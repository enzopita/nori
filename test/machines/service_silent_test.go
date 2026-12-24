package main

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// saysNoDecision is what an agent writes when the server neither accepts nor refuses it.
const saysNoDecision = "cannot connect: the server did not accept or refuse the agent within 30s"

const silentServer = "/usr/local/bin/silent-server"

// installSilentServer copies to a machine the server that stalls.
func (m *machine) installSilentServer(t *testing.T) {
	t.Helper()
	built := filepath.Join(t.TempDir(), "silent-server")
	if err := build(t.Context(), "linux", "build", "-trimpath", "-o", built, "github.com/enzopita/nori/test/silent/server"); err != nil {
		t.Fatal(err)
	}
	if err := m.copyFile(t.Context(), built, "cat >silent-server && sudo install silent-server "+silentServer); err != nil {
		t.Fatal(err)
	}
	m.cleanUp(t, "sudo rm silent-server "+silentServer)
}

// stalls puts a server that stalls in the place of the one on its machine, until the test
// calls recovers. It runs as a unit with this name.
func (i *interrupted) stalls(t *testing.T, unit, options string) (recovers func(*testing.T)) {
	t.Helper()
	i.home.must(t, userSystemctl+"stop nori-server")
	i.home.must(t, "sudo systemd-run --quiet --user --machine nori@.host --unit "+unit+" "+silentServer+
		" -data "+serverData+" -listen "+i.home.serverAddress()+" "+options)
	i.home.cleanUp(t, userSystemctl+"stop "+unit) // a test that failed must not keep the address
	waitUntil(t, "the server that stalls listens", func() bool { return strings.Contains(i.home.logOf(t, unit), "listens") })
	return func(t *testing.T) {
		t.Helper()
		i.home.must(t, userSystemctl+"stop "+unit+" && "+userSystemctl+"start nori-server")
	}
}

// The server connects with the agent and answers its signs of life, and nothing else. The
// agent also fails, in the middle of a change that does not work.
func TestAgentFinishesAChangeWhileTheServerStalls(t *testing.T) {
	home, other := pair[0], pair[1]
	step(t, "prepare", func(t *testing.T, m *machine) { m.prepare(t) })
	i := interrupts(t, home, other)
	home.installSilentServer(t)
	home.must(t, other.create("web", webImage))
	before := other.app(t, "web")

	for _, test := range []struct {
		name, unit, options string
		fails               failure
	}{
		{"before it takes the agent", "silent-before", "", i.agentFails()},
		{"after it changed the number of the agent", "silent-after", "-change-number", i.agentFails()},
		{"after it changed the number, and the machine loses power", "silent-power", "-change-number", i.machineFails()},
	} {
		if !t.Run(test.name, func(t *testing.T) {
			i.waitForMachine(t, other, true)
			// Its time is over soon after the agent gives up on the server.
			started := answerOf[listedOperation](t, home,
				strings.TrimPrefix(other.change("web", "--image "+otherWebImage+" --health-cmd false --ready-timeout 40s"), "nori ")+" --no-wait")
			waitUntil(t, "the new container is there", func() bool {
				steps := i.operation(t, started.ID).Steps
				return len(steps) > 0 && steps[len(steps)-1].Step == "checking"
			})
			recovers := i.stalls(t, test.unit, test.options)
			test.fails.begin(t)
			gaveUp := strings.Count(other.logOf(t, "nori-agent"), saysNoDecision) // a loss of power can take a part of the log

			waitUntil(t, "the agent gives up on the server", func() bool {
				return strings.Count(other.logOf(t, "nori-agent"), saysNoDecision) > gaveUp
			})
			i.waitForRecord(t, started, `"outcome"`)
			waitUntil(t, "the agent gives up a second time", func() bool {
				return strings.Count(other.logOf(t, "nori-agent"), saysNoDecision) > gaveUp+1
			})
			if state := other.property(t, "nori-app-"+before.ID, "ActiveState"); state != "active" {
				t.Errorf("while the server stalls, the app is %s, want active", state)
			}
			invocation := other.property(t, "nori-app-"+before.ID, "InvocationID")
			t.Logf("the server that stalls wrote:\n%s", home.logOf(t, test.unit))

			recovers(t)
			i.waitForMachine(t, other, true)
			i.wantEnd(t, started, "undone")
			now := other.app(t, "web")
			if now.State != "running" {
				t.Errorf("the app is %s, want running", now.State)
			}
			if now.Image != before.Image {
				t.Errorf("the app has the image %s, want %s", now.Image, before.Image)
			}
			if got := other.property(t, "nori-app-"+before.ID, "InvocationID"); got != invocation {
				t.Error("once the server was back, the app started again")
			}
			if results := i.auditedResults(t, started.ID); len(results) != 2 {
				t.Errorf("the audit log has the change with the results %v, want one for its beginning and one for its end", results)
			}
		}) {
			t.FailNow() // the next ones need the app as it was
		}
	}

	t.Run("and the connection with the server that recovered has no limit", func(t *testing.T) {
		process := other.property(t, "nori-agent", "MainPID")
		failures := strings.Count(other.logOf(t, "nori-agent"), "not connected to the server")
		time.Sleep(40 * time.Second) // more than what a server has to accept an agent
		if now := strings.Count(other.logOf(t, "nori-agent"), "not connected to the server"); now != failures {
			t.Errorf("the agent lost the connection %d times, want none", now-failures)
		}
		if now := other.property(t, "nori-agent", "MainPID"); now != process {
			t.Errorf("the agent has the process %s, want still %s", now, process)
		}
		if !i.isListed(t, other, true) {
			t.Error("the machine is offline, want its agent to stay connected")
		}
	})
}

// auditedResults returns the results that the audit log has of an operation.
func (i *interrupted) auditedResults(t *testing.T, operation string) (results []string) {
	t.Helper()
	entries := answerOf[struct {
		Entries []struct {
			Operation string `json:"operation"`
			Result    string `json:"result"`
		} `json:"entries"`
	}](t, i.home, "audit list").Entries
	for _, e := range entries {
		if e.Operation == operation {
			results = append(results, e.Result)
		}
	}
	return results
}
