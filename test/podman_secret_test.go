package test

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// fileOf returns the owner, the group and the mode of a file of an app, and its
// content, as a program of the app finds them.
func (m *podmanMachine) fileOf(of app, path string) (owner, content string) {
	m.t.Helper()
	printed := m.run("podman", "exec", appPrefix+of.ID, "/"+appProgram, "file", path)
	owner, content, _ = strings.Cut(printed, "\n")
	return owner, content
}

// checkShowsNoSecret fails the test if one of its secrets is where every program of the
// user, or a copy of the configuration, shows it.
func (m *podmanMachine) checkShowsNoSecret(of app) {
	m.t.Helper()
	name := appPrefix + of.ID
	checkNoSecret(m.t, "the unit", []byte(m.unitOf(of.ID)))
	checkNoSecret(m.t, "podman inspect", []byte(m.run("podman", "container", "inspect", name)))
	for _, project := range m.projects {
		inspected := m.run("podman", append([]string{"secret", "inspect"}, m.secretsOf(project)...)...)
		checkNoSecret(m.t, "podman secret inspect", []byte(inspected))
	}
	checkNoSecret(m.t, "the service", []byte(m.run("systemctl", "--user", "show", name)))
	checkNoSecret(m.t, "the arguments of programs", []byte(m.run("ps", "-ww", "-e", "-o", "args")))
	checkNoSecret(m.t, "the events of Podman", []byte(m.run("podman", "events", "--stream=false", "--since", "10m")))
	checkNoSecret(m.t, "the journal", []byte(m.journalWith(of)))
}

// journalWith returns all that the journal keeps of the last minutes, with what it says
// about who wrote it. It has to know the app.
func (m *podmanMachine) journalWith(of app) string {
	m.t.Helper()
	journal := m.run("journalctl", "--user", "--no-pager", "--output", "export", "--since", "-10min")
	if !strings.Contains(journal, appPrefix+of.ID) {
		m.t.Errorf("the journal says nothing about the app, in %d bytes", len(journal))
	}
	return journal
}

func TestPodmanAppReceivesItsSecretsExactly(t *testing.T) {
	t.Parallel()
	m := newPodmanMachine(t)
	s, admin, _ := m.joinWithProjects("blog")
	image := m.startRegistry().push("1", appImage{command: []string{"serve", "hello"}})
	tool, token := newTool(t, s), admin.createToken("tool", "admin")
	arguments := []string{"--image", image}
	variables, files := map[string]string{}, map[string]string{}
	for name, value := range hostileValues {
		if value == "" {
			continue // no secret is empty
		}
		value += " walrus-7 " + value // long enough to look for it
		tool.createSecretExactly(token, name, value)
		arguments = append(arguments, "-e", "WHOLE_"+name+"="+asSecret(name), "-e", "PART_"+name+"=a "+asSecret(name)+asSecret(name)+" b",
			"--secret-file", name+":/run/secrets/"+name)
		variables["WHOLE_"+name], variables["PART_"+name] = value, "a "+value+value+" b"
		files["/run/secrets/"+name] = value
	}

	created := admin.createdApp("blog/web", arguments...)
	check := func() {
		t.Helper()
		m.checkEnvironment(created, variables)
		for _, path := range slices.Sorted(maps.Keys(files)) {
			if _, got := m.fileOf(created, path); got != files[path] {
				t.Errorf("%s has %q, want %q", path, got, files[path])
			}
		}
		m.checkShowsNoSecret(created)
	}
	check()
	m.run("systemctl", "--user", "restart", appPrefix+created.ID)
	check()

	// Without them, the app cannot start again.
	m.run("podman", append([]string{"secret", "rm"}, m.secretsOf(m.projects[0])...)...)
	admin.changed("apply", "blog/web")
	check()
	if drift := admin.appNow().Drift; len(drift) != 0 {
		t.Errorf("the app has the drift %+v, want none", drift)
	}
}

