package test

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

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
	if volumes := admin.volumes(); len(volumes) != 0 {
		t.Errorf("the server has the volumes %+v, want none", volumes)
	}
	if left := web.keptVolumes(); len(left) != 0 {
		t.Errorf("the machine has the volumes %v, want none", left)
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
	o := admin.operation(started.ID)
	if o.Result != "cancelled" {
		t.Errorf("the operation has %s (%s), want cancelled", o.Result, o.Reason)
	}
	if o.EndedAt == "" {
		t.Error("the operation did not end")
	}
	if o.Reason != "" {
		t.Errorf("the reason is %q, want none", o.Reason)
	}
	checkNothingWasCreated(t, admin, web)
	release()
	if created := admin.createdApp("blog/web"); created.State != "running" {
		t.Errorf("the next app with the name is %s, want running", created.State)
	}
}

func TestCreationThatIsCancelledLeavesNoVolume(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	web.keepsDataIn("/data")
	release := web.holdsVolumes()
	started := readJSON[appOperation](admin, "app", "create", "blog/web", "--image", "nginx", "--volume", "files:/files", "--no-wait")
	waitUntil(t, "the machine has a volume", func() bool { return len(web.keptVolumes()) == 1 })

	if r := admin.cancel(started.ID); r.exitCode != 0 {
		t.Errorf("operation cancel exited with %d: %s", r.exitCode, r.stderr)
	}
	checkNothingWasCreated(t, admin, web)
	release()
	if volumes := admin.createdApp("blog/web", "--volume", "files:/files").Volumes; len(volumes) != 2 {
		t.Errorf("the next app with the name has the volumes %+v, want its two", volumes)
	}
}

// Otherwise, whoever reads the log of the agent does not see why the operation stopped.
func TestAgentLogsWhatACancellationInterrupted(t *testing.T) {
	t.Parallel()
	i := startsInterruption(t)
	i.web.holdsDownloads()
	started := i.admin.startsApp()
	i.admin.waitForStep(started.ID, "downloading")

	if r := i.admin.cancel(started.ID); r.exitCode != 0 {
		t.Fatalf("operation cancel exited with %d: %s", r.exitCode, r.stderr)
	}
	i.agent.waitForMessage("INFO an operation was cancelled before it ended operation=" + started.ID + " error=")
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
	if f.Code != "cancelled" {
		t.Errorf("the code is %q, want cancelled", f.Code)
	}
	if f.Operation != started.ID {
		t.Errorf("the operation is %q, want %q", f.Operation, started.ID)
	}
	if want := "the app blog/web was not created: someone cancelled the operation"; f.Error != want {
		t.Errorf("printed %q, want %q", f.Error, want)
	}
}

