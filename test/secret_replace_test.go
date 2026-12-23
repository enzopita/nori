package test

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
)

// newSecretValue is the one that replaces secretValue.
const newSecretValue = "walrus-9 \"newer\" $HOME %s"

// replacedApp is what nori says about an app in the replacement of a secret.
type replacedApp struct {
	App     string `json:"app"`
	AppID   string `json:"app_id"`
	Machine string `json:"machine"`
	Result  string `json:"result"`
	Reason  string `json:"reason"`
}

// replaceSecret replaces a secret of the project blog without being asked.
func (c *computer) replaceSecret(name, value string, args ...string) result {
	c.t.Helper()
	return c.operateWith(value, append([]string{"secret", "replace", "blog/" + name, "--yes"}, args...)...)
}

// seenUses returns what replacing the secret PASSWORD of the project blog takes.
func (c *computer) seenUses() string {
	c.t.Helper()
	response := newTool(c.t, c.server).call("GET", "/api/v1/projects/blog/secrets/PASSWORD/uses", "Bearer "+c.server.token())
	var uses struct {
		Seen string `json:"seen"`
	}
	if err := json.Unmarshal([]byte(readAll(c.t, response)), &uses); err != nil {
		c.t.Fatal(err)
	}
	return uses.Seen
}

// results says what happened to each app in the replacement of a secret, by its name.
func (o appOperation) results() map[string]string {
	results := map[string]string{}
	for _, a := range o.Apps {
		results[a.App] = a.Result
	}
	return results
}

// valuesInPodman returns the values of all the secrets that Podman has, in order.
func (c *computer) valuesInPodman() []string {
	c.t.Helper()
	var values []string
	for _, path := range c.secretsOfPodman() {
		value, err := os.ReadFile(path)
		if err != nil {
			c.t.Fatal(err)
		}
		values = append(values, string(value))
	}
	slices.Sort(values)
	return values
}

func TestReplacedSecretReachesEveryAppThatUsesIt(t *testing.T) { //nolint:tparallel // as below
	t.Parallel()
	admin, db, web := startServerWithTwoMachines(t)
	admin.createSecret("blog/PASSWORD", secretValue)
	admin.createSecret("blog/OTHER", "another "+secretValue)
	api := admin.createdApp("blog/api", "--machine", "db", "-e", "A="+asSecret("PASSWORD"), "-e", "B="+asSecret("OTHER"))
	site := admin.createdApp("blog/web", "--machine", "web", "--secret-file", "PASSWORD:/run/a")
	worker := admin.createdApp("blog/worker", "--machine", "web", "-e", "A="+asSecret("PASSWORD"))
	admin.changed("stop", "blog/worker")
	plain := admin.createdApp("blog/plain", "--machine", "web", "-e", "B="+asSecret("OTHER"))
	before := admin.secrets("blog")[1]

	r := admin.replaceSecret("PASSWORD", newSecretValue)
	if r.exitCode != 0 {
		t.Fatalf("secret replace exited with %d: %s", r.exitCode, r.stderr)
	}
	want := "Replaced the secret PASSWORD of the project blog:\n" +
		"  api on db: updated, and running with the new value\n" +
		"  web on web: updated, and running with the new value\n" +
		"  worker on web: prepared: it is stopped, and gets the new value once it starts\n"
	if r.stdout != want {
		t.Errorf("secret replace printed:\n%s\nwant:\n%s", r.stdout, want)
	}

	found := db.variablesInSecrets(api.ID)
	if found["A"] != newSecretValue {
		t.Errorf("api has A=%q, want %q", found["A"], newSecretValue)
	}
	if found["B"] != "another "+secretValue {
		t.Errorf("api has B=%q, want %q", found["B"], "another "+secretValue)
	}
	if got := web.filesInSecrets(site.ID)["/run/a uid=0,gid=0,mode=0444"]; got != newSecretValue {
		t.Errorf("web receives %q, want the new value", got)
	}
	for name, test := range map[string]struct { //nolint:paralleltest // the cases share a server
		machine    *computer
		app        app
		containers int
		state      string
	}{
		"api":    {db, api, 2, "running"},
		"web":    {web, site, 2, "running"},
		"worker": {web, worker, 1, "stopped"},
		"plain":  {web, plain, 1, "running"},
	} {
		t.Run(name, func(t *testing.T) {
			admin := admin.in(t)
			if got := test.machine.in(t).containersOf(test.app.ID); got != test.containers {
				t.Errorf("it had %d containers in all, want %d", got, test.containers)
			}
			now := readJSON[app](admin, "app", "show", "blog/"+name)
			if now.State != test.state {
				t.Errorf("it is %s, want %s", now.State, test.state)
			}
			if len(now.Drift) != 0 {
				t.Errorf("it has the drift %+v, want none", now.Drift)
			}
		})
	}
	if got, want := web.valuesInPodman(), []string{"another " + secretValue, newSecretValue, newSecretValue}; !slices.Equal(got, want) {
		t.Errorf("the machine web has the values %q, want %q", got, want)
	}

	admin.changed("start", "blog/worker")
	if got := web.variablesInSecrets(worker.ID)["A"]; got != newSecretValue {
		t.Errorf("once it starts, worker receives %q, want the new value", got)
	}
	after := admin.secrets("blog")[1]
	if after.ID != before.ID {
		t.Errorf("the secret has the ID %s, want %s", after.ID, before.ID)
	}
	if !slices.Equal(after.Apps, before.Apps) {
		t.Errorf("the secret has the apps %q, want %q", after.Apps, before.Apps)
	}
}

