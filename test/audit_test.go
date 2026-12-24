package test

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// entry is what the audit log says about one action.
type entry struct {
	Time            time.Time `json:"time"`
	User            string    `json:"user"`
	AccessTokenName string    `json:"access_token_name"`
	AccessTokenID   int       `json:"access_token_id"`
	Action          string    `json:"action"`
	Target          string    `json:"target"`
	Operation       string    `json:"operation"`
	Relaxed         writtenAs `json:"relaxed"`
	Result          string    `json:"result"`
	Repeats         int       `json:"repeats"`
}

// writtenAs is a value of an answer, as its JSON has it.
type writtenAs string

func (w *writtenAs) UnmarshalJSON(value []byte) error {
	*w = writtenAs(value)
	return nil
}

// auditLog returns the audit log as the person signed in on the computer sees
// it.
func (c *computer) auditLog(args ...string) []entry {
	c.t.Helper()
	r := c.nori("", append([]string{"audit", "list", "--json"}, args...)...)
	if r.exitCode != 0 {
		c.t.Fatalf("audit list exited with %d: %s", r.exitCode, r.stderr)
	}
	var log struct {
		Entries []entry `json:"entries"`
	}
	if err := json.Unmarshal([]byte(r.stdout), &log); err != nil {
		c.t.Fatalf("audit list printed %q: %v", r.stdout, err)
	}
	return log.Entries
}

// checkEntries compares entries, but not when they happened, nor the ID of the
// access token.
func checkEntries(t *testing.T, got, want []entry) {
	t.Helper()
	got = slices.Clone(got)
	for i := range got {
		got[i].Time, got[i].AccessTokenID = time.Time{}, 0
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
		{User: "admin", AccessTokenName: "first", Action: "create-access-token", Target: "assistant", Result: "success"},
		{User: "admin", AccessTokenName: "first", Action: "revoke-access-token", Target: "assistant", Result: "success"},
	})
}

func TestAuditLogSaysWhen(t *testing.T) {
	t.Parallel()
	before := time.Now().Truncate(time.Second)
	_, admin := startServerAndSignIn(t)
	admin.createToken("assistant", "read")
	after := time.Now()

	for _, e := range admin.auditLog() {
		if e.Time.Before(before) {
			t.Errorf("%s of %s happened at %v, before the test began at %v", e.Action, e.Target, e.Time, before)
		}
		if e.Time.After(after) {
			t.Errorf("%s of %s happened at %v, after the test ended at %v", e.Action, e.Target, e.Time, after)
		}
	}
}

func TestAuditListPrintsOneEntryPerLine(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	admin.createToken("assistant", "read")
	admin.nori("", "token", "revoke", "assistant")

	r := admin.nori("", "audit", "list")
	lines := strings.Split(strings.TrimSuffix(r.stdout, "\n"), "\n")
	want := []string{
		`^TIME +USER +ACCESS TOKEN +TOKEN ID +COVERS +ACTION +TARGET +RESULT$`,
		`^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ +- +- +- +- +create-access-token +first \(covers the whole installation\) +success$`,
		`^\S+ +admin +first +1 +the whole installation +create-access-token +assistant \(covers the whole installation\) +success$`,
		`^\S+ +admin +first +1 +the whole installation +revoke-access-token +assistant +success$`,
	}
	if len(lines) != len(want) {
		t.Fatalf("audit list printed %d lines, want %d:\n%s%s", len(lines), len(want), r.stdout, r.stderr)
	}
	for i, pattern := range want {
		if !regexp.MustCompile(pattern).MatchString(lines[i]) {
			t.Errorf("line %d of audit list is %q, want it to match %s", i+1, lines[i], pattern)
		}
	}
}

