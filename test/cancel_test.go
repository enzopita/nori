package test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/enzopita/nori/test/hostile"
)

// cancel cancels an operation, and returns what the command said.
func (c *computer) cancel(id string, args ...string) result {
	c.t.Helper()
	return c.nori("", append([]string{"operation", "cancel", id}, args...)...)
}

// checkNothingWasCreated checks that a creation that was cancelled left nothing, on
// the server and on the machine, and that the name of the app can be used again.
func checkNothingWasCreated(t *testing.T, admin, web *computer) {
	t.Helper()
	if apps := admin.apps(); len(apps) != 0 {
		t.Errorf("the server has the apps %+v, want none", apps)
	}
	if left := web.traces(); len(left) != 0 {
		t.Errorf("the machine has %v, want nothing", left)
	}
}

func TestCreationThatStillDownloadsIsCancelled(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	release := web.holdsDownloads()
	started := admin.startsApp()
	admin.waitForStep(started.ID, "downloading")

	r := admin.cancel(started.ID)
	if r.exitCode != 0 {
		t.Errorf("operation cancel exited with %d: %s", r.exitCode, r.stderr)
	}
	if want := "Cancelled the operation " + started.ID + ", and the app blog/web was not created\n"; r.stdout != want {
		t.Errorf("operation cancel printed %q, want %q", r.stdout, want)
	}
	if o := admin.operation(started.ID); o.Result != "cancelled" || o.EndedAt == "" || o.Reason != "" {
		t.Errorf("the operation is %+v, want it to be cancelled", o)
	}
	checkNothingWasCreated(t, admin, web)
	release()
	if created := admin.createdApp("blog/web"); created.State != "running" {
		t.Errorf("the next app with the name is %s, want running", created.State)
	}
}

func TestCommandWhoseOperationWasCancelledFails(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	web.holdsDownloads()
	started := admin.startsApp()
	admin.waitForStep(started.ID, "downloading")
	if r := admin.cancel(started.ID, "--no-wait"); r.exitCode != 0 {
		t.Errorf("operation cancel exited with %d: %s", r.exitCode, r.stderr)
	}

	r := admin.nori("", "operation", "watch", started.ID, "--json")
	if r.exitCode != exitNotDone {
		t.Errorf("operation watch exited with %d, want %d", r.exitCode, exitNotDone)
	}
	f := parseFailure(t, r.stderr)
	if f.Code != "cancelled" || f.Operation != started.ID {
		t.Errorf("the error has the code %q and the operation %q, want cancelled and %s", f.Code, f.Operation, started.ID)
	}
	if want := "the app blog/web was not created: someone cancelled the operation"; f.Error != want {
		t.Errorf("printed %q, want %q", f.Error, want)
	}
}

func TestOperationIsNotCancelledOnceItsContainerStarts(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	release := web.holdsStarts()
	started := admin.startsApp()
	admin.waitForStep(started.ID, "starting")

	for name, inJSON := range map[string]bool{"while it runs": false, "in JSON": true} {
		var args []string
		if inJSON {
			args = []string{"--json"}
		}
		r := admin.cancel(started.ID, args...)
		if r.exitCode != exitConflict {
			t.Errorf("%s, operation cancel exited with %d, want %d", name, r.exitCode, exitConflict)
		}
		if want := "the container of the app started already"; !strings.Contains(r.stderr, want) {
			t.Errorf("%s, it printed %q, want it to say %q", name, r.stderr, want)
		}
		if inJSON {
			if got, want := parseFailure(t, r.stderr).Code, "too-late-to-cancel"; got != want {
				t.Errorf("the code is %q, want %q", got, want)
			}
		}
	}
	release()
	waitUntil(t, "the operation ends", func() bool { return admin.operation(started.ID).EndedAt != "" })
	if o := admin.operation(started.ID); o.Result != "succeeded" {
		t.Errorf("the operation has %s (%s), want succeeded", o.Result, o.Reason)
	}
	r := admin.cancel(started.ID)
	if r.exitCode != exitConflict {
		t.Errorf("after it ended, operation cancel exited with %d, want %d", r.exitCode, exitConflict)
	}
	if want := "it ended already, and its result is succeeded"; !strings.Contains(r.stderr, want) {
		t.Errorf("after it ended, it printed %q, want it to say %q", r.stderr, want)
	}
}