// part returns how the part of an app in an operation goes, or ended.
func (o appOperation) part(appName string) (result string, steps []string) {
	for _, p := range o.Parts {
		if p.App != appName {
			continue
		}
		for _, step := range p.Steps {
			steps = append(steps, step.Step)
		}
		return p.Result, steps
	}
	return "", nil
}

// partOf returns the ID of the part of an app in an operation.
func (o appOperation) partOf(appName string) string {
	for _, p := range o.Parts {
		if p.App == appName {
			return p.ID
		}
	}
	return ""
}

// waitForPartOf waits until the part of an app in an operation began a step.
func (c *computer) waitForPartOf(id, appName, step string) {
	c.t.Helper()
	waitUntil(c.t, "the part of "+appName+" begins the step "+step, func() bool {
		_, steps := c.operation(id).part(appName)
		return slices.Contains(steps, step)
	})
}

// startsReplacement replaces the secret PASSWORD without waiting for its end.
func (c *computer) startsReplacement() appOperation {
	c.t.Helper()
	r := c.replaceSecret("PASSWORD", newSecretValue, "--no-wait", "--json")
	if r.exitCode != 0 {
		c.t.Fatalf("secret replace exited with %d: %s", r.exitCode, r.stderr)
	}
	var started appOperation
	if err := json.Unmarshal([]byte(r.stdout), &started); err != nil {
		c.t.Fatalf("secret replace printed %q: %v", r.stdout, err)
	}
	return started
}

func TestCancelledReplacementStopsOnlyWhatDidNotBegin(t *testing.T) {
	t.Parallel()
	admin, db, web := startServerWithTwoMachines(t)
	admin.createSecret("blog/PASSWORD", secretValue)
	api := admin.createdApp("blog/api", "--machine", "db", "-e", "A="+asSecret("PASSWORD"))
	base := admin.createdApp("blog/base", "--machine", "web", "-e", "A="+asSecret("PASSWORD"))
	site := admin.createdApp("blog/site", "--machine", "web", "-e", "A="+asSecret("PASSWORD"), "--depends-on", "base")
	goOnDB, goOnWeb := db.holdsStarts(), web.holdsStarts()
	started := admin.startsReplacement()
	admin.waitForPartOf(started.ID, "api", "starting")
	admin.waitForPartOf(started.ID, "base", "starting")
	admin.waitForPartOf(started.ID, "site", "waiting")

	if r := admin.cancel(started.ID, "--no-wait"); r.exitCode != 0 {
		t.Fatalf("operation cancel exited with %d: %s", r.exitCode, r.stderr)
	}
	waitUntil(t, "the part of site ends", func() bool { result, _ := admin.operation(started.ID).part("site"); return result == "cancelled" })
	r := admin.cancel(started.ID)
	if r.exitCode != exitConflict {
		t.Errorf("the second time, operation cancel exited with %d, want %d: %s", r.exitCode, exitConflict, r.stderr)
	}
	if want := "it began to change the container of each app that uses the secret"; !strings.Contains(r.stderr, want) {
		t.Errorf("the second time, operation cancel printed %q, want it to say %q", r.stderr, want)
	}
	goOnDB()
	goOnWeb()
	r = admin.operate("operation", "watch", started.ID)
	if r.exitCode != exitNotDone {
		t.Errorf("operation watch exited with %d, want %d", r.exitCode, exitNotDone)
	}
	if want := "site on web: outdated. It has the value from before until someone applies it again: nori app apply blog/site"; !strings.Contains(r.stderr, want) {
		t.Errorf("operation watch printed %q, want it to say %q", r.stderr, want)
	}

	o := admin.operation(started.ID)
	if o.Result != "cancelled" {
		t.Errorf("the operation has %s (%s), want cancelled", o.Result, o.Reason)
	}
	if want := map[string]string{"api": "updated", "base": "updated", "site": "outdated"}; !maps.Equal(o.results(), want) {
		t.Errorf("the results are %v, want %v", o.results(), want)
	}
	for id, machine := range map[string]*computer{api.ID: db, base.ID: web} {
		if got := machine.variablesInSecrets(id)["A"]; got != newSecretValue {
			t.Errorf("the app %s receives %q, want the new value", id, got)
		}
	}
	if got := web.variablesInSecrets(site.ID)["A"]; got != secretValue {
		t.Errorf("site receives %q, want the value from before", got)
	}
	admin.changed("apply", "blog/site")
	if got := web.variablesInSecrets(site.ID)["A"]; got != newSecretValue {
		t.Errorf("once it is applied again, site receives %q, want the new value", got)
	}
}