func TestAuditLogShowsRefusedAttempts(t *testing.T) {
	t.Parallel()
	s, admin := startServerAndSignIn(t)
	assistant := newComputer(t)
	assistant.signInWith(admin.createToken("assistant", "read"), s)
	start := len(admin.auditLog())

	assistant.nori("", "token", "create", "mine")
	assistant.nori("", "token", "revoke", "first")
	assistant.nori("", "token", "list")
	assistant.nori("", "audit", "list")

	newComputer(t).nori(otherToken(s.token()), "login", s.address)

	leaked := admin.createToken("leaked", "admin")
	admin.nori("", "token", "revoke", "leaked")
	newComputer(t).nori(leaked, "login", s.address)

	checkEntries(t, admin.auditLog()[start:], []entry{
		{User: "admin", AccessTokenName: "assistant", Action: "create-access-token", Target: "mine", Result: "denied"},
		{User: "admin", AccessTokenName: "assistant", Action: "revoke-access-token", Target: "first", Result: "denied"},
		{User: "admin", AccessTokenName: "assistant", Action: "list-access-tokens", Result: "denied"},
		{User: "admin", AccessTokenName: "assistant", Action: "list-audit-log", Result: "denied"},
		{Action: "authenticate", Result: "denied"},
		{User: "admin", AccessTokenName: "first", Action: "create-access-token", Target: "leaked", Result: "success"},
		{User: "admin", AccessTokenName: "first", Action: "revoke-access-token", Target: "leaked", Result: "success"},
		{User: "admin", AccessTokenName: "leaked", Action: "authenticate", Result: "denied"},
	})
}

func TestAuditLogShowsRefusalsToChangeAccessTokens(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		command []string
		want    entry
	}{
		"for the last one with admin permission": {
			[]string{"token", "revoke", "first"}, entry{Action: "revoke-access-token", Target: "first"},
		},
		"for a name that is taken": {
			[]string{"token", "create", "first"}, entry{Action: "create-access-token", Target: "first"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin := startServerAndSignIn(t)
			start := len(admin.auditLog())
			admin.nori("", test.command...)

			test.want.User, test.want.AccessTokenName, test.want.Result = "admin", "first", "denied"
			checkEntries(t, admin.auditLog()[start:], []entry{test.want})
		})
	}
}

func TestStrangersDoNotFillTheAuditLog(t *testing.T) {
	t.Parallel()
	admin, data := newComputer(t), t.TempDir()
	s := admin.startServer("--data", data, "--listen", ownAddress())
	admin.signIn(s)
	start := len(admin.auditLog())
	const attempts = 3000
	stranger := newTool(t, s)
	for range attempts {
		stranger.call(http.MethodGet, "/api/v1/whoami", "").Body.Close()
	}

	first := entry{Action: "authenticate", Result: "denied"}
	checkEntries(t, admin.auditLog()[start:], []entry{first})
	s.stop()
	admin.startServer("--data", data, "--listen", s.address)
	counted := first
	counted.Repeats = attempts - 1
	checkEntries(t, admin.auditLog()[start:], []entry{first, counted})

	last := regexp.MustCompile(`\n\S+ +- +- +- +- +authenticate +- +denied 2999 more times within an hour\n$`)
	if r := admin.nori("", "audit", "list"); !last.MatchString(r.stdout) {
		t.Errorf("audit list printed\n%s\nwant it to end with %s", r.stdout, last)
	}
}

func TestAuditLogTellsAccessTokensWithTheSameNameApart(t *testing.T) {
	t.Parallel()
	s, admin := startServerAndSignIn(t)
	start := len(admin.auditLog())
	use := func() (id int) {
		assistant := newComputer(t)
		assistant.signInWith(admin.createToken("assistant", "read"), s)
		assistant.nori("", "audit", "list") // it is denied, which leaves an entry
		return admin.accessTokenID("assistant")
	}
	before := use()
	admin.nori("", "token", "revoke", "assistant")
	after := use()

	if before == after {
		t.Errorf("both access tokens have the ID %d", before)
	}
	var got []int
	for _, e := range admin.auditLog()[start:] {
		if e.AccessTokenName == "assistant" {
			got = append(got, e.AccessTokenID)
		}
	}
	if want := []int{before, after}; !slices.Equal(got, want) {
		t.Errorf("the audit log has the IDs %v, want %v", got, want)
	}
}

// accessTokenID returns the ID that the list of access tokens has for a name.
func (c *computer) accessTokenID(name string) int {
	c.t.Helper()
	r := c.nori("", "token", "list", "--json")
	var list struct {
		AccessTokens []struct {
			ID   int    `json:"id"`
			Name string `json:"name"`
		} `json:"access_tokens"`
	}
	if err := json.Unmarshal([]byte(r.stdout), &list); err != nil {
		c.t.Fatalf("token list printed %q: %v", r.stdout, err)
	}
	for _, token := range list.AccessTokens {
		if token.Name == name {
			return token.ID
		}
	}
	c.t.Fatalf("token list does not have %s: %s", name, r.stdout)
	return 0
}

