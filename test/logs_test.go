package test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

// logLine is what nori says about a line of a log.
type logLine struct {
	At        time.Time `json:"at"`
	Stream    string    `json:"stream"`
	Text      string    `json:"text"`
	Base64    []byte    `json:"base64"`
	Continues bool      `json:"continues"`
	Operation string    `json:"operation"`
	Container string    `json:"container"`
}

type logs struct {
	Lines  []logLine `json:"lines"`
	Older  string    `json:"older"`
	Newest string    `json:"newest"`
}

// parseLogs reads the answer of the API to a request for a log.
func parseLogs(t *testing.T, text string) logs {
	t.Helper()
	var l logs
	if err := json.Unmarshal([]byte(text), &l); err != nil {
		t.Fatalf("%q is not a log in JSON: %v", text, err)
	}
	return l
}

func (l logs) texts() []string {
	texts := []string{}
	for _, line := range l.Lines {
		texts = append(texts, line.Text)
	}
	return texts
}

// numbered returns lines that an app writes, each with its number, from the first to
// the last.
func numbered(first, last int) []written {
	var lines []written
	for number := first; number <= last; number++ {
		lines = append(lines, written{text: fmt.Sprint("line ", number)})
	}
	return lines
}

// textOf returns the output of nori app logs for lines that an app wrote.
func textOf(lines []written) string {
	var text strings.Builder
	for _, line := range lines {
		fmt.Fprintln(&text, line.text)
	}
	return text.String()
}

// logsOf returns what nori app logs prints for a person.
func (c *computer) logsOf(args ...string) result {
	c.t.Helper()
	r := c.nori("", append([]string{"app", "logs"}, args...)...)
	if r.exitCode != 0 {
		c.t.Fatalf("app logs exited with %d: %s", r.exitCode, r.stderr)
	}
	return r
}

// startServerWithApp starts a server with the app blog/web on the machine web.
func startServerWithApp(t *testing.T) (s *server, admin, web *computer, created app) {
	t.Helper()
	s, admin, web = startServerWithMachine(t)
	created = admin.createdApp("blog/web")
	return s, admin, web, created
}

func TestLogsShowWhatAnAppWrote(t *testing.T) {
	t.Parallel()
	_, admin, web, created := startServerWithApp(t)
	other := admin.createdApp("blog/db")
	web.appWrites(created.ID, written{text: "listening on 80"}, written{text: "no route", stderr: true}, written{text: ""})
	web.appWrites(other.ID, written{text: "ready for queries"})

	r := admin.logsOf("blog/web")
	if want := "listening on 80\nno route\n\n"; r.stdout != want {
		t.Errorf("app logs printed %q, want %q", r.stdout, want)
	}
	if r.stderr != "" {
		t.Errorf("app logs printed %q besides the log", r.stderr)
	}
}

const saysThatThereAreOlderLines = "Older lines are not shown. For more of them, use --lines\n"

func TestLogsShowTheNewestLines(t *testing.T) {
	t.Parallel()
	_, admin, web, created := startServerWithApp(t)
	web.appWrites(created.ID, numbered(1, 101)...)
	for name, test := range map[string]struct {
		args  []string
		first int
	}{
		"100 without a number":         {nil, 2},
		"as many as a person says":     {[]string{"--lines", "3"}, 99},
		"all of them, if it says more": {[]string{"--lines", "500"}, 1},
		"exactly all of them":          {[]string{"--lines", "101"}, 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := admin.in(t).logsOf(append(test.args, "blog/web")...)
			if want := textOf(numbered(test.first, 101)); r.stdout != want {
				t.Errorf("app logs printed %q, want %q", r.stdout, want)
			}
			want := ""
			if test.first > 1 {
				want = saysThatThereAreOlderLines
			}
			if r.stderr != want {
				t.Errorf("app logs said %q, want %q", r.stderr, want)
			}
		})
	}
}