func TestPodmanSecretFileHasItsOwnerAndMode(t *testing.T) { //nolint:tparallel // as below
	t.Parallel()
	m := newPodmanMachine(t)
	_, admin, _ := m.joinWithProjects("blog")
	image := m.startRegistry().push("1", appImage{command: []string{"serve", "hello"}})
	largest := strings.Repeat("walrus-7", 32<<10)
	admin.createSecret("blog/SMALLEST", "x")
	admin.createSecret("blog/LARGEST", largest)

	created := admin.createdApp("blog/web", "--image", image,
		"--secret-file", "SMALLEST:/run/secrets/usual",
		"--secret-file", "LARGEST:/run/secrets/key:user=999,group=1000,mode=0400",
		"--secret-file", "LARGEST:/new/folder/of/the/app/key:user=65535,group=65535,mode=640",
		"--secret-file", "SMALLEST:/etc/ends:group=7,mode=0000",
		"--volume", "keys:/var/keys", "--secret-file", "LARGEST:/var/keys/inside/key:mode=0444")
	for path, want := range map[string]struct{ owner, content string }{ //nolint:paralleltest // the cases share an app
		"/run/secrets/usual":         {"0 0 0444", "x"},
		"/run/secrets/key":           {"999 1000 0400", largest},
		"/new/folder/of/the/app/key": {"65535 65535 0640", largest},
		"/etc/ends":                  {"0 7 0000", "x"},
		"/var/keys/inside/key":       {"0 0 0444", largest},
	} {
		t.Run(path, func(t *testing.T) {
			m := m.in(t)
			owner, content := m.fileOf(created, path)
			if owner != want.owner {
				t.Errorf("it is of %q, want %q", owner, want.owner)
			}
			if content != want.content {
				t.Errorf("it has %d bytes, and not the %d of its secret", len(content), len(want.content))
			}
		})
	}
	m.checkShowsNoSecret(created)
}

func TestPodmanAppReceivesAsManySecretsAsItCanHave(t *testing.T) {
	t.Parallel()
	m := newPodmanMachine(t)
	s, admin, _ := m.joinWithProjects("blog")
	image := m.startRegistry().push("1", appImage{command: []string{"serve", "hello"}})
	tool, token := newTool(t, s), admin.createToken("tool", "admin")
	arguments := []string{"--image", image}
	want := largeVariables(growsInJSON, 0)
	for _, name := range slices.Sorted(maps.Keys(want)) {
		tool.createSecretExactly(token, name, want[name])
		arguments = append(arguments, "-e", name+"="+asSecret(name))
	}
	files := map[string]string{}
	for i := range 4 {
		name, path := fmt.Sprintf("FILE_%d", i), fmt.Sprintf("/run/secrets/%d", i)
		files[path] = strings.Repeat(growsInJSON, 256<<10-1) + fmt.Sprint(i)
		tool.createSecretExactly(token, name, files[path])
		arguments = append(arguments, "--secret-file", name+":"+path)
	}

	created := admin.createdApp("blog/web", arguments...)
	m.checkEnvironment(created, want)
	for path, content := range files {
		if _, got := m.fileOf(created, path); got != content {
			t.Errorf("%s has %d bytes, and not the %d of its secret", path, len(got), len(content))
		}
	}
}

// createChecking creates the app blog/web, whose health check and a variable have a
// secret with this value.
func (m *podmanMachine) createChecking(s *server, admin *computer, value string) app {
	m.t.Helper()
	image := m.startRegistry().push("1", appImage{command: []string{"serve", "hello"}})
	tool, token := newTool(m.t, s), admin.createToken("tool", "admin")
	tool.createSecretExactly(token, "CHECKED", value)
	document, err := json.Marshal(map[string]any{
		"image": image, "variables": map[string]string{"EXPECTED": asSecret("CHECKED")},
		"health_check": map[string]any{"test": []string{"CMD", "/" + appProgram, "same", asSecret("CHECKED")}, "interval": "1s"},
	})
	if err != nil {
		m.t.Fatal(err)
	}

	response := tool.send(http.MethodPost, "/api/v1/projects/blog/apps", "Bearer "+token,
		strings.NewReader(`{"name":"web","document":`+string(document)+`}`))
	answered := readAll(m.t, response)
	if response.StatusCode != http.StatusAccepted {
		m.t.Fatalf("the server answered %s: %s", response.Status, answered)
	}
	var started appOperation
	if err := json.Unmarshal([]byte(answered), &started); err != nil {
		m.t.Fatal(err)
	}
	exposesSecrets(m.t, started.AppID)
	waitAtMost(m.t, operationPatience, "the operation ends", func() bool { return admin.operation(started.ID).EndedAt != "" })
	if o := admin.operation(started.ID); o.Result != "succeeded" {
		m.t.Fatalf("the operation has %s: %s", o.Result, o.Reason)
	}
	return admin.appNow()
}