func TestOperationIsNotCancelledOnceItsContainerStarts(t *testing.T) { //nolint:tparallel // as below
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	release := web.holdsStarts()
	started := admin.startsApp()
	admin.waitForStep(started.ID, "starting")

	for name, inJSON := range map[string]bool{"while it runs": false, "in JSON": true} { //nolint:paralleltest // the cases share a server
		t.Run(name, func(t *testing.T) {
			admin := admin.in(t)
			var args []string
			if inJSON {
				args = []string{"--json"}
			}
			r := admin.cancel(started.ID, args...)
			if r.exitCode != exitConflict {
				t.Errorf("operation cancel exited with %d, want %d", r.exitCode, exitConflict)
			}
			if want := "it began to change the container of the app"; !strings.Contains(r.stderr, want) {
				t.Errorf("it printed %q, want it to say %q", r.stderr, want)
			}
			if inJSON {
				if got, want := parseFailure(t, r.stderr).Code, "too-late-to-cancel"; got != want {
					t.Errorf("the code is %q, want %q", got, want)
				}
			}
		})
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
	web.waitForDownloads(1)
	kill(agent.cmd)
	<-agent.exited
	admin.waitForMachine("web", false)

	r := admin.cancel(started.ID, "--no-wait")
	if r.exitCode != 0 {
		t.Fatalf("operation cancel exited with %d: %s", r.exitCode, r.stderr)
	}
	if want := "the machine web does not answer. Once it is back, it is told to cancel the operation " + started.ID; !strings.Contains(r.stdout, want) {
		t.Errorf("printed %q, want it to say %q", r.stdout, want)
	}
	if o := readJSON[appOperation](admin, "operation", "cancel", started.ID, "--no-wait"); o.Result != "unknown" {
		t.Errorf("the answer says that the operation is %s, want unknown", o.Result)
	}
	o := admin.operation(started.ID)
	if o.EndedAt != "" {
		t.Errorf("the operation ended at %s, want it to go on", o.EndedAt)
	}
	if !o.CancelRequested {
		t.Error("the operation does not say that someone cancelled it")
	}
	r = admin.cancel(started.ID)
	if r.exitCode != exitNotKnown {
		t.Errorf("waiting for a machine that is away exited with %d, want %d: %s", r.exitCode, exitNotKnown, r.stderr)
	}
	if !strings.Contains(r.stderr, "nori operation watch "+started.ID) {
		t.Errorf("waiting for a machine that is away printed %q, want it to say %q", r.stderr, "nori operation watch "+started.ID)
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

// The agent is killed after it wrote the cancellation down, and before the operation ends: it
// lists the secrets to undo the creation.
func TestCancelledOperationStaysCancelledIfItsAgentIsKilled(t *testing.T) {
	t.Parallel()
	i := startsInterruption(t)
	release := i.web.holdsDownloads()
	started := i.admin.startsApp()
	i.admin.waitForStep(started.ID, "downloading")
	i.web.keepsFile("ls-secret-held", "")
	if r := i.admin.cancel(started.ID, "--no-wait"); r.exitCode != 0 {
		t.Fatalf("operation cancel exited with %d: %s", r.exitCode, r.stderr)
	}
	i.killsAgentWaitingFor("ls-secret")
	release()
	i.web.startAgent("agent")

	if o := i.admin.ended(started.ID); o.Result != "cancelled" {
		t.Errorf("the operation has %s (%s), want cancelled", o.Result, o.Reason)
	}
	checkNothingWasCreated(t, i.admin, i.web)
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
			o := on.operation(started.ID)
			if o.Result != "running" {
				t.Errorf("the operation has %s (%s), want running", o.Result, o.Reason)
			}
			if o.CancelRequested {
				t.Error("the operation says that someone cancelled it")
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
	if first, want := <-asked, "PUT"; first != want {
		t.Errorf("the server asked %s of the operation, want %s, which gives the order", first, want)
	}
	if then, want := <-asked, "DELETE"; then != want {
		t.Errorf("the server then asked %s of the operation, want %s, which closes it", then, want)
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

// Until Nori replaces the container, a change that is cancelled leaves the app as it was.
func TestChangeOfAnAppIsCancelled(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		stopped bool
		holds   func(web *computer)
		held    func(web *computer) bool
	}{
		"while it downloads": {
			false, func(web *computer) { web.holdsDownloads() }, func(web *computer) bool { return web.downloads() == 2 },
		},
		"while it downloads for a stopped app": {
			true, func(web *computer) { web.holdsDownloads() }, func(web *computer) bool { return web.downloads() == 2 },
		},
		"while Podman keeps its variables": {
			false,
			func(web *computer) {
				web.keepsSecretsWith(`case "${10}" in *-2) while [ -e "$HOME/secret.sh" ]; do sleep 0.02; done; exit 1 ;; esac`)
			},
			func(web *computer) bool { return len(web.secretsOfPodman()) == 3 },
		},
		"while Podman creates its volume": {
			false, func(web *computer) { web.holdsVolumes() }, func(web *computer) bool { return len(web.keptVolumes()) == 2 },
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin, web := startServerWithMachine(t)
			before := admin.createdApp("blog/web", "--variable", "A=x\uffff", "--variable", "B=x\uffff", "--volume", "pages:/pages",
				"--file", admin.personFile("x.conf", "old", 0o600)+":/x")
			if test.stopped {
				admin.changed("stop", "blog/web")
				before = admin.appNow()
			}
			traces, volumes, unit := web.traces(), web.keptVolumes(), web.unitOfApp(before.ID)
			test.holds(web)
			started := readJSON[appOperation](admin, "app", "change", "blog/web", "--image", "nginx:1.30", "--variable", "A=y\uffff", "--volume", "files:/files",
				"--file", admin.personFile("x.conf", "new", 0o600)+":/x", "--no-wait")
			waitUntil(t, "the change waits", func() bool { return test.held(web) })

			r := admin.cancel(started.ID)
			if r.exitCode != 0 {
				t.Errorf("operation cancel exited with %d: %s", r.exitCode, r.stderr)
			}
			if want := "Cancelled the operation " + started.ID + ", and the app blog/web was not changed, and is as it was\n"; r.stdout != want {
				t.Errorf("operation cancel printed %q, want %q", r.stdout, want)
			}
			o := admin.operation(started.ID)
			if o.Result != "cancelled" {
				t.Errorf("the operation has %s (%s), want cancelled", o.Result, o.Reason)
			}
			if o.Made != 0 {
				t.Errorf("the operation made the revision %d, want none", o.Made)
			}
			if want := []string{"downloading"}; !slices.Equal(o.steps(), want) {
				t.Errorf("the steps are %q, want %q", o.steps(), want)
			}
			now := admin.appNow()
			if now.State != before.State {
				t.Errorf("the app is %s, want %s", now.State, before.State)
			}
			if now.Image != before.Image {
				t.Errorf("the app has the image %s, want %s", now.Image, before.Image)
			}
			if *now.Revision != *before.Revision {
				t.Errorf("the app has the revision %+v, want %+v", *now.Revision, *before.Revision)
			}
			if got := web.traces(); !slices.Equal(got, traces) {
				t.Errorf("the machine has %v, want %v", got, traces)
			}
			if got := web.keptVolumes(); !slices.Equal(got, volumes) {
				t.Errorf("the machine has the volumes %v, want %v", got, volumes)
			}
			if got := admin.volumes(); len(got) != 1 {
				t.Fatalf("the server has the volumes %+v, want one", got)
			} else if want := before.Volumes[0].ID; got[0].ID != want {
				t.Errorf("the server has the volume %s, want the one from before, %s", got[0].ID, want)
			}
			if got, want := web.filesOfApps(), []string{"old"}; !slices.Equal(got, want) {
				t.Errorf("the machine has config files with %q, want %q", got, want)
			}
			if got := web.unitOfApp(before.ID); got != unit {
				t.Errorf("the machine has the unit\n%s\nwant\n%s", got, unit)
			}
			if got := web.containersOf(before.ID); got != 1 {
				t.Errorf("the app had %d containers, want the one from before", got)
			}
		})
	}
}

// Once a change gives an app its new unit, a cancellation could not say that the app is
// as it was. A stopped app has no container to replace, and so no step that says it.
func TestOperationThatMakesARevisionIsCancelled(t *testing.T) {
	t.Parallel()
	for action, args := range map[string][]string{"go-back": {"1"}, "update-image": nil} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			_, admin, web := startServerWithMachine(t)
			had := openPort(freePort(t), 80)
			admin.createdApp("blog/web", "--port", fmt.Sprintf("%d:80", had.Machine), "--variable", "A=x\uffff")
			web.updatesTo(admin, version2)
			web.updatesTo(admin, version3) // so that the machine does not have the image of the first revision
			admin.changed("change", "blog/web", "--remove-port", "80")
			web.downloadsVersion(version4, runtime.GOARCH)
			web.waitForImages(version3) // the current and the previous revision have the same one
			before := admin.appNow()
			traces, unit := web.traces(), web.unitOfApp(before.ID)
			web.holdsDownloads()
			started := readJSON[appOperation](admin, append([]string{"app", action, "blog/web", "--no-wait"}, args...)...)
			admin.waitForStep(started.ID, "downloading")

			r := admin.cancel(started.ID)
			if r.exitCode != 0 {
				t.Errorf("operation cancel exited with %d: %s", r.exitCode, r.stderr)
			}
			if want := "Cancelled the operation " + started.ID + ", and the app blog/web was not changed, and is as it was\n"; r.stdout != want {
				t.Errorf("operation cancel printed %q, want %q", r.stdout, want)
			}
			now := admin.appNow()
			if now.State != before.State {
				t.Errorf("the app is %s, want %s", now.State, before.State)
			}
			if now.Image != before.Image {
				t.Errorf("the app has the image %s, want %s", now.Image, before.Image)
			}
			if *now.Revision != *before.Revision {
				t.Errorf("the app has the revision %+v, want %+v", *now.Revision, *before.Revision)
			}
			if got := web.traces(); !slices.Equal(got, traces) {
				t.Errorf("the machine has the traces %q, want %q", got, traces)
			}
			if web.unitOfApp(before.ID) != unit {
				t.Errorf("the machine has the unit\n%s\nwant\n%s", web.unitOfApp(before.ID), unit)
			}
			web.goesOn()
			admin.checkFree([]appPort{had})
		})
	}
}

func TestChangeIsTooLateToCancelOnceItChangesTheApp(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		stopped bool
		holds   func(web *computer) (release func())
	}{
		"while the new container starts":            {false, (*computer).holdsStarts},
		"while systemd reads the unit of a stopped": {true, func(web *computer) func() { return web.makesSystemd("reloads-held") }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin, web := startServerWithMachine(t)
			created := admin.createdApp("blog/web")
			if test.stopped {
				admin.changed("stop", "blog/web")
			}
			release := test.holds(web)
			started := readJSON[appOperation](admin, "app", "change", "blog/web", "--variable", "A=1", "--no-wait")
			waitUntil(t, "the unit of the app changes", func() bool { return strings.Contains(web.unitOfApp(created.ID), `"A=1"`) })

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
			o := admin.operation(started.ID)
			if o.Result != "succeeded" {
				t.Errorf("the operation has %s (%s), want succeeded", o.Result, o.Reason)
			}
			if o.Made != 2 {
				t.Errorf("the operation made the revision %d, want 2", o.Made)
			}
		})
	}
}

