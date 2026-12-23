package test

import (
	"context"
	"maps"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/enzopita/nori/test/hostile"
)

func TestCommandDoesNotWaitWhenAsked(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	release := web.holdsDownloads()

	r := admin.nori("", "app", "create", "blog/web", "--image", "nginx:1.29", "--no-wait")
	if r.exitCode != 0 {
		t.Errorf("app create exited with %d: %s", r.exitCode, r.stderr)
	}
	said := regexp.MustCompile(`^The operation (\S+) started\. To follow it: nori operation watch (\S+)\n$`).FindStringSubmatch(r.stdout)
	if len(said) == 0 || said[1] != said[2] {
		t.Fatalf("app create printed %q, want it to say how to follow the operation", r.stdout)
	}
	admin.waitForStep(said[1], "downloading")
	o := admin.operation(said[1])
	if o.Result != "running" {
		t.Errorf("the operation has %s (%s), want running", o.Result, o.Reason)
	}
	if o.EndedAt != "" {
		t.Errorf("the operation ended at %s, want it to go on", o.EndedAt)
	}
	if state := readJSON[app](admin, "app", "show", "blog/web").State; state != "starting" {
		t.Errorf("the app is %s while it is being created, want starting", state)
	}
	release()
	watched := admin.nori("", "operation", "watch", said[1])
	if watched.exitCode != 0 {
		t.Errorf("operation watch exited with %d: %s", watched.exitCode, watched.stderr)
	}
	if want := "Created the app blog/web on web, and it is running\n"; watched.stdout != want {
		t.Errorf("operation watch printed %q, want %q", watched.stdout, want)
	}
}

func TestOperationInJSONIsTheOnlyAnswer(t *testing.T) {
	t.Parallel()
	_, admin, _ := startServerWithMachine(t)
	started := admin.startsApp()
	if started.Result != "running" {
		t.Errorf("with --no-wait, the operation has %s (%s), want running", started.Result, started.Reason)
	}
	if started.Action != "create" {
		t.Errorf("with --no-wait, the operation has the action %q, want create", started.Action)
	}
	if started.Project != "blog" {
		t.Errorf("with --no-wait, the operation has the project %q, want blog", started.Project)
	}
	if started.App != "web" {
		t.Errorf("with --no-wait, the operation has the app %q, want web", started.App)
	}
	if started.Machine != "web" {
		t.Errorf("with --no-wait, the operation has the machine %q, want web", started.Machine)
	}

	r := admin.nori("", "operation", "watch", started.ID, "--json")
	if r.stderr != "" {
		t.Errorf("printed %q besides the answer", r.stderr)
	}
	ended := admin.operation(started.ID)
	got := parseJSON(t, r.stdout)
	if got["id"] != started.ID {
		t.Errorf("the id is %q, want %q", got["id"], started.ID)
	}
	if got["result"] != "succeeded" {
		t.Errorf("the result is %q, want succeeded", got["result"])
	}
	if want := []string{"downloading", "starting", "checking"}; !slices.Equal(ended.steps(), want) {
		t.Errorf("the operation has the steps %v, want %v", ended.steps(), want)
	}
}

func TestWatchingAnOperationThatFailedFails(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	web.failsToRunApps()
	started := admin.startsApp()
	waitUntil(t, "the operation ends", func() bool { return admin.operation(started.ID).Result == "failed" })

	r := admin.nori("", "operation", "watch", started.ID)
	if r.exitCode != exitNotDone {
		t.Errorf("operation watch exited with %d, want %d", r.exitCode, exitNotDone)
	}
	if want := "Error: the app blog/web was created, but did not become ready, so it is stopped: it did not run for "; !strings.Contains(r.stderr, want) {
		t.Errorf("printed %q, want it to say %q", r.stderr, want)
	}
}