// Whoever lost the key of a server gives each secret a new value. An app that uses several
// of them receives nothing until the last one can be read.
func TestSecretsThatTheServerCannotReadAreReplaced(t *testing.T) {
	t.Parallel()
	i := startsInterruption(t)
	i.admin.createSecret("blog/OTHER", "another "+secretValue)
	i.admin.createSecret("blog/PASSWORD", secretValue)
	web := i.admin.createdApp("blog/web", "-e", "A="+asSecret("PASSWORD"), "-e", "B="+asSecret("OTHER"))
	i.damages(damagedSecrets)
	i.admin.waitForMachine("web", true)

	r := i.admin.replaceSecret("PASSWORD", newSecretValue)
	if r.exitCode != exitNotDone {
		t.Errorf("secret replace exited with %d, want %d", r.exitCode, exitNotDone)
	}
	for _, want := range []string{
		"web on web: outdated.", "the server cannot read the secret OTHER of the project blog", "replace the secret: nori secret replace blog/OTHER",
	} {
		if !strings.Contains(r.stderr, want) {
			t.Errorf("secret replace printed %q, want it to say %q", r.stderr, want)
		}
	}
	if got := i.web.containersOf(web.ID); got != 1 {
		t.Errorf("the app had %d containers in all, want only the one from before", got)
	}

	if r := i.admin.replaceSecret("OTHER", "newer"); r.exitCode != 0 {
		t.Fatalf("secret replace exited with %d: %s", r.exitCode, r.stderr)
	}
	if got, want := i.web.variablesInSecrets(web.ID), map[string]string{"A": newSecretValue, "B": "newer"}; !maps.Equal(got, want) {
		t.Errorf("the app receives %q, want %q", got, want)
	}
}

// Podman and the apps can have the value by then, so the commands say that it is there, and
// never show it.
func TestGeneratedValueOfAReplacementIsShownOnce(t *testing.T) {
	t.Parallel()
	for name, inJSON := range map[string]bool{"in text": false, "in JSON": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin, web := startServerWithMachine(t)
			admin.createSecret("blog/PASSWORD", secretValue)
			site := admin.createdApp("blog/web", "-e", "A="+asSecret("PASSWORD"))
			replace := func() result {
				args := []string{"--generate", "--show", "--request-key", "key-1"}
				if inJSON {
					args = append(args, "--json")
				}
				return admin.replaceSecret("PASSWORD", "", args...)
			}

			first := replace()
			if first.exitCode != 0 {
				t.Fatalf("secret replace exited with %d: %s", first.exitCode, first.stderr)
			}
			value := web.variablesInSecrets(site.ID)["A"]
			if !generatedPattern.MatchString(value) {
				t.Fatalf("the app receives a value of %d bytes, want 32 letters and digits", len(value))
			}
			if strings.Count(first.stdout, value) != 1 {
				t.Fatalf("secret replace printed the value %d times, want once", strings.Count(first.stdout, value))
			}
			// From now on, whatever a command prints and the data of the server are searched for it.
			searchFor(t, value)

			again := replace()
			if again.exitCode != exitFailure {
				t.Errorf("the second time, it exited with %d, want %d: %s", again.exitCode, exitFailure, again.stderr)
			}
			if again.stdout != "" {
				t.Errorf("the second time, it printed %q, want nothing", again.stdout)
			}
			text := again.stderr
			if inJSON {
				f := parseFailure(t, again.stderr)
				if text = f.Error; f.Code != "secret-lost" {
					t.Errorf("the code is %q, want secret-lost", f.Code)
				}
			}
			if want := "nori secret replace blog/PASSWORD --generate --show"; !strings.Contains(text, want) {
				t.Errorf("printed %q, want it to say %q", text, want)
			}
			if got := web.containersOf(site.ID); got != 2 {
				t.Errorf("the app had %d containers in all, want one from before and one that has the new value", got)
			}
			if got := web.variablesInSecrets(site.ID)["A"]; got != value {
				t.Error("the app receives another value than the first time")
			}
			for _, args := range [][]string{{"secret", "list", "blog"}, {"operation", "show", admin.lastReplacement()}, {"app", "show", "blog/web"}} {
				if r := admin.nori("", args...); r.exitCode != 0 {
					t.Errorf("%v exited with %d: %s", args, r.exitCode, r.stderr)
				}
			}
		})
	}
}

