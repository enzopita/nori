package main

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// interrupted is a machine that a test interrupts in the middle of operations, and
// the server that asked for them.
type interrupted struct {
	*installation
	on    *machine
	holds int // how many times a test held the data of the server
}

const holdDataFile = "/home/nori/hold-data.py"

// holdData keeps the server from recording anything: at once, or from when it has one
// more operation. It can still read what it has.
const holdData = `import sqlite3, sys, time
data = sqlite3.connect("` + serverData + `/nori.db", timeout=60, isolation_level=None)
count = lambda: data.execute("SELECT count(*) FROM operations").fetchone()[0]
before = count()
print("ready", flush=True)
while sys.argv[1] == "next" and count() == before: time.sleep(0.02)
data.execute("BEGIN IMMEDIATE")
print("held", flush=True)
time.sleep(600)
`

// interrupts prepares a server on one machine, and the agent of the other, or of the
// same one.
func interrupts(t *testing.T, home, on *machine) *interrupted {
	t.Helper()
	i := &interrupted{installation: install(t, home, slices.Compact([]*machine{home, on})...), on: on}
	i.join(t, on)
	home.must(t, "nori project create blog")
	if r := home.runWith(t, "sudo -iu nori tee "+holdDataFile, strings.NewReader(holdData), nil); r.exitCode != 0 {
		t.Fatal(r.stderr)
	}
	home.cleanUp(t, "sudo rm "+holdDataFile)
	return i
}

// start starts to create an app, and does not wait for it.
func (i *interrupted) start(t *testing.T, name string) listedOperation {
	t.Helper()
	return answerOf[listedOperation](t, i.home, strings.TrimPrefix(i.on.create(name, webImage), "nori ")+" --no-wait")
}

func (i *interrupted) operation(t *testing.T, id string) listedOperation {
	t.Helper()
	return answerOf[listedOperation](t, i.home, "operation show "+id)
}

// startChecking starts to create an app, whose container then runs. The operation goes
// on for 10 seconds from there.
func (i *interrupted) startChecking(t *testing.T, name string) listedOperation {
	t.Helper()
	i.waitForMachine(t, i.on, true) // what failed before can still be coming back
	started := i.start(t, name)
	waitUntil(t, "the container of "+name+" runs", func() bool { return len(i.operation(t, started.ID).Steps) == 3 })
	return started
}

// startAccepted starts to create an app, and stops the operation once the agent wrote
// it down. The server cannot let it begin before the test calls release.
func (i *interrupted) startAccepted(t *testing.T, name string) (started listedOperation, release func()) {
	t.Helper()
	thaw := i.freeze(t)
	i.holds++
	unit := fmt.Sprintf("hold-data-%d", i.holds)
	i.home.must(t, "sudo systemd-run --quiet --user --machine nori@.host --unit "+unit+" python3 "+holdDataFile+" next")
	i.home.cleanUp(t, userSystemctl+"stop "+unit) // a test that failed must not hold the ones after it
	says := func(what string) func() bool {
		return func() bool { return strings.Contains(i.home.logOf(t, unit), what) }
	}
	waitUntil(t, "the test can hold the data", says("ready"))
	started = i.start(t, name)
	waitUntil(t, "the test holds the data", says("held"))
	thaw()
	i.waitForRecord(t, started, `"allowed":false`)
	return started, func() {
		t.Helper()
		i.home.must(t, userSystemctl+"stop "+unit)
	}
}

// waitForRecord waits until the agent wrote something down about an operation.
func (i *interrupted) waitForRecord(t *testing.T, o listedOperation, what string) {
	t.Helper()
	waitUntil(t, "the agent writes "+what, func() bool {
		return strings.Contains(i.on.run(t, "sudo cat "+agentData+"/operations/"+o.ID+"/record.json").stdout, what)
	})
}

// freeze stops the process of the agent halfway, until the test calls thaw.
func (i *interrupted) freeze(t *testing.T) (thaw func()) {
	t.Helper()
	process := i.on.property(t, "nori-agent", "MainPID")
	i.on.must(t, "sudo kill -STOP "+process)
	i.on.cleanUp(t, "sudo kill -CONT "+process)
	return func() {
		t.Helper()
		i.on.run(t, "sudo kill -CONT "+process) // the process can be gone
	}
}

