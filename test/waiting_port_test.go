package test

import (
	"fmt"
	"strings"
	"testing"
)

// beginsWithPort starts an action on blog/web that gives it a volume, this port of the
// machine and one that Nori chooses. It returns the operation once it waits for blog/db,
// whose health check does not pass.
func (w *waiting) beginsWithPort(action string, port int) appOperation {
	w.t.Helper()
	w.machine().passesChecksOfOthers(w.db.ID)
	args := []string{"app", action, "blog/web", "--port", fmt.Sprintf("%d:80", port), "--port", "443", "--volume", "data:/data", "--no-wait"}
	if action == "create" {
		args = append(args, "--image", "nginx:1.29", "--depends-on", "db=healthy")
	}
	started := readJSON[appOperation](w.admin, args...)
	w.admin.waitForStep(started.ID, "waiting")
	return started
}

func TestAppThatWaitsHasItsPorts(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"create", "change"} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			w := startsWaiting(t, action, "healthy", "--ready-timeout", "1m") // the commands of the test take a while
			started := w.beginsWithPort(action, freePort(t))
			if len(started.Ports) != 2 {
				t.Fatalf("the operation has the ports %+v, want two", started.Ports)
			}
			for _, port := range started.Ports {
				w.admin.checkTaken(port.Machine, "waiting for another app")
			}
			w.machine().checksAppsWith("true")
			if o := w.ends(started.ID); o.Result != "succeeded" {
				t.Fatalf("the operation has %s (%s), want succeeded", o.Result, o.Reason)
			}
			w.admin.checkPorts(w.machine(), started.Ports, "waiting for another app")
		})
	}
}

// What an operation reserved is free again if it changed nothing, whatever kept it from
// going on.
func TestOperationThatWaitedAndFailedReturnsWhatItReserved(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		breaks func(t *testing.T, w *waiting, port int) (repair func())
		reason string
	}{
		"because the other app stopped": {
			func(_ *testing.T, w *waiting, _ int) func() {
				w.machine().losesApp(w.db.ID)
				return func() {}
			},
			"it depends on blog/db, which does not run",
		},
		"because a program took the port meanwhile": {
			func(t *testing.T, w *waiting, port int) func() {
				t.Helper()
				stop := takePort(t, "127.0.0.1", port)
				w.machine().checksAppsWith("true")
				return stop
			},
			"of the machine is not free anymore",
		},
	} {
		for _, action := range []string{"create", "change"} {
			t.Run(action+" "+name, func(t *testing.T) {
				t.Parallel()
				w := startsWaiting(t, action, "healthy", "--ready-timeout", "1m") // the commands of the test take a while
				port := freePort(t)
				started := w.beginsWithPort(action, port)
				repair := test.breaks(t, w, port)

				o := w.ends(started.ID)
				if o.Result != "failed" {
					t.Errorf("the operation has %s (%s), want failed", o.Result, o.Reason)
				}
				if !strings.Contains(o.Reason, test.reason) {
					t.Errorf("the reason is %q, want it to say %q", o.Reason, test.reason)
				}
				repair()
				w.checkUntouched(action)
				if volumes := w.admin.volumes(); len(volumes) != 0 {
					t.Errorf("the server has the volumes %+v, want none", volumes)
				}
				if kept := w.machine().keptVolumes(); len(kept) != 0 {
					t.Errorf("the machine has the volumes %q, want none", kept)
				}
				w.admin.checkFree(started.Ports)
			})
		}
	}
}