// lastReplacement returns the ID of the last operation that the audit log has about the
// secret PASSWORD of the project blog.
func (c *computer) lastReplacement() string {
	c.t.Helper()
	about := slices.DeleteFunc(c.auditLog(), func(e entry) bool { return e.Target != "blog/PASSWORD" || e.Operation == "" })
	if len(about) == 0 {
		c.t.Fatal("the audit log has no replacement of the secret")
	}
	return about[len(about)-1].Operation
}

// replacement is the request that replaces the secret PASSWORD of the project blog.
func replacement(seen, value string) change {
	body, _ := json.Marshal(map[string]string{"seen": seen, "value": value}) //nolint:errcheck // a map of texts always works
	return change{"POST", "/api/v1/projects/blog/secrets/PASSWORD/replace", string(body)}
}

func TestSecretIsNotReplacedByWhatNobodyConfirmed(t *testing.T) {
	t.Parallel()
	for name, happens := range map[string]func(admin *computer){
		"an app starts using it": func(admin *computer) { admin.createdApp("blog/api", "-e", "A="+asSecret("PASSWORD")) },
		"an app stops using it":  func(admin *computer) { admin.changed("remove", "blog/web", "--yes") },
		"someone replaces it": func(admin *computer) {
			if r := admin.replaceSecret("PASSWORD", "of someone else"); r.exitCode != 0 {
				admin.t.Fatalf("secret replace exited with %d: %s", r.exitCode, r.stderr)
			}
		},
		"someone makes another one with the name": func(admin *computer) {
			admin.changed("remove", "blog/web", "--yes")
			if r := admin.nori("", "secret", "delete", "blog/PASSWORD", "--yes"); r.exitCode != 0 {
				admin.t.Fatalf("secret delete exited with %d: %s", r.exitCode, r.stderr)
			}
			admin.createSecret("blog/PASSWORD", secretValue)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, admin, web := startServerWithMachine(t)
			admin.createSecret("blog/PASSWORD", secretValue)
			admin.createdApp("blog/web", "-e", "A="+asSecret("PASSWORD"))
			seen := admin.seenUses()
			happens(admin)
			values := web.valuesInPodman()

			tool, bearer := newTool(t, s), "Bearer "+s.token()
			status, answer := tool.sendWithKey(replacement(seen, newSecretValue), bearer, "key-1")
			checkRefused(t, status, answer, http.StatusConflict, "revision-changed")
			if got := web.valuesInPodman(); !slices.Equal(got, values) {
				t.Errorf("the machine has the values %q, want the ones from before: %q", got, values)
			}
			status, answer = tool.sendWithKey(replacement(admin.seenUses(), newSecretValue), bearer, "key-1")
			if status != http.StatusAccepted {
				t.Errorf("once it was confirmed, the server answered %d: %s", status, answer)
			}
			admin.waitForEndOf(answer)
		})
	}
}

