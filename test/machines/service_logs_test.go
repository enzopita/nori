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
	if !slices.ContainsFunc(before, func(l logLine) bool { return strings.Contains(l.Text, webStarted) }) {
		t.Fatalf("the log had %+v, want what nginx writes when it starts", before)
	}
	waitUntil(t, "the app writes on "+m.system+" again", func() bool {
		now := m.logOfWeb(t)
		return len(now) > len(before) && strings.Contains(now[len(now)-1].Text, webStarted)
	})
	now := m.logOfWeb(t)
	if !slices.Equal(now[:len(before)], before) {
		t.Errorf("the log begins with %+v, want %+v", now[:len(before)], before)
	}
	// The first ones after them can still be of the container that stopped.
	if last := now[len(now)-1]; last.Container == before[0].Container {
		t.Errorf("what the app wrote when it started again is of the same container: %+v", last)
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
