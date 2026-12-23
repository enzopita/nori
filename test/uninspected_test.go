package test

import (
	"slices"
	"strings"
	"testing"
)

// endsUncompared is why an operation failed that would have replaced a container which Podman
// could not describe.
const endsUncompared = "Podman could not check the container. Run nori doctor as nori on the machine that runs the app."

// onceChecked is a script for container inspect and healthcheck run that does something for
// each inspection after the first health check, which passes.
func onceChecked(script string) (commands, whole string) {
	return `container\ inspect\ *|healthcheck\ run\ *`,
		"if [ \"$1\" = healthcheck ]; then : >\"$HOME/was-checked\"; elif [ -e \"$HOME/was-checked\" ]; then\n" + script + "\nfi"
}

func TestAppGoesBackIfPodmanDoesNotSayWhetherItHasAHealthCheck(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct{ script, logged string }{
		"because it does not answer": {hangs, "no answer from Podman in time"},
		"because it fails":           {failsWith(saysPrivate, 125), privateName},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			i := startsInterruption(t)
			before := i.admin.createdApp("blog/web")
			i.web.breaksPodmanFor(`container\ inspect\ *`, "if /bin/grep -q A=new \"$HOME/unit-in-container-"+appPrefix+before.ID+"\"; then\n"+test.script+"\nfi")

			r := i.admin.change("change", "blog/web", "--variable", "A=new", "--json")
			operation := i.admin.operation(parseFailure(t, r.stderr).Operation)
			if operation.Result != "undone" {
				t.Errorf("the operation has %s (%s), want undone", operation.Result, operation.Reason)
			}
			if operation.Reason != endsUncompared {
				t.Errorf("the reason is %q, want %q", operation.Reason, endsUncompared)
			}
			i.agent.waitForMessage(test.logged)
			now := i.admin.appNow()
			if now.State != "running" {
				t.Errorf("the app is %s, want running", now.State)
			}
			if *now.Revision != *before.Revision {
				t.Errorf("the app has the revision %+v, want %+v", *now.Revision, *before.Revision)
			}
			if len(now.Drift) != 0 {
				t.Errorf("the app has the drift %+v, want none", now.Drift)
			}
		})
	}
}

func TestAppStopsAlthoughPodmanCannotCheckItsContainer(t *testing.T) {
	t.Parallel()
	for name, script := range map[string]string{"because it does not answer": hangs, "because it fails": failsWith(saysOther, 125)} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin, web := startServerWithMachine(t)
			created := admin.createdApp("blog/web")
			web.breaksPodmanFor(`container\ inspect\ *`, script)

			admin.changed("stop", "blog/web")
			if state := web.systemd().appState(appPrefix + created.ID); state.Active != "inactive" {
				t.Errorf("the service of the app is %s, want inactive", state.Active)
			}
		})
	}
}

func TestDriftOfAUnitIsShownWhilePodmanDoesNotCheckContainers(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	created := admin.createdApp("blog/web")
	web.editsUnit(created.ID, "RestartSec=1", "RestartSec=9")
	web.breaksPodmanFor(`container\ inspect\ *`, hangs)

	now := admin.appNow()
	if now.State != "running" {
		t.Errorf("the app is %s, want running", now.State)
	}
	if want := []string{"unit-changed"}; !slices.Equal(kindsOf(now.Drift), want) {
		t.Errorf("the app has the drift %v, want %v", now.Drift, want)
	}
}

func TestOperationEndsAlthoughPodmanDoesNotAnswerAfterIt(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	web.checksAppsWith("true")
	admin.createdApp("blog/web", "--health-cmd", "true")
	web.breaksPodmanFor(onceChecked(hangs))

	admin.changed("restart", "blog/web")
}