func TestSecretIsReplacedOnceByWhoeverConfirmedTheSame(t *testing.T) {
	t.Parallel()
	s, admin, web := startServerWithMachine(t)
	admin.createSecret("blog/PASSWORD", secretValue)
	site := admin.createdApp("blog/web", "-e", "A="+asSecret("PASSWORD"))
	tool, bearer, seen := newTool(t, s), "Bearer "+s.token(), admin.seenUses()
	const people = 8
	var accepted, answers [people]string
	var requests sync.WaitGroup
	for i := range people {
		requests.Go(func() {
			value := fmt.Sprintf("%s of the person %d", newSecretValue, i)
			status, answer := tool.sendWithKey(replacement(seen, value), bearer, fmt.Sprintf("key-%d", i))
			if status == http.StatusAccepted {
				accepted[i], answers[i] = value, answer
				return
			}
			if code := parseFailure(t, answer).Code; code != "operation-running" && code != "revision-changed" {
				t.Errorf("the server answered %d with the code %q: %s", status, code, answer)
			}
		})
	}
	requests.Wait()

	values := slices.DeleteFunc(accepted[:], func(value string) bool { return value == "" })
	if len(values) != 1 {
		t.Fatalf("the server accepted the values %q, want one", values)
	}
	admin.waitForEndOf(strings.Join(answers[:], ""))
	if got := web.variablesInSecrets(site.ID)["A"]; got != values[0] {
		t.Errorf("the app receives %q, want %q", got, values[0])
	}
	if got := web.containersOf(site.ID); got != 2 {
		t.Errorf("the app had %d containers in all, want one from before and one with the new value", got)
	}
}

// The server records each step of each app, and each of these requests writes too.
func TestSecretIsReplacedWhileManyOthersWrite(t *testing.T) {
	t.Parallel()
	const apps, others = 3, 20
	s, admin, web := startServerWithMachine(t)
	admin.createSecret("blog/PASSWORD", secretValue)
	ids := map[string]string{}
	for i := range apps {
		name := fmt.Sprintf("web-%d", i)
		ids[name] = admin.createdApp("blog/"+name, "-e", "A="+asSecret("PASSWORD")).ID
	}

	tool, bearer := newTool(t, s), "Bearer "+s.token()
	replaced := make(chan struct{})
	var requests sync.WaitGroup
	for other := range others {
		requests.Go(func() {
			for i := 0; ; i++ {
				select {
				case <-replaced:
					return
				default:
				}
				body := fmt.Sprintf(`{"name":"TOKEN_%d_%d","value":"of someone else"}`, other, i)
				status, answer := tool.sendWithKey(change{"POST", "/api/v1/projects/blog/secrets", body}, bearer, fmt.Sprintf("key-%d-%d", other, i))
				if status != http.StatusCreated {
					t.Errorf("the server answered %d to another request: %s", status, answer)
					return
				}
			}
		})
	}
	r := admin.replaceSecret("PASSWORD", newSecretValue)
	close(replaced)
	requests.Wait()

	if r.exitCode != 0 {
		t.Fatalf("secret replace exited with %d: %s", r.exitCode, r.stderr)
	}
	for name, id := range ids {
		if got := web.variablesInSecrets(id)["A"]; got != newSecretValue {
			t.Errorf("%s receives %q, want the new value", name, got)
		}
		if got := web.containersOf(id); got != 2 {
			t.Errorf("%s had %d containers in all, want one from before and one with the new value", name, got)
		}
	}
}