// Until Nori begins to replace the container, applying an app again repairs nothing.
func TestApplyingAgainIsCancelled(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		holds func(web *computer) (release func())
		held  func(web *computer) bool
	}{
		"while it downloads an image that is gone": {
			func(web *computer) func() {
				web.losesImages()
				return web.holdsDownloads()
			},
			func(web *computer) bool { return web.downloads() == 2 },
		},
		"while Podman keeps its variables": {
			func(web *computer) func() {
				web.keepsSecretsWith(`case "${10}" in *-2) while [ -e "$HOME/secret.sh" ]; do sleep 0.02; done; exit 1 ;; esac`)
				return func() { web.keepsSecretsWith("") }
			},
			func(web *computer) bool { return len(web.secretsOfPodman()) == 3 },
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin, web := startServerWithMachine(t)
			created := admin.createdApp("blog/web", "--variable", "A=x\uffff", "--variable", "B=x\uffff")
			web.editsUnit(created.ID, "RestartSec=1", "RestartSec=9")
			traces, unit := web.traces(), web.unitOfApp(created.ID)
			release := test.holds(web)
			started := readJSON[appOperation](admin, "app", "apply", "blog/web", "--no-wait")
			waitUntil(t, "the operation waits", func() bool { return test.held(web) })

			r := admin.cancel(started.ID)
			if r.exitCode != 0 {
				t.Errorf("operation cancel exited with %d: %s", r.exitCode, r.stderr)
			}
			if want := "Cancelled the operation " + started.ID + ", and the app blog/web was not applied again\n"; r.stdout != want {
				t.Errorf("operation cancel printed %q, want %q", r.stdout, want)
			}
			if got := web.traces(); !slices.Equal(got, traces) {
				t.Errorf("the machine has %v, want %v", got, traces)
			}
			if got := web.unitOfApp(created.ID); got != unit {
				t.Errorf("the unit of the app is\n%s\nwant nothing to change:\n%s", got, unit)
			}
			if web.containersOf(created.ID) != 1 {
				t.Errorf("the app had %d containers, want 1", web.containersOf(created.ID))
			}
			if got, want := kindsOf(admin.appNow().Drift), []string{"unit-changed"}; !slices.Equal(got, want) {
				t.Errorf("the app has the drift %v, want still %v", got, want)
			}
			release()
			admin.changed("apply", "blog/web")
		})
	}
}