func TestLogsShowOnlyWhatIsNotTooOld(t *testing.T) {
	t.Parallel()
	_, admin, web, created := startServerWithApp(t)
	web.appWrites(created.ID, written{text: "days ago", age: 50 * time.Hour}, written{text: "hours ago", age: 3 * time.Hour}, written{text: "now"})
	for name, test := range map[string]struct{ since, want string }{
		"of some minutes":   {"10m", "now\n"},
		"of hours":          {"4h30m", "hours ago\nnow\n"},
		"of days":           {"2d", "hours ago\nnow\n"},
		"of more days":      {"3d", "days ago\nhours ago\nnow\n"},
		"after some moment": {time.Now().Add(-time.Hour).Format(time.RFC3339), "now\n"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := admin.in(t).logsOf("blog/web", "--since", test.since)
			if r.stdout != test.want {
				t.Errorf("app logs printed %q, want %q", r.stdout, test.want)
			}
			if r.stderr != "" {
				t.Errorf("app logs said %q, although no other line is new enough", r.stderr)
			}
		})
	}
}

func TestLogsSayThatThereIsNothing(t *testing.T) {
	t.Parallel()
	_, admin, _, _ := startServerWithApp(t)
	r := admin.logsOf("blog/web")
	if r.stdout != "" {
		t.Errorf("app logs printed %q", r.stdout)
	}
	if want := "The app wrote nothing\n"; r.stderr != want {
		t.Errorf("app logs said %q, want %q", r.stderr, want)
	}
}

func TestLogsRefuseAnAgeThatIsNotOne(t *testing.T) {
	t.Parallel()
	c := newComputer(t)
	for _, since := range []string{"", "yesterday", "-10m", "2026-12-23", "10", "1e9d"} {
		t.Run(since, func(t *testing.T) {
			t.Parallel()
			r := c.in(t).nori("", "app", "logs", "blog/web", "--json", "--since", since)
			f := parseFailure(t, r.stderr)
			if want := "invalid-command"; f.Code != want {
				t.Errorf("the code is %q, want %q", f.Code, want)
			}
			if want := "the value of --since is not valid"; !strings.Contains(f.Error, want) {
				t.Errorf("printed %q, want it to say %q", f.Error, want)
			}
		})
	}
}

// Limits of one request to the API.
const (
	mostLines = 1000
	mostText  = 256 << 10 // bytes
)

func TestOneRequestForLogsHasALimitOfLines(t *testing.T) {
	t.Parallel()
	s, admin, web, created := startServerWithApp(t)
	web.appWrites(created.ID, numbered(1, 2*mostLines+1)...)

	const path = "/api/v1/projects/blog/apps/web/logs"
	refused := newTool(t, s).call(http.MethodGet, fmt.Sprintf("%s?lines=%d", path, mostLines+1), "Bearer "+s.token())
	if refused.StatusCode != http.StatusUnprocessableEntity {
		t.Errorf("for one line more than the limit, the server answered %s", refused.Status)
	}
	// The command asks as many times as it needs.
	r := admin.logsOf("blog/web", "--lines", fmt.Sprint(2*mostLines))
	if want := textOf(numbered(2, 2*mostLines+1)); r.stdout != want {
		t.Errorf("app logs printed %d bytes, want the %d of the newest lines", len(r.stdout), len(want))
	}
	if r.stderr != saysThatThereAreOlderLines {
		t.Errorf("app logs said %q, want %q", r.stderr, saysThatThereAreOlderLines)
	}
}

