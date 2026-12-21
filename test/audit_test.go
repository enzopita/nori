package test

import (
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

// entry is what the audit log says about one action.
type entry struct {
	Time        time.Time `json:"time"`
	User        string    `json:"user"`
	AccessToken string    `json:"access_token_name"`
	Action      string    `json:"action"`
	Target      string    `json:"target"`
	Result      string    `json:"result"`
}

// auditLog returns the audit log as the person signed in on the computer sees
// it.
func (c *computer) auditLog(args ...string) []entry {
	c.t.Helper()
	r := c.nori("", append([]string{"audit", "list", "--json"}, args...)...)
	var log struct{ Entries []entry }
	if err := json.Unmarshal([]byte(r.stdout), &log); r.exitCode != 0 || err != nil {
		c.t.Fatalf("audit list exited with %d and printed %q: %v\n%s", r.exitCode, r.stdout, err, r.stderr)
	}
	for _, e := range log.Entries {
		if time.Since(e.Time) > time.Minute || time.Until(e.Time) > time.Second {
			c.t.Errorf("entry %+v happened at %v, not now", e, e.Time)
		}
	}
	return log.Entries
}

// checkEntries compares entries, but not when they happened.
func checkEntries(t *testing.T, got, want []entry) {
	t.Helper()
	got = slices.Clone(got)
	for i := range got {
		got[i].Time = time.Time{}
	}
	if !slices.Equal(got, want) {
		t.Errorf("the audit log has:\n%+v\nwant:\n%+v", got, want)
	}
}

func TestAuditLogShowsWhoChangedWhat(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	admin.createToken("assistant", "read")
	admin.nori("", "token", "revoke", "assistant")

	checkEntries(t, admin.auditLog(), []entry{
		{Action: "create-access-token", Target: "first", Result: "success"},
		{User: "admin", AccessToken: "first", Action: "create-access-token", Target: "assistant", Result: "success"},
		{User: "admin", AccessToken: "first", Action: "revoke-access-token", Target: "assistant", Result: "success"},
	})

	r := admin.nori("", "audit", "list")
	lines := strings.Split(strings.TrimSuffix(r.stdout, "\n"), "\n")
	if r.exitCode != 0 || len(lines) != 4 ||
		!regexpMatch(`^TIME +USER +ACCESS TOKEN +ACTION +TARGET +RESULT$`, lines[0]) ||
		!regexpMatch(`^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ +- +- +create-access-token +first +success$`, lines[1]) ||
		!regexpMatch(`^\S+ +admin +first +revoke-access-token +assistant +success$`, lines[3]) {
		t.Errorf("audit list exited with %d and printed:\n%s%s", r.exitCode, r.stdout, r.stderr)
	}
}

func TestAuditLogShowsRefusedAttempts(t *testing.T) {
	t.Parallel()
	s, admin := startServerAndSignIn(t)
	assistant := newComputer(t)
	assistant.signInWith(admin.createToken("assistant", "read"), s)
	assistant.nori("", "token", "create", "mine")
	assistant.nori("", "token", "revoke", "first")
	assistant.nori("", "token", "list")
	assistant.nori("", "audit", "list")

	token := s.token()
	newComputer(t).nori(token[:len(token)-4]+"AAAA", "login", s.address)

	leaked := admin.createToken("leaked", "admin")
	admin.nori("", "token", "revoke", "leaked")
	newComputer(t).nori(leaked, "login", s.address)

	log := admin.auditLog()
	checkEntries(t, log[2:], []entry{
		{User: "admin", AccessToken: "assistant", Action: "create-access-token", Target: "mine", Result: "denied"},
		{User: "admin", AccessToken: "assistant", Action: "revoke-access-token", Target: "first", Result: "denied"},
		{User: "admin", AccessToken: "assistant", Action: "list-access-tokens", Result: "denied"},
		{User: "admin", AccessToken: "assistant", Action: "list-audit-log", Result: "denied"},
		{Action: "authenticate", Result: "denied"},
		{User: "admin", AccessToken: "first", Action: "create-access-token", Target: "leaked", Result: "success"},
		{User: "admin", AccessToken: "first", Action: "revoke-access-token", Target: "leaked", Result: "success"},
		{User: "admin", AccessToken: "leaked", Action: "authenticate", Result: "denied"},
	})
}

func TestAuditLogShowsThatTheServerListenedOnAPublicAddress(t *testing.T) {
	t.Parallel()
	c := newComputer(t)
	data := t.TempDir()
	public := c.startServerInNetwork(nil, "--listen", "0.0.0.0:6674", "--data", data)
	public.stop()
	private := c.startServer("--data", data)
	c.signInWith(public.token(), private)

	checkEntries(t, c.auditLog(), []entry{
		{Action: "listen-on-public-address", Target: "0.0.0.0:6674", Result: "success"},
		{Action: "create-access-token", Target: "first", Result: "success"},
	})
}

func TestNoCommandOrOperationEditsOrDeletesAnEntry(t *testing.T) {
	t.Parallel()
	data := t.TempDir()
	admin := newComputer(t)
	s := admin.startServer("--data", data)
	admin.signIn(s)
	assistant := newComputer(t)
	assistant.signInWith(admin.createToken("assistant", "read"), s)
	assistant.nori("", "token", "revoke", "first")
	before := admin.auditLog()

	for _, command := range []string{"delete", "edit", "clear"} {
		if r := admin.nori("", "audit", command); r.exitCode == 0 {
			t.Errorf("audit %s exited with 0:\n%s", command, r.stdout)
		}
	}
	tool := newTool(t, s)
	for path, operations := range tool.openAPIDocument("Bearer " + s.token()).Paths {
		if strings.Contains(path, "audit") && (len(operations) != 1 || operations["get"] == nil) {
			t.Errorf("the API offers %s on %s", slices.Collect(maps.Keys(operations)), path)
		}
	}
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		if response := tool.call(method, "/api/v1/audit-log", "Bearer "+s.token()); response.StatusCode != http.StatusMethodNotAllowed {
			t.Errorf("%s on the audit log answered %s", method, response.Status)
		}
	}
	admin.nori("", "token", "revoke", "assistant")
	s.stop()
	admin.startServer("--data", data, "--listen", s.address)

	if after := admin.auditLog(); len(after) < len(before) || !slices.Equal(after[:len(before)], before) {
		t.Errorf("the audit log changed from:\n%+v\nto:\n%+v", before, after)
	}
}

func TestAuditLogListsTheNewestEntries(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	for _, name := range []string{"one", "two", "three"} {
		admin.createToken(name, "read")
	}

	checkEntries(t, admin.auditLog("--limit", "2"), []entry{
		{User: "admin", AccessToken: "first", Action: "create-access-token", Target: "two", Result: "success"},
		{User: "admin", AccessToken: "first", Action: "create-access-token", Target: "three", Result: "success"},
	})
	if r := admin.nori("", "audit", "list", "--limit", "0"); r.exitCode != 1 || !strings.Contains(r.stderr, "limit") {
		t.Errorf("audit list --limit 0 exited with %d: %s", r.exitCode, r.stderr)
	}
}

func TestAuditLogCannotTakeControlOfTheTerminal(t *testing.T) {
	t.Parallel()
	s, admin := startServerAndSignIn(t)
	assistant := newComputer(t)
	assistant.signInWith(admin.createToken("assistant", "read"), s)

	const clearScreen = "\x1b[2J"
	assistant.nori("", "token", "revoke", "x"+clearScreen)

	if r := admin.nori("", "audit", "list"); strings.Contains(r.stdout, "\x1b") {
		t.Errorf("audit list shows a control character:\n%q", r.stdout)
	}
}
