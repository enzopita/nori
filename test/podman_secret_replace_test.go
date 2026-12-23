package test

import (
	"crypto/rand"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
)

// checkForgot checks that neither Podman nor anything else of the machine has a value of a
// secret anymore.
func (m *podmanMachine) checkForgot(value string) {
	m.t.Helper()
	m.checkKeepsNothing(value)
	for _, name := range m.secretsOf(m.projects[0]) {
		if strings.Contains(m.run("podman", "secret", "inspect", "--showsecret", "--format", "{{.SecretData}}", name), value) {
			m.t.Errorf("the secret %s of Podman still has a value from before", name)
		}
	}
}

func TestPodmanAppsReceiveTheNewValueOfASecret(t *testing.T) {
	t.Parallel()
	m := newPodmanMachine(t)
	_, admin, agent := m.joinWithProjects("blog")
	registry := m.startRegistry()
	plain := registry.push("plain", appImage{command: []string{"serve", "hello"}})
	first := rand.Text()
	admin.createSecret("blog/PASSWORD", first)
	admin.createSecret("blog/OTHER", secretValue)
	db := admin.createdApp("blog/db", "-e", "A="+asSecret("PASSWORD"), "--image", registry.push("db", appImage{
		command: []string{"serve", "hello"}, healthCheck: []string{"CMD", "/" + appProgram, "check"}, ofDocker: true,
	}))
	web := admin.createdApp("blog/web", "--image", plain, "--depends-on", "db=healthy", "-e", "URL=db://me:"+asSecret("PASSWORD")+"@db",
		"-e", "B="+asSecret("OTHER"), "--secret-file", "PASSWORD:/run/secrets/password")
	stopped := admin.createdApp("blog/stopped", "--image", plain, "-e", "A="+asSecret("PASSWORD"))
	admin.changed("stop", "blog/stopped")
	apart := admin.createdApp("blog/apart", "--image", plain, "-e", "B="+asSecret("OTHER"))
	container := m.container(apart)
	check := func(value string) {
		t.Helper()
		m.checkEnvironment(db, map[string]string{"A": value})
		m.checkEnvironment(web, map[string]string{"URL": "db://me:" + value + "@db", "B": secretValue})
		if _, got := m.fileOf(web, "/run/secrets/password"); got != value {
			t.Errorf("the file of web has another value than %q", value)
		}
		m.checkShowsNoSecret(web)
	}
	check(first)

	second := rand.Text()
	if r := admin.replaceSecret("PASSWORD", second); r.exitCode != 0 {
		t.Fatalf("secret replace exited with %d: %s", r.exitCode, r.stderr)
	}
	o := admin.operation(admin.lastReplacement())
	if want := map[string]string{"db": "updated", "web": "updated", "stopped": "prepared"}; !maps.Equal(o.results(), want) {
		t.Errorf("the apps are %v, want %v", o.results(), want)
	}
	check(second)
	m.checkForgot(first)
	if now := m.container(apart); now != container {
		t.Errorf("the app that does not use the secret has the container %q, want still %q", now, container)
	}
	m.run("systemctl", "--user", "restart", appPrefix+web.ID)
	check(second)
	if state := m.property(stopped, "ActiveState"); state != "inactive" {
		t.Errorf("the app that someone stopped is %s", state)
	}
	admin.changed("start", "blog/stopped")
	m.checkEnvironment(stopped, map[string]string{"A": second})

	// While its machine is offline, an app keeps what it has.
	agent.stop()
	admin.waitForMachine("web", false)
	third := rand.Text()
	if r := admin.replaceSecret("PASSWORD", third, "--skip-offline"); r.exitCode != 0 {
		t.Fatalf("secret replace exited with %d: %s", r.exitCode, r.stderr)
	}
	m.startAgent("agent", "--data", m.data)
	admin.waitForMachine("web", true)
	check(second)
	for _, name := range []string{"db", "web", "stopped"} {
		if shown := admin.nori("", "app", "show", "blog/"+name).stdout; !strings.Contains(shown, "Outdated: ") {
			t.Errorf("app show does not say that %s is outdated:\n%s", name, shown)
		}
		admin.changed("apply", "blog/"+name)
	}
	check(third)
	m.checkForgot(second)
	states := map[string]string{}
	for _, a := range admin.apps() {
		states[a.Name] = a.State
		if len(a.Drift) != 0 {
			t.Errorf("%s has the drift %+v, want none", a.Name, a.Drift)
		}
	}
	if want := map[string]string{"db": "healthy", "web": "running", "stopped": "running", "apart": "running"}; !maps.Equal(states, want) {
		t.Errorf("the apps are %v, want %v", states, want)
	}
	if got := admin.nori("", "secret", "list", "blog").stdout; strings.Contains(got, "outdated") {
		t.Errorf("once each app was applied again, secret list prints:\n%s", got)
	}
}

