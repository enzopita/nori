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
	if logs := "nori app logs blog/web --operation " + failed.ID; !strings.Contains(r.stderr, logs) {
		t.Errorf("app create said %q, want it to lead to %q", r.stderr, logs)
	}
	checkSaysOnly(t, admin.logOfOperation(failed.ID), reason)
}

// checkSaysOnly checks the log of an app that says why it ends. systemd starts it more
// than once, and each time it says the same.
func checkSaysOnly(t *testing.T, log, reason string) {
	t.Helper()
	if log == "" || strings.ReplaceAll(log, reason+"\n", "") != "" {
		t.Errorf("the log is %q, want only %q", log, reason)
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
	for name, test := range map[string]struct {
		args []string
		want string
	}{
		"of the app":          {nil, appOutput + appLastWords + appOutput},
		"of the revision 1":   {[]string{"--revision", "1"}, appOutput + appLastWords},
		"of the revision 2":   {[]string{"--revision", "2"}, appOutput},
		"of the first change": {[]string{"--operation", admin.appNow().Revision.Operation}, appOutput},
	} {
		got := readJSON[logs](admin, append([]string{"app", "logs", "blog/web"}, test.args...)...)
		if wrote := got.wrote("stdout"); wrote != test.want {
			t.Errorf("the log %s has %q, want %q", name, wrote, test.want)
		}
	}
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
	if r.exitCode != exitNotDone || undone.Result != "undone" {
		t.Fatalf("app change exited with %d, and the operation is %+v, want it undone", r.exitCode, undone)
	}
	checkSaysOnly(t, admin.logOfOperation(undone.ID), reason)
	got := readJSON[logs](admin, "app", "logs", "blog/web", "--revision", "1")
	if want, wrote := appOutput+appLastWords+appOutput, got.wrote("stdout"); wrote != want {
		t.Errorf("the log of the revision has %q, want %q, from before the change and after it", wrote, want)
	}
}