// startServerWithEntries starts a server whose audit log ends with this many
// entries, of which each has its number as its target, from 1 on. It returns the
// computer of whoever can read them.
func startServerWithEntries(t *testing.T, entries int) *computer {
	t.Helper()
	admin, data := newComputer(t), t.TempDir()
	s := admin.startServer("--data", data, "--listen", ownAddress())
	admin.signIn(s)
	s.stop()
	changeData(t, data, `WITH RECURSIVE numbers (n) AS (SELECT 1 UNION ALL SELECT n + 1 FROM numbers WHERE n < ?)
		INSERT INTO audit_log (time, user_name, access_token_name, access_token_id, access_token_scope, action, target, granted_scope, operation_id, result, repeats)
			SELECT unixepoch(), '', '', 0, '', 'authenticate', n, '', '', 'denied', 0 FROM numbers`, entries)
	admin.startServer("--data", data, "--listen", s.address)
	return admin
}

// checkNumbered checks that entries have the numbers from first to last.
func checkNumbered(t *testing.T, entries []entry, first, last int) {
	t.Helper()
	if want := last - first + 1; len(entries) != want {
		t.Fatalf("got %d entries, want %d", len(entries), want)
	}
	for i := range entries {
		if want := strconv.Itoa(first + i); entries[i].Target != want {
			t.Fatalf("entry %d is %s, want %s", i, entries[i].Target, want)
		}
	}
}

func TestAuditListReadsAsManyEntriesAsItIsAskedFor(t *testing.T) {
	t.Parallel()
	admin := startServerWithEntries(t, 5100)
	for _, limit := range []int{999, 1000, 1001, 5000} {
		t.Run(strconv.Itoa(limit), func(t *testing.T) {
			t.Parallel()
			checkNumbered(t, admin.in(t).auditLog("--limit", strconv.Itoa(limit)), 5100-limit+1, 5100)
		})
	}
}

func TestAuditListEndsWithTheFirstEntry(t *testing.T) {
	t.Parallel()
	admin := startServerWithEntries(t, 2000)

	log := admin.auditLog("--limit", "1000000")
	if first := log[0]; first.Target != "first" {
		t.Errorf("the oldest entry is %+v, want the one of the first access token", first)
	}
	checkNumbered(t, log[1:], 1, 2000)
}

// auditPage is what the API answers to whoever reads the audit log.
type auditPage struct {
	Entries []entry `json:"entries"`
	Older   int     `json:"older"`
}

func (tool *tool) auditPage(query string) auditPage {
	tool.t.Helper()
	response := tool.call(http.MethodGet, "/api/v1/audit-log?"+query, "Bearer "+tool.server.token())
	if response.StatusCode != http.StatusOK {
		tool.t.Fatalf("the server answered %s to %s", response.Status, query)
	}
	var page auditPage
	if err := json.NewDecoder(response.Body).Decode(&page); err != nil {
		tool.t.Fatal(err)
	}
	return page
}

func TestAPIGivesTheWholeAuditLogInPages(t *testing.T) {
	t.Parallel()
	s := newComputer(t).startServer()
	tool := newTool(t, s)
	for range 5 { // with the one of the first access token, both pages are full
		tool.call(http.MethodDelete, "/api/v1/access-tokens/first", "Bearer "+s.token())
	}
	want := tool.auditPage("limit=1000").Entries

	newest := tool.auditPage("limit=3")
	oldest := tool.auditPage(fmt.Sprintf("limit=3&before=%d", newest.Older))
	if got := slices.Concat(oldest.Entries, newest.Entries); !slices.Equal(got, want) {
		t.Errorf("the pages have:\n%+v\nwant:\n%+v", got, want)
	}
	if oldest.Older != 0 {
		t.Errorf("the page with the first entry says that there are older ones, before %d", oldest.Older)
	}
}

