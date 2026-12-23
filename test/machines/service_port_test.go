package main

import (
	"fmt"
	"regexp"
	"strings"
	"testing"
)

// tunnelPattern finds the command that nori app create prints to reach an app from
// another computer.
var tunnelPattern = regexp.MustCompile(`(?m)^ *(ssh -N -L .*)$`)

// letsSignIn makes the name of another machine enough for the person at this one to
// sign in there with SSH, as many people have it.
func (m *machine) letsSignIn(t *testing.T, other *machine) {
	t.Helper()
	const key = ".ssh/key-of-test"
	m.cleanUp(t, "rm -f .ssh/config "+key+" "+key+".pub")
	other.cleanUp(t, "sed -i /key-of-test/d .ssh/authorized_keys")
	public := strings.TrimSpace(m.must(t, "ssh-keygen -q -t ed25519 -N '' -C key-of-test -f "+key+" && cat "+key+".pub"))
	other.must(t, fmt.Sprintf("echo '%s' >>.ssh/authorized_keys", public))
	m.must(t, fmt.Sprintf(`printf 'Host %s\n HostName %s\n User ubuntu\n IdentityFile ~/%s\n StrictHostKeyChecking accept-new\n' >.ssh/config`,
		other.system, other.private, key))
}

func TestTunnelOpensAnAppThatTheNetworkDoesNotReach(t *testing.T) {
	home, other := pair[0], pair[1]
	step(t, "prepare", func(t *testing.T, m *machine) { m.prepare(t) })
	i := install(t, home, pair...)
	i.join(t, other)
	home.must(t, "nori project create blog")
	said := home.must(t, other.create("web", webImage)+" --port 80")
	port := other.app(t, "web").Ports[0].Machine
	fetch := func(m *machine, host string) result {
		return m.run(t, fmt.Sprintf("curl --silent --show-error --max-time 5 http://%s:%d", host, port))
	}
	const greeting = "Welcome to nginx"

	if r := fetch(other, "127.0.0.1"); !strings.Contains(r.stdout, greeting) {
		t.Errorf("the app does not answer on its own machine: %s%s", r.stdout, r.stderr)
	}
	for _, m := range pair {
		if r := fetch(m, other.private); r.exitCode == 0 {
			t.Errorf("from %s, the app answers at the address %s of its machine: %s", m.system, other.private, r.stdout)
		}
	}
	tunnel := tunnelPattern.FindStringSubmatch(said)
	if tunnel == nil {
		t.Fatalf("app create printed no tunnel:\n%s", said)
	}
	home.letsSignIn(t, other)
	started := strings.TrimSpace(home.must(t, "nohup "+tunnel[1]+" >tunnel.log 2>&1 </dev/null & echo $!"))
	home.cleanUp(t, "kill "+started+"; rm -f tunnel.log")
	waitUntil(t, "the app answers through the tunnel", func() bool { return strings.Contains(fetch(home, "127.0.0.1").stdout, greeting) })

	const inUse = 8 // how nori exits when something is in use
	if r := home.run(t, other.create("again", webImage)+fmt.Sprintf(" --port %d:80", port)); r.exitCode != inUse {
		t.Errorf("asking for the same port exited with %d, want %d: %s", r.exitCode, inUse, r.stderr)
	}
}
