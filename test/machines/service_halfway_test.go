package main

import (
	"encoding/json"
	"fmt"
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
func (m *machine) hold(t *testing.T, app listedApp, at moment) (release func(*testing.T)) {
	t.Helper()
	container := "nori-app-" + app.ID
	// A machine that restarts would wait until systemd gives up on the app.
	wait := `while test -e %t/hold-` + app.ID + ` && test "$$(systemctl is-system-running)" != stopping; do sleep 0.5; done`
	if at == beforeItStops {
		// This goes before what Quadlet does to stop the app, so it has to take its place.
		wait += "; exec podman rm --volumes --force --ignore " + container
	}
	settings := fmt.Sprintf("[Service]\n%[1]s=\n%[1]s=/bin/sh -c '%s'\n", at.command, wait)
	r := m.runWith(t, `sudo -iu nori sh -c 'cd /run/user/$(id -u) && touch hold-`+app.ID+` && mkdir -p systemd/user/`+container+`.service.d &&
		cat >systemd/user/`+container+`.service.d/hold.conf' && `+userSystemctl+"daemon-reload", strings.NewReader(settings), nil)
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
