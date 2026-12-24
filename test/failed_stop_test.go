package test

import (
	"slices"
	"testing"
)

// systemd says of an app that did not end with 0 when it stopped it that it failed, as of one
// that it cannot start. Many programs end with 143 when someone asks them to stop.
func TestAppThatDidNotEndWellWhenItStoppedStartsAgain(t *testing.T) {
	t.Parallel()
	starts := func(args ...string) func(i *interruption) string {
		return func(i *interruption) string {
			return readJSON[appOperation](i.admin, append([]string{"app"}, append(args, "--no-wait")...)...).ID
		}
	}
	restarts, applies, changes := starts("restart", "blog/web"), starts("apply", "blog/web"), starts("change", "blog/web", "-e", "B=1")
	replaces := func(i *interruption) string { return i.admin.startsReplacement().partOf("web") }
	for name, test := range map[string]struct {
		starts        func(i *interruption) (operation string)
		isInterrupted bool // while systemd stops the app
		result        string
	}{
		"for a restart":                              {restarts, false, "succeeded"},
		"for an apply":                               {applies, false, "succeeded"},
		"for a replaced secret":                      {replaces, false, "succeeded"},
		"for a change, which goes back":              {changes, false, "undone"},
		"for a restart that was interrupted":         {restarts, true, "succeeded"},
		"for an apply that was interrupted":          {applies, true, "succeeded"},
		"for a replaced secret that was interrupted": {replaces, true, "succeeded"},
		"for a change that was interrupted":          {changes, true, "succeeded"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			i := startsInterruption(t)
			i.hasEditableApp()
			i.web.endsStoppedAppsWith(143)
			release := i.web.makesSystemd("stops-held")
			operation := test.starts(i)
			waitUntil(t, "systemd stops the app", func() bool { return i.web.systemd().makesWait("stops-held") })
			repair := i.web.makesSystemd("starts-fail")
			if test.isInterrupted {
				kill(i.agent.cmd)
				<-i.agent.exited
			}
			release()
			if test.isInterrupted {
				i.web.startAgent("agent")
			}

			i.admin.waitForReason(operation, "the container does not start")
			repair()
			i.web.waitForRecord(operation, `"closed":true`)
			if o := i.admin.operation(operation); o.Result != test.result {
				t.Errorf("the operation has %s (%s), want %s", o.Result, o.Reason, test.result)
			}
			now := i.admin.appNow()
			if now.State != "healthy" {
				t.Errorf("the app is %s, want healthy", now.State)
			}
			if len(now.Drift) != 0 {
				t.Errorf("the app has the drift %+v, want none", now.Drift)
			}
		})
	}
}

func TestAppThatNoriStoppedIsStoppedHoweverItEnded(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		happens func(web *computer, id string) // once it is stopped
		drift   []string
	}{
		"and nothing else happened":      {func(*computer, string) {}, nil},
		"and someone changed its unit":   {func(web *computer, id string) { web.editsUnit(id, "RestartSec=1", "RestartSec=9") }, []string{"unit-changed"}},
		"and Podman lists no containers": {func(web *computer, _ string) { web.breaksPodman(saysDamagedLater) }, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin, web := startServerWithMachine(t)
			created := admin.createdApp("blog/web")
			web.startsAppAgain(created.ID, 2) // systemd keeps the count until the next start
			web.endsStoppedAppsWith(143)
			admin.changed("stop", "blog/web")
			test.happens(web, created.ID)

			now := admin.appNow()
			if now.State != "stopped" {
				t.Errorf("the app is %s, want stopped", now.State)
			}
			if now.Failures != 0 {
				t.Errorf("the app failed %d times, want 0", now.Failures)
			}
			if got := kindsOf(now.Drift); !slices.Equal(got, test.drift) {
				t.Errorf("the app has the drift %v, want %v", got, test.drift)
			}
		})
	}
}