// Whatever starts using a secret while it is replaced would have the value from before, or
// nobody would know which one.
func TestNothingStartsUsingASecretWhileItIsReplaced(t *testing.T) { //nolint:tparallel // as below
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	admin.createSecret("blog/PASSWORD", secretValue)
	admin.createSecret("blog/OTHER", "another "+secretValue)
	site := admin.createdApp("blog/web", "-e", "A="+asSecret("PASSWORD"))
	plain := admin.createdApp("blog/plain", "-e", "A="+asSecret("OTHER"))
	release := web.holdsStarts()
	started := admin.startsReplacement()
	admin.waitForPartOf(started.ID, "web", "starting")

	for name, args := range map[string][]string{
		"creating an app":        {"app", "create", "blog/api", "--image", "nginx", "-e", "A=" + asSecret("PASSWORD")},
		"changing an app":        {"app", "change", "blog/plain", "-e", "B=" + asSecret("PASSWORD")},
		"changing the app":       {"app", "change", "blog/web", "-e", "B=2"},
		"applying the app again": {"app", "apply", "blog/web"},
		"stopping the app":       {"app", "stop", "blog/web"},
		"removing the app":       {"app", "remove", "blog/web", "--yes"},
		"updating its image":     {"app", "update-image", "blog/web"},
		"going back":             {"app", "go-back", "blog/web", "1"},
		"replacing it again":     {"secret", "replace", "blog/PASSWORD", "--yes", "--generate"},
		"removing the project":   {"project", "remove", "blog", "--yes"},
	} {
		t.Run(name, func(t *testing.T) {
			admin := admin.in(t)
			r := admin.nori("", append(args, "--json")...)
			if r.exitCode != exitConflict {
				t.Errorf("exited with %d, want %d: %s", r.exitCode, exitConflict, r.stderr)
			}
			refused := parseFailure(t, r.stderr)
			if refused.Code != "operation-running" {
				t.Errorf("the code is %q, want operation-running: %s", refused.Code, refused.Error)
			}
			if refused.Operation != started.ID {
				t.Errorf("the operation is %q, want %s", refused.Operation, started.ID)
			}
		})
	}
	r := admin.nori("", "secret", "delete", "blog/PASSWORD", "--yes", "--json")
	if r.exitCode != exitConflict {
		t.Errorf("deleting the secret exited with %d, want %d: %s", r.exitCode, exitConflict, r.stderr)
	}
	if f := parseFailure(t, r.stderr); f.Code != "in-use" {
		t.Errorf("deleting the secret printed the code %q, want in-use", f.Code)
	}
	if o := admin.operation(started.ID); o.Result != "running" {
		t.Errorf("the operation is %s, want it to run", o.Result)
	}
	// What does not use the secret goes on as always. Its machine starts nothing now.
	admin.changed("stop", "blog/plain")

	release()
	admin.waitForResult(started.ID, "succeeded")
	found := web.variablesInSecrets(plain.ID)
	if found["A"] != "another "+secretValue {
		t.Errorf("the other app has A=%q, want %q", found["A"], "another "+secretValue)
	}
	if len(found) != 1 {
		t.Errorf("the other app has the variables in secrets %v, want one", found)
	}
	created := admin.createdApp("blog/api", "-e", "A="+asSecret("PASSWORD"))
	for _, id := range []string{site.ID, created.ID} { //nolint:paralleltest // the cases above share a server
		if got := web.variablesInSecrets(id)["A"]; got != newSecretValue {
			t.Errorf("the app %s receives %q, want the new value", id, got)
		}
	}
}

func TestSecretOfAnAppWithARunningOperationIsNotReplaced(t *testing.T) {
	t.Parallel()
	for name, action := range map[string][]string{
		"that creates one that uses it":  {"create", "blog/api", "--image", "nginx", "-e", "A=" + asSecret("PASSWORD")},
		"that makes one use it":          {"change", "blog/plain", "-e", "A=" + asSecret("PASSWORD")},
		"that makes one stop using it":   {"change", "blog/web", "--remove-variable", "A"},
		"of an app that uses it":         {"restart", "blog/web"},
		"that creates a job and runs it": {"create", "blog/seed", "--job", "--image", "nginx", "-e", "A=" + asSecret("PASSWORD")},
		"that did not run a job yet":     {"run", "blog/migrate"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin, web := startServerWithMachine(t)
			admin.createSecret("blog/PASSWORD", secretValue)
			admin.createdApp("blog/web", "-e", "A="+asSecret("PASSWORD"))
			admin.createdApp("blog/plain")
			admin.createdApp("blog/migrate", "--job", "-e", "A="+asSecret("PASSWORD"))
			release := web.holdsStarts()
			running := readJSON[appOperation](admin, append(append([]string{"app"}, action...), "--no-wait")...)
			admin.waitForStep(running.ID, "starting")
			values := web.valuesInPodman()

			r := admin.replaceSecret("PASSWORD", newSecretValue, "--json")
			f := parseFailure(t, r.stderr)
			if r.exitCode != exitConflict {
				t.Errorf("secret replace exited with %d, want %d: %s", r.exitCode, exitConflict, r.stderr)
			}
			if f.Code != "operation-running" {
				t.Errorf("secret replace printed the code %q, want operation-running", f.Code)
			}
			if f.Operation != running.ID {
				t.Errorf("secret replace printed the operation %q, want %q", f.Operation, running.ID)
			}
			if got := web.valuesInPodman(); !slices.Equal(got, values) {
				t.Errorf("the machine has the values %q, want the ones from before: %q", got, values)
			}
			release()
			admin.waitForResult(running.ID, "succeeded")
			if r := admin.replaceSecret("PASSWORD", newSecretValue); r.exitCode != 0 {
				t.Errorf("once the operation ended, secret replace exited with %d: %s", r.exitCode, r.stderr)
			}
			if got := web.valuesInPodman(); slices.Contains(got, secretValue) {
				t.Errorf("the machine has the values %q, want none from before", got)
			}
		})
	}
}

