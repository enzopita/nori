package test

import (
	"strings"
	"testing"
	"time"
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

// checkWrote checks what the app blog/web wrote, and returns its log. The journal
// receives each stream a moment later, and apart from the other one.
func (c *computer) checkWrote(stdout, stderr string, args ...string) logs {
	c.t.Helper()
	var got logs
	for deadline := time.Now().Add(patience); ; time.Sleep(100 * time.Millisecond) {
		got = readJSON[logs](c, append([]string{"app", "logs", "blog/web"}, args...)...)
		if got.wrote("stdout") == stdout && got.wrote("stderr") == stderr {
			return got
		}
		if time.Now().After(deadline) {
			break
		}
	}
	for stream, want := range map[string]string{"stdout": stdout, "stderr": stderr} {
		if wrote := got.wrote(stream); wrote != want {
			c.t.Errorf("the log %v has %q in %s, want %q", args, wrote, stream, want)
		}
	}
	return got
}

func TestPodmanLogsHaveExactlyWhatTheAppWrote(t *testing.T) {
	t.Parallel()
	m := newPodmanMachine(t)
	_, admin, _ := m.joinWithProjects("blog")
	created := admin.createdApp("blog/web", "--image", m.startRegistry().push("1", appImage{command: []string{"write"}}))

	// Without the lines of Podman and of systemd about the app.
	for _, line := range admin.checkWrote(appOutput, appErrors).Lines {
		if line.Operation != created.Revision.Operation {
			t.Errorf("the line %q is of the operation %s, want %s", line.Text, line.Operation, created.Revision.Operation)
		}
	}
}

// followsNewLogs starts to follow what the app blog/web writes from now on, and
// returns once the machine does.
func (m *podmanMachine) followsNewLogs(admin *computer, of app) *process {
	m.t.Helper()
	following := admin.followsLogs("--lines", "0")
	waitUntil(m.t, "nori follows the log", func() bool {
		return strings.Contains(m.run("ps", "-A", "-o", "args"), "CONTAINER_NAME="+appPrefix+of.ID)
	})
	return following
}

// waitForAnotherContainer waits until a command that follows the app that writes to
// its log has the last words of a container, and what the next one writes.
func (p *process) waitForAnotherContainer() {
	p.t.Helper()
	waitUntil(p.t, "the command prints what another container of the app writes", func() bool {
		said := p.stdout.String()
		return strings.HasPrefix(said, appLastWords+"\n") && strings.Contains(said, "hello\n") && strings.Contains(said, appErrors)
	})
}

func TestPodmanLogsGoOnAfterTheAppStartsAgain(t *testing.T) {
	t.Parallel()
	m := newPodmanMachine(t)
	_, admin, _ := m.joinWithProjects("blog")
	created := admin.createdApp("blog/web", "--image", m.startRegistry().push("1", appImage{command: []string{"write"}}))
	following := m.followsNewLogs(admin, created)

	m.run("systemctl", "--user", "restart", appPrefix+created.ID)
	following.waitForAnotherContainer()
	containers := map[string]bool{}
	for _, line := range admin.checkWrote(appOutput+appLastWords+appOutput, appErrors+appErrors).Lines {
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
	if logs := "nori app logs blog/web --operation " + failed.ID; !strings.Contains(r.stderr, logs) {
		t.Errorf("app create said %q, want it to lead to %q", r.stderr, logs)
	}
	admin.checkSaysOnly(reason, failed.ID)
}

// checkSaysOnly checks the log of an operation whose app says why it ends. systemd
// starts it more than once, and each time it says the same.
func (c *computer) checkSaysOnly(reason, operation string) {
	c.t.Helper()
	var log string
	waitUntil(c.t, "the operation has a log", func() bool {
		log = c.logOfOperation(operation)
		return log != ""
	})
	if strings.ReplaceAll(log, reason+"\n", "") != "" {
		c.t.Errorf("the log is %q, want only %q", log, reason)
	}
}

func TestPodmanLogsSurviveAChange(t *testing.T) {
	t.Parallel()
	m := newPodmanMachine(t)
	_, admin, _ := m.joinWithProjects("blog")
	created := admin.createdApp("blog/web", "--image", m.startRegistry().push("1", appImage{command: []string{"write"}}))
	following := m.followsNewLogs(admin, created)

	admin.changed("change", "blog/web", "--variable", "A=1")
	following.waitForAnotherContainer()
	admin.checkWrote(appOutput+appLastWords+appOutput, appErrors+appErrors)
	admin.checkWrote(appOutput+appLastWords, appErrors, "--revision", "1")
	admin.checkWrote(appOutput, appErrors, "--revision", "2")
	admin.checkWrote(appOutput, appErrors, "--operation", admin.appNow().Revision.Operation)
}

func TestPodmanUndoneChangeLeadsToItsLog(t *testing.T) {
	t.Parallel()
	m := newPodmanMachine(t)
	_, admin, _ := m.joinWithProjects("blog")
	registry := m.startRegistry()
	admin.createdApp("blog/web", "--image", registry.push("1", appImage{command: []string{"write"}}))

	const reason = "no such file: config.yml"
	r := admin.change("change", "blog/web", "--image", registry.push("2", appImage{command: []string{"fail", reason}}), "--ready-timeout", "15s")
	undone := admin.operation(admin.auditLog("--limit", "1")[0].Operation)
	if r.exitCode != exitNotDone {
		t.Fatalf("app change exited with %d, want %d: %s", r.exitCode, exitNotDone, r.stderr)
	}
	if undone.Result != "undone" {
		t.Fatalf("app change has %s (%s), want undone", undone.Result, undone.Reason)
	}
	admin.checkSaysOnly(reason, undone.ID)
	// The revision wrote before the change, and again after it.
	admin.checkWrote(appOutput+appLastWords+appOutput, appErrors+appErrors, "--revision", "1")
}