// A stopped app has no container to replace, but its unit changes too.
func TestApplyingAStoppedAppAgainIsTooLateToCancelOnceItBegan(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	created := admin.createdApp("blog/web")
	admin.changed("stop", "blog/web")
	web.editsUnit(created.ID, "RestartSec=1", "RestartSec=9")
	release := web.makesSystemd("reloads-held")
	started := readJSON[appOperation](admin, "app", "apply", "blog/web", "--no-wait")
	admin.waitForStep(started.ID, "stopping")

	r := admin.cancel(started.ID, "--json")
	if got, want := parseFailure(t, r.stderr).Code, "too-late-to-cancel"; got != want {
		t.Errorf("the code is %q, want %q", got, want)
	}
	release()
	admin.waitForResult(started.ID, "succeeded")
	now := admin.appNow()
	if now.State != "stopped" {
		t.Errorf("the app is %s, want stopped", now.State)
	}
	if len(now.Drift) != 0 {
		t.Errorf("the app has the drift %+v, want none", now.Drift)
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
	o := admin.operation(started.ID)
	if o.Result != "cancelled" {
		t.Errorf("the operation has %s (%s), want cancelled", o.Result, o.Reason)
	}
	if len(o.Steps) != 0 {
		t.Errorf("the steps are %+v, want none", o.Steps)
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

// The app can only be stopped once nori gave up on its start.
func TestStartThatIsCheckedIsNotCancelledOrStopped(t *testing.T) { //nolint:tparallel // as below
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	web.checksAppsWith("true")
	const limit = 10 * time.Second // so that a slow machine still has time for the commands below
	created := admin.createdApp("blog/web", "--health-cmd", "true", "--ready-timeout", limit.String())
	admin.changed("stop", "blog/web")
	web.keepsFile("check-held", "")
	web.checksAppsWith(`while [ -e "$HOME/check-held" ]; do sleep 0.02; done; exit 1`)
	checks := web.checks()
	started := readJSON[appOperation](admin, "app", "start", "blog/web", "--no-wait")
	waitUntil(t, "nori checks the app", func() bool { return web.checks() > checks })
	admin.waitForStep(started.ID, "checking")

	for code, r := range map[string]result{ //nolint:paralleltest // the cases share a server
		"too-late-to-cancel": admin.cancel(started.ID, "--json"),
		"operation-running":  admin.nori("", "app", "stop", "blog/web", "--json"),
	} {
		t.Run(code, func(t *testing.T) {
			if r.exitCode != exitConflict {
				t.Errorf("exited with %d, want %d: %s", r.exitCode, exitConflict, r.stderr)
			}
			refused := parseFailure(t, r.stderr)
			if refused.Code != code {
				t.Errorf("the code is %q, want %q", refused.Code, code)
			}
			if code == "operation-running" && refused.Operation != started.ID {
				t.Errorf("app stop was refused because of the operation %q, want the start, %s", refused.Operation, started.ID)
			}
		})
	}

	waitAtMost(t, limit+patience, "the start ends", func() bool { return admin.operation(started.ID).EndedAt != "" })
	o := admin.operation(started.ID)
	if o.Result != "failed" {
		t.Errorf("the start has %s (%s), want failed", o.Result, o.Reason)
	}
	if want := "its health check did not pass within 10s"; !strings.Contains(o.Reason, want) {
		t.Errorf("the start has the reason %q, want it to say %q", o.Reason, want)
	}
	admin.changed("stop", "blog/web")
	if state := web.systemd().appState(appPrefix + created.ID); state.Active != "inactive" {
		t.Errorf("the app is %+v, want it stopped", state)
	}
}

func TestDeletionOfAVolumeIsTooLateToCancelOnceItBegan(t *testing.T) {
	t.Parallel()
	s, admin, web := startServerWithMachine(t)
	admin.leavesVolume()
	operator := signedInWith(t, admin.createProjectToken("operator", "operate", "blog"), s)
	web.deletesVolumesWith(`while [ -e "$HOME/deletes-held" ]; do sleep 0.02; done`)
	held := filepath.Join(web.home, "deletes-held")
	if err := os.WriteFile(held, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	started := readJSON[appOperation](admin, "volume", "delete", "blog/data", "--yes", "--no-wait")
	admin.waitForStep(started.ID, "deleting")
	start := len(admin.auditLog())

	r := admin.cancel(started.ID)
	if r.exitCode != exitConflict {
		t.Errorf("operation cancel exited with %d, want %d", r.exitCode, exitConflict)
	}
	if want := "it began to delete the data"; !strings.Contains(r.stderr, want) {
		t.Errorf("printed %q, want it to say %q", r.stderr, want)
	}
	if r := operator.cancel(started.ID); r.exitCode != exitDenied {
		t.Errorf("with operate, operation cancel exited with %d, want %d: %s", r.exitCode, exitDenied, r.stderr)
	}
	checkEntries(t, admin.auditLog()[start:], []entry{
		{User: "admin", AccessTokenName: "first", Action: "cancel-operation", Target: "blog/data", Operation: started.ID, Result: "denied"},
		{User: "admin", AccessTokenName: "operator", Action: "cancel-operation", Target: "blog/data", Operation: started.ID, Result: "denied"},
	})
	if err := os.Remove(held); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the operation ends", func() bool { return admin.operation(started.ID).EndedAt != "" })
	if o := admin.operation(started.ID); o.Result != "succeeded" {
		t.Errorf("the operation has %s (%s), want succeeded", o.Result, o.Reason)
	}
}

func TestCancelNeedsWhatStartingTheActionNeeds(t *testing.T) {
	t.Parallel()
	for action, wantExitCode := range map[string]int{
		"change": exitDenied, "go-back": exitDenied, "update-image": exitDenied, "stop": exitConflict, "restart": exitConflict,
		"apply": exitConflict, "remove": exitDenied,
	} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			s, admin, _ := startServerWithMachine(t)
			created := admin.createdApp("blog/web")
			args := append([]string{"app", action, "blog/web"}, argumentsOf[action]...)
			if action == "remove" {
				args = append(args, "--yes")
			}
			ended := readJSON[appOperation](admin, args...)
			if ended.AppID != created.ID {
				t.Fatalf("app %s has the ID of the app %s, want %s", action, ended.AppID, created.ID)
			}
			if ended.Result != "succeeded" {
				t.Fatalf("app %s has %s (%s), want succeeded", action, ended.Result, ended.Reason)
			}
			operator := signedInWith(t, admin.createProjectToken("operator", "operate", "blog"), s)
			// It ended, so whoever could cancel it hears that it is too late.
			if r := operator.cancel(ended.ID); r.exitCode != wantExitCode {
				t.Errorf("operation cancel exited with %d, want %d: %s", r.exitCode, wantExitCode, r.stderr)
			}
		})
	}
}
