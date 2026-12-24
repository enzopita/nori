package test

import (
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/enzopita/nori/test/hostile"
)

// lettingIn is more than it takes for an agent that was refused to connect again.
const lettingIn = 30*time.Second + patience

// refuseRestored joins a machine as web, restores its agent from a backup of before its
// last connection, and returns the agent once the server refused it.
func (c *computer) refuseRestored(admin *computer) *process {
	c.t.Helper()
	return c.refuseRestoredAs(admin, "web")
}

// refuseRestoredAs is refuseRestored for a machine with another name.
func (c *computer) refuseRestoredAs(admin *computer, name string) *process {
	c.t.Helper()
	c.join(admin, name).stop()
	backup := c.backUpAgent()
	c.startAgent("agent").stop()
	c.restoreAgent(backup)
	agent := c.startAgentOffline()
	agent.waitForMessage(saysOldNumber)
	return agent
}

func TestListSaysWhyAMachineWasRefused(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	newMachine(t, "5.4.2").refuseRestored(admin)

	t.Run("to a person", func(t *testing.T) {
		t.Parallel()
		r := admin.in(t).nori("", "machine", "list")
		checkLines(t, r.stdout, `^NAME +STATUS +LAST SEEN +ARCHITECTURE +PODMAN$`, `^web +offline \(old-number\) +\d{4}-.*Z +\w+ +5\.4\.2$`)
		for _, part := range []string{"the server refused the agent of web", "copy", "backup", "nori machine accept web"} {
			if !strings.Contains(r.stderr, part) {
				t.Errorf("printed %q, want it to say %q", r.stderr, part)
			}
		}
	})
	t.Run("in JSON", func(t *testing.T) {
		t.Parallel()
		web := admin.in(t).machines()[0]
		if web.Online {
			t.Error("the machine is online")
		}
		if web.Refusal == nil {
			t.Fatal("the machine has no refusal")
		}
		if want := "old-number"; web.Refusal.Reason != want {
			t.Errorf("the reason is %q, want %q", web.Refusal.Reason, want)
		}
	})
}

func TestListForgetsTheRefusalOnceTheRightAgentIsBack(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	m := newMachine(t, "5.4.2")
	m.join(admin, "web").stop()
	old := m.backUpAgent()
	m.startAgent("agent").stop()
	stolen := newCopy(t, old).startAgentOffline()
	stolen.waitForMessage(saysOldNumber)
	stolen.stop()

	agent := m.startAgent("agent")
	if web := admin.waitForMachine("web", true); web.Refusal != nil {
		t.Errorf("the list has the refusal %+v of a machine that is online", *web.Refusal)
	}
	agent.stop()
	if web := admin.waitForMachine("web", false); web.Refusal != nil {
		t.Errorf("the list still has the refusal %+v", *web.Refusal)
	}
}

func TestListKeepsWhenTheMachineWasSeenAndNotItsCopy(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	m := newMachine(t, "5.4.2")
	m.join(admin, "web").stop()
	old := m.backUpAgent()
	m.startAgent("agent").stop()
	seen := admin.waitForMachine("web", false).LastSeen

	// The list says it in whole seconds.
	time.Sleep(time.Until(seen.Add(1100 * time.Millisecond)))
	newCopy(t, old).startAgentOffline().waitForMessage(saysOldNumber)
	if now := admin.machines()[0].LastSeen; !now.Equal(seen) {
		t.Errorf("the machine was last seen at %v, want %v", now, seen)
	}
}

