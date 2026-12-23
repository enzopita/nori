package test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"
)

// followsLogs starts nori app logs --follow, which runs until the test ends it.
func (c *computer) followsLogs(args ...string) *process {
	c.t.Helper()
	return start(c.t, c.command(context.Background(), append([]string{"app", "logs", "blog/web", "--follow"}, args...)...))
}

// waitForOutput waits until the process printed exactly this.
func (p *process) waitForOutput(want string) {
	p.t.Helper()
	waitUntil(p.t, "nori printed "+want, func() bool { return p.stdout.String() == want })
}

func TestFollowingShowsLinesAsTheAppWritesThem(t *testing.T) {
	t.Parallel()
	_, admin, web, created := startServerWithApp(t)
	web.appWrites(created.ID, written{text: "before"})

	following := admin.followsLogs()
	following.waitForOutput("before\n")
	web.appWrites(created.ID, written{text: "first"})
	following.waitForOutput("before\nfirst\n")
	web.appWrites(created.ID, written{text: "Password: ", unfinished: true})
	following.waitForOutput("before\nfirst\nPassword: ")
	web.appWrites(created.ID, written{text: "***"}, written{text: "error", stderr: true})
	following.waitForOutput("before\nfirst\nPassword: ***\nerror\n")

	following.signal(syscall.SIGINT)
	if code := following.exitCode(); code != 0 {
		t.Errorf("app logs exited with %d, want 0, because a person ends it like that", code)
	}
	if said := following.stderr.String(); said != "" {
		t.Errorf("app logs said %q", said)
	}
}

func TestFollowingBeginsWithTheLinesThatWereAskedFor(t *testing.T) {
	t.Parallel()
	_, admin, web, created := startServerWithApp(t)
	web.appWrites(created.ID, numbered(1, 5)...)
	two := admin.followsLogs("--lines", "2")
	none := admin.followsLogs("--lines", "0")
	two.waitForOutput("line 4\nline 5\n")
	// It says this before the lines, but the two arrive apart.
	two.waitForMessage(saysThatThereAreOlderLines)
	if want := saysThatThereAreOlderLines; two.stderr.String() != want {
		t.Errorf("app logs said %q, want %q", two.stderr.String(), want)
	}
	// Nothing shows when the second one began, so the app writes until it shows a line.
	waitUntil(t, "the one without lines shows a new one", func() bool {
		web.appWrites(created.ID, written{text: "new"})
		return strings.HasPrefix(none.stdout.String(), "new\n")
	})
}

func TestFollowingMissesNothingAndRepeatsNothing(t *testing.T) {
	t.Parallel()
	_, admin, web, created := startServerWithApp(t)
	const last = 400
	writing := make(chan struct{})
	go func() {
		defer close(writing)
		for number := 1; number <= last; number++ {
			web.appWrites(created.ID, numbered(number, number)...)
			time.Sleep(2 * time.Millisecond) // so that the app writes while the command begins
		}
	}()
	waitUntil(t, "the app wrote something", func() bool { return admin.logsOf("blog/web").stdout != "" })
	following := admin.followsLogs("--lines", fmt.Sprint(last))
	<-writing
	following.waitForOutput(textOf(numbered(1, last)))
}

func TestFollowingGoesOnThroughAChange(t *testing.T) {
	t.Parallel()
	_, admin, web, created := startServerWithApp(t)
	web.appWrites(created.ID, written{text: "of the first"})
	following := admin.followsLogs()
	following.waitForOutput("of the first\n")
	admin.changed("change", "blog/web", "--variable", "A=1")
	web.appWrites(created.ID, written{text: "of the second"})
	following.waitForOutput("of the first\nof the second\n")
}

