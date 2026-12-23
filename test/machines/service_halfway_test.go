package main

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
)

// moment is where systemd waits in what it does with an app.
type moment struct {
	command string // which systemd runs before it goes on, as a unit names it
	state   string // what systemd says of the app meanwhile
}

var (
	beforeItStops  = moment{"ExecStop", "stop"}
	beforeItStarts = moment{"ExecStartPre", "start-pre"}
)

// hold makes systemd wait each time that an app gets to a moment, until the test calls
// release or the machine starts again.
//
// The settings are for the services of all apps, because Nori refuses to change an app
// whose service has some of its own. %j is the ID of an app, and its file has the
// moment where it waits.
func (m *machine) hold(t *testing.T, app listedApp, at moment) (release func(*testing.T)) {
	t.Helper()
	// A machine that restarts would wait until systemd gives up on the app.
	wait := "while grep -qsx " + at.command + ` %t/hold-%j && test "$$(systemctl is-system-running)" != stopping; do sleep 0.5; done`
	if at == beforeItStops {
		// This goes before what Quadlet does to stop the app, so it has to take its place.
		wait += "; exec podman rm --volumes --force --ignore nori-app-%j"
	}
	settings := fmt.Sprintf("[Service]\n%[1]s=\n%[1]s=/bin/sh -c '%s'\n", at.command, wait)
	r := m.runWith(t, `sudo -iu nori sh -c 'cd /run/user/$(id -u) && echo `+at.command+` >hold-`+app.ID+` && mkdir -p systemd/user/nori-app-.service.d &&
		cat >systemd/user/nori-app-.service.d/hold-`+at.command+`.conf' && `+userSystemctl+"daemon-reload", strings.NewReader(settings), nil)
	if r.exitCode != 0 {
		t.Fatalf("cannot hold the app: %s", r.stderr)
	}
	return func(t *testing.T) {
		t.Helper()
		m.must(t, `sudo -iu nori sh -c 'rm /run/user/$(id -u)/hold-`+app.ID+`'`)
	}
}

func (m *machine) waitForMoment(t *testing.T, app listedApp, at moment) {
	t.Helper()
	waitUntil(t, "systemd waits with an app of "+m.system+" in "+at.command, func() bool {
		return m.property(t, "nori-app-"+app.ID, "SubState") == at.state
	})
}

// keptRecord is what the agent keeps of an operation.
type keptRecord struct {
	Steps   []string `json:"steps"`
	Outcome *struct {
		Result string `json:"result"`
		Reason string `json:"reason"`
	} `json:"outcome"`
	Closed bool `json:"closed"`
}

// record returns what the agent of a machine keeps of an operation, without asking the
// server. It is empty until the agent accepts the operation.
func (m *machine) record(t *testing.T, operation string) keptRecord {
	t.Helper()
	var kept keptRecord
	r := m.run(t, "sudo cat "+agentData+"/operations/"+operation+"/record.json")
	if r.exitCode != 0 {
		return kept
	}
	if err := json.Unmarshal([]byte(r.stdout), &kept); err != nil {
		t.Fatalf("the record of the operation has %q: %v", r.stdout, err)
	}
	return kept
}

// lastStep returns the step where the agent of a machine is in an operation.
func (m *machine) lastStep(t *testing.T, operation string) string {
	t.Helper()
	steps := m.record(t, operation).Steps
	if len(steps) == 0 {
		return ""
	}
	return steps[len(steps)-1]
}

// beginChange begins to change an app, and does not wait for it.
func (m *machine) beginChange(t *testing.T, name, options string) (operation string) {
	t.Helper()
	return answerOf[startedOperation](t, m, strings.TrimPrefix(m.change(name, options), "nori ")+" --no-wait").ID
}

// together runs commands that each ask for an operation, and waits until all of them
// worked. An app takes 10 seconds or more to become ready, which it does not share.
func (m *machine) together(t *testing.T, commands ...string) {
	t.Helper()
	started := make([]startedOperation, len(commands))
	for n, command := range commands {
		started[n] = answerOf[startedOperation](t, m, strings.TrimPrefix(command, "nori ")+" --no-wait")
	}
	for _, o := range started {
		m.must(t, "nori operation watch "+o.ID)
	}
}