func TestInterruptStopsOnlyTheWatching(t *testing.T) {
	t.Parallel()
	for name, inJSON := range map[string]bool{"for a person": false, "in JSON": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin, web := startServerWithMachine(t)
			release := web.holdsDownloads()
			args := []string{"app", "create", "blog/web", "--image", "nginx:1.29"}
			if inJSON {
				args = append(args, "--json")
			}
			creating := start(t, admin.command(context.Background(), args...))
			// The operation is known from the audit log before the command says anything.
			var id string
			waitUntil(t, "the operation starts", func() bool {
				last := admin.auditLog("--limit", "1")[0]
				id = last.Operation
				return id != ""
			})
			admin.waitForStep(id, "downloading")
			if !inJSON {
				waitUntil(t, "the command shows the progress", func() bool { return creating.stderr.String() != "" })
			}

			creating.signal(syscall.SIGINT)
			if code := creating.exitCode(); code != exitNotKnown {
				t.Errorf("app create exited with %d, want %d", code, exitNotKnown)
			}
			if want := "To go back to it: nori operation watch " + id; !strings.Contains(creating.stderr.String(), want) {
				t.Errorf("printed %q, want it to say %q", creating.stderr.String(), want)
			}
			if inJSON {
				stopped := parseFailure(t, creating.stderr.String())
				if stopped.Code != "running" {
					t.Errorf("the code is %q, want running", stopped.Code)
				}
				if stopped.Operation != id {
					t.Errorf("the operation is %q, want %q", stopped.Operation, id)
				}
			}
			release()
			if r := admin.nori("", "operation", "watch", id); r.exitCode != 0 {
				t.Errorf("operation watch exited with %d: %s", r.exitCode, r.stderr)
			}
		})
	}
}

func TestAnyoneWithReadFollowsAnOperation(t *testing.T) {
	t.Parallel()
	s, admin, _ := startServerWithMachine(t)
	started := admin.startsApp()
	for name, token := range map[string]string{
		"over the installation": admin.createToken("reader", "read"),
		"over the project":      admin.createProjectToken("client", "read", "blog"),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if r := signedInWith(t, token, s).nori("", "operation", "watch", started.ID); r.exitCode != 0 {
				t.Errorf("operation watch exited with %d: %s", r.exitCode, r.stderr)
			}
		})
	}
}

func TestAuditLogHasAnOperationTwice(t *testing.T) {
	t.Parallel()
	s, admin, _ := startServerWithMachine(t)
	client := signedInWith(t, admin.createProjectToken("client", "admin", "blog"), s)
	start := len(admin.auditLog())
	created := client.createdApp("blog/web")

	entries := admin.auditLog()[start:]
	checkEntries(t, entries, []entry{
		{User: "admin", AccessTokenName: "client", Action: "create-app", Target: "blog/web", Operation: created.Revision.Operation, Result: "accepted"},
		{User: "admin", AccessTokenName: "client", Action: "create-app", Target: "blog/web", Operation: created.Revision.Operation, Result: "succeeded"},
	})
	if len(entries) == 2 && entries[0].AccessTokenID != entries[1].AccessTokenID {
		t.Errorf("the entries have the access tokens %d and %d, want the same one", entries[0].AccessTokenID, entries[1].AccessTokenID)
	}
	if line, want := admin.nori("", "audit", "list", "--limit", "1").stdout, created.Revision.Operation; !strings.Contains(line, want) {
		t.Errorf("audit list printed %q, want it to have the operation %s", line, want)
	}
}

func TestOperationGoesOnWhileTheServerIsStopped(t *testing.T) {
	t.Parallel()
	admin, data := newComputer(t), t.TempDir()
	s := admin.startServer("--data", data, "--listen", ownAddress())
	admin.signIn(s)
	web := newMachine(t, "5.4.2")
	web.join(admin, "web")
	admin.createProject("blog")
	release := web.holdsDownloads()
	started := admin.startsApp()
	admin.waitForStep(started.ID, "downloading")

	s.stop()
	release()
	admin.startServer("--data", data, "--listen", s.address)
	waitUntil(t, "the operation ends", func() bool { return admin.operation(started.ID).Result == "succeeded" })
	if state := readJSON[app](admin, "app", "show", "blog/web").State; state != "running" {
		t.Errorf("the app is %s, want running", state)
	}
}

