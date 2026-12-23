package test

import (
	"slices"
	"testing"
)

// An operation has its volumes from when it is accepted, and creates them on the machine
// only once the other apps are ready.
func TestAppThatWaitsHasItsVolumes(t *testing.T) {
	t.Parallel()
	w := startsWaiting(t, "create", "healthy", "--ready-timeout", "1m") // the commands of the test take a while
	w.admin.createdApp("blog/old", "--volume", "pages:/pages")
	w.admin.changed("remove", "blog/old")
	w.machine().keepsDataIn("/config")
	w.machine().passesChecksOfOthers(w.db.ID)
	kept := w.machine().keptVolumes()

	started := readJSON[appOperation](w.admin, "app", "create", "blog/web", "--image", "nginx:1.29", "--depends-on", "db=healthy",
		"--volume", "data:/data", "--volume", "pages:/pages", "--no-wait")
	w.admin.waitForStep(started.ID, "waiting")
	if got := w.machine().keptVolumes(); !slices.Equal(got, kept) {
		t.Errorf("the machine has the volumes %v while the app waits, want still %v", got, kept)
	}
	for _, name := range []string{"blog/data", "blog/pages"} { // the new one, and the one that the project had
		if refused := parseFailure(t, w.admin.deleteVolume(name, "--yes", "--json").stderr); refused.Code != "in-use" {
			t.Errorf("deleting the volume %s gave the code %q, want in-use", name, refused.Code)
		}
	}
	refused := parseFailure(t, w.admin.createApp("blog/other", "--image", "nginx:1.29", "--volume", "data:/data", "--json").stderr)
	if refused.Code != "operation-running" {
		t.Errorf("using the new volume printed the code %q, want operation-running", refused.Code)
	}
	if refused.Operation != started.ID {
		t.Errorf("using the new volume printed the operation %q, want %q", refused.Operation, started.ID)
	}

	w.machine().checksAppsWith("true")
	if o := w.ends(started.ID); o.Result != "succeeded" {
		t.Fatalf("the operation has %s (%s), want succeeded", o.Result, o.Reason)
	}
	now := w.admin.appNow()
	if got, want := placed(now.Volumes), []string{"/config web-config", "/data data", "/pages pages"}; !slices.Equal(got, want) {
		t.Errorf("the app has the volumes %q, want %q", got, want)
	}
	w.machine().checkMounts(now)
}

func TestAppWhoseDependencyDoesNotGetThereLeavesNoVolume(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"create", "change"} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			w := startsWaiting(t, action, "started")
			w.machine().keepsDataIn("/config")
			w.admin.changed("stop", "blog/db")

			args := []string{"app", action, "blog/web", "--volume", "data:/data", "--no-wait"}
			if action == "create" {
				args = append(args, "--image", "nginx:1.29", "--depends-on", "db")
			}
			o := w.ends(readJSON[appOperation](w.admin, args...).ID)
			if o.Result != "failed" {
				t.Errorf("the operation has %s (%s), want failed", o.Result, o.Reason)
			}
			if want := "it depends on blog/db, which does not run, and nothing starts it. To start it: nori app start blog/db"; o.Reason != want {
				t.Errorf("the reason is %q, want %q", o.Reason, want)
			}
			w.checkUntouched(action)
			if left := w.admin.volumes(); len(left) != 0 {
				t.Errorf("the server has the volumes %+v, want none", left)
			}
			if left := w.machine().keptVolumes(); len(left) != 0 {
				t.Errorf("the machine has the volumes %v, want none", left)
			}
		})
	}
}