func TestPodmanHealthCheckReceivesItsSecretsExactly(t *testing.T) {
	t.Parallel()
	m := newPodmanMachine(t)
	s, admin, _ := m.joinWithProjects("blog")
	mark := rand.Text()
	hostile := mark
	for _, name := range slices.Sorted(maps.Keys(hostileValues)) {
		hostile += " " + hostileValues[name]
	}

	created := m.createChecking(s, admin, hostile)
	m.run("systemctl", "--user", "restart", appPrefix+created.ID)
	admin.changed("change", "blog/web", "-e", "LEVEL=debug")
	admin.changed("apply", "blog/web")
	now := admin.appNow()
	if now.State != "healthy" {
		t.Errorf("the app is %s, want healthy", now.State)
	}
	if len(now.Drift) != 0 {
		t.Errorf("the app has the drift %+v, want none", now.Drift)
	}
	var test []string
	inspected := m.run("podman", "container", "inspect", "--format", "{{json .Config.Healthcheck.Test}}", appPrefix+created.ID)
	if err := json.Unmarshal([]byte(inspected), &test); err != nil {
		t.Fatal(err)
	}
	if want := []string{"CMD", "/" + appProgram, "same", hostile}; !slices.Equal(test, want) {
		t.Errorf("Podman runs %q, want %q", test, want)
	}
	// It keeps the arguments of the programs that write to it.
	if strings.Contains(m.journalWith(created), mark) {
		t.Error("the journal has the secret")
	}
	waitUntilForgotten(t, m.data)
}

func TestPodmanCommandReceivesItsSecretsExactly(t *testing.T) {
	t.Parallel()
	m := newPodmanMachine(t)
	s, admin, _ := m.joinWithProjects("blog")
	image := m.startRegistry().push("1", appImage{command: []string{"end", "3", "0s"}})
	tool, token := newTool(t, s), admin.createToken("tool", "admin")
	mark := rand.Text()
	command, want := []string{"serve", "hello"}, []string{"/" + appProgram, "serve", "hello"}
	for _, name := range slices.Sorted(maps.Keys(hostileValues)) {
		if name == "NOT_CHARACTERS" { // no unit can have these
			continue
		}
		value := mark + hostileValues[name]
		tool.createSecretExactly(token, name, value)
		command = append(command, asSecret(name), "$"+asSecret(name)+asSecret(name)+asSecret(name)+" b")
		want = append(want, value, asSecret(name)+value+value+" b")
	}

	created := admin.createdApp("blog/web", slices.Concat([]string{"--image", image, "--"}, command)...)
	exposesSecrets(t, created.ID)
	m.checkArguments(created, want)
	m.run("systemctl", "--user", "restart", appPrefix+created.ID)
	m.checkArguments(created, want)
	admin.changed("change", "blog/web", "-e", "LEVEL=debug")
	m.checkArguments(admin.appNow(), want)
	// It keeps the arguments of the programs that write to it.
	if strings.Contains(m.journalWith(created), mark) {
		t.Error("the journal has a secret")
	}
	waitUntilForgotten(t, m.data)
}

func TestPodmanAppReceivesItsSecretsOnlyWhenItStarts(t *testing.T) {
	t.Parallel()
	m := newPodmanMachine(t)
	_, admin, _ := m.joinWithProjects("blog")
	registry := m.startRegistry()
	plain := registry.push("plain", appImage{command: []string{"serve", "hello"}})
	db := admin.createdApp("blog/db", "--image", registry.push("db", servingWithCheck("hello")))
	admin.createSecret("blog/PASSWORD", secretValue)
	waits := func() appOperation {
		t.Helper()
		m.run("podman", "exec", appPrefix+db.ID, "/"+appProgram, "break")
		started := readJSON[appOperation](admin, "app", "create", "blog/web", "--image", plain, "--depends-on", "db=healthy",
			"-e", "PASSWORD="+asSecret("PASSWORD"), "--secret-file", "PASSWORD:/run/secrets/password", "--no-wait")
		admin.waitLongerForStep(started.ID, "waiting")
		if secrets := m.secretsOf(m.projects[0]); len(secrets) != 0 {
			t.Errorf("while the app waits, Podman has the secrets %v, want none", secrets)
		}
		return started
	}

	if r := admin.cancel(waits().ID); r.exitCode != 0 {
		t.Fatalf("operation cancel exited with %d: %s", r.exitCode, r.stderr)
	}
	if secrets := m.secretsOf(m.projects[0]); len(secrets) != 0 {
		t.Errorf("after the creation was cancelled, Podman has the secrets %v, want none", secrets)
	}

	started := waits()
	m.run("podman", "exec", appPrefix+db.ID, "/"+appProgram, "mend")
	if r := admin.operate("operation", "watch", started.ID); r.exitCode != 0 {
		t.Fatalf("the operation exited with %d: %s", r.exitCode, r.stderr)
	}
	web := admin.appNow()
	m.checkEnvironment(web, map[string]string{"PASSWORD": secretValue})
	if _, got := m.fileOf(web, "/run/secrets/password"); got != secretValue {
		t.Errorf("the app has the file %q, want %q", got, secretValue)
	}
	m.checkShowsNoSecret(web)
}