func TestOperationCancelledWhileItsMachineWasAwayIsNotResumed(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	web := newMachine(t, "5.4.2")
	agent := web.join(admin, "web")
	admin.createProject("blog")
	release := web.holdsDownloads()
	started := admin.startsApp()
	admin.waitForStep(started.ID, "downloading")
	kill(agent.cmd)
	<-agent.exited
	admin.waitForMachine("web", false)

	if r := admin.cancel(started.ID, "--no-wait"); r.exitCode != 0 {
		t.Fatalf("operation cancel exited with %d: %s", r.exitCode, r.stderr)
	}
	if o := admin.operation(started.ID); o.EndedAt != "" || !o.CancelRequested {
		t.Errorf("the operation is %+v before the machine said how it ended, want it to say that someone cancelled it", o)
	}
	if r := admin.cancel(started.ID); r.exitCode != exitNotKnown || !strings.Contains(r.stderr, "nori operation watch "+started.ID) {
		t.Errorf("waiting for a machine that is away exited with %d: %s, want %d and how to follow the operation", r.exitCode, r.stderr, exitNotKnown)
	}
	release()
	web.startAgent("agent")
	waitUntil(t, "the operation ends", func() bool { return admin.operation(started.ID).EndedAt != "" })
	if o := admin.operation(started.ID); o.Result != "cancelled" {
		t.Errorf("the operation has %s (%s), want cancelled", o.Result, o.Reason)
	}
	if downloads := web.downloads(); downloads != 1 {
		t.Errorf("the machine downloaded the image %d times, want once", downloads)
	}
	checkNothingWasCreated(t, admin, web)
}

func TestCancelledOperationStaysCancelledIfItsAgentIsKilled(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	web := newMachine(t, "5.4.2")
	agent := web.join(admin, "web")
	admin.createProject("blog")
	web.holdsDownloads()
	started := admin.startsApp()
	admin.waitForStep(started.ID, "downloading")
	if r := admin.cancel(started.ID); r.exitCode != 0 {
		t.Fatalf("operation cancel exited with %d: %s", r.exitCode, r.stderr)
	}
	kill(agent.cmd)
	<-agent.exited
	web.startAgent("agent")
	admin.waitForMachine("web", true)

	if o := admin.operation(started.ID); o.Result != "cancelled" {
		t.Errorf("the operation has %s (%s), want cancelled", o.Result, o.Reason)
	}
	checkNothingWasCreated(t, admin, web)
}

func TestCancelNeedsTheLevelOfStarting(t *testing.T) {
	t.Parallel()
	s, admin, web := startServerWithMachine(t)
	admin.createProject("shop")
	web.holdsDownloads()
	started := admin.startsApp()
	admin.waitForStep(started.ID, "downloading")

	for name, test := range map[string]struct {
		permission, project string
		exitCode            int
		code                string
	}{
		"with read":                     {"read", "blog", exitDenied, "permission-denied"},
		"with operate":                  {"operate", "blog", exitDenied, "permission-denied"},
		"with admin over other project": {"admin", "shop", exitFailure, "operation-not-found"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			token := "client-" + strings.ReplaceAll(name, " ", "-")
			on := admin.in(t)
			client := signedInWith(t, on.createProjectToken(token, test.permission, test.project), s)
			r := client.cancel(started.ID, "--json")
			if r.exitCode != test.exitCode {
				t.Errorf("operation cancel exited with %d, want %d", r.exitCode, test.exitCode)
			}
			if got := parseFailure(t, r.stderr).Code; got != test.code {
				t.Errorf("the code is %q, want %q", got, test.code)
			}
			attempt := func(e entry) bool {
				return e.AccessTokenName == token && e.Action == "cancel-operation" && e.Result == "denied"
			}
			if entries := on.auditLog(); !slices.ContainsFunc(entries, attempt) {
				t.Errorf("the audit log does not have the attempt: %+v", entries)
			}
			if o := on.operation(started.ID); o.Result != "running" || o.CancelRequested {
				t.Errorf("the operation is %+v, want it to go on", o)
			}
		})
	}
}

func TestCancelIsInTheAuditLog(t *testing.T) {
	t.Parallel()
	s, admin, web := startServerWithMachine(t)
	web.holdsDownloads()
	started := admin.startsApp()
	admin.waitForStep(started.ID, "downloading")
	other := signedInWith(t, admin.createToken("other", "admin"), s)
	start := len(admin.auditLog())
	if r := other.cancel(started.ID); r.exitCode != 0 {
		t.Fatalf("operation cancel exited with %d: %s", r.exitCode, r.stderr)
	}

	checkEntries(t, admin.auditLog()[start:], []entry{
		{User: "admin", AccessTokenName: "other", Action: "cancel-operation", Target: "blog/web", Operation: started.ID, Result: "accepted"},
		{User: "admin", AccessTokenName: "first", Action: "create-app", Target: "blog/web", Operation: started.ID, Result: "cancelled"},
	})
}

