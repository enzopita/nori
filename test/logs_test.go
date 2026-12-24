package test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/enzopita/nori/test/hostile"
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

// logOfOperation runs the command that nori operation show gives for the log of an
// operation, and returns what it prints.
func (c *computer) logOfOperation(id string) string {
	c.t.Helper()
	shown := c.nori("", "operation", "show", id).stdout
	_, command, found := strings.Cut(shown, "\nLog:     nori app logs ")
	if !found {
		c.t.Fatalf("operation show printed %q, want a command that shows the log", shown)
	}
	command, _, _ = strings.Cut(command, "\n")
	return c.logsOf(strings.Fields(command)...).stdout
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
	// Each case waits for the tests that wait already, so "now" can be many minutes ago.
	for name, test := range map[string]struct{ since, want string }{
		"of minutes":        {"90m", "now\n"},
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
	if size > mostText {
		t.Errorf("the answer has %d bytes of text, want at most %d", size, mostText)
	}
	if size < mostText/2 {
		t.Errorf("the answer has %d bytes of text, want at least %d", size, mostText/2)
	}
	if answered.Older == "" {
		t.Error("the answer does not say that there are older lines")
	}
	if got := admin.logsOf("blog/web").stdout; got != textOf(long) {
		t.Errorf("app logs printed %d bytes, want every line", len(got))
	}
}

// Anybody with the user of an app on the machine can write to its journal.
func TestEntryThatNoAppWroteHidesNoLine(t *testing.T) {
	t.Parallel()
	_, admin, web, created := startServerWithApp(t)
	web.appWrites(created.ID, numbered(1, 5)...)
	web.appWrites(created.ID, slices.Repeat([]written{{text: "strange", container: "none"}}, 4)...)

	r := admin.logsOf("blog/web", "--lines", "3")
	if want := textOf(numbered(3, 5)); r.stdout != want {
		t.Errorf("app logs printed %q, want %q", r.stdout, want)
	}
	if r.stderr != saysThatThereAreOlderLines {
		t.Errorf("app logs said %q, want %q", r.stderr, saysThatThereAreOlderLines)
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

func TestLogsCannotControlTheTerminal(t *testing.T) {
	t.Parallel()
	_, admin, web, created := startServerWithApp(t)
	shown := map[string]string{
		"\x1b[31mred\x1b[0m and \x1b[1;38;5;12mblue\x1b[m": "red and blue",
		"\x1b[2J\x1b[Hnothing before":                      "\uFFFD[2J\uFFFD[Hnothing before",
		"\x1b]0;title\x07":                                 "\uFFFD]0;title\uFFFD",
		"\x1b]52;c;cm0gLXJm\x1b\\":                         "\uFFFD]52;c;cm0gLXJm\uFFFD\\",
		"\u009b31mred":                                     "\uFFFD31mred",
		"10%\r20%":                                         "10%\uFFFD20%",
		"a line of Windows\r":                              "a line of Windows",
		"a\tb":                                             "a\tb",
		"gone\b\b\b\b":                                     "gone\uFFFD\uFFFD\uFFFD\uFFFD",
		"nul\x00 and delete\x7f":                           "nul\uFFFD and delete\uFFFD",
		"\u202etxt.exe":                                    "\uFFFDtxt.exe",
		"two\u2028lines":                                   "two\uFFFDlines",
		"bytes \xff\xfe":                                   "bytes \uFFFD\uFFFD",
		"não há 日本語 e\u0301 👩\u200d🚀":                      "não há 日本語 e\u0301 👩\u200d🚀",
	}
	var lines []written
	var want strings.Builder
	for text, line := range shown {
		lines = append(lines, written{text: text})
		fmt.Fprintln(&want, line)
	}
	web.appWrites(created.ID, lines...)

	if got := admin.logsOf("blog/web").stdout; got != want.String() {
		t.Errorf("app logs printed %q, want %q", got, want.String())
	}
}

// The package json leaves DEL, the controls of C1 and what turns the text around as they are.
func TestLogsInJSONCannotControlTheTerminal(t *testing.T) {
	t.Parallel()
	_, admin, web, created := startServerWithApp(t)
	const text = "\x1b[2J \x7f \u0085 \u009b31m \u202e \u2028 end"
	web.appWrites(created.ID, written{text: text})
	following := admin.followsLogs("--json")
	waitUntil(t, "the line is there", func() bool { return strings.HasSuffix(following.stdout.String(), "\n") })

	for name, printed := range map[string]string{
		"at once":       admin.logsOf("blog/web", "--json").stdout,
		"with --follow": following.stdout.String(),
	} {
		if i := strings.IndexFunc(strings.TrimSuffix(printed, "\n"), func(r rune) bool { return !unicode.IsPrint(r) }); i >= 0 {
			t.Errorf("%s, nori printed a character that is not printable: %q", name, printed[i:])
		}
	}
	var line logLine
	if err := json.Unmarshal([]byte(following.stdout.String()), &line); err != nil {
		t.Fatal(err)
	}
	if line.Text != text {
		t.Errorf("with --follow, the line is %q, want exactly %q", line.Text, text)
	}
}

func TestLogsInJSONAreExactlyWhatTheAppWrote(t *testing.T) {
	t.Parallel()
	_, admin, web, created := startServerWithApp(t)
	texts := []string{
		"", " ", "hello", "\x1b[31mred\x1b[0m\r", "nul\x00\x7f\b", "\u202etxt.exe\u2028", `"quotes" and \ and <tags> & more`,
		"bytes \xff\xfe in the middle", "\xe6\x97", "a = b", "não há 日本語",
	}
	var lines []written
	for _, text := range texts {
		lines = append(lines, written{text: text})
	}
	web.appWrites(created.ID, lines...)

	got := readJSON[logs](admin, "app", "logs", "blog/web").Lines
	if len(got) != len(texts) {
		t.Fatalf("app logs answered %d lines, want %d", len(got), len(texts))
	}
	for i, line := range got {
		exact := line.Text
		if line.Base64 != nil {
			exact = string(line.Base64)
		}
		if exact != texts[i] {
			t.Errorf("line %d is %q, want %q", i+1, exact, texts[i])
		}
	}
}

func TestLogsInJSONSayWhereEachLineComesFrom(t *testing.T) {
	t.Parallel()
	_, admin, web, created := startServerWithApp(t)
	const first, second = "aaaaaaaaaaaa", "bbbbbbbbbbbb"
	web.appWrites(created.ID, written{text: "started", container: first, age: time.Hour}, written{text: "failed", stderr: true, unfinished: true, container: first},
		written{text: "started again", container: second})

	got := readJSON[logs](admin, "app", "logs", "blog/web").Lines
	if len(got) != 3 {
		t.Fatalf("app logs answered %+v, want 3 lines", got)
	}
	age := time.Since(got[0].At)
	if age < time.Hour {
		t.Errorf("the first line is from %s ago, want at least %s", age, time.Hour)
	}
	if age > time.Hour+patience {
		t.Errorf("the first line is from %s ago, want at most %s", age, time.Hour+patience)
	}
	for i := range got {
		got[i].At = time.Time{}
	}
	operation := created.Revision.Operation
	want := []logLine{
		{Stream: "stdout", Text: "started", Operation: operation, Container: first},
		{Stream: "stderr", Text: "failed", Operation: operation, Container: first, Continues: true},
		{Stream: "stdout", Text: "started again", Operation: operation, Container: second},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("app logs answered %+v, want %+v", got, want)
	}
}

// A machine divides a long line, anywhere in it.
func TestLogsShowALongLineAsOne(t *testing.T) {
	t.Parallel()
	const first, second = "aaaaaaaaaaaa", "bbbbbbbbbbbb"
	for name, test := range map[string]struct {
		written []written
		want    string
	}{
		"in parts": {
			[]written{{text: "one, ", unfinished: true}, {text: "two, ", unfinished: true}, {text: "three"}, {text: "next"}}, "one, two, three\nnext\n",
		},
		"in the middle of a character": {
			[]written{{text: "a\xe6\x97", unfinished: true}, {text: "\xa5b"}}, "a日b\n",
		},
		"that an app never ended": {
			[]written{{text: "out of memo\xe6\x97", unfinished: true, container: first}, {text: "hello", container: second}}, "out of memo\uFFFD\uFFFD\nhello\n",
		},
		"that a line of the other stream divides": {
			[]written{{text: "1, ", unfinished: true}, {text: "error", stderr: true}, {text: "2"}}, "1, \nerror\n2\n",
		},
		"that is the last one": {
			[]written{{text: "Password: ", unfinished: true}}, "Password: \n",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin, web, created := startServerWithApp(t)
			web.appWrites(created.ID, test.written...)
			if got := admin.logsOf("blog/web").stdout; got != test.want {
				t.Errorf("app logs printed %q, want %q", got, test.want)
			}
		})
	}
}

func TestLogsOfOneRevisionAreReadApart(t *testing.T) {
	t.Parallel()
	_, admin, web, created := startServerWithApp(t)
	const another = "bbbbbbbbbbbb"
	web.appWrites(created.ID, written{text: "of the first"}, written{text: "of another", operation: another}, written{text: "of the first again"})

	const want = "of the first\nof the first again\n"
	if got := admin.logsOf("blog/web", "--revision", "1").stdout; got != want {
		t.Errorf("with the revision, app logs printed %q, want %q", got, want)
	}
	if got := admin.logsOf("blog/web", "--operation", created.Revision.Operation).stdout; got != want {
		t.Errorf("with the operation, app logs printed %q, want %q", got, want)
	}
	if got, want := admin.logsOf("blog/web").stdout, "of the first\nof another\nof the first again\n"; got != want {
		t.Errorf("without either, app logs printed %q, want %q", got, want)
	}
}

func TestEachLineIsOfTheRevisionThatWroteIt(t *testing.T) { //nolint:tparallel // as below
	t.Parallel()
	_, admin, web, created := startServerWithApp(t)
	web.appWrites(created.ID, written{text: "of the first"})
	admin.changed("change", "blog/web", "--variable", "A=1")
	web.appWrites(created.ID, written{text: "of the second"})
	web.failsToRunAppsWith("BAD=1")
	undone := admin.change("change", "blog/web", "--variable", "BAD=1")
	web.appWrites(created.ID, written{text: "after going back"})

	for revision, want := range map[string]string{"1": "of the first\n", "2": "of the second\nafter going back\n"} { //nolint:paralleltest // the cases share a server
		t.Run("the revision "+revision, func(t *testing.T) {
			admin := admin.in(t)
			if got := admin.logsOf("blog/web", "--revision", revision).stdout; got != want {
				t.Errorf("app logs printed %q, want %q", got, want)
			}
		})
	}
	operation := admin.auditLog("--limit", "1")[0].Operation
	if want := "To see what the app wrote: nori app logs blog/web --operation " + operation + "\n"; !strings.HasSuffix(undone.stderr, want) {
		t.Errorf("app change said %q, want %q at the end", undone.stderr, want)
	}
}

func TestLogsNeedARevisionOfTheApp(t *testing.T) {
	t.Parallel()
	_, admin, _, _ := startServerWithApp(t)
	other := admin.createdApp("blog/db")
	admin.changed("restart", "blog/web")
	restart := admin.auditLog("--limit", "1")[0].Operation
	for name, test := range map[string]struct {
		args []string
		code string
	}{
		"that exists":             {[]string{"--revision", "2"}, "revision-not-found"},
		"that is a number":        {[]string{"--revision", "one"}, "invalid-command"},
		"from 1 on":               {[]string{"--revision", "0"}, "invalid-request"},
		"or an operation of it":   {[]string{"--operation", other.Revision.Operation}, "operation-not-found"},
		"or one that gave it one": {[]string{"--operation", restart}, "invalid-request"},
		"or one that is an ID":    {[]string{"--operation", "../x"}, "invalid-request"},
		"and not both":            {[]string{"--revision", "1", "--operation", other.Revision.Operation}, "invalid-command"},
		"or one that is not none": {[]string{"--operation", ""}, "invalid-request"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := admin.in(t).nori("", append([]string{"app", "logs", "blog/web", "--json"}, test.args...)...)
			if got := parseFailure(t, r.stderr).Code; got != test.code {
				t.Errorf("the code is %q, want %q", got, test.code)
			}
		})
	}
}

// failedCreation creates an app that ends at once, and returns the operation.
func failedCreation(t *testing.T, admin, web *computer) (result, appOperation) {
	t.Helper()
	web.failsToRunApps()
	r := admin.createApp("blog/web", "--image", "nginx:1.29")
	return r, admin.operation(admin.auditLog("--limit", "1")[0].Operation)
}

func TestFailedCreationLeadsToItsLog(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	r, failed := failedCreation(t, admin, web)
	web.appWrites(failed.AppID, written{text: "no such file: config.yml", stderr: true})

	if logs := "nori app logs blog/web --operation " + failed.ID; !strings.Contains(r.stderr, logs) {
		t.Errorf("app create said %q, want it to lead to %q", r.stderr, logs)
	}
	if got, want := admin.logOfOperation(failed.ID), "no such file: config.yml\n"; got != want {
		t.Errorf("the log of the operation is %q, want %q", got, want)
	}
}

func TestUndoneChangeLeadsToItsLog(t *testing.T) {
	t.Parallel()
	_, admin, web, created := startServerWithApp(t)
	web.appWrites(created.ID, written{text: "before"})
	web.failsToRunAppsWith("BAD=1")
	admin.change("change", "blog/web", "--variable", "BAD=1")
	undone := admin.operation(admin.auditLog("--limit", "1")[0].Operation)
	web.appWrites(created.ID, written{text: "no such file: config.yml", stderr: true, operation: undone.ID}, written{text: "after"})

	if undone.Result != "undone" {
		t.Fatalf("the operation is %+v, want it undone", undone)
	}
	if got, want := admin.logOfOperation(undone.ID), "no such file: config.yml\n"; got != want {
		t.Errorf("the log of the operation is %q, want %q", got, want)
	}
	if got, want := admin.logsOf("blog/web", "--revision", "1").stdout, "before\nafter\n"; got != want {
		t.Errorf("the log of the revision is %q, want %q", got, want)
	}
}

// Starting an app again keeps its configuration, and so the mark of its lines. An
// operation that does so has to lead to a log that has them.
func TestStartingAgainLeadsToTheWholeLog(t *testing.T) {
	t.Parallel()
	_, admin, web, created := startServerWithApp(t)
	const command = "nori app logs blog/web"
	leadsToLog := func(action string) {
		t.Helper()
		shown := admin.nori("", "operation", "show", admin.auditLog("--limit", "1")[0].Operation).stdout
		if want := "Log:     " + command + "\n"; !strings.Contains(shown, want) {
			t.Errorf("after app %s, operation show printed %q, want it to have %q", action, shown, want)
		}
	}
	admin.changed("restart", "blog/web")
	leadsToLog("restart")
	admin.changed("stop", "blog/web")
	web.failsToRunApps()
	r := admin.change("start", "blog/web")
	if want := "To see what the app wrote: " + command + "\n"; !strings.HasSuffix(r.stderr, want) {
		t.Errorf("app start said %q, want %q at the end", r.stderr, want)
	}
	leadsToLog("start")

	web.appWrites(created.ID, written{text: "no such file: config.yml", stderr: true})
	got := parseLogs(t, admin.logsOf("blog/web", "--json").stdout)
	if len(got.Lines) != 1 {
		t.Fatalf("the log has %+v, want one line", got.Lines)
	}
	if got, want := got.Lines[0].Operation, created.Revision.Operation; got != want {
		t.Errorf("the line is of the operation %s, want %s", got, want)
	}
}

func TestOperationThatStartedNothingHasNoLog(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	web.pullsWith("echo 'no such image' >&2; exit 1")
	r := admin.createApp("blog/web", "--image", "nginx:1.29")
	if strings.Contains(r.stderr, "app logs") {
		t.Errorf("app create said %q, which leads to a log that does not exist", r.stderr)
	}
	shown := admin.nori("", "operation", "show", admin.auditLog("--limit", "1")[0].Operation).stdout
	if want := "Log:     -\n"; !strings.Contains(shown, want) {
		t.Errorf("operation show printed %q, want it to have %q", shown, want)
	}
}

func TestLogThatAMachineCannotSendIsNotShown(t *testing.T) {
	t.Parallel()
	const (
		created  = `{"steps":["downloading"],"outcome":{"result":"succeeded","applied":true,"image":"docker.io/library/nginx@` + digestOfImage + `","unit":{"digest":"` + digestOfUnit + `","starts":true}}}`
		position = "s=0123456789abcdef0123456789abcdef;i=1;b=0123456789abcdef0123456789abcdef;m=1;t=1;x=1"
		line     = `{"at":"2026-01-01T00:00:00Z","stream":"stdout","text":"aGlkZGVu","operation":"aaaaaaaaaaaa","container":"0123456789ab"}` // hidden
	)
	answer := func(lines, newest string) string { return `{"lines":[` + lines + `],"newest":"` + newest + `"}` }
	for name, test := range map[string]struct {
		answer string
		shown  bool
	}{
		"unless it is right":                      {answer(line, position), true},
		"because it has too many lines":           {answer(strings.Repeat(line+",", 100)+line, position), false},
		"because it has a position that is none":  {answer(line, `\u001b[2J`), false},
		"because no line comes from there":        {answer(strings.Replace(line, "stdout", `\u001b[2J`, 1), position), false},
		"because the operation is none":           {answer(strings.Replace(line, "aaaaaaaaaaaa", `\u001b[2J`, 1), position), false},
		"because the container is none":           {answer(strings.Replace(line, "0123456789ab", `\u001b[2J`, 1), position), false},
		"because it is longer than a server asks": {answer(strings.Replace(line, "aGlkZGVu", strings.Repeat("aGlk", 20_000), 1), position), false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			admin := hostileMachine(t, created, map[string]string{hostile.Apps: "{}", hostile.Logs: test.answer})
			admin.createdApp("blog/web")
			r := admin.nori("", "app", "logs", "blog/web")
			if shown := r.stdout == "hidden\n"; shown != test.shown {
				t.Errorf("app logs printed %q and %q, want it to show the line: %v", r.stdout, r.stderr, test.shown)
			}
			if (r.exitCode == 0) != test.shown {
				t.Errorf("app logs exited with %d", r.exitCode)
			}
			if strings.Contains(r.stdout+r.stderr, "\x1b") {
				t.Errorf("the machine controls the terminal with %q", r.stdout+r.stderr)
			}
		})
	}
}

