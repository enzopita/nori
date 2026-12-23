package test

import (
	"maps"
	"slices"
	"strings"
	"syscall"
	"testing"
)

// interruptedReplacement is the replacement of a secret that the app api on db and the app
// site on web use. It stops while db starts the container that has the new value.
type interruptedReplacement struct {
	*removal // whose fields say what takes part
	api      app
	site     app
	goesOn   func() // lets db start containers again
}

// startsInterruptedReplacement starts a replacement, after what prepare does if it is not
// nil.
func startsInterruptedReplacement(t *testing.T, prepare func(*interruptedReplacement)) *interruptedReplacement {
	t.Helper()
	r := &interruptedReplacement{removal: &removal{t: t, data: t.TempDir(), admin: newComputer(t), db: newMachine(t, "5.4.2"), web: newMachine(t, "5.4.2")}}
	r.server = r.admin.startServer("--data", r.data, "--listen", ownAddress())
	r.admin.signIn(r.server)
	r.agentOfDB = r.db.join(r.admin, "db")
	r.web.join(r.admin, "web")
	r.admin.createProject("blog")
	r.admin.createSecret("blog/PASSWORD", secretValue)
	r.api = r.admin.createdApp("blog/api", "--machine", "db", "-e", "A="+asSecret("PASSWORD"))
	r.site = r.admin.createdApp("blog/site", "--machine", "web", "-e", "A="+asSecret("PASSWORD"))
	r.backup = r.db.backUpAgent()
	r.goesOn = r.db.holdsStarts()
	if prepare != nil {
		prepare(r)
	}
	r.operation = r.admin.startsReplacement().ID
	return r
}

// onlyWaitsForDB waits until web ended its part, and db began to start its container.
func (r *interruptedReplacement) onlyWaitsForDB() {
	r.t.Helper()
	r.admin.waitForPartOf(r.operation, "api", "starting")
	r.waitForResult("web", "succeeded")
}

// checkResults checks how the operation goes or ended, and what it did to each app.
func (r *interruptedReplacement) checkResults(result, api, site string) {
	r.t.Helper()
	o := r.admin.operation(r.operation)
	got := o.results()
	if o.Result != result {
		r.t.Errorf("the operation has %s (%s), want %s", o.Result, o.Reason, result)
	}
	if got["api"] != api {
		r.t.Errorf("the part of api has %q, want %q", got["api"], api)
	}
	if got["site"] != site {
		r.t.Errorf("the part of site has %q, want %q", got["site"], site)
	}
}

// checkReserved checks that nothing else can use the secret, nor change the apps with these
// names.
func (r *interruptedReplacement) checkReserved(apps ...string) {
	r.t.Helper()
	refused := map[string][]string{
		"creating an app":    {"app", "create", "blog/other", "--machine", "web", "--image", "nginx", "-e", "A=" + asSecret("PASSWORD")},
		"replacing it again": {"secret", "replace", "blog/PASSWORD", "--yes", "--generate", "--skip-offline"},
		"applying site":      {"app", "apply", "blog/site"},
	}
	for _, name := range apps {
		refused["restarting "+name] = []string{"app", "restart", "blog/" + name}
	}
	for name, args := range refused {
		r.t.Run(name, func(t *testing.T) {
			refused := parseFailure(t, r.admin.in(t).nori("", append(args, "--json")...).stderr)
			if refused.Code != "operation-running" {
				t.Errorf("the code is %q, want operation-running: %s", refused.Code, refused.Error)
			}
			if refused.Operation != r.operation {
				t.Errorf("the operation is %q, want %s", refused.Operation, r.operation)
			}
		})
	}
}

// checkOutdated checks that api has the value from before, and that applying it again
// gives it the new one.
func (r *interruptedReplacement) checkOutdated() {
	r.t.Helper()
	if want := "Outdated: this app has the value from before of PASSWORD"; !strings.Contains(r.admin.nori("", "app", "show", "blog/api").stdout, want) {
		r.t.Errorf("app show does not say %q", want)
	}
	r.admin.changed("apply", "blog/api")
	if got := r.db.variablesInSecrets(r.api.ID)["A"]; got != newSecretValue {
		r.t.Errorf("once it was applied again, api receives %q, want the new value", got)
	}
	if shown := r.admin.nori("", "app", "show", "blog/api").stdout; strings.Contains(shown, "Outdated") {
		r.t.Errorf("once it was applied again, app show prints:\n%s", shown)
	}
}