// The journal keeps the arguments of a program that writes to it, and the ones of Podman
// have the secret. A person still has to find there why the app does not start.
func TestPodmanJournalSaysWhyAnAppWithASecretInItsHealthCheckDoesNotStart(t *testing.T) {
	t.Parallel()
	m := newPodmanMachine(t)
	s, admin, _ := m.joinWithProjects("blog")
	mark := rand.Text()
	created := m.createChecking(s, admin, mark)
	name := appPrefix + created.ID
	m.run("systemctl", "--user", "stop", name)
	m.run("podman", append([]string{"secret", "rm"}, m.secretsOf(m.projects[0])...)...)

	if _, err := m.try("systemctl", "--user", "start", name); err == nil {
		t.Error("the app starts without its secret")
	}
	waitUntil(t, "the journal says why", func() bool { return strings.Contains(m.journal(name), "no such secret") })
	if strings.Contains(m.journalWith(created), mark) {
		t.Error("the journal has the secret")
	}
	admin.changed("remove", "blog/web", "--yes")
	if left, err := filepath.Glob(filepath.Join(os.Getenv("XDG_RUNTIME_DIR"), name+"*")); err != nil {
		t.Fatal(err)
	} else if len(left) != 0 {
		t.Errorf("without the app, the machine has %q, want nothing", left)
	}
	waitUntilForgotten(t, m.data)
}

// checkLogsHaveNot fails the test if a secret is where what a program did stays: in the
// journal, in the log of the app, in the audit log, or in the reason of the last operation,
// which did not end well. The test looks by itself for its secrets in all that nori prints.
func (m *podmanMachine) checkLogsHaveNot(mark string, admin *computer, of app) {
	m.t.Helper()
	entries := admin.auditLog()
	m.checkLogsOfOperation(mark, admin, admin.operation(entries[len(entries)-1].Operation), of)
}

// checkLogsOfOperation does the same for an operation.
func (m *podmanMachine) checkLogsOfOperation(mark string, admin *computer, o appOperation, of app) {
	m.t.Helper()
	if journal := m.journalWith(of); strings.Contains(journal, mark) {
		for line := range strings.Lines(journal) {
			if strings.Contains(line, mark) {
				m.t.Errorf("after %q, the journal has the secret: %.300s", o.Reason, strings.ReplaceAll(line, mark, "<secret>"))
			}
		}
	}
	if o.Reason == "" {
		m.t.Errorf("the operation is %+v, want one that did not end well", o)
	}
	admin.logsOf(o.Project+"/"+o.App, "--operation", o.ID)
}

// If a program cannot run, Podman and what it uses write its name to the journal, and to
// the log of the app, which everyone with read sees.
func TestPodmanSecretAsTheNameOfAProgramIsNotTried(t *testing.T) {
	t.Parallel()
	m := newPodmanMachine(t)
	_, admin, _ := m.joinWithProjects("blog")
	image := m.startRegistry().push("1", appImage{noEntrypoint: true, command: []string{"/" + appProgram, "serve", "hello"}})
	mark := rand.Text()
	admin.createSecret("blog/PASSWORD", mark)
	named := []string{"--image", image, "--ready-timeout", "10s", "--", asSecret("PASSWORD"), "x"}

	r := admin.createApp(append([]string{"blog/web"}, named...)...)
	if r.exitCode != exitNotDone {
		t.Errorf("app create exited with %d, want %d: %s", r.exitCode, exitNotDone, r.stderr)
	}
	if want := "command[0]: the name of the program cannot have a secret"; !strings.Contains(r.stderr, want) {
		t.Errorf("app create printed %q, want it to say %q", r.stderr, want)
	}
	if r := admin.createApp("blog/migrate", "--job", "--image", image, "--", "/"+asSecret("PASSWORD"), "x"); r.exitCode != exitNotDone {
		t.Errorf("app create --job exited with %d, want %d: %s", r.exitCode, exitNotDone, r.stderr)
	}
	if found := m.traces(m.projects[0]); found != "" {
		t.Errorf("the machine has this, want nothing:\n%s", found)
	}
	created := admin.createdApp("blog/web", "--image", image)
	container := m.container(created)
	if r := admin.change("change", "blog/web", named[2:]...); r.exitCode == 0 {
		t.Error("app change put the secret in the name of the program")
	}
	if now := m.container(created); now != container {
		t.Errorf("the app has the container %q, want the one that it had: %q", now, container)
	}
	m.checkLogsHaveNot(mark, admin, created)
	waitUntilForgotten(t, m.data)
}