func TestAcceptedAgentConnectsByItself(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	m := newMachine(t, "5.4.2")
	agent := m.refuseRestored(admin)
	start := len(admin.auditLog())

	r := admin.nori("", "machine", "accept", "web", "--yes")
	if r.exitCode != 0 {
		t.Errorf("machine accept exited with %d: %s", r.exitCode, r.stderr)
	}
	if want := "Accepted the agent of web"; !strings.Contains(r.stdout, want) {
		t.Errorf("machine accept printed %q, want it to say %q", r.stdout, want)
	}
	if want := "does not have the number of the last connection"; !strings.Contains(r.stderr, want) {
		t.Errorf("machine accept printed %q, want it to show the reason", r.stderr)
	}
	admin.waitLongerForMachine(lettingIn, "web", true)
	agent.stop()
	m.startAgent("agent") // with the number that it got after it was accepted
	checkEntries(t, admin.auditLog()[start:], []entry{
		{User: "admin", AccessTokenName: "first", Action: "accept-machine", Target: "web", Result: "success"},
	})
}

func TestAcceptAnswersInJSON(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	newMachine(t, "5.4.2").refuseRestored(admin)

	r := admin.nori("", "machine", "accept", "web", "--yes", "--json")
	got := parseJSON(t, r.stdout)
	if got["name"] != "web" {
		t.Errorf("machine accept answered %q, want the name web", r.stdout)
	}
	if got["reason"] != "old-number" {
		t.Errorf("machine accept answered %q, want the reason old-number", r.stdout)
	}
	if r.stderr != "" {
		t.Errorf("printed %q besides the JSON", r.stderr)
	}
}

func TestAcceptAsksInATerminal(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		keys    string
		accepts bool
	}{
		"and takes yes":     {"yes\n", true},
		"and takes y":       {"y\n", true},
		"and takes no":      {"no\n", false},
		"and takes nothing": {"\n", false},
		"and takes Ctrl+D":  {"\x04", false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin := startServerAndSignIn(t)
			newMachine(t, "5.4.2").refuseRestored(admin)

			term := admin.openTerminal("machine", "accept", "web")
			term.waitFor("[y/N] ")
			if screen := term.screen.String(); !strings.Contains(screen, "does not have the number of the last connection") {
				t.Errorf("the terminal asks without the reason:\n%s", screen)
			}
			term.typeKeys(test.keys)
			if code := term.exitCode(); (code == 0) != test.accepts {
				t.Errorf("machine accept exited with %d:\n%s", code, term.screen.String())
			}
			// Once it was accepted, the agent can connect at any moment.
			if accepted := admin.machines()[0].Refusal == nil; accepted != test.accepts {
				t.Errorf("accepted the agent: %v, want %v", accepted, test.accepts)
			}
		})
	}
}

func TestAcceptNeedsYesOutsideATerminal(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	newMachine(t, "5.4.2").refuseRestored(admin)
	start := len(admin.auditLog())

	r := admin.nori("yes\n", "machine", "accept", "web", "--json")
	if r.exitCode != exitFailure {
		t.Errorf("machine accept exited with %d, want %d", r.exitCode, exitFailure)
	}
	f := parseFailure(t, r.stderr)
	if want := "confirmation-needed"; f.Code != want {
		t.Errorf("the code is %q, want %q", f.Code, want)
	}
	if !strings.Contains(f.Error, "--yes") {
		t.Errorf("printed %q, want it to say how to go on", f.Error)
	}
	if admin.machines()[0].Refusal == nil {
		t.Error("the agent was accepted")
	}
	checkEntries(t, admin.auditLog()[start:], nil)
}

func TestAcceptNeedsAdminPermission(t *testing.T) {
	t.Parallel()
	for name, createToken := range map[string]func(admin *computer) string{
		"and not operate": func(admin *computer) string { return admin.createToken("assistant", "operate") },
		"over the installation, and not only over a project": func(admin *computer) string {
			admin.createProject("blog")
			return admin.createProjectToken("assistant", "admin", "blog")
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, admin := startServerAndSignIn(t)
			newMachine(t, "5.4.2").refuseRestored(admin)
			assistant := signedInWith(t, createToken(admin), s)
			start := len(admin.auditLog())

			if r := assistant.nori("", "machine", "accept", "web", "--yes"); r.exitCode != exitDenied {
				t.Errorf("machine accept exited with %d, want %d: %s", r.exitCode, exitDenied, r.stderr)
			}
			if admin.machines()[0].Refusal == nil {
				t.Error("the agent was accepted")
			}
			checkEntries(t, admin.auditLog()[start:], []entry{
				{User: "admin", AccessTokenName: "assistant", Action: "accept-machine", Target: "web", Result: "denied"},
			})
		})
	}
}