func TestReplacementIsUnknownUntilItsMachineIsBack(t *testing.T) {
	t.Parallel()
	r := startsInterruptedReplacement(t, nil)
	r.onlyWaitsForDB()
	kill(r.agentOfDB.cmd)
	r.admin.waitForMachine("db", false)

	r.checkResults("unknown", "unknown", "updated")
	r.checkReserved("api")
	watched := r.admin.nori("", "operation", "watch", r.operation)
	if watched.exitCode != exitNotKnown {
		t.Errorf("operation watch exited with %d, want %d: %s", watched.exitCode, exitNotKnown, watched.stderr)
	}
	if want := "the machine db does not answer"; !strings.Contains(watched.stderr, want) {
		t.Errorf("operation watch printed %q, want it to say %q", watched.stderr, want)
	}
	r.admin.changed("restart", "blog/site") // whose part ended

	r.goesOn()
	r.db.startAgent("agent")
	if watched := r.admin.operate("operation", "watch", r.operation); watched.exitCode != 0 {
		t.Errorf("once db is back, operation watch exited with %d: %s", watched.exitCode, watched.stderr)
	}
	r.checkResults("succeeded", "updated", "updated")
	if got := r.db.variablesInSecrets(r.api.ID)["A"]; got != newSecretValue {
		t.Errorf("api receives %q, want the new value", got)
	}
	if got := r.db.containersOf(r.api.ID); got != 2 {
		t.Errorf("api had %d containers in all, want one from before and one with the new value", got)
	}
}

// Nothing is sent later to a machine that never began.
func TestAppWhosePartNeverBeganStaysOutdated(t *testing.T) {
	t.Parallel()
	for name, disappears := range map[string]func(*interruptedReplacement){
		"because the server stopped": func(r *interruptedReplacement) {
			kill(r.server.cmd)
			<-r.server.exited
			r.agentOfDB.signal(syscall.SIGCONT)
			r.admin.startServer("--data", r.data, "--listen", r.server.address)
		},
		"because its machine disappeared": func(r *interruptedReplacement) {
			kill(r.agentOfDB.cmd)
			<-r.agentOfDB.exited
			r.admin.waitForMachine("db", false)
			r.waitForResult("db", "failed")
			r.db.startAgent("agent")
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := startsInterruptedReplacement(t, func(r *interruptedReplacement) { r.agentOfDB.signal(syscall.SIGSTOP) })
			r.goesOn()
			r.waitForResult("web", "succeeded")
			disappears(r)
			r.admin.waitForMachine("db", true)

			r.checkResults("failed", "outdated", "updated")
			if o := r.admin.operation(r.operation); !strings.Contains(o.Reason, "for api on db, ") {
				t.Errorf("the reason is %q, want it to name api on db", o.Reason)
			}
			r.admin.changed("restart", "blog/api") // so that the agent had time to do more than it should
			if got := r.db.valuesInPodman(); !slices.Equal(got, []string{secretValue}) {
				t.Errorf("db has the values %q, want only the one from before", got)
			}
			r.checkOutdated()
		})
	}
}

func TestForgettingAMachineEndsItsPartOfAReplacement(t *testing.T) {
	t.Parallel()
	var goesOnInWeb func()
	r := startsInterruptedReplacement(t, func(r *interruptedReplacement) { goesOnInWeb = r.web.holdsStarts() })
	r.admin.waitForPartOf(r.operation, "api", "starting")
	r.admin.waitForPartOf(r.operation, "site", "starting")

	forgotten := readJSON[forgottenMachine](r.admin, "machine", "forget", "db", "--yes")
	if want := []string{r.operation}; !slices.Equal(forgotten.Operations, want) {
		t.Errorf("machine forget says that it ended the operations %q, want %q", forgotten.Operations, want)
	}
	r.checkResults("running", "unknown", "replacing")
	r.checkReserved("site") // the part of api ended with its machine
	goesOnInWeb()
	r.waitForResult("web", "succeeded")
	r.checkResults("abandoned", "unknown", "updated")

	now := readJSON[outdatedApp](r.admin, "app", "show", "blog/site")
	if now.State != "running" {
		t.Errorf("site is %s, want running", now.State)
	}
	if len(now.Outdated) != 0 {
		t.Errorf("site has the outdated secrets %q, want none", now.Outdated)
	}
	// Only the app of the other machine uses the secret now.
	if secret := r.admin.secrets("blog")[0]; !slices.Equal(secret.Apps, []string{"site"}) {
		t.Errorf("the secret is %+v, want only site to use it", secret)
	}
	if again := r.admin.replaceSecret("PASSWORD", secretValue); again.exitCode != 0 {
		t.Errorf("the next time, secret replace exited with %d: %s", again.exitCode, again.stderr)
	}
	if o := r.admin.operation(r.admin.lastReplacement()); !maps.Equal(o.results(), map[string]string{"site": "updated"}) {
		t.Errorf("the next replacement has %v, want only site", o.results())
	}
}