func TestAppThatIsNotReadyWithTheNewValueKeepsIt(t *testing.T) {
	t.Parallel()
	admin, db, web := startServerWithTwoMachines(t)
	admin.createSecret("blog/PASSWORD", secretValue)
	db.checksAppsWith("true")
	api := admin.createdApp("blog/api", "--machine", "db", "--health-cmd", "check", "--ready-timeout", "10s", "-e", "A="+asSecret("PASSWORD"))
	admin.createdApp("blog/web", "--machine", "web", "-e", "A="+asSecret("PASSWORD"))
	db.checksAppsWith("false")

	r := admin.replaceSecret("PASSWORD", newSecretValue)
	if r.exitCode != exitNotDone {
		t.Errorf("secret replace exited with %d, want %d", r.exitCode, exitNotDone)
	}
	for _, want := range []string{
		"  api on db: not ready. It has the new value, and its machine goes on starting it\n", "  web on web: updated, and running with the new value\n",
		"the secret blog/PASSWORD was replaced, and not every app that uses it works with the new value: for api on db, ",
	} {
		if !strings.Contains(r.stderr, want) {
			t.Errorf("secret replace printed:\n%s\nwant it to say %q", r.stderr, want)
		}
	}
	o := admin.operation(admin.lastReplacement())
	if o.Result != "failed" {
		t.Errorf("the operation has %s (%s), want failed", o.Result, o.Reason)
	}
	if want := map[string]string{"api": "not-ready", "web": "updated"}; !maps.Equal(o.results(), want) {
		t.Errorf("the results are %v, want %v", o.results(), want)
	}
	if got, want := db.valuesInPodman(), []string{newSecretValue}; !slices.Equal(got, want) {
		t.Errorf("db has the values %q, want nothing to be undone: %q", got, want)
	}
	if got := web.valuesInPodman(); !slices.Equal(got, []string{newSecretValue}) {
		t.Errorf("web has the values %q, want only the new one", got)
	}
	shown := readJSON[outdatedApp](admin, "app", "show", "blog/api")
	if shown.State == "stopped" {
		t.Errorf("api is %s, want another one than stopped", shown.State)
	}
	if len(shown.Outdated) != 0 {
		t.Errorf("api has the outdated secrets %q, want none", shown.Outdated)
	}
	if shown.ID != api.ID {
		t.Errorf("api has the ID %s, want %s", shown.ID, api.ID)
	}
}

// outdatedApp is an app with the secrets of which it has an older value.
type outdatedApp struct {
	app
	Outdated []string `json:"outdated"`
}

func TestAppsOfAnOfflineMachineAreOutdatedOnlyIfSomeoneSaysSo(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	db := newMachine(t, "5.4.2")
	agent := db.join(admin, "db")
	admin.createSecret("blog/PASSWORD", secretValue)
	api := admin.createdApp("blog/api", "--machine", "db", "-e", "A="+asSecret("PASSWORD"))
	site := admin.createdApp("blog/web", "--machine", "web", "-e", "A="+asSecret("PASSWORD"))
	agent.stop()
	admin.waitForMachine("db", false)

	r := admin.replaceSecret("PASSWORD", newSecretValue)
	if r.exitCode != exitOffline {
		t.Errorf("secret replace exited with %d, want %d", r.exitCode, exitOffline)
	}
	if want := "apps on db use the secret, and db is not online, so nothing changed. To leave those apps with the value that they have, use --skip-offline"; !strings.Contains(r.stderr, want) {
		t.Errorf("secret replace printed %q, want %q", r.stderr, want)
	}
	if got := web.valuesInPodman(); !slices.Equal(got, []string{secretValue}) {
		t.Errorf("web has the values %q, want nothing to have changed", got)
	}

	r = admin.replaceSecret("PASSWORD", newSecretValue, "--skip-offline")
	want := "Replaced the secret PASSWORD of the project blog:\n" +
		"  api on db: outdated. It has the value from before until someone applies it again: nori app apply blog/api\n" +
		"  web on web: updated, and running with the new value\n"
	if r.exitCode != 0 {
		t.Errorf("secret replace exited with %d: %s", r.exitCode, r.stderr)
	}
	if r.stdout != want {
		t.Errorf("secret replace printed %q, want %q", r.stdout, want)
	}
	if got := web.variablesInSecrets(site.ID)["A"]; got != newSecretValue {
		t.Errorf("web receives %q, want the new value", got)
	}

	db.startAgent("agent")
	admin.waitForMachine("db", true)
	got := readJSON[outdatedApp](admin, "app", "show", "blog/api")
	if want := []string{"PASSWORD"}; !slices.Equal(got.Outdated, want) {
		t.Errorf("api has the outdated secrets %q, want %q", got.Outdated, want)
	}
	if got.State != "running" {
		t.Errorf("api is %s, want running", got.State)
	}
	if len(got.Drift) != 0 {
		t.Errorf("api has the drift %+v, want none", got.Drift)
	}
	if list, want := admin.nori("", "app", "list").stdout, "running, outdated"; strings.Count(list, want) != 1 {
		t.Errorf("app list printed:\n%s\nwant it to say %q once", list, want)
	}
	if got := admin.nori("", "secret", "list", "blog").stdout; !strings.Contains(got, "api (outdated), web") {
		t.Errorf("secret list printed:\n%s\nwant it to say that api is outdated", got)
	}
	admin.changed("restart", "blog/api") // which gives it what it has
	if got := db.variablesInSecrets(api.ID)["A"]; got != secretValue {
		t.Errorf("before it is applied again, api receives %q, want the value from before", got)
	}
	admin.changed("apply", "blog/api")
	if got := db.variablesInSecrets(api.ID)["A"]; got != newSecretValue {
		t.Errorf("once it is applied again, api receives %q, want the new value", got)
	}
	if got := readJSON[outdatedApp](admin, "app", "show", "blog/api"); len(got.Outdated) != 0 {
		t.Errorf("once it is applied again, api has the outdated secrets %v", got.Outdated)
	}
}