// Replacing the container would lose what someone changed in it, which nobody can see.
func TestContainerThatPodmanCannotCheckIsNotReplaced(t *testing.T) {
	t.Parallel()
	for name, does := range map[string]func(admin *computer) result{
		"by a change":            func(admin *computer) result { return admin.change("change", "blog/web", "--variable", "B=1") },
		"by a newer image":       func(admin *computer) result { return admin.change("update-image", "blog/web") },
		"by a restart":           func(admin *computer) result { return admin.change("restart", "blog/web") },
		"by the value of secret": func(admin *computer) result { return admin.replaceSecret("PASSWORD", newSecretValue) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin, web := startServerWithMachine(t)
			admin.createSecret("blog/PASSWORD", secretValue)
			created := admin.createdApp("blog/web", "-e", "A="+asSecret("PASSWORD"))
			web.updatesContainer(created.ID)
			repair := web.breaksPodmanFor(`container\ inspect\ *`, failsWith(saysOther, 125))

			r := does(admin)
			if r.exitCode != exitNotDone {
				t.Errorf("nori exited with %d, want %d: %s", r.exitCode, exitNotDone, r.stderr)
			}
			if !strings.Contains(r.stderr, endsUncompared) {
				t.Errorf("nori printed %q, want it to say %q", r.stderr, endsUncompared)
			}
			if got := web.containersOf(created.ID); got != 1 {
				t.Errorf("the app had %d containers, want only the one that someone changed", got)
			}
			repair()
			if got := kindsOf(admin.appNow().Drift); !slices.Equal(got, []string{"container-changed"}) {
				t.Errorf("the app has the drift %v, want its container to be different", got)
			}
		})
	}
}

func TestAppIsAppliedAgainAlthoughPodmanCannotCheckItsContainer(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	created := admin.createdApp("blog/web")
	web.updatesContainer(created.ID)
	web.breaksPodmanFor(`container\ inspect\ *`, "[ ! -e \"$HOME/memory-of-"+appPrefix+created.ID+"\" ] || {\n"+failsWith(saysOther, 125)+"\n}")

	admin.changed("apply", "blog/web")
	now := admin.appNow()
	if now.State != "running" {
		t.Errorf("the app is %s, want running", now.State)
	}
	if len(now.Drift) != 0 {
		t.Errorf("the app has the drift %+v, want none", now.Drift)
	}
}

func TestChangeOfAContainerIsSeenAlthoughPodmanFailedOnceAfterItStarted(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	web.checksAppsWith("true")
	web.breaksPodmanFor(onceChecked("[ -e \"$HOME/has-failed\" ] || {\n: >\"$HOME/has-failed\"\n" + failsWith(saysOther, 125) + "\n}"))
	created := admin.createdApp("blog/web", "--health-cmd", "true")
	web.updatesContainer(created.ID)

	if got := kindsOf(admin.appNow().Drift); !slices.Equal(got, []string{"container-changed"}) {
		t.Errorf("the app has the drift %v, want its container to be different", got)
	}
}

// What a person reads is a fixed text, because what Podman says can name anything that the
// machine has. Without the log, nobody could find out what went wrong once it is over.
func TestLogOfTheAgentHasWhyPodmanFailed(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		commands string // the ones of Podman that fail
		args     []string
	}{
		"to list the containers for an operation":  {`ps\ *`, []string{"app", "restart", "blog/web"}},
		"to list the containers for the states":    {`ps\ *`, []string{"app", "list"}},
		"to check the image for an operation":      {`image\ inspect\ *`, []string{"app", "restart", "blog/web"}},
		"to check the container for an operation":  {`container\ inspect\ *`, []string{"app", "restart", "blog/web"}},
		"to check the containers for their states": {`container\ inspect\ *`, []string{"app", "list"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			i := startsInterruption(t)
			i.admin.createdApp("blog/web")
			i.web.breaksPodmanFor(test.commands, failsWith(saysPrivate, 125))

			if r := i.admin.nori("", test.args...); strings.Contains(r.stdout+r.stderr, privateName) {
				t.Errorf("nori %v printed what Podman said: %s%s", test.args, r.stdout, r.stderr)
			}
			i.agent.waitForMessage(privateName)
		})
	}
}