func TestPodmanLogsHaveNoSecretThatAProgramWouldReceiveIfItRan(t *testing.T) {
	t.Parallel()
	for name, program := range map[string]string{"a program that does not exist": "/missing", "a file that is no program": "/run/broken"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := newPodmanMachine(t)
			_, admin, _ := m.joinWithProjects("blog")
			created := admin.createdApp("blog/web", "--image", m.startRegistry().push("1", appImage{command: []string{"serve", "hello"}}))
			exposesSecrets(t, created.ID)
			mark := rand.Text()
			admin.createSecret("blog/PASSWORD", mark)
			admin.createSecret("blog/BROKEN", "not a program")

			r := admin.change("change", "blog/web", "--ready-timeout", "10s", "--secret-file", "BROKEN:/run/broken:mode=0555",
				"--entrypoint", program, "--", "--password", asSecret("PASSWORD"))
			if r.exitCode != exitNotDone {
				t.Errorf("app change exited with %d, want %d: %s", r.exitCode, exitNotDone, r.stderr)
			}
			if strings.Contains(r.stderr, mark) {
				t.Errorf("app change printed the secret: %s", r.stderr)
			}
			waitUntil(t, "the journal names the program", func() bool { return strings.Contains(m.journalWith(created), program) })
			m.checkLogsHaveNot(mark, admin, created)
			waitUntilForgotten(t, m.data)
		})
	}
}

// If the program of a health check cannot run, some versions of Podman write its name to the
// journal each time that they try. So Nori takes no secret there, and what is left to check
// is that Podman writes nothing else of the check.
func TestPodmanLogsHaveNoSecretOfAHealthCheckThatFails(t *testing.T) { //nolint:tparallel // as below
	t.Parallel()
	m := newPodmanMachine(t)
	s, admin, _ := m.joinWithProjects("blog")
	image := m.startRegistry().push("1", appImage{command: []string{"serve", "hello"}})
	mark := rand.Text()
	admin.createSecret("blog/PASSWORD", mark)
	admin.createSecret("blog/BROKEN", "not a program")
	tool, token := newTool(t, s), admin.createToken("tool", "admin")
	create := func(name, test string) *http.Response {
		return tool.send(http.MethodPost, "/api/v1/projects/blog/apps", "Bearer "+token, strings.NewReader(
			`{"name":"`+name+`","document":{"image":"`+image+`","ready_timeout":"10s","variables":{"EXPECTED":"another"},`+
				`"secret_files":[{"secret":"BROKEN","path":"/run/broken","mode":"0555"},{"secret":"BROKEN","path":"/run/text","mode":"0444"}],`+
				`"health_check":{"test":`+test+`,"interval":"1s"}}}`))
	}
	checkRefusedOption(t, create("web", `["CMD","/missing/${PASSWORD}","x"]`), "body.document.health_check.test", "Give it the secret in an argument", mark)

	started := map[string]appOperation{} // all at the same time, because each one takes the whole limit
	for name, test := range map[string]string{
		"fails":     `["CMD","/` + appProgram + `","same","${PASSWORD}"]`,
		"missing":   `["CMD","/missing","${PASSWORD}"]`,
		"broken":    `["CMD","/run/broken","${PASSWORD}"]`,
		"text":      `["CMD","/run/text","${PASSWORD}"]`,
		"shell-out": `["CMD-SHELL","check ${PASSWORD}"]`, // the image has no shell
	} {
		answered := readAll(t, create(name, test))
		var o appOperation
		if err := json.Unmarshal([]byte(answered), &o); err != nil {
			t.Fatalf("the server answered %s, want an operation: %v", answered, err)
		}
		if o.AppID == "" {
			t.Fatalf("the server answered %s, want an operation of an app", answered)
		}
		exposesSecrets(t, o.AppID)
		started[name] = o
	}
	for name, o := range started { //nolint:paralleltest // the cases share a server
		t.Run(name, func(t *testing.T) {
			m := m.in(t)
			admin := admin.in(t)
			waitAtMost(t, operationPatience, "the operation ends", func() bool { return admin.operation(o.ID).EndedAt != "" })
			o := admin.operation(o.ID)
			if o.Result != "failed" {
				t.Errorf("the operation has %s, want failed", o.Result)
			}
			if want := "its health check did not pass within 10s"; !strings.Contains(o.Reason, want) {
				t.Errorf("the reason is %q, want it to say %q", o.Reason, want)
			}
			m.checkLogsOfOperation(mark, admin, o, readJSON[app](admin, "app", "show", "blog/"+name))
		})
	}
	waitUntilForgotten(t, m.data)
}