// A revision names its secrets, and never has their values.
func TestAppThatGoesBackHasTheNewValue(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	admin.createSecret("blog/PASSWORD", secretValue)
	created := admin.createdApp("blog/web", "-e", "A="+asSecret("PASSWORD"))
	admin.changed("change", "blog/web", "--remove-variable", "A")
	if r := admin.replaceSecret("PASSWORD", newSecretValue); r.exitCode != 0 {
		t.Fatalf("secret replace exited with %d: %s", r.exitCode, r.stderr)
	}
	if got := web.containersOf(created.ID); got != 2 {
		t.Errorf("the app that does not use the secret now had %d containers in all, want still 2", got)
	}

	if r := admin.operate("app", "go-back", "blog/web", "1"); r.exitCode != 0 {
		t.Fatalf("app go-back exited with %d: %s", r.exitCode, r.stderr)
	}
	if got := web.variablesInSecrets(created.ID)["A"]; got != newSecretValue {
		t.Errorf("the app receives %q, want the new value", got)
	}
	if got := readJSON[outdatedApp](admin, "app", "show", "blog/web").Outdated; len(got) != 0 {
		t.Errorf("the app has the outdated secrets %v, want none", got)
	}
}

// The revision that did not work had the new value, and the one from before keeps its own.
func TestAppStaysOutdatedIfItsChangeIsUndone(t *testing.T) {
	t.Parallel()
	i := startsInterruption(t)
	i.admin.createSecret("blog/PASSWORD", secretValue)
	created := i.admin.createdApp("blog/web", "-e", "A="+asSecret("PASSWORD"))
	i.agent.stop()
	i.admin.waitForMachine("web", false)
	if r := i.admin.replaceSecret("PASSWORD", newSecretValue, "--skip-offline"); r.exitCode != 0 {
		t.Fatalf("secret replace exited with %d: %s", r.exitCode, r.stderr)
	}
	i.web.startAgent("agent")
	i.admin.waitForMachine("web", true)
	outdated := func() []string {
		t.Helper()
		return readJSON[outdatedApp](i.admin, "app", "show", "blog/web").Outdated
	}

	i.web.failsToRunAppsWith("BROKEN=1")
	if r := i.admin.change("change", "blog/web", "-e", "BROKEN=1"); r.exitCode != exitNotDone {
		t.Errorf("app change exited with %d, want %d: %s", r.exitCode, exitNotDone, r.stderr)
	}
	if got := i.web.variablesInSecrets(created.ID)["A"]; got != secretValue {
		t.Errorf("after the change was undone, the app receives %q, want %q", got, secretValue)
	}
	if want := []string{"PASSWORD"}; !slices.Equal(outdated(), want) {
		t.Errorf("after the change was undone, the app has the outdated secrets %q, want %q", outdated(), want)
	}
	i.admin.changed("change", "blog/web", "-e", "B=2")
	if got := i.web.variablesInSecrets(created.ID)["A"]; got != newSecretValue {
		t.Errorf("after a change that worked, the app receives %q, want %q", got, newSecretValue)
	}
	if len(outdated()) != 0 {
		t.Errorf("after a change that worked, the app has the outdated secrets %q, want none", outdated())
	}
}