// waitUntilUnknown waits until the server noticed that it cannot ask about an operation.
func (i *interrupted) waitUntilUnknown(t *testing.T, o listedOperation) {
	t.Helper()
	waitUntil(t, "the operation is unknown", func() bool { return i.operation(t, o.ID).Result == "unknown" })
}

// wantEnd waits until an operation ends, and checks how, and what that left on the
// machine.
func (i *interrupted) wantEnd(t *testing.T, o listedOperation, want string) {
	t.Helper()
	waitUntil(t, "the operation ends", func() bool { return i.operation(t, o.ID).EndedAt != "" })
	ended := i.operation(t, o.ID)
	t.Logf("the operation %s ended as %s %s", o.ID, ended.Result, ended.Reason)
	if ended.Result != want {
		t.Errorf("the operation %s ended as %s (%s), want %s", o.ID, ended.Result, ended.Reason, want)
	}
	switch want {
	case "succeeded":
		waitUntil(t, "the app runs", func() bool { return i.on.property(t, "nori-app-"+o.AppID, "ActiveState") == "active" })
	case "failed":
		i.wantNothing(t, o)
	}
}

// wantNothing checks that an operation that never began left nothing on the machine.
func (i *interrupted) wantNothing(t *testing.T, o listedOperation) {
	t.Helper()
	if unit := i.on.must(t, "sudo -iu nori find .config/containers/systemd -name 'nori-app-"+o.AppID+"*'"); unit != "" {
		t.Errorf("the machine has %s, of an operation that never began", unit)
	}
}

// accept lets in the agent that has no record of an operation that it was let begin,
// which ends the operation as abandoned.
func (i *interrupted) accept(t *testing.T, missing listedOperation) {
	t.Helper()
	if now := i.operation(t, missing.ID); now.Result != "unknown" {
		t.Errorf("before the agent is accepted, the operation is %s (%s), want unknown", now.Result, now.Reason)
	}
	if watched := i.home.run(t, "nori operation watch "+missing.ID); watched.exitCode != notKnown {
		t.Errorf("following it exited with %d, want %d: %s", watched.exitCode, notKnown, watched.stderr)
	}
	accepted := i.home.run(t, "nori machine accept --yes "+i.on.system)
	t.Logf("nori machine accept printed:\n%s%s", accepted.stderr, accepted.stdout)
	if accepted.exitCode != 0 {
		t.Fatalf("machine accept exited with %d", accepted.exitCode)
	}
	i.wantEnd(t, missing, "abandoned")
	watched := i.home.run(t, "nori operation watch "+missing.ID)
	t.Logf("following the operation printed:\n%s", watched.stderr)
	if watched.exitCode != notDone {
		t.Errorf("following it exited with %d, want %d", watched.exitCode, notDone)
	}
	i.on.must(t, userSystemctl+"restart nori-agent") // which would wait up to half a minute
	i.waitForMachine(t, i.on, true)
}

// failure is something that stops working for a while.
type failure struct {
	name  string
	begin func(*testing.T)
	end   func(*testing.T) // brings it back
	// cuts says that nothing reaches the other side after begin.
	cuts bool
	// hidden says that nobody can ask the server meanwhile.
	hidden bool
}

func (i *interrupted) serverFails() failure {
	return failure{
		name: "the server",
		begin: func(t *testing.T) {
			t.Helper()
			i.home.must(t, "sudo kill -KILL "+i.home.property(t, "nori-server", "MainPID"))
		},
		end: func(t *testing.T) {
			t.Helper()
			waitUntil(t, "the server answers", func() bool { return i.home.run(t, "nori whoami").exitCode == 0 })
		},
		hidden: true,
	}
}

func (i *interrupted) agentFails() failure {
	return failure{
		name: "the agent",
		begin: func(t *testing.T) {
			t.Helper()
			i.on.must(t, "sudo kill -KILL "+i.on.property(t, "nori-agent", "MainPID"))
		},
		end: func(*testing.T) {}, // systemd starts it again
	}
}