func TestAppThatWaitedGetsItsVolumesAfterItsAgentWasKilled(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"create", "change"} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			w := startsWaiting(t, action, "healthy", "--ready-timeout", "1m") // the commands of the test take a while
			w.machine().keepsDataIn("/config")
			w.machine().passesChecksOfOthers(w.db.ID)
			args := []string{"app", action, "blog/web", "--volume", "data:/data", "--no-wait"}
			if action == "create" {
				args = append(args, "--image", "nginx:1.29", "--depends-on", "db=healthy")
			}
			started := readJSON[appOperation](w.admin, args...)
			w.admin.waitForStep(started.ID, "waiting")
			kill(w.agent.cmd)
			<-w.agent.exited
			w.machine().checksAppsWith("true")
			w.machine().startAgent("agent")

			if o := w.ends(started.ID); o.Result != "succeeded" {
				t.Fatalf("the operation has %s (%s), want succeeded", o.Result, o.Reason)
			}
			now := w.admin.appNow()
			if got, want := placed(now.Volumes), []string{"/config web-config", "/data data"}; !slices.Equal(got, want) {
				t.Errorf("the app has the volumes %q, want %q", got, want)
			}
			w.machine().checkMounts(now)
			if kept := w.machine().keptVolumes(); len(kept) != 2 {
				t.Errorf("the machine has the volumes %v, want only the two of the app", kept)
			}
		})
	}
}

// The machine says both of an image at once, however the operation ends.
func TestImageCanHaveAHealthCheckAndData(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		args    []string // of the change that brings the image, or none if the app begins with it
		breaks  bool
		stopped bool // which has to start before another app can wait for it
	}{
		"when it is created":                     {},
		"when it is changed":                     {args: []string{"--image", "redis:8"}},
		"when it is changed while it is stopped": {args: []string{"--image", "redis:8"}, stopped: true},
		"when it stays after a failure":          {args: []string{"--image", "redis:8", "--stay-after-failure", "--variable", "BAD=1"}, breaks: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin, web := startServerWithMachine(t)
			web.checksAppsWith("true")
			if len(test.args) > 0 {
				admin.createdApp("blog/db")
			}
			web.hasImagesWithACheck()
			web.keepsDataIn("/data")
			switch {
			case len(test.args) == 0:
				admin.createdApp("blog/db")
			case test.breaks:
				web.failsToRunAppsWith("BAD=1")
				checkFailure(t, admin.change("change", "blog/db", append(test.args, "--json")...), "failed")
				web.runsAppsAgain()
				admin.changed("restart", "blog/db")
			case test.stopped:
				admin.changed("stop", "blog/db")
				admin.changed("change", "blog/db", test.args...)
				admin.changed("start", "blog/db")
			default:
				admin.changed("change", "blog/db", test.args...)
			}

			db := readJSON[app](admin, "app", "show", "blog/db")
			if got, want := placed(db.Volumes), []string{"/data db-data"}; !slices.Equal(got, want) {
				t.Errorf("the app has the volumes %q, want %q", got, want)
			}
			// The server would refuse this one if it believed that the image has no check.
			admin.createdApp("blog/web", "--depends-on", "db=healthy")
		})
	}
}

// Deleting a volume is an operation of no app, which the ones that wait do not mistake for
// one of the app that they need.
func TestAppWaitsWhileAVolumeIsDeleted(t *testing.T) {
	t.Parallel()
	w := startsWaiting(t, "create", "healthy", "--ready-timeout", "1m") // the commands of the test take a while
	w.admin.createdApp("blog/old", "--volume", "pages:/pages")
	w.admin.changed("remove", "blog/old")
	w.machine().deletesVolumesWith(waitsToGoOn)
	deleting := readJSON[appOperation](w.admin, "volume", "delete", "blog/pages", "--yes", "--no-wait")
	w.admin.waitForStep(deleting.ID, "deleting")

	w.machine().passesChecksOfOthers(w.db.ID)
	started := w.begins("create", "healthy")
	w.admin.waitForStep(started.ID, "waiting")
	w.machine().checksAppsWith("true")
	if o := w.ends(started.ID); o.Result != "succeeded" {
		t.Errorf("the operation has %s (%s), want succeeded", o.Result, o.Reason)
	}
	w.machine().goesOn()
	if o := w.ends(deleting.ID); o.Result != "succeeded" {
		t.Errorf("the deletion has %s (%s), want succeeded", o.Result, o.Reason)
	}
}