func TestOperationThatItsMachineDidNotBeginIsCancelledAtOnce(t *testing.T) {
	t.Parallel()
	s, admin := startServerAndSignIn(t)
	admin.createProject("blog")
	ordered, goOn := make(chan struct{}), make(chan struct{})
	asked := make(chan string, 10)
	stop := connectHostile(t, s, &hostile.Machine{
		Certificate: admin.joinByHand(s, "web"),
		Answers:     map[string]string{hostile.Description: hostile.HonestMachine},
		Progress:    `{"steps":["downloading"]}`,
		Asked: func(method, path string) {
			asked <- method + strings.TrimLeft(path, "abcdefghijklmnopqrstuvwxyz234567")
			if method == http.MethodPut && !strings.Contains(path, "/") {
				close(ordered)
				<-goOn
			}
		},
	})
	t.Cleanup(stop)
	admin.waitForMachine("web", true)
	started := admin.startsApp()
	<-ordered

	if r := admin.cancel(started.ID); r.exitCode != 0 {
		t.Errorf("operation cancel exited with %d: %s", r.exitCode, r.stderr)
	}
	close(goOn)
	if first, then := <-asked, <-asked; first != "PUT" || then != "DELETE" {
		t.Errorf("the server asked %s and then %s of the operation, want it to give the order and then to close it", first, then)
	}
	if apps := admin.apps(); len(apps) != 0 {
		t.Errorf("the server has the apps %+v, want none", apps)
	}
}

func TestMachineCannotCancelAnOperationByItself(t *testing.T) {
	t.Parallel()
	admin := hostileMachine(t, `{"steps":["downloading"],"outcome":{"result":"cancelled","applied":false}}`, nil)

	r := admin.createApp("blog/web", "--image", "nginx:1.29", "--json")
	if got, want := parseFailure(t, r.stderr).Code, "failed"; got != want {
		t.Errorf("the code is %q, want %q", got, want)
	}
	if want := "nobody asked for that"; !strings.Contains(r.stderr, want) {
		t.Errorf("printed %q, want it to say %q", r.stderr, want)
	}
}

// A start changes nothing until its first step, so a person can still take it back.
func TestChangeOfAnAppThatIsCancelledInTimeChangesNothing(t *testing.T) {
	t.Parallel()
	s, admin, web := startServerWithMachine(t)
	created := admin.createdApp("blog/web")
	admin.changed("stop", "blog/web")
	operator := signedInWith(t, admin.createProjectToken("operator", "operate", "blog"), s)
	release := web.holdsChecks()
	started := readJSON[appOperation](operator, "app", "start", "blog/web", "--no-wait")

	if r := operator.cancel(started.ID); r.exitCode != 0 {
		t.Errorf("operation cancel exited with %d: %s", r.exitCode, r.stderr)
	}
	release()
	if o := admin.operation(started.ID); o.Result != "cancelled" || len(o.Steps) != 0 {
		t.Errorf("the operation is %+v, want it cancelled before any step", o)
	}
	if web.startsWithMachine(created.ID) {
		t.Error("the app starts with the machine, and it was stopped")
	}
	if now := admin.appNow(); now.State != "stopped" {
		t.Errorf("the app is %s, want stopped", now.State)
	}
	admin.changed("start", "blog/web")
}

// From the moment that a start changes the unit of the app, a cancellation could not say
// that nothing changed.
func TestStartIsTooLateToCancelOnceItChangesTheMachine(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	created := admin.createdApp("blog/web")
	admin.changed("stop", "blog/web")
	release := web.makesSystemd("reloads-held")
	started := readJSON[appOperation](admin, "app", "start", "blog/web", "--no-wait")
	waitUntil(t, "the unit of the app changes", func() bool { return web.startsWithMachine(created.ID) })

	canceling := make(chan result, 1)
	go func() { canceling <- admin.cancel(started.ID, "--json") }()
	waitUntil(t, "someone asks to cancel it", func() bool {
		return len(canceling) > 0 || admin.operation(started.ID).CancelRequested
	})
	release()
	r := <-canceling
	if r.exitCode != exitConflict {
		t.Errorf("operation cancel exited with %d, want %d: %s", r.exitCode, exitConflict, r.stderr)
	}
	if got, want := parseFailure(t, r.stderr).Code, "too-late-to-cancel"; got != want {
		t.Errorf("the code is %q, want %q", got, want)
	}
	waitUntil(t, "the operation ends", func() bool { return admin.operation(started.ID).EndedAt != "" })
	if o := admin.operation(started.ID); o.Result != "succeeded" {
		t.Errorf("the operation has %s (%s), want succeeded", o.Result, o.Reason)
	}
}

func TestCancelNeedsWhatStartingTheActionNeeds(t *testing.T) {
	t.Parallel()
	for action, wantExitCode := range map[string]int{"stop": exitConflict, "restart": exitConflict, "remove": exitDenied} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			s, admin, _ := startServerWithMachine(t)
			created := admin.createdApp("blog/web")
			args := []string{"app", action, "blog/web"}
			if action == "remove" {
				args = append(args, "--yes")
			}
			ended := readJSON[appOperation](admin, args...)
			if ended.AppID != created.ID || ended.Result != "succeeded" {
				t.Fatalf("app %s ended as %+v", action, ended)
			}
			operator := signedInWith(t, admin.createProjectToken("operator", "operate", "blog"), s)
			// It ended, so whoever could cancel it hears that it is too late.
			if r := operator.cancel(ended.ID); r.exitCode != wantExitCode {
				t.Errorf("operation cancel exited with %d, want %d: %s", r.exitCode, wantExitCode, r.stderr)
			}
		})
	}
}