func (i *interrupted) machineFails() failure {
	return failure{
		name: "the machine",
		begin: func(t *testing.T) {
			t.Helper()
			i.on.losePowerExceptOnFedora(t)
		},
		end: func(*testing.T) {},
	}
}

func (i *interrupted) connectionFails() failure {
	var before int
	failed := func(t *testing.T) int {
		t.Helper()
		return strings.Count(i.on.logOf(t, "nori-agent"), "not connected to the server")
	}
	return failure{
		name: "the connection",
		begin: func(t *testing.T) {
			t.Helper()
			before = failed(t)
			i.home.must(t, "sudo ip route add blackhole "+i.on.private)
			i.on.must(t, "sudo ip route add blackhole "+i.home.private)
		},
		end: func(t *testing.T) {
			t.Helper()
			waitUntil(t, "the agent notices", func() bool { return failed(t) > before })
			i.home.must(t, "sudo ip route delete blackhole "+i.on.private)
			i.on.must(t, "sudo ip route delete blackhole "+i.home.private)
		},
		cuts: true,
	}
}

// survives checks how operations end when something fails right before and after each
// moment that the server or the agent records. Every failure stops several of them.
func (i *interrupted) survives(t *testing.T, fails failure) {
	t.Helper()
	name := strings.TrimPrefix(fails.name, "the ")
	var all []listedOperation
	defer func() { // the machine is small
		for _, o := range all {
			i.on.run(t, "sudo -iu nori rm -f .config/containers/systemd/nori-app-"+o.AppID+".container; "+userSystemctl+"stop nori-app-"+o.AppID)
		}
		i.on.must(t, userSystemctl+"daemon-reload")
	}()

	t.Run(fails.name+" fails before the agent accepts one, and in the middle of another", func(t *testing.T) {
		middle := i.startChecking(t, name+"-middle")
		thaw := i.freeze(t)
		offered := i.start(t, name+"-offered")
		all = append(all, middle, offered)
		fails.begin(t)
		if fails.cuts {
			i.waitUntilUnknown(t, middle)
		}
		thaw()
		fails.end(t)
		i.wantEnd(t, middle, "succeeded")
		i.wantEnd(t, offered, "failed")
	})
	t.Run(fails.name+" fails after the agent accepted one, and after another ended", func(t *testing.T) {
		ended := i.startChecking(t, name+"-ended")
		accepted, release := i.startAccepted(t, name+"-accepted")
		all = append(all, ended, accepted)
		i.waitForRecord(t, ended, `"outcome"`)
		fails.begin(t)
		if !fails.hidden {
			i.waitUntilUnknown(t, ended)
		}
		release()
		fails.end(t)
		i.wantEnd(t, ended, "succeeded")
		i.wantEnd(t, accepted, "failed")
	})
	t.Run(fails.name+" fails before the agent hears that one can begin, and that another was recorded", func(t *testing.T) {
		recorded := i.startChecking(t, name+"-recorded")
		allowed, release := i.startAccepted(t, name+"-allowed")
		all = append(all, recorded, allowed)
		i.waitForRecord(t, recorded, `"outcome"`)
		waitUntil(t, "the server tries to record both", func() bool {
			log := i.home.logOf(t, "nori-server")
			return slices.IndexFunc([]string{recorded.ID, allowed.ID}, func(id string) bool {
				return !strings.Contains(log, "could not record how an operation goes operation="+id)
			}) < 0
		})
		thaw := i.freeze(t)
		if fails.cuts {
			fails.begin(t)
		}
		release()
		waitUntil(t, "the server recorded both", func() bool {
			query := fmt.Sprintf(`import sqlite3; print(sqlite3.connect("%s/nori.db").execute("SELECT count(*) FROM operations WHERE `+
				`id = ? AND ended_at IS NOT NULL OR id = ? AND allowed_at IS NOT NULL", ("%s", "%s")).fetchone()[0])`, serverData, recorded.ID, allowed.ID)
			return strings.TrimSpace(i.home.must(t, "sudo -iu nori python3 -c '"+query+"'")) == "2"
		})
		if !fails.cuts {
			fails.begin(t)
		}
		thaw()
		fails.end(t)
		i.wantEnd(t, recorded, "succeeded")
		waitUntil(t, "the agent is refused, or goes on", func() bool {
			return i.refusal(t, i.on) != "" || i.operation(t, allowed.ID).EndedAt != ""
		})
		if i.refusal(t, i.on) == "" && fails.hidden {
			// The permission had arrived, and the agent read it once it went on.
			i.wantEnd(t, allowed, "succeeded")
			return
		}
		if why := i.refusal(t, i.on); why != "missing-operation" {
			t.Errorf("the agent is refused because of %q, want missing-operation", why)
		}
		i.accept(t, allowed)
		i.wantNothing(t, allowed)
	})
}