func TestPodmanJobReceivesTheNewValueOfASecretTheNextTimeThatItRuns(t *testing.T) {
	t.Parallel()
	m := newPodmanMachine(t)
	_, admin, _ := m.joinWithProjects("blog")
	first, second, third := rand.Text(), rand.Text(), rand.Text()
	admin.createSecret("blog/PASSWORD", first)
	started := readJSON[appOperation](admin, "app", "create", "blog/migrate", "--job", "--no-wait",
		"--image", m.startRegistry().push("1", appImage{command: []string{"serve", "hello"}}),
		"-e", "A="+asSecret("PASSWORD"), "--secret-file", "PASSWORD:/run/secrets/password", "--volume", "data:/data")
	replaces := func(value string) {
		t.Helper()
		if r := admin.replaceSecret("PASSWORD", value); r.exitCode != 0 {
			t.Fatalf("secret replace exited with %d: %s", r.exitCode, r.stderr)
		}
		if got, want := admin.operation(admin.lastReplacement()).results(), map[string]string{"migrate": "prepared"}; !maps.Equal(got, want) {
			t.Errorf("the apps are %v, want %v", got, want)
		}
	}
	// ends checks that the job runs with a value, and ends it.
	ends := func(value string) app {
		t.Helper()
		job := admin.jobNow()
		m.checkEnvironment(job, map[string]string{"A": value})
		if _, content := m.fileOf(job, "/run/secrets/password"); content != value {
			t.Errorf("the file of the job has another value than %q", value)
		}
		m.checkShowsNoSecret(job)
		m.signalsJob(job, "TERM")
		waitAtMost(t, operationPatience, "the job ends", func() bool { return admin.operation(started.ID).EndedAt != "" })
		if o := admin.operation(started.ID); o.Result != "succeeded" {
			t.Fatalf("the job has %s (%s)", o.Result, o.Reason)
		}
		m.checkGone("migrate", job)
		return job
	}

	admin.waitForJob(started.ID)
	container := m.container(admin.jobNow())
	replaces(second)
	if now := m.container(admin.jobNow()); now != container {
		t.Errorf("the job that ran has the container %q, want still %q", now, container)
	}
	ends(first)

	started = readJSON[appOperation](admin, "app", "run", "blog/migrate", "--no-wait")
	admin.waitForJob(started.ID)
	m.checkForgot(first)
	job := ends(second)

	replaces(third) // while it does not run
	m.checkForgot(second)
	if starts := m.starts(job); starts != 2 {
		t.Errorf("the job started %d times, want 2, because a new value does not run it", starts)
	}
	started = readJSON[appOperation](admin, "app", "run", "blog/migrate", "--no-wait")
	admin.waitForJob(started.ID)
	ends(third)
	if drift := admin.jobNow().Drift; len(drift) != 0 {
		t.Errorf("the job has the drift %+v, want none", drift)
	}
}

// Podman gets the secrets one after the other, so with many of them there is time to cancel the
// run when it has only some.
func TestPodmanCancelledRunOfAJobLeavesNothingOfTheNewValue(t *testing.T) {
	t.Parallel()
	m := newPodmanMachine(t)
	_, admin, _ := m.joinWithProjects("blog")
	first, second := rand.Text(), rand.Text()
	admin.createSecret("blog/PASSWORD", first)
	args := []string{
		"app", "create", "blog/migrate", "--job", "--no-wait", "--file", admin.personFile("migrate.conf", "level = info", 0o600) + ":/etc/migrate.conf",
		"--image", m.startRegistry().push("1", appImage{command: []string{"serve", "hello"}}),
	}
	for i := range 30 {
		args = append(args, "--secret-file", fmt.Sprintf("PASSWORD:/run/secrets/%d", i))
	}
	ends := func(started appOperation) {
		t.Helper()
		m.signalsJob(admin.jobNow(), "TERM")
		waitAtMost(t, operationPatience, "the job ends", func() bool { return admin.operation(started.ID).EndedAt != "" })
		if o := admin.operation(started.ID); o.Result != "succeeded" {
			t.Fatalf("the job has %s (%s)", o.Result, o.Reason)
		}
	}
	started := readJSON[appOperation](admin, args...)
	admin.waitForJob(started.ID)
	if r := admin.replaceSecret("PASSWORD", second); r.exitCode != 0 {
		t.Fatalf("secret replace exited with %d: %s", r.exitCode, r.stderr)
	}
	ends(started)
	job := admin.jobNow()
	files := func() []string {
		t.Helper()
		entries, err := os.ReadDir(m.filesOf(appPrefix + job.ID))
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, entry := range entries {
			names = append(names, entry.Name())
		}
		return names
	}
	traces, filesBefore := m.traces(m.projects[0]), files()

	cancelled := readJSON[appOperation](admin, "app", "run", "blog/migrate", "--no-wait")
	waitAtMost(t, operationPatience, "Podman has the new value", func() bool {
		return strings.Contains(m.run("podman", "secret", "ls", "--format", "{{.Name}}"), appPrefix+job.ID+"-"+cancelled.ID+"-")
	})
	if r := admin.cancel(cancelled.ID); r.exitCode != 0 {
		t.Fatalf("operation cancel exited with %d: %s", r.exitCode, r.stderr)
	}
	ended := admin.operation(cancelled.ID)
	if ended.Result != "cancelled" {
		t.Fatalf("the run has %s (%s), want cancelled", ended.Result, ended.Reason)
	}
	if want := "starting"; slices.Contains(ended.steps(), want) {
		t.Fatalf("the run has the steps %q, want them not to have %q", ended.steps(), want)
	}
	m.checkForgot(second)
	if now := m.traces(m.projects[0]); now != traces {
		t.Errorf("after the run was cancelled, the machine has\n%s\nwant what it had before:\n%s", now, traces)
	}
	if now := files(); !slices.Equal(now, filesBefore) {
		t.Errorf("after the run was cancelled, the machine has the files %v of the job, want %v", now, filesBefore)
	}
	m.checkGone("migrate", job)

	next := readJSON[appOperation](admin, "app", "run", "blog/migrate", "--no-wait")
	admin.waitForJob(next.ID)
	if _, content := m.fileOf(job, "/run/secrets/29"); content != second {
		t.Error("the next run does not have the new value")
	}
	m.checkForgot(first)
	ends(next)
}