func TestReplacementGoesOnWhileARestoredMachineIsAccepted(t *testing.T) {
	t.Parallel()
	var goesOnInWeb func()
	r := startsInterruptedReplacement(t, func(r *interruptedReplacement) { goesOnInWeb = r.web.holdsStarts() })
	r.admin.waitForPartOf(r.operation, "api", "starting")
	r.admin.waitForPartOf(r.operation, "site", "starting")
	kill(r.agentOfDB.cmd)
	<-r.agentOfDB.exited
	r.db.restoreAgent(r.backup)
	r.db.startAgentOffline().waitForMessage(saysMissingOperation)
	r.checkResults("unknown", "unknown", "replacing")
	if accepted := r.admin.nori("", "machine", "accept", "db", "--yes"); accepted.exitCode != 0 {
		t.Fatalf("machine accept exited with %d: %s", accepted.exitCode, accepted.stderr)
	}

	r.checkResults("running", "unknown", "replacing")
	goesOnInWeb()
	r.waitForResult("web", "succeeded")
	r.checkResults("abandoned", "unknown", "updated")
	watched := r.admin.nori("", "operation", "watch", r.operation)
	if watched.exitCode != exitNotDone {
		t.Errorf("operation watch exited with %d, want %d: %s", watched.exitCode, exitNotDone, watched.stderr)
	}
	if want := "nori app apply blog/api"; !strings.Contains(watched.stderr, want) {
		t.Errorf("operation watch printed %q, want it to say %q", watched.stderr, want)
	}
	r.goesOn()
	r.admin.waitLongerForMachine(lettingIn, "db", true)
	r.checkOutdated()
}

func TestReplacementGoesOnAfterItsAgentWasKilled(t *testing.T) {
	t.Parallel()
	for name, withoutServer := range map[string]bool{"and is told to go on": false, "and ends it without the server": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := startsInterruptedReplacement(t, nil)
			r.onlyWaitsForDB()
			kill(r.agentOfDB.cmd)
			<-r.agentOfDB.exited
			part := r.admin.operation(r.operation).partOf("api")
			r.server.stop()
			r.goesOn()
			if withoutServer {
				r.db.startAgentOffline()
				r.db.waitForRecord(part, `"outcome"`)
				if got := r.db.variablesInSecrets(r.api.ID)["A"]; got != newSecretValue {
					t.Errorf("without the server, api receives %q, want the new value", got)
				}
				r.admin.startServer("--data", r.data, "--listen", r.server.address)
			} else {
				r.admin.startServer("--data", r.data, "--listen", r.server.address)
				r.db.startAgent("agent")
			}

			r.admin.waitForResult(r.operation, "succeeded")
			r.checkResults("succeeded", "updated", "updated")
			if got := r.db.valuesInPodman(); !slices.Equal(got, []string{newSecretValue}) {
				t.Errorf("db has the values %q, want only the new one", got)
			}
			found := readJSON[outdatedApp](r.admin, "app", "show", "blog/api")
			if found.State != "running" {
				t.Errorf("api is %s, want running", found.State)
			}
			if len(found.Drift) != 0 {
				t.Errorf("api has the drift %+v, want none", found.Drift)
			}
			if len(found.Outdated) != 0 {
				t.Errorf("api has the outdated secrets %q, want none", found.Outdated)
			}
		})
	}
}

// The machine lost what it received, and what it has then still counts.
func TestMachineReceivesTheNewValueAgainIfItWasInterruptedBefore(t *testing.T) {
	t.Parallel()
	i := startsInterruption(t)
	i.admin.createSecret("blog/PASSWORD", secretValue)
	created := i.admin.createdApp("blog/web", "-e", "A="+asSecret("PASSWORD"))
	release := i.web.holdsChecks() // before the machine looks at the app, and so before it replaces it
	started := i.admin.startsReplacement()
	i.web.waitForRecord(started.partOf("web"), `"allowed":true`)
	kill(i.agent.cmd)
	<-i.agent.exited
	release()
	if got := i.web.valuesInPodman(); !slices.Equal(got, []string{secretValue}) {
		t.Errorf("the machine has the values %q, want only the one from before", got)
	}
	i.web.startAgent("agent")

	i.admin.waitForResult(started.ID, "succeeded")
	if got := i.web.variablesInSecrets(created.ID)["A"]; got != newSecretValue {
		t.Errorf("the app receives %q, want the new value", got)
	}
	if got := i.web.containersOf(created.ID); got != 2 {
		t.Errorf("the app had %d containers in all, want one from before and one with the new value", got)
	}
}