// checkChangeEnded checks, without the server, that the agent ended a change with a
// result, and that the app runs as that result says.
func (m *machine) checkChangeEnded(t *testing.T, operation, result string, before listedApp) {
	t.Helper()
	waitUntil(t, "the agent of "+m.system+" ends the operation", func() bool { return m.record(t, operation).Outcome != nil })
	if ended := m.record(t, operation).Outcome; ended.Result != result {
		t.Errorf("without the server, the operation ended as %s (%s), want %s", ended.Result, ended.Reason, result)
	}
	if state := m.property(t, "nori-app-"+before.ID, "ActiveState"); state != "active" {
		t.Errorf("without the server, the app is %s, want active", state)
	}
	image := strings.TrimSpace(m.must(t, "sudo -iu nori podman container inspect --format {{.ImageName}} nori-app-"+before.ID))
	if isBefore := image == before.Image; isBefore != (result == "undone") {
		t.Errorf("without the server, the app has the image %s, and it had %s. The change is %s", image, before.Image, result)
	}
}

// startsAgain is a way to start a machine again.
type startsAgain struct {
	name string
	do   func(*machine, *testing.T)
}

// A machine starts again while its agent is somewhere in a change of each of these apps.
// The server is away until every app is back.
func TestAgentFinishesChangesAfterItsMachineRestarted(t *testing.T) {
	const (
		works = "--image " + otherWebImage
		ends  = "--image " + endsAtOnce + " --ready-timeout 30s"
		fails = works + " --health-cmd false --ready-timeout "
		boot  = "/proc/sys/kernel/random/boot_id"
	)
	changes := []struct {
		name     string
		options  string
		held     moment
		lastStep string
		result   string
	}{
		// This one is the first because it takes a while to get there.
		{"back", fails + "20s", beforeItStarts, "going-back", "undone"},
		{"stops-works", works, beforeItStops, "stopping", "succeeded"},
		{"stops-ends", ends, beforeItStops, "stopping", "undone"},
		{"starts-works", works, beforeItStarts, "starting", "succeeded"},
		{"starts-ends", ends, beforeItStarts, "starting", "undone"},
		// Its health check passes only once the machine started again. The time that an app
		// has goes on while the machine is off.
		{"checked-works", works + ` --health-cmd "! grep -q $(cat ` + boot + ") " + boot + `" --ready-timeout 10m`, moment{}, "checking", "succeeded"},
		{"checked-fails", fails + "75s", moment{}, "checking", "undone"},
	}
	step := func(t *testing.T, name string, do func(*testing.T, *machine)) {
		t.Helper()
		if !t.Run(name, func(t *testing.T) { onEach(t, do) }) {
			t.FailNow()
		}
	}
	home := machines[0]
	step(t, "prepare", func(t *testing.T, m *machine) { m.prepare(t) })
	i := install(t, home, machines...)
	for _, m := range machines {
		i.join(t, m)
	}
	home.must(t, "nori project create blog")

	for _, again := range []startsAgain{{"after a restart", (*machine).restart}, {"after a loss of power", (*machine).losePowerExceptOnFedora}} {
		if !t.Run(again.name, func(t *testing.T) {
			before, operations := map[*machine][]listedApp{}, map[*machine][]string{}
			for _, m := range machines {
				before[m], operations[m] = make([]listedApp, len(changes)), make([]string, len(changes))
			}
			step(t, "create", func(t *testing.T, m *machine) {
				create := make([]string, len(changes))
				for n, c := range changes {
					create[n] = m.create(c.name, webImage)
				}
				m.together(t, create...)
				for n, c := range changes {
					before[m][n] = m.app(t, c.name)
				}
			})
			step(t, "begin", func(t *testing.T, m *machine) {
				for n, c := range changes {
					app := before[m][n]
					goesBack := c.lastStep == "going-back"
					if c.held != (moment{}) && !goesBack {
						m.hold(t, app, c.held)
					}
					operations[m][n] = m.beginChange(t, c.name, c.options)
					if goesBack {
						waitUntil(t, "the new container is there", func() bool { return m.lastStep(t, operations[m][n]) == "checking" })
						m.hold(t, app, c.held)
					}
				}
				for n, c := range changes {
					waitUntil(t, "the change "+c.name+" gets to "+c.lastStep, func() bool { return m.lastStep(t, operations[m][n]) == c.lastStep })
					if c.held != (moment{}) {
						m.waitForMoment(t, before[m][n], c.held)
					}
				}
			})
			home.must(t, userSystemctl+"disable --now nori-server")
			step(t, "start the machine again", func(t *testing.T, m *machine) { again.do(m, t) })

			t.Run("the apps come back without the server", func(t *testing.T) {
				onEach(t, func(t *testing.T, m *machine) {
					for n, c := range changes {
						t.Run(c.name, func(t *testing.T) {
							m.checkChangeEnded(t, operations[m][n], c.result, before[m][n])
							t.Logf("%s after the machine started, the change is %s", strings.Fields(m.must(t, "cat /proc/uptime"))[0], c.result)
						})
					}
					if log := m.logOf(t, "nori-agent"); strings.Contains(log, "could not go on with an operation") {
						t.Errorf("the agent wrote:\n%s", log)
					}
				})
			})
			// The address of the machine appears late, and systemd would try again by itself.
			home.must(t, "sudo systemctl start private-network && "+userSystemctl+"enable --now nori-server")
			t.Run("and the server hears of them", func(t *testing.T) {
				onEach(t, func(t *testing.T, m *machine) {
					i.waitForMachine(t, m, true)
					for n, c := range changes {
						t.Run(c.name, func(t *testing.T) {
							show := func() listedOperation { return answerOf[listedOperation](t, m, "operation show "+operations[m][n]) }
							waitUntil(t, "the operation ends", func() bool { return show().EndedAt != "" })
							if ended := show(); ended.Result != c.result {
								t.Errorf("the operation has %s (%s), want %s", ended.Result, ended.Reason, c.result)
							}
							want := []string{"running"}
							if c.lastStep == "checking" && c.result == "succeeded" {
								want = []string{"starting", "healthy"} // Podman checks it for the first time after a while
							}
							now := m.app(t, c.name)
							if !slices.Contains(want, now.State) {
								t.Errorf("the app is %s, want %s", now.State, strings.Join(want, " or "))
							}
							if isBefore := now.Image == before[m][n].Image; isBefore != (c.result == "undone") {
								t.Errorf("the app has the image %s, and it had %s. The change is %s", now.Image, before[m][n].Image, c.result)
							}
							m.must(t, "nori app remove --yes blog/"+m.system+"-"+c.name)
						})
					}
				})
			})
		}) {
			t.FailNow() // the next ones have the same names
		}
	}
}