// hostileMachine connects a machine web that someone else controls, for a project
// blog.
func hostileMachine(t *testing.T, progress string, answers map[string]string) *computer {
	t.Helper()
	s, admin := startServerAndSignIn(t)
	admin.createProject("blog")
	all := map[string]string{hostile.Description: hostile.HonestMachine}
	maps.Copy(all, answers)
	t.Cleanup(connectHostile(t, s, &hostile.Machine{Certificate: admin.joinByHand(s, "web"), Answers: all, Progress: progress}))
	admin.waitForMachine("web", true)
	return admin
}

// digestOfUnit is one that an honest machine could give.
const digestOfUnit = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

// saysCreated is what a machine says of an operation that created an app.
const saysCreated = `{"steps":["downloading"],"outcome":{"result":"succeeded","applied":true,"image":"docker.io/library/nginx@` + digestOfImage + `","unit":{"digest":"` + digestOfUnit + `","starts":true}}}`

func TestStateThatAMachineCannotSayIsUnknown(t *testing.T) {
	t.Parallel()
	for name, answer := range map[string]string{
		"because it is not JSON":        `<html>`,
		"because no state has the name": `{"aaaaaaaaaaaa":{"state":"\u001b[2J"}}`,
		"because no app has the ID":     `{"../../etc":{"state":"running"}}`,
		"because no count is below 0":   `{"aaaaaaaaaaaa":{"state":"running","failures":-1}}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			admin := hostileMachine(t, saysCreated, map[string]string{hostile.Apps: answer})
			if state := admin.createdApp("blog/web").State; state != "unknown" {
				t.Errorf("the app is %q, want unknown", state)
			}
		})
	}
}

func TestResultThatAMachineCannotSayIsNotShown(t *testing.T) {
	t.Parallel()
	for name, outcome := range map[string]string{
		"because its reason controls the terminal": `{"result":"failed","applied":false,"reason":"\u001b[2Jhidden"}`,
		"because no operation ends with it":        `{"result":"hidden","applied":false}`,
		"because it did nothing":                   `{"result":"succeeded","applied":false,"reason":"hidden"}`,
		"because its image is not a version":       `{"result":"succeeded","applied":true,"image":"hidden\nimage"}`,
		"because only a change is undone":          `{"result":"undone","applied":false,"reason":"hidden"}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			admin := hostileMachine(t, `{"steps":["downloading"],"outcome":`+outcome+`}`, nil)
			started := admin.startsApp()
			// The server refuses each answer of the machine as a whole, so it never gets to
			// the step either. Asking a few times lets a server that believes it show it.
			for range 5 {
				time.Sleep(100 * time.Millisecond)
				o := admin.operation(started.ID)
				if o.Result != "running" {
					t.Fatalf("the operation has %s (%s), want running", o.Result, o.Reason)
				}
				if len(o.Steps) != 0 {
					t.Fatalf("the steps are %+v, want none", o.Steps)
				}
				if o.Reason != "" {
					t.Fatalf("the reason is %q, want none", o.Reason)
				}
			}
		})
	}
}

