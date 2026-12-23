package test

import (
	"strings"
	"testing"
)

// wrote returns the bytes that the app wrote to a stream.
func (l logs) wrote(stream string) string {
	var text strings.Builder
	for _, line := range l.Lines {
		if line.Stream != stream {
			continue
		}
		if line.Base64 != nil {
			text.Write(line.Base64)
		} else {
			text.WriteString(line.Text)
		}
		if !line.Continues {
			text.WriteString("\n")
		}
	}
	return text.String()
}

func TestPodmanLogsHaveExactlyWhatTheAppWrote(t *testing.T) {
	t.Parallel()
	m := newPodmanMachine(t)
	_, admin, _ := m.joinWithProjects("blog")
	created := admin.createdApp("blog/web", "--image", m.startRegistry().push("1", appImage{command: []string{"write"}}))

	// Without the lines of Podman and of systemd about the app.
	got := readJSON[logs](admin, "app", "logs", "blog/web")
	for stream, want := range map[string]string{"stdout": appOutput, "stderr": appErrors} {
		if wrote := got.wrote(stream); wrote != want {
			t.Errorf("the log has %q in %s, want %q", wrote, stream, want)
		}
	}
	for _, line := range got.Lines {
		if line.Operation != created.Revision.Operation {
			t.Errorf("the line %q is of the operation %s, want %s", line.Text, line.Operation, created.Revision.Operation)
		}
	}
}

func TestPodmanLogsGoOnAfterTheAppStartsAgain(t *testing.T) {
	t.Parallel()
	m := newPodmanMachine(t)
	_, admin, _ := m.joinWithProjects("blog")
	created := admin.createdApp("blog/web", "--image", m.startRegistry().push("1", appImage{command: []string{"write"}}))
	following := admin.followsLogs("--lines", "0")
	waitUntil(t, "nori follows the log", func() bool {
		return strings.Contains(m.run("ps", "-A", "-o", "args"), "CONTAINER_NAME="+appPrefix+created.ID)
	})

	m.run("systemctl", "--user", "restart", appPrefix+created.ID)
	waitUntil(t, "the command prints what the app writes again", func() bool {
		said := following.stdout.String()
		return strings.HasPrefix(said, appLastWords+"\n") && strings.Contains(said, "hello\n") && strings.Contains(said, appErrors)
	})
	got := readJSON[logs](admin, "app", "logs", "blog/web")
	if want, wrote := appOutput+appLastWords+appOutput, got.wrote("stdout"); wrote != want {
		t.Errorf("the log has %q, want %q", wrote, want)
	}
	containers := map[string]bool{}
	for _, line := range got.Lines {
		containers[line.Container] = true
	}
	if len(containers) != 2 {
		t.Errorf("the lines are of the containers %v, want 2 of them", containers)
	}
}

func TestPodmanCreationThatFailedLeadsToItsLog(t *testing.T) {
	t.Parallel()
	m := newPodmanMachine(t)
	_, admin, _ := m.joinWithProjects("blog")
	const reason = "no such file: config.yml"
	r := admin.createApp("blog/web", "--image", m.startRegistry().push("1", appImage{command: []string{"fail", reason}}))
	if r.exitCode != exitNotDone {
		t.Errorf("app create exited with %d, want %d", r.exitCode, exitNotDone)
	}

	failed := admin.operation(admin.auditLog("--limit", "1")[0].Operation)
	logs := "nori app logs blog/web --operation " + failed.ID
	if !strings.Contains(r.stderr, logs) {
		t.Errorf("app create said %q, want it to lead to %q", r.stderr, logs)
	}
	// systemd started the app more than once, and each time it says the same.
	got := admin.logsOf("blog/web", "--operation", failed.ID).stdout
	if got == "" || strings.ReplaceAll(got, reason+"\n", "") != "" {
		t.Errorf("that command printed %q, want only %q", got, reason)
	}
}