// keeps checks that an app that is ready, and the operation that created it, stay as
// they are while something else happens.
func (i *interrupted) keeps(t *testing.T, name string) (check func(startedAgain bool)) {
	t.Helper()
	i.home.must(t, i.on.create(name, webImage))
	app := i.on.app(t, name)
	operation := answerOf[struct {
		Revision struct {
			Operation string `json:"operation"`
		} `json:"revision"`
	}](t, i.home, "app show blog/"+i.on.system+"-"+name).Revision.Operation
	show := func() string { return i.home.must(t, "nori operation show "+operation) }
	invocation := func() string { return i.on.property(t, "nori-app-"+app.ID, "InvocationID") }
	shown, started := show(), invocation()
	return func(startedAgain bool) {
		t.Helper()
		if now := show(); now != shown {
			t.Errorf("the operation that had been confirmed is now:\n%s\nand it was:\n%s", now, shown)
		}
		if now := invocation(); now != started && !startedAgain {
			t.Error("the app that had been confirmed started again")
		}
		if state := i.on.property(t, "nori-app-"+app.ID, "ActiveState"); state != "active" {
			t.Errorf("the app that had been confirmed is %s, want active", state)
		}
	}
}

func TestInterruptedOperationsEndAsTheyWere(t *testing.T) {
	t.Run("with the server on the same machine", func(t *testing.T) {
		t.Parallel()
		alone := machines[slices.IndexFunc(machines, func(m *machine) bool { return !slices.Contains(pair, m) })]
		alone.prepare(t)
		i := interrupts(t, alone, alone)
		check := i.keeps(t, "confirmed")
		i.survives(t, i.serverFails())
		i.survives(t, i.agentFails())
		check(false)
	})
	t.Run("with the server on another machine", func(t *testing.T) {
		t.Parallel()
		home, other := pair[0], pair[1]
		step(t, "prepare", func(t *testing.T, m *machine) { m.prepare(t) })
		i := interrupts(t, home, other)
		check := i.keeps(t, "confirmed")
		i.survives(t, i.connectionFails())
		check(false)
		i.survives(t, i.machineFails())
		check(true)
		t.Run("the machine restarts in the middle of one", func(t *testing.T) {
			middle := i.startChecking(t, "restart")
			other.restart(t)
			i.wantEnd(t, middle, "succeeded")
		})
		t.Run("the agent is restored from before one began", func(t *testing.T) {
			backup := other.backUp(t, "before")
			started := i.startChecking(t, "restored-before")
			other.restore(t, backup)
			waitUntil(t, "the agent is refused", func() bool { return i.refusal(t, other) == "missing-operation" })
			i.accept(t, started)
		})
		t.Run("the agent is restored from between its acceptance and its permission", func(t *testing.T) {
			started, release := i.startAccepted(t, "restored-between")
			backup := other.backUp(t, "between")
			release()
			waitUntil(t, "the container runs", func() bool { return len(i.operation(t, started.ID).Steps) == 3 })
			other.restore(t, backup)
			waitUntil(t, "the agent is refused", func() bool { return i.refusal(t, other) == "missing-operation" })
			i.accept(t, started)
		})
	})
}