func TestAcceptSaysWhenThereIsNothingToAccept(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	newMachine(t, "5.4.2").join(admin, "web")
	for name, want := range map[string]struct{ message, code string }{
		"web": {"is not refusing an agent of web", "machine-not-refused"},
		"db":  {"no machine has this name", "machine-not-found"},
		"..":  {"cannot be the name of a machine", "invalid-request"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := admin.in(t).nori("", "machine", "accept", name, "--yes", "--json")
			if r.exitCode != exitFailure {
				t.Errorf("machine accept exited with %d, want %d", r.exitCode, exitFailure)
			}
			f := parseFailure(t, r.stderr)
			if !strings.Contains(f.Error, want.message) {
				t.Errorf("printed %q, want it to say %q", f.Error, want.message)
			}
			if f.Code != want.code {
				t.Errorf("the code is %q, want %q", f.Code, want.code)
			}
		})
	}
}

// refusedCopies joins a machine that someone else controls, and returns what
// makes the server refuse a copy of it, with a number that the machine never had.
func refusedCopies(t *testing.T, s *server, admin *computer) (refuse func(number string)) {
	t.Helper()
	certificate := admin.joinByHand(s, "web")
	return func(number string) {
		t.Helper()
		failures := strings.Count(s.stderr.String(), "an agent was disconnected")
		stop := connectHostile(t, s, &hostile.Machine{Certificate: certificate, LastConnection: `{"number":` + number + `}`})
		defer stop()
		waitUntil(t, "the server refuses the copy", func() bool {
			return strings.Count(s.stderr.String(), "an agent was disconnected") > failures
		})
	}
}

func TestAcceptAsksAgainWhenAnotherAgentWasRefusedSince(t *testing.T) {
	t.Parallel()
	s, admin := startServerAndSignIn(t)
	refuse := refusedCopies(t, s, admin)
	refuse("1")
	term := admin.openTerminal("machine", "accept", "web")
	term.waitFor("[y/N] ")
	first := admin.machines()[0].Refusal
	refuse("2")
	second := admin.machines()[0].Refusal
	if first.ID == second.ID {
		t.Fatalf("both agents have the refusal %s", first.ID)
	}

	term.typeKeys("yes\n")
	asks := regexp.MustCompile(`(?s)\[y/N\] .*another.*\[y/N\] `)
	waitUntil(t, "it asks again", func() bool { return asks.MatchString(term.screen.String()) })
	if now := admin.machines()[0].Refusal; now == nil {
		t.Fatalf("the machine has no refusal, want %+v", second)
	} else if now.ID != second.ID {
		t.Errorf("the refusal is %+v, want %+v", now, second)
	}
	term.typeKeys("yes\n")
	if code := term.exitCode(); code != 0 {
		t.Errorf("machine accept exited with %d:\n%s", code, term.screen.String())
	}
	if now := admin.machines()[0].Refusal; now != nil {
		t.Errorf("the refusal is still %+v", now)
	}
}

