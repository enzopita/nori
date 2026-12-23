package test

import "testing"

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
