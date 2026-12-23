package test

import (
	"strings"
	"testing"
)

func TestOperationGoesOnAfterItsAgentWasKilled(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		step      string
		hold      func(*computer) (release func())
		downloads int // in all
	}{
		"while it downloads":                    {"downloading", (*computer).holdsDownloads, 2},
		"while the container starts":            {"starting", (*computer).holdsStarts, 1},
		"while it waits until the app is ready": {"checking", func(*computer) func() { return func() {} }, 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin := startServerAndSignIn(t)
			web := newMachine(t, "5.4.2")
			agent := web.join(admin, "web")
			admin.createProject("blog")
			release := test.hold(web)
			started := admin.startsApp()
			admin.waitForStep(started.ID, test.step)

			kill(agent.cmd)
			<-agent.exited
			release()
			web.startAgent("agent")
			waitUntil(t, "the operation ends", func() bool { return admin.operation(started.ID).EndedAt != "" })
			if o := admin.operation(started.ID); o.Result != "succeeded" {
				t.Errorf("the operation has %s (%s), want succeeded", o.Result, o.Reason)
			}
			if state := readJSON[app](admin, "app", "show", "blog/web").State; state != "running" {
				t.Errorf("the app is %s, want running", state)
			}
			if downloads := web.downloads(); downloads != test.downloads {
				t.Errorf("the machine downloaded the image %d times, want %d", downloads, test.downloads)
			}
		})
	}
}

func TestOperationIsUnknownUntilItsMachineIsBack(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	web := newMachine(t, "5.4.2")
	agent := web.join(admin, "web")
	admin.createProject("blog")
	release := web.holdsDownloads()
	defer release()
	started := admin.startsApp()
	admin.waitForStep(started.ID, "downloading")
	kill(agent.cmd)
	admin.waitForMachine("web", false)

	if o := admin.operation(started.ID); o.Result != "unknown" || o.EndedAt != "" {
		t.Errorf("while the machine is offline, the operation is %+v, want it to be unknown and not to have ended", o)
	}
	if state := readJSON[app](admin, "app", "show", "blog/web").State; state != "unknown" {
		t.Errorf("while the machine is offline, the app is %s, want unknown", state)
	}
	watched := admin.nori("", "operation", "watch", started.ID)
	if watched.exitCode != exitNotKnown {
		t.Errorf("operation watch exited with %d, want %d", watched.exitCode, exitNotKnown)
	}
	if want := "nori operation watch " + started.ID; !strings.Contains(watched.stderr, want) {
		t.Errorf("operation watch printed %q, want it to say how to go back: %q", watched.stderr, want)
	}
	failure := parseFailure(t, admin.nori("", "operation", "watch", started.ID, "--json").stderr)
	if failure.Code != "unknown" {
		t.Errorf("in JSON, the error has the code %q, want unknown", failure.Code)
	}
	if failure.Operation != started.ID {
		t.Errorf("in JSON, the error has the operation %q, want %s", failure.Operation, started.ID)
	}

	release()
	web.startAgent("agent")
	if r := admin.nori("", "operation", "watch", started.ID); r.exitCode != 0 {
		t.Errorf("once the machine is back, operation watch exited with %d: %s", r.exitCode, r.stderr)
	}
}

// saysMissingOperation is what the agent writes when the server refuses it because it
// has no permission for an operation that the server let it begin.
const saysMissingOperation = "no record of an operation that the server let it begin"

func TestOperationThatARestoredAgentDoesNotKnowIsAbandoned(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	web := newMachine(t, "5.4.2")
	agent := web.join(admin, "web")
	admin.createProject("blog")
	backup := web.backUpAgent()
	release := web.holdsDownloads()
	defer release()
	started := admin.startsApp()
	admin.waitForStep(started.ID, "downloading")
	kill(agent.cmd)
	<-agent.exited
	web.restoreAgent(backup)
	web.startAgentOffline().waitForMessage(saysMissingOperation)

	refused := admin.machines()[0]
	if refused.Online {
		t.Error("the machine is online, want its agent to be refused")
	}
	if refused.Refusal == nil {
		t.Fatal("the machine has no refusal")
	}
	if refused.Refusal.Reason != "missing-operation" {
		t.Errorf("the agent was refused because of %s, want missing-operation", refused.Refusal.Reason)
	}
	if got := refused.Refusal.Operations; len(got) != 1 || got[0] != started.ID {
		t.Errorf("the refusal is about the operations %v, want %s", got, started.ID)
	}
	if warning := admin.nori("", "machine", "list").stderr; !strings.Contains(warning, started.ID) {
		t.Errorf("machine list warned %q, want it to name the operation %s", warning, started.ID)
	}
	if o := admin.operation(started.ID); o.Result != "unknown" {
		t.Errorf("before anyone accepts the agent, the operation is %s, want unknown", o.Result)
	}

	start := len(admin.auditLog())
	accepted := admin.nori("", "machine", "accept", "web", "--yes")
	if accepted.exitCode != 0 {
		t.Fatalf("machine accept exited with %d: %s", accepted.exitCode, accepted.stderr)
	}
	if !strings.Contains(accepted.stderr, started.ID) {
		t.Errorf("machine accept warned %q, want it to name the operation %s", accepted.stderr, started.ID)
	}
	if o := admin.operation(started.ID); o.Result != "abandoned" || o.EndedAt == "" {
		t.Errorf("the operation is %+v, want it to have ended as abandoned", o)
	}
	watched := admin.nori("", "operation", "watch", started.ID)
	if watched.exitCode != exitNotDone {
		t.Errorf("operation watch exited with %d, want %d", watched.exitCode, exitNotDone)
	}
	if want := "nori app show blog/web"; !strings.Contains(watched.stderr, want) {
		t.Errorf("operation watch printed %q, want it to say how to look at the app: %q", watched.stderr, want)
	}
	checkEntries(t, admin.auditLog()[start:], []entry{
		{User: "admin", AccessTokenName: "first", Action: "create-app", Target: "blog/web", Operation: started.ID, Result: "abandoned"},
		{User: "admin", AccessTokenName: "first", Action: "accept-machine", Target: "web", Result: "success"},
	})
	admin.waitLongerForMachine(lettingIn, "web", true)
	if state := readJSON[app](admin, "app", "show", "blog/web").State; state != "failed" {
		t.Errorf("the app is %s, want failed, because it does not run", state)
	}
}
