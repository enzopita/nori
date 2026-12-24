package agent

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/enzopita/nori/internal/app"
)

// imageOfNobody is the digest of the only image that the machine of hasNoApps has.
const imageOfNobody = "sha256:0000000000000000000000000000000000000000000000000000000000000000"

// hasNoApps gives the test a machine where Podman and systemd have nothing.
func hasNoApps(t *testing.T) {
	t.Helper()
	programs := t.TempDir()
	for name, script := range map[string]string{
		"podman": `case "$*" in
"image inspect "*) echo '[{"Digest":"` + imageOfNobody + `","Os":"linux","Architecture":"` + runtime.GOARCH + `"}]' ;;
*) echo "[]" ;;
esac`,
		"systemctl": `case "$*" in
*SystemState*) echo running ;;
*"*.service") ;;
*) printf "ActiveState=inactive\nNRestarts=0\n" ;;
esac`,
	} {
		if err := os.WriteFile(filepath.Join(programs, name), []byte("#!/bin/sh\n"+script+"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", programs+":"+os.Getenv("PATH"))
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
}

// The server sends the orders of two apps at the same time, so the one of the app that
// waits can come first. The other app is not there yet then, and that is not a failure.
func TestAppWaitsForAnOperationThatTheMachineDidNotHearOf(t *testing.T) { //nolint:paralleltest // it changes the environment
	hasNoApps(t)
	o, _ := openNew(t)
	order := validOrder
	waitingFor(func(a *app.Awaited) { a.Operation = "cdefghijklmn" })(&order)
	// This action needs neither a registry nor a unit from before.
	order.Action, order.Revision, order.Image = app.Apply, order.Operation, "docker.io/library/nginx@"+imageOfNobody
	if err := o.Accept(order); err != nil {
		t.Fatal(err)
	}
	if err := o.Allow(order.Operation, app.Confidential{}); err != nil {
		t.Fatal(err)
	}
	// An answer without news comes after some seconds, and by then the machine looked at
	// the other app several times.
	progress, err := o.Progress(t.Context(), order.Operation, 1)
	if err != nil {
		t.Fatal(err)
	}
	if progress.Outcome != nil {
		t.Fatalf("the operation ended with %+v before the machine heard of the other one", *progress.Outcome)
	}
	if !slices.Equal(progress.Steps, []app.Step{app.Waiting}) {
		t.Fatalf("the operation began the steps %v, want only %s", progress.Steps, app.Waiting)
	}

	if err := o.Close("cdefghijklmn"); err != nil { // the server ended it before it began
		t.Fatal(err)
	}
	for deadline := time.Now().Add(10 * time.Second); ; {
		progress, err := o.Progress(t.Context(), order.Operation, 1)
		if err != nil {
			t.Fatal(err)
		}
		if progress.Outcome != nil {
			if want := "it depends on blog/db, which was not created"; !strings.Contains(progress.Outcome.Reason, want) {
				t.Errorf("the operation ended with %+v, want it to say %q", *progress.Outcome, want)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the operation goes on after the other one ended")
		}
	}
}
