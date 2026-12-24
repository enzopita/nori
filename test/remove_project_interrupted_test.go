package test

import (
	"slices"
	"strings"
	"syscall"
	"testing"
)

// removal is the removal of the project blog from the machines db and web, each of which
// has an app and a volume of it. It stops while db deletes its volume.
type removal struct {
	t              *testing.T
	server         *server
	data           string // of the server
	admin, db, web *computer
	agentOfDB      *process
	backup         string // of the agent of db, from before the removal
	operation      string
}

// startsRemoval starts a removal, after what prepare does if it is not nil.
func startsRemoval(t *testing.T, prepare func(*removal)) *removal {
	t.Helper()
	r := &removal{t: t, data: t.TempDir(), admin: newComputer(t), db: newMachine(t, "5.4.2"), web: newMachine(t, "5.4.2")}
	r.server = r.admin.startServer("--data", r.data, "--listen", ownAddress())
	r.admin.signIn(r.server)
	r.agentOfDB = r.db.join(r.admin, "db")
	r.web.join(r.admin, "web")
	r.admin.createProject("blog")
	r.admin.createdApp("blog/db", "--machine", "db", "--volume", "data:/data")
	r.admin.createdApp("blog/web", "--machine", "web", "--volume", "pages:/pages")
	r.backup = r.db.backUpAgent()
	r.db.deletesVolumesWith(waitsToGoOn)
	if prepare != nil {
		prepare(r)
	}
	r.operation = readJSON[appOperation](r.admin, "project", "remove", "blog", "--yes", "--delete-volumes", "--no-wait").ID
	return r
}

// onlyWaitsForDB waits until web ended its part, and db began to delete its volume.
func (r *removal) onlyWaitsForDB() {
	r.t.Helper()
	r.admin.waitForPart(r.operation, "db", "deleting")
	r.waitForResult("web", "succeeded")
}

// waitForResult waits until the part of a machine has a result.
func (r *removal) waitForResult(machine, result string) {
	r.t.Helper()
	waitUntil(r.t, "the part of "+machine+" is "+result, func() bool { return r.results()[machine] == result })
}

// results returns the result of each part by its machine.
func (r *removal) results() map[string]string {
	r.t.Helper()
	results := map[string]string{}
	for _, part := range r.admin.operation(r.operation).Parts {
		results[part.Machine] = part.Result
	}
	return results
}

// goesOnWithoutAgent lets what db was doing when its agent was killed end.
func (r *removal) goesOnWithoutAgent() {
	r.t.Helper()
	r.db.goesOn()
	waitUntil(r.t, "db deletes its volume", func() bool { return len(r.db.keptVolumes()) == 0 })
}

// checkProject checks the state of the project blog, and which apps it still has.
func (r *removal) checkProject(state string, apps ...string) {
	r.t.Helper()
	blog := readJSON[project](r.admin, "project", "show", "blog")
	if blog.State != state {
		r.t.Errorf("the project is %s, want %s", blog.State, state)
	}
	if !slices.Equal(blog.Apps, apps) {
		r.t.Errorf("the project has the apps %v, want %v", blog.Apps, apps)
	}
}

func TestRemovalIsUnknownUntilItsMachineIsBack(t *testing.T) {
	t.Parallel()
	r := startsRemoval(t, nil)
	r.onlyWaitsForDB()
	kill(r.agentOfDB.cmd)
	r.admin.waitForMachine("db", false)

	o := r.admin.operation(r.operation)
	if o.Result != "unknown" {
		t.Errorf("while db is offline, the operation has %s (%s), want unknown", o.Result, o.Reason)
	}
	if o.EndedAt != "" {
		t.Errorf("while db is offline, the operation ended at %s, want it to go on", o.EndedAt)
	}
	got := r.results()
	if got["db"] != "unknown" {
		t.Errorf("the part of db has %q, want unknown", got["db"])
	}
	if got["web"] != "succeeded" {
		t.Errorf("the part of web has %q, want succeeded", got["web"])
	}
	r.checkProject("partly-removed", "db")
	refused := parseFailure(t, r.admin.nori("", "app", "create", "blog/api", "--machine", "web", "--image", "nginx", "--json").stderr)
	if refused.Code != "operation-running" {
		t.Errorf("creating an app printed the code %q, want operation-running", refused.Code)
	}
	if refused.Operation != r.operation {
		t.Errorf("creating an app printed the operation %q, want %q", refused.Operation, r.operation)
	}
	again := r.admin.removeProject("blog", "--yes")
	if again.exitCode != exitNotKnown {
		t.Errorf("project remove exited with %d, want %d", again.exitCode, exitNotKnown)
	}
	if want := "the machine db does not answer"; !strings.Contains(again.stderr, want) {
		t.Errorf("project remove printed %q, want it to say %q", again.stderr, want)
	}

	r.goesOnWithoutAgent()
	r.db.startAgent("agent")
	if watched := r.admin.nori("", "operation", "watch", r.operation); watched.exitCode != 0 {
		t.Errorf("once db is back, operation watch exited with %d: %s", watched.exitCode, watched.stderr)
	}
	if !r.admin.removedAll(r.db, r.web) {
		t.Error("the project was not removed")
	}
}