func TestFollowingInJSONGivesAnObjectForEachLine(t *testing.T) {
	t.Parallel()
	_, admin, web, created := startServerWithApp(t)
	web.appWrites(created.ID, numbered(1, 2)...)
	following := admin.followsLogs("--json", "--lines", "1")
	waitUntil(t, "the last line is there", func() bool { return strings.Contains(following.stdout.String(), "line 2") })
	web.appWrites(created.ID, written{text: "\x1b[31mred", stderr: true})
	waitUntil(t, "the new line is there", func() bool { return strings.Count(following.stdout.String(), "\n") == 2 })

	var got []logLine
	for text := range strings.Lines(following.stdout.String()) {
		var line logLine
		if err := json.Unmarshal([]byte(text), &line); err != nil {
			t.Fatalf("%q is not JSON: %v", text, err)
		}
		got = append(got, logLine{Stream: line.Stream, Text: line.Text, Operation: line.Operation})
	}
	operation := created.Revision.Operation
	if want := []logLine{{Stream: "stdout", Text: "line 2", Operation: operation}, {Stream: "stderr", Text: "\x1b[31mred", Operation: operation}}; !reflect.DeepEqual(got, want) {
		t.Errorf("app logs answered %+v, want %+v", got, want)
	}
	if said := following.stderr.String(); said != "" {
		t.Errorf("app logs said %q, although a tool asked", said)
	}
}

// A server, or what is between it and nori, can send the end together with the last lines.
func TestFollowingShowsTheLinesThatCameWithTheEnd(t *testing.T) {
	t.Parallel()
	const line = `{"line":{"at":"2026-12-23T10:00:00Z","stream":"stdout","text":"last words","operation":"abcdefgh2345"}}` + "\n"
	for name, test := range map[string]struct {
		sent, code string
	}{
		"when the server ends it":  {line + `{"end":{"status":404,"code":"app-not-found","detail":"the project has no app with this name"}}` + "\n", "app-not-found"},
		"when the server hangs up": {line + `{"line":{"at":"2026`, "server-unreachable"},
	} {
		for how, args := range map[string][]string{"for a person": nil, "in JSON": {"--json"}} {
			t.Run(name+" "+how, func(t *testing.T) {
				t.Parallel()
				c := newComputer(t)
				c.signInToStandIn(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, test.sent) }) //nolint:errcheck // then the command shows nothing
				r := c.nori("", append([]string{"app", "logs", "blog/web", "--follow", "--lines", "0"}, args...)...)
				if r.exitCode != exitFailure {
					t.Errorf("app logs exited with %d, want %d: %s", r.exitCode, exitFailure, r.stderr)
				}
				if got := strings.Count(r.stdout, "last words"); got != 1 {
					t.Errorf("app logs printed %q, want the last line once", r.stdout)
				}
				if args == nil {
					return
				}
				if got := parseFailure(t, r.stderr).Code; got != test.code {
					t.Errorf("the code is %q, want %q", got, test.code)
				}
			})
		}
	}
}

func TestFollowingEndsWhenTheAccessTokenIsRevoked(t *testing.T) {
	t.Parallel()
	s, admin, web, created := startServerWithApp(t)
	client := signedInWith(t, admin.createProjectToken("client", "read", "blog"), s)
	web.appWrites(created.ID, written{text: "public"})
	revoked, other := client.followsLogs("--json"), admin.followsLogs()
	other.waitForOutput("public\n")
	waitUntil(t, "both follow the log", func() bool { return web.followers() == 2 })

	if r := admin.nori("", "token", "revoke", "client"); r.exitCode != 0 {
		t.Fatalf("token revoke exited with %d: %s", r.exitCode, r.stderr)
	}
	if code := revoked.exitCode(); code != exitUnauthenticated {
		t.Errorf("app logs exited with %d, want %d", code, exitUnauthenticated)
	}
	if got, want := parseFailure(t, revoked.stderr.String()).Code, "unauthenticated"; got != want {
		t.Errorf("the code is %q, want %q", got, want)
	}
	web.appWrites(created.ID, written{text: "secret"})
	other.waitForOutput("public\nsecret\n")
	if strings.Contains(revoked.stdout.String(), "secret") {
		t.Error("the revoked access token still got a line")
	}
}