func TestOneRequestForLogsHasALimitOfBytes(t *testing.T) {
	t.Parallel()
	s, admin, web, created := startServerWithApp(t)
	long := make([]written, 100)
	for i := range long {
		long[i].text = strings.Repeat(string(rune('a'+i%26)), 8000)
	}
	web.appWrites(created.ID, long...)

	response := newTool(t, s).call(http.MethodGet, "/api/v1/projects/blog/apps/web/logs?lines=100", "Bearer "+s.token())
	answered := parseLogs(t, readAll(t, response))
	size := len(strings.Join(answered.texts(), ""))
	if size > mostText || size < mostText/2 {
		t.Errorf("the answer has %d bytes of text, want up to %d", size, mostText)
	}
	if answered.Older == "" {
		t.Error("the answer does not say that there are older lines")
	}
	if got := admin.logsOf("blog/web").stdout; got != textOf(long) {
		t.Errorf("app logs printed %d bytes, want every line", len(got))
	}
}

func TestReadIsEnoughForLogs(t *testing.T) {
	t.Parallel()
	s, admin, web, created := startServerWithApp(t)
	web.appWrites(created.ID, written{text: "hello"})
	for name, token := range map[string]string{
		"over the installation": admin.createToken("reader", "read"),
		"over the project":      admin.createProjectToken("client", "read", "blog"),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got, want := signedInWith(t, token, s).logsOf("blog/web").stdout, "hello\n"; got != want {
				t.Errorf("app logs printed %q, want %q", got, want)
			}
		})
	}
}

func TestLogsOfAnAppThatIsNotCoveredLookAsIfItDidNotExist(t *testing.T) {
	t.Parallel()
	s, admin, _, _ := startServerWithApp(t)
	admin.createProject("shop")
	client := signedInWith(t, admin.createProjectToken("client", "admin", "shop"), s)
	start := len(admin.auditLog())

	notCovered := client.nori("", "app", "logs", "blog/web", "--json")
	missing := client.nori("", "app", "logs", "nothing/web", "--json")
	if got, want := parseFailure(t, notCovered.stderr).Code, "project-not-found"; got != want {
		t.Errorf("the code is %q, want %q", got, want)
	}
	if notCovered != missing {
		t.Errorf("an app that is not covered gives %+v, and one that does not exist gives %+v", notCovered, missing)
	}
	checkEntries(t, admin.auditLog()[start:], []entry{
		{User: "admin", AccessTokenName: "client", Action: "read-logs", Target: "blog/web", Result: "denied"},
		{User: "admin", AccessTokenName: "client", Action: "read-logs", Target: "nothing/web", Result: "denied"},
	})
}

func TestLogsOfAMachineThatIsOfflineSaySo(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	web := newMachine(t, "5.4.2")
	agent := web.join(admin, "web")
	admin.createProject("blog")
	web.appWrites(admin.createdApp("blog/web").ID, written{text: "hello"})
	agent.stop()
	admin.waitForMachine("web", false)

	r := admin.nori("", "app", "logs", "blog/web", "--json")
	if r.exitCode != exitOffline {
		t.Errorf("app logs exited with %d, want %d", r.exitCode, exitOffline)
	}
	failed := parseFailure(t, r.stderr)
	if want := "machine-offline"; failed.Code != want {
		t.Errorf("the code is %q, want %q", failed.Code, want)
	}
	if want := "the machine is offline, and only it has the log"; !strings.Contains(failed.Error, want) {
		t.Errorf("app logs said %q, want it to say %q", failed.Error, want)
	}
}

func TestLogsThatTheMachineCannotReadSaySo(t *testing.T) {
	t.Parallel()
	_, admin, web, created := startServerWithApp(t)
	web.appWrites(created.ID, written{text: "hello"})
	web.write(web.systemd().journalLost(), "", 0o600)

	r := admin.nori("", "app", "logs", "blog/web", "--json")
	failed := parseFailure(t, r.stderr)
	if want := "logs-unreadable"; failed.Code != want {
		t.Errorf("the code is %q, want %q", failed.Code, want)
	}
	if want := "nori doctor"; !strings.Contains(failed.Error, want) {
		t.Errorf("app logs said %q, want it to lead to %q", failed.Error, want)
	}
}