func TestAPIRefusesAPageOfTheAuditLogThatIsTooLong(t *testing.T) {
	t.Parallel()
	s := newComputer(t).startServer()

	response := newTool(t, s).call(http.MethodGet, "/api/v1/audit-log?limit=1001", "Bearer "+s.token())
	if response.StatusCode != http.StatusUnprocessableEntity {
		t.Errorf("the server answered %s", response.Status)
	}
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

func TestNoCommandEditsTheAuditLog(t *testing.T) {
	t.Parallel()
	for _, command := range []string{"delete", "edit", "clear"} {
		t.Run(command, func(t *testing.T) {
			t.Parallel()
			r := newComputer(t).nori("", "audit", command)
			if !strings.Contains(r.stderr, "unknown command") {
				t.Errorf("audit %s exited with %d and printed %q", command, r.exitCode, r.stderr)
			}
		})
	}
}

func TestAPIOffersOnlyToReadTheAuditLog(t *testing.T) {
	t.Parallel()
	s := newComputer(t).startServer()

	found := 0
	for path, operations := range newTool(t, s).openAPIDocument("Bearer " + s.token()).Paths {
		if !strings.Contains(path, "audit") {
			continue
		}
		found++
		if methods := slices.Sorted(maps.Keys(operations)); !slices.Equal(methods, []string{"get"}) {
			t.Errorf("the API offers %v on %s", methods, path)
		}
	}
	if found == 0 {
		t.Error("the API describes no path for the audit log")
	}
}

func TestAPIRefusesToChangeTheAuditLog(t *testing.T) {
	t.Parallel()
	s := newComputer(t).startServer()

	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		t.Run(method, func(t *testing.T) {
			t.Parallel()
			response := newTool(t, s).call(method, "/api/v1/audit-log", "Bearer "+s.token())
			if response.StatusCode != http.StatusMethodNotAllowed {
				t.Errorf("the API answered %s", response.Status)
			}
		})
	}
}

func TestAuditLogKeepsEveryEntry(t *testing.T) {
	t.Parallel()
	data := t.TempDir()
	admin := newComputer(t)
	s := admin.startServer("--data", data, "--listen", ownAddress())
	admin.signIn(s)
	assistant := newComputer(t)
	assistant.signInWith(admin.createToken("assistant", "read"), s)
	assistant.nori("", "token", "revoke", "first")
	before := admin.auditLog()

	admin.nori("", "token", "revoke", "assistant")
	s.stop()
	admin.startServer("--data", data, "--listen", s.address)

	after := admin.auditLog()
	if len(after) < len(before) {
		t.Fatalf("the audit log lost entries: it had\n%+v\nand has\n%+v", before, after)
	}
	if !slices.Equal(after[:len(before)], before) {
		t.Errorf("the audit log changed from:\n%+v\nto:\n%+v", before, after[:len(before)])
	}
}

func TestAuditLogListsTheNewestEntries(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	for _, name := range []string{"one", "two", "three"} {
		admin.createToken(name, "read")
	}

	checkEntries(t, admin.auditLog("--limit", "2"), []entry{
		{User: "admin", AccessTokenName: "first", Action: "create-access-token", Target: "two", Result: "success"},
		{User: "admin", AccessTokenName: "first", Action: "create-access-token", Target: "three", Result: "success"},
	})
}

func TestAuditLogRefusesALimitBelowOne(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)

	r := admin.nori("", "audit", "list", "--limit", "0")
	if r.exitCode != 1 {
		t.Errorf("audit list --limit 0 exited with %d, want 1", r.exitCode)
	}
	if !strings.Contains(r.stderr, "limit") {
		t.Errorf("audit list --limit 0 printed %q, want it to mention the limit", r.stderr)
	}
}

func TestAuditLogCannotTakeControlOfTheTerminal(t *testing.T) {
	t.Parallel()
	s, admin := startServerAndSignIn(t)
	assistant := admin.createToken("assistant", "read")

	// The audit log names what a denied attempt was about. The command line
	// refuses such a name itself, so this calls the server as another tool
	// would.
	const clearScreen = "%1B%5B2J"
	response := newTool(t, s).call(http.MethodDelete, "/api/v1/access-tokens/x"+clearScreen, "Bearer "+assistant)
	if response.StatusCode != http.StatusUnprocessableEntity {
		t.Errorf("the server answered %s to a name that clears the screen", response.Status)
	}

	r := admin.nori("", "audit", "list")
	if r.exitCode != 0 {
		t.Fatalf("audit list exited with %d: %s", r.exitCode, r.stderr)
	}
	if strings.Contains(r.stdout, "\x1b") {
		t.Errorf("audit list shows a control character:\n%q", r.stdout)
	}
}