func TestFollowingEndsWhenTheServerStops(t *testing.T) {
	t.Parallel()
	s, admin, web, _ := startServerWithApp(t)
	following := admin.followsLogs("--json")
	waitUntil(t, "the machine follows the log", func() bool { return web.followers() == 1 })

	s.stop()
	following.exitCode()
	if got, want := parseFailure(t, following.stderr.String()).Code, "server-stopping"; got != want {
		t.Errorf("the code is %q, want %q", got, want)
	}
}

func TestFollowingEndsWhenTheMachineGoesOffline(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	web := newMachine(t, "5.4.2")
	agent := web.join(admin, "web")
	admin.createProject("blog")
	admin.createdApp("blog/web")
	following := admin.followsLogs()
	waitUntil(t, "the machine follows the log", func() bool { return web.followers() == 1 })

	agent.stop()
	if code := following.exitCode(); code != exitOffline {
		t.Errorf("app logs exited with %d, want %d", code, exitOffline)
	}
	if want := "the machine is offline"; !strings.Contains(following.stderr.String(), want) {
		t.Errorf("app logs said %q, want it to say %q", following.stderr.String(), want)
	}
	waitUntil(t, "nothing on the machine follows the log", func() bool { return web.followers() == 0 })
}

func TestFollowingEndsWhenTheAppIsRemoved(t *testing.T) {
	t.Parallel()
	for name, remove := range map[string][]string{
		"by itself":        {"app", "remove", "blog/web", "--yes"},
		"with its project": {"project", "remove", "blog", "--yes"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin, web, created := startServerWithApp(t)
			admin.createProject("shop")
			other := admin.createdApp("shop/web")
			following, ofOther := admin.followsLogs("--json"), start(t, admin.command(t.Context(), "app", "logs", "shop/web", "--follow"))
			waitUntil(t, "the machine follows both logs", func() bool { return web.followers() == 2 })
			web.appWrites(created.ID, written{text: "bye"})
			waitUntil(t, "nori shows the line", func() bool { return strings.Contains(following.stdout.String(), `"text":"bye"`) })

			if r := admin.operate(remove...); r.exitCode != 0 {
				t.Fatalf("nori %v exited with %d: %s", remove, r.exitCode, r.stderr)
			}
			if code := following.exitCode(); code != exitFailure {
				t.Errorf("app logs exited with %d, want %d", code, exitFailure)
			}
			ended := parseFailure(t, following.stderr.String())
			if want := "app-not-found"; ended.Code != want {
				t.Errorf("the code is %q, want %q", ended.Code, want)
			}
			if want := "the app was removed"; !strings.Contains(ended.Error, want) {
				t.Errorf("app logs said %q, want it to say %q", ended.Error, want)
			}
			waitUntil(t, "the machine follows only the log of the other app", func() bool { return web.followers() == 1 })
			web.appWrites(other.ID, written{text: "still here"})
			ofOther.waitForOutput("still here\n")
		})
	}
}

func TestMachineStopsFollowingWhenTheCallerLeaves(t *testing.T) {
	t.Parallel()
	_, admin, web, _ := startServerWithApp(t)
	following := admin.followsLogs()
	waitUntil(t, "the machine follows the log", func() bool { return web.followers() == 1 })
	kill(following.cmd)
	waitUntil(t, "nothing on the machine follows the log", func() bool { return web.followers() == 0 })
}

func TestFollowingEndsWithWhoReadsTheOutput(t *testing.T) {
	t.Parallel()
	_, admin, web, created := startServerWithApp(t)
	web.appWrites(created.ID, written{text: "one"}, written{text: "two"})
	following := admin.command(t.Context(), "app", "logs", "blog/web", "--follow")
	head := exec.Command("head", "-n", "1")
	pipe, err := following.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	head.Stdin = pipe
	var said output
	following.Stderr = &said
	if err := errors.Join(head.Start(), following.Start()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { kill(following) })
	pipe.Close() // only head has it now
	if err := head.Wait(); err != nil {
		t.Fatal(err)
	}
	web.appWrites(created.ID, written{text: "three"})
	if err := following.Wait(); err != nil {
		t.Errorf("app logs ended with %v, want it to succeed", err)
	}
	if said.String() != "" {
		t.Errorf("app logs said %q", said.String())
	}
}