// Nothing refuses a connection to these servers, so the agents find out only after a
// while that nobody answers.
func TestAppsComeBackWhileTheServerDoesNotAnswer(t *testing.T) {
	home, others := machines[0], machines[1:]
	gone := others[1] // gets no answer at all, and the others get no more than a connection
	step := func(t *testing.T, name string, do func(*testing.T, *machine)) {
		t.Helper()
		if !t.Run(name, func(t *testing.T) { runOn(t, others, do) }) {
			t.FailNow()
		}
	}
	home.prepare(t)
	step(t, "prepare", func(t *testing.T, m *machine) { m.prepare(t) })
	i := install(t, home, machines...)
	for _, m := range others {
		i.join(t, m)
	}
	home.must(t, "nori project create blog")

	before, operations := make([]listedApp, len(others)), make([]string, len(others))
	of := func(m *machine) int { return slices.Index(others, m) }
	step(t, "begin a change that does not work", func(t *testing.T, m *machine) {
		m.must(t, m.create("web", webImage))
		before[of(m)] = m.app(t, "web")
		m.hold(t, before[of(m)], beforeItStarts)
		operations[of(m)] = m.beginChange(t, "web", "--image "+endsAtOnce+" --ready-timeout 30s")
		m.waitForMoment(t, before[of(m)], beforeItStarts)
	})
	server := home.property(t, "nori-server", "MainPID")
	answers := "pref 1 to " + gone.private + " ipproto tcp sport 6674 blackhole"
	home.must(t, "sudo kill -STOP "+server+" && sudo ip rule add "+answers)
	home.cleanUp(t, "sudo kill -CONT "+server+"; sudo ip rule delete "+answers)

	step(t, "the app comes back", func(t *testing.T, m *machine) {
		// The agent starts only once the machine has its address in the private network.
		// Without it, there would be no server to wait for.
		m.must(t, userSystemctl+"disable nori-agent")
		m.restart(t)
		waitUntil(t, "the machine is in the private network", func() bool {
			return m.run(t, "ip -oneline address show to "+m.private).stdout != ""
		})
		written := len(m.logOf(t, "nori-agent"))
		m.must(t, userSystemctl+"enable --now nori-agent")
		m.checkChangeEnded(t, operations[of(m)], "undone", before[of(m)])
		log := m.logOf(t, "nori-agent")[written:]
		t.Logf("the agent wrote:\n%s", log)
		for _, atOnce := range []string{"connection refused", "unreachable", "no route to host"} {
			if strings.Contains(log, atOnce) {
				t.Errorf("the agent found out at once that the server is away: %s", atOnce)
			}
		}
	})
	home.must(t, "sudo kill -CONT "+server+" && sudo ip rule delete "+answers)
	step(t, "and the server hears of it", func(t *testing.T, m *machine) {
		show := func() listedOperation { return answerOf[listedOperation](t, home, "operation show "+operations[of(m)]) }
		waitUntil(t, "the operation ends", func() bool { return show().EndedAt != "" })
		if ended := show(); ended.Result != "undone" {
			t.Errorf("the operation has %s (%s), want undone", ended.Result, ended.Reason)
		}
	})
}
