package podman

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// What the agent does next, and the server, count on it: only an end that was good can wait for
// more output.
func TestPodmanEndsSoonOnceNobodyWaitsForIt(t *testing.T) {
	folder := t.TempDir()
	// What it starts keeps its output open.
	const stubborn = "#!/bin/sh\ntrap '' TERM\n/bin/sleep 30\n"
	if err := os.WriteFile(filepath.Join(folder, "podman"), []byte(stubborn), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", folder)
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()

	begun := time.Now()
	if err := CheckListing(ctx); err == nil {
		t.Error("Podman listed the containers, and the stand-in does not")
	}
	if took := time.Since(begun); took > outputTime/2 {
		t.Errorf("it took %s, want about %s", took, endingTime)
	}
}
