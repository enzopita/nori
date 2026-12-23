package main

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// logLine is what "nori app logs" says about a line.
type logLine struct {
	At        time.Time `json:"at"`
	Text      string    `json:"text"`
	Container string    `json:"container"`
}

// webStarted is in what nginx writes each time that it starts.
const webStarted = "start worker process"

// logOfWeb returns the log of the app web of a machine.
func (m *machine) logOfWeb(t *testing.T) []logLine {
	t.Helper()
	return answerOf[struct {
		Lines []logLine `json:"lines"`
	}](t, m, "app logs blog/"+m.system+"-web --lines 1000").Lines
}

// checkLogOfWeb checks that the log still has the lines from before the app started
// again, and has new ones after them.
func (m *machine) checkLogOfWeb(t *testing.T, before []logLine) {
	t.Helper()
	ofStart := func(l logLine) bool { return strings.Contains(l.Text, webStarted) }
	if !slices.ContainsFunc(before, ofStart) {
		t.Fatalf("the log had %+v, want what nginx writes when it starts", before)
	}
	var now []logLine
	var again logLine
	waitUntil(t, "the app writes on "+m.system+" again", func() bool {
		now = m.logOfWeb(t)
		if len(now) < len(before) {
			return false
		}
		// The container that stopped can have written after before, and nginx writes about
		// each request that it gets once it started.
		after := now[len(before):]
		i := slices.IndexFunc(after, ofStart)
		if i >= 0 {
			again = after[i]
		}
		return i >= 0
	})
	if !slices.Equal(now[:len(before)], before) {
		t.Errorf("the log begins with %+v, want %+v", now[:len(before)], before)
	}
	if again.Container == before[0].Container {
		t.Errorf("what the app wrote when it started again is of the same container: %+v", again)
	}
}

func TestLogsWithAJournalInMemory(t *testing.T) {
	step := func(t *testing.T, name string, do func(*testing.T, *machine)) {
		t.Helper()
		if !t.Run(name, func(t *testing.T) { onEach(t, do) }) {
			t.FailNow()
		}
	}
	step(t, "prepare", func(t *testing.T, m *machine) { m.prepare(t) })
	i := install(t, machines[0], machines...)
	for _, m := range machines {
		m.cleanUp(t, "sudo rm -rf "+journalSettings+" && sudo systemctl restart systemd-journald")
		i.join(t, m)
	}
	machines[0].must(t, "nori project create blog")

	step(t, "say that the machine cannot read them", func(t *testing.T, m *machine) {
		m.must(t, keepJournalInMemory)
		m.must(t, m.create("web", webImage))
		r := m.run(t, "nori app logs blog/"+m.system+"-web --json")
		if want := "logs-unreadable"; !strings.Contains(r.stderr, want) {
			t.Errorf("app logs exited with %d and printed %q, want %s", r.exitCode, r.stdout+r.stderr, want)
		}
	})
	step(t, "come back with the fix of nori doctor", func(t *testing.T, m *machine) {
		problems := m.problems(t, "nori")
		if found := checks(problems); !slices.Equal(found, []string{"journal"}) {
			t.Fatalf("nori doctor found problems in %v, want journal", found)
		}
		m.must(t, problems[0].Fix)
		m.must(t, userSystemctl+"restart nori-app-"+m.app(t, "web").ID)
		waitUntil(t, "the log has what the app writes", func() bool {
			return slices.ContainsFunc(m.logOfWeb(t), func(l logLine) bool { return strings.Contains(l.Text, webStarted) })
		})
	})
}