func TestRemovalThatWasAbandonedGoesOnWithTheSameCommand(t *testing.T) {
	t.Parallel()
	r := startsRemoval(t, nil)
	r.onlyWaitsForDB()
	kill(r.agentOfDB.cmd)
	<-r.agentOfDB.exited
	r.db.restoreAgent(r.backup)
	r.db.startAgentOffline().waitForMessage(saysMissingOperation)
	start := len(r.admin.auditLog())
	if accepted := r.admin.nori("", "machine", "accept", "db", "--yes"); accepted.exitCode != 0 {
		t.Fatalf("machine accept exited with %d: %s", accepted.exitCode, accepted.stderr)
	}

	o := r.admin.operation(r.operation)
	if o.Result != "abandoned" {
		t.Errorf("the operation has %s (%s), want abandoned", o.Result, o.Reason)
	}
	if o.EndedAt == "" {
		t.Error("the operation did not end")
	}
	checkEntries(t, r.admin.auditLog()[start:], []entry{
		{User: "admin", AccessTokenName: "first", Action: "remove-project", Target: "blog", Operation: r.operation, Result: "abandoned"},
		{User: "admin", AccessTokenName: "first", Action: "accept-machine", Target: "db", Result: "success"},
	})
	watched := r.admin.nori("", "operation", "watch", r.operation)
	if watched.exitCode != exitNotDone {
		t.Errorf("operation watch exited with %d, want %d", watched.exitCode, exitNotDone)
	}
	if want := "nori project remove blog"; !strings.Contains(watched.stderr, want) {
		t.Errorf("operation watch printed %q, want it to say how to go on: %q", watched.stderr, want)
	}
	r.checkProject("partly-removed", "db")

	r.goesOnWithoutAgent()
	r.admin.waitLongerForMachine(lettingIn, "db", true)
	again := r.admin.removeProject("blog", "--yes", "--delete-volumes")
	if want := "Removed the project blog, with all that it had on db\n"; again.stdout != want {
		t.Errorf("project remove printed %q, want %q%s", again.stdout, want, again.stderr)
	}
	if !r.admin.removedAll(r.db, r.web) {
		t.Error("the project was not removed")
	}
}

func TestPartsOfARemovalEndSeparately(t *testing.T) {
	t.Parallel()
	r := startsRemoval(t, func(r *removal) { r.web.deletesVolumesWith(waitsToGoOn) })
	r.admin.waitForPart(r.operation, "db", "deleting")
	r.admin.waitForPart(r.operation, "web", "deleting")
	// What a person knows is the whole operation, and not its part.
	refused := r.admin.nori("", "machine", "remove", "db", "--json")
	f := parseFailure(t, refused.stderr)
	if f.Code != "in-use" {
		t.Errorf("machine remove printed the code %q, want in-use", f.Code)
	}
	if !strings.Contains(f.Error, r.operation) {
		t.Errorf("machine remove printed the error %q, want it to say %q", f.Error, r.operation)
	}
	if left := readJSON[forgottenMachine](r.admin, "machine", "forget", "db", "--yes"); !slices.Equal(left.Operations, []string{r.operation}) {
		t.Errorf("machine forget ended the operations %v, want %s", left.Operations, r.operation)
	}

	o := r.admin.operation(r.operation)
	if o.Result != "running" {
		t.Errorf("while web does its part, the operation has %s (%s), want running", o.Result, o.Reason)
	}
	if o.EndedAt != "" {
		t.Errorf("while web does its part, the operation ended at %s, want it to go on", o.EndedAt)
	}
	got := r.results()
	if got["db"] != "abandoned" {
		t.Errorf("the part of db has %q, want abandoned", got["db"])
	}
	if got["web"] != "running" {
		t.Errorf("the part of web has %q, want running", got["web"])
	}
	r.checkProject("removing", "web")
	r.web.goesOn()
	r.waitForResult("web", "succeeded")
	ended := r.admin.operation(r.operation)
	if ended.Result != "abandoned" {
		t.Errorf("after web did its part, the operation has %s (%s), want abandoned", ended.Result, ended.Reason)
	}
	if ended.EndedAt == "" {
		t.Error("after web did its part, the operation did not end")
	}
	r.checkProject("partly-removed")
	if left := append(r.web.traces(), r.web.keptVolumes()...); len(left) != 0 {
		t.Errorf("web has %v, want nothing", left)
	}
	again := r.admin.removeProject("blog", "--yes")
	if want := "Removed the project blog\n"; again.stdout != want {
		t.Errorf("project remove printed %q, want %q%s", again.stdout, want, again.stderr)
	}
	if projects := r.admin.projects(); len(projects) != 0 {
		t.Errorf("the server has the projects %+v, want none", projects)
	}
}