func TestTokenCreateSaysThatLogsCanHaveSecrets(t *testing.T) {
	t.Parallel()
	r := newComputer(t).nori("", "token", "create", "--help")
	help := strings.Join(strings.Fields(r.stdout), " ") // wherever its lines end
	for _, part := range []string{
		"The permission read also shows the logs of the apps", "An app can write a secret to its own log",
		"What a health check prints counts as a log",
	} {
		if !strings.Contains(help, part) {
			t.Errorf("the help does not say %q:\n%s", part, r.stdout)
		}
	}
}

func TestPositionWithOtherDigitsIsRefused(t *testing.T) {
	t.Parallel()
	s := newComputer(t).startServer()
	id := strings.Repeat("0", 32)
	position := url.QueryEscape("s=" + id + "0;i=1;b=" + id + ";m=2;t=3;x=4")
	for path, location := range map[string]string{
		"/api/v1/projects/blog/apps/web/logs?before=" + position: "query.before",
		followPath + "?after=" + position:                        "query.after",
	} {
		t.Run(location, func(t *testing.T) {
			t.Parallel()
			response := newTool(t, s).call(http.MethodGet, path, "Bearer "+s.token())
			body := readAll(t, response)
			if response.StatusCode != http.StatusUnprocessableEntity {
				t.Errorf("the server answered %s, want 422", response.Status)
			}
			if !strings.Contains(body, location) {
				t.Errorf("the answer does not blame %s: %s", location, body)
			}
		})
	}
}