func TestServerAcceptsOnlyTheRefusalThatWasShown(t *testing.T) {
	t.Parallel()
	s, admin := startServerAndSignIn(t)
	refuse := refusedCopies(t, s, admin)
	refuse("1")
	shown := admin.machines()[0].Refusal
	refuse("2")
	start := len(admin.auditLog())

	body, err := json.Marshal(map[string]string{"refusal": shown.ID})
	if err != nil {
		t.Fatal(err)
	}
	response := newTool(t, s).send(http.MethodPost, "/api/v1/machines/web/accept", "Bearer "+s.token(), strings.NewReader(string(body)))
	if response.StatusCode != http.StatusConflict {
		t.Errorf("the server answered %s, want %d", response.Status, http.StatusConflict)
	}
	if got, want := parseFailure(t, readAll(t, response)).Code, "refusal-changed"; got != want {
		t.Errorf("the code is %q, want %q", got, want)
	}
	if admin.machines()[0].Refusal == nil {
		t.Error("the other agent was accepted")
	}
	checkEntries(t, admin.auditLog()[start:], []entry{
		{User: "admin", AccessTokenName: "first", Action: "accept-machine", Target: "web", Result: "denied"},
	})
}

func TestAcceptingAnAgentRefusesTheOneFromBefore(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	m := newMachine(t, "5.4.2")
	m.join(admin, "web").stop()
	old := m.backUpAgent()
	m.startAgent("agent").stop()
	restored := newCopy(t, old).startAgentOffline()
	restored.waitForMessage(saysOldNumber)
	restored.stop() // otherwise, the server refuses the one from before because this one is connected
	if r := admin.nori("", "machine", "accept", "web", "--yes"); r.exitCode != 0 {
		t.Fatalf("machine accept exited with %d: %s", r.exitCode, r.stderr)
	}

	m.startAgentOffline().waitForMessage(saysOldNumber)
}

func TestRefusalStaysAfterTheServerRestarts(t *testing.T) {
	t.Parallel()
	admin, data := newComputer(t), t.TempDir()
	s := admin.startServer("--data", data, "--listen", ownAddress())
	admin.signIn(s)
	newMachine(t, "5.4.2").refuseRestored(admin).stop()
	before := admin.machines()[0].Refusal
	s.stop()
	admin.startServer("--data", data, "--listen", s.address)

	if now := admin.machines()[0].Refusal; now == nil {
		t.Fatalf("the machine has no refusal, want %+v", before)
	} else if now.ID != before.ID {
		t.Errorf("the refusal is %+v, want %+v", now, before)
	}
}

func TestRefusedMachineCannotJoinAgain(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	m := newMachine(t, "5.4.2")
	m.refuseRestored(admin).stop()
	added := admin.addMachine()

	r := m.nori("", append(added.arguments(t), "--name", "again", "--json")...)
	if r.exitCode != exitUnauthenticated {
		t.Errorf("the agent exited with %d, want %d", r.exitCode, exitUnauthenticated)
	}
	f := parseFailure(t, r.stderr)
	if want := "machine-not-accepted"; f.Code != want {
		t.Errorf("the code is %q, want %q", f.Code, want)
	}
	if !strings.Contains(f.Error, "nori machine accept web") {
		t.Errorf("printed %q, want it to say how to let the agent in", f.Error)
	}
	if list := admin.machines(); len(list) != 1 {
		t.Errorf("the server has %d machines, want 1: %+v", len(list), list)
	}

	admin.removeMachine("web")
	m.startAgent(append(added.arguments(t), "--name", "again")...) // the join token was not used
	admin.waitForMachine("again", true)
}

func TestInstallingARefusedAgentWarns(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	m := newMachine(t, "5.4.2")
	m.refuseRestored(admin).stop()

	r := m.nori("", "agent", "install")
	if r.exitCode != 0 {
		t.Errorf("agent install exited with %d: %s", r.exitCode, r.stderr)
	}
	if want := "Warning: "; !strings.Contains(r.stderr, want) {
		t.Errorf("printed %q, want it to say %q", r.stderr, want)
	}
	if want := "nori machine accept web"; !strings.Contains(r.stderr, want) {
		t.Errorf("printed %q, want it to say %q", r.stderr, want)
	}
	admin.nori("", "machine", "accept", "web", "--yes")
	admin.waitLongerForMachine(lettingIn, "web", true)
}