func TestRemovalGoesOnAfterItsServerWasKilled(t *testing.T) {
	t.Parallel()
	r := startsRemoval(t, nil)
	r.onlyWaitsForDB()
	kill(r.server.cmd)
	<-r.server.exited
	r.db.goesOn()
	r.admin.startServer("--data", r.data, "--listen", r.server.address)
	r.admin.waitForMachine("db", true)

	if watched := r.admin.nori("", "operation", "watch", r.operation); watched.exitCode != 0 {
		t.Errorf("operation watch exited with %d: %s", watched.exitCode, watched.stderr)
	}
	if !r.admin.removedAll(r.db, r.web) {
		t.Error("the project was not removed")
	}
}

func TestRemovalFailsIfAMachineNeverBeganIt(t *testing.T) {
	t.Parallel()
	r := startsRemoval(t, func(r *removal) { r.agentOfDB.signal(syscall.SIGSTOP) })
	r.waitForResult("web", "succeeded")
	kill(r.server.cmd)
	<-r.server.exited
	r.agentOfDB.signal(syscall.SIGCONT)
	r.admin.startServer("--data", r.data, "--listen", r.server.address)
	r.admin.waitForMachine("db", true)

	o := r.admin.operation(r.operation)
	if o.Result != "failed" {
		t.Errorf("the operation has %s (%s), want failed", o.Result, o.Reason)
	}
	if want := "on db, the server stopped before"; !strings.Contains(o.Reason, want) {
		t.Errorf("the reason is %q, want it to say %q", o.Reason, want)
	}
	r.checkProject("partly-removed", "db")
	r.db.goesOn()
	if again := r.admin.removeProject("blog", "--yes", "--delete-volumes"); again.exitCode != 0 {
		t.Errorf("project remove exited with %d: %s", again.exitCode, again.stderr)
	}
	if !r.admin.removedAll(r.db, r.web) {
		t.Error("the project was not removed")
	}
}

func TestVolumeThatTheServerNeverHeardOfGoesWithItsProject(t *testing.T) {
	t.Parallel()
	for name, prepare := range map[string]func(i *interruption){
		"that someone created": func(*interruption) {},
		"that someone imported": func(i *interruption) {
			i.admin.importsBlog("services: {cache: {image: redis}}")
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			i := startsInterruption(t)
			prepare(i)
			i.web.keepsDataIn("/data")
			backup := i.web.backUpAgent()
			release := i.web.holdsChecks()
			i.admin.waitForStep(i.admin.startsApp().ID, "checking")
			kill(i.agent.cmd)
			<-i.agent.exited
			release()
			i.web.restoreAgent(backup)
			agent := i.web.startAgentOffline()
			agent.waitForMessage(saysMissingOperation)
			if accepted := i.admin.nori("", "machine", "accept", "web", "--yes"); accepted.exitCode != 0 {
				t.Fatalf("machine accept exited with %d: %s", accepted.exitCode, accepted.stderr)
			}
			i.admin.waitLongerForMachine(lettingIn, "web", true)
			for _, a := range i.admin.apps() {
				i.admin.changed("remove", "blog/"+a.Name)
			}
			kept := i.web.keptVolumes()
			if len(kept) != 1 {
				t.Fatalf("the machine has the volumes %q, want one", kept)
			}
			if len(i.admin.volumes()) != 0 {
				t.Fatalf("the server has the volumes %+v, want none", i.admin.volumes())
			}

			agent.stop()
			i.admin.waitForMachine("web", false)
			if refused := parseFailure(t, i.admin.removeProject("blog", "--yes", "--json").stderr); refused.Code != "machine-offline" {
				t.Errorf("without the machine, the code is %q, want machine-offline", refused.Code)
			}
			i.web.startAgent("agent")
			r := i.admin.removeProject("blog", "--yes")
			if r.exitCode != exitNotDone {
				t.Errorf("project remove exited with %d, want %d", r.exitCode, exitNotDone)
			}
			for _, want := range []string{kept[0], "--delete-volumes"} {
				if !strings.Contains(r.stderr, want) {
					t.Errorf("project remove printed %q, want it to say %q", r.stderr, want)
				}
			}
			if state := i.admin.projects()[0].State; state != "active" {
				t.Errorf("the project is %s, want active, because nothing was removed", state)
			}
			if r := i.admin.removeProject("blog", "--yes", "--delete-volumes"); r.exitCode != 0 {
				t.Errorf("with --delete-volumes, project remove exited with %d: %s", r.exitCode, r.stderr)
			}
			if !i.admin.removedAll(i.web) {
				t.Error("the project was not removed")
			}
		})
	}
}

func TestRemovalDeletesTheDataOfAVolumeThatPodmanForgotMeanwhile(t *testing.T) {
	t.Parallel()
	r := startsRemoval(t, func(r *removal) { r.db.deletesVolumesWith(forgetsVolume + waitsToGoOn) })
	r.onlyWaitsForDB()
	r.db.waitForDeletion(0)
	kill(r.agentOfDB.cmd)
	<-r.agentOfDB.exited
	r.db.deletesVolumesWith("")
	r.db.startAgent("agent")

	if watched := r.admin.nori("", "operation", "watch", r.operation); watched.exitCode != 0 {
		t.Errorf("operation watch exited with %d: %s", watched.exitCode, watched.stderr)
	}
	if !r.admin.removedAll(r.db, r.web) {
		t.Error("the project was not removed")
	}
}