// The server does not try to record a result that it cannot record. It would go on after
// the machine left, and a machine could add another attempt with each connection.
func TestCreationWithoutAnImageIsRefused(t *testing.T) {
	t.Parallel()
	s, admin := startServerAndSignIn(t)
	admin.createProject("blog")
	t.Cleanup(connectHostile(t, s, &hostile.Machine{
		Certificate: admin.joinByHand(s, "web"),
		Answers:     map[string]string{hostile.Description: hostile.HonestMachine},
		Progress:    `{"steps":["downloading"],"outcome":{"result":"succeeded","applied":true}}`,
	}))
	admin.waitForMachine("web", true)
	started := admin.startsApp()

	waitUntil(t, "the log says what is wrong with the result", func() bool {
		return strings.Contains(s.stderr.String(), "the machine does not say which version of the image the app has")
	})
	if tries := "could not record how an operation goes"; strings.Contains(s.stderr.String(), tries) {
		t.Errorf("the server tried to record the result:\n%s", s.stderr.String())
	}
	o := admin.operation(started.ID)
	if o.Result != "running" {
		t.Errorf("the operation has %s (%s), want running", o.Result, o.Reason)
	}
	if len(o.Steps) != 0 {
		t.Errorf("the steps are %+v, want none", o.Steps)
	}
}

func TestChangeWithoutAnImageIsRefused(t *testing.T) {
	t.Parallel()
	s, admin := startServerAndSignIn(t)
	admin.createProject("blog")
	const nameless = `{"steps":["downloading"],"outcome":{"result":"succeeded","applied":true`
	machine := &hostile.Machine{
		Certificate: admin.joinByHand(s, "web"),
		Answers:     map[string]string{hostile.Description: hostile.HonestMachine},
		Progress:    nameless + `,"image":"docker.io/library/nginx@` + digestOfImage + `","unit":{"digest":"` + digestOfUnit + `","starts":true}}}`,
	}
	leave := connectHostile(t, s, machine)
	admin.waitForMachine("web", true)
	admin.createdApp("blog/web")
	leave()
	admin.waitForMachine("web", false)
	machine.Progress = nameless + `}}`
	t.Cleanup(connectHostile(t, s, machine))
	admin.waitForMachine("web", true)

	started := readJSON[appOperation](admin, "app", "change", "blog/web", "--variable", "A=1", "--no-wait")
	waitUntil(t, "the log says what is wrong with the result", func() bool {
		return strings.Contains(s.stderr.String(), "the machine does not say which version of the image the app has")
	})
	if tries := "could not record how an operation goes"; strings.Contains(s.stderr.String(), tries) {
		t.Errorf("the server tried to record the result:\n%s", s.stderr.String())
	}
	if o := admin.operation(started.ID); o.Result != "running" {
		t.Errorf("the operation is %+v, want it to be running", o)
	}
}

func TestOrderThatTheMachineDoesNotAcceptFails(t *testing.T) {
	t.Parallel()
	admin := hostileMachine(t, "", nil)

	r := admin.createApp("blog/web", "--image", "nginx:1.29", "--json")
	if r.exitCode != exitNotDone {
		t.Errorf("app create exited with %d, want %d", r.exitCode, exitNotDone)
	}
	if want := "the machine did not accept the operation, and nothing changed"; !strings.Contains(parseFailure(t, r.stderr).Error, want) {
		t.Errorf("printed %q, want it to say %q", r.stderr, want)
	}
	if apps := admin.apps(); len(apps) != 0 {
		t.Errorf("the server has the apps %+v, want none", apps)
	}
}

func TestMachineThatSaysItHasAnImpossibleOperationIsNotAccepted(t *testing.T) {
	t.Parallel()
	for name, kept := range map[string]string{
		"because its ID is a path": `{"../../etc":true}`,
		"because it is not JSON":   `<html>`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, admin := startServerAndSignIn(t)
			t.Cleanup(connectHostile(t, s, &hostile.Machine{
				Certificate: admin.joinByHand(s, "web"), Answers: map[string]string{hostile.Description: hostile.HonestMachine}, Kept: kept,
			}))
			s.waitForMessage("an agent was disconnected")
			if admin.machines()[0].Online {
				t.Error("the machine is online")
			}
			if strings.Contains(s.stderr.String(), "../../etc") {
				t.Errorf("the log of the server repeats what the machine said:\n%s", s.stderr.String())
			}
		})
	}
}
