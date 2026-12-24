package test

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
)

// seen is the option that names the revision of an app that someone read.
func (a app) seen() string {
	number := 0
	if a.Revision != nil {
		number = a.Revision.Number
	}
	return "--if-revision=" + a.ID + ":" + strconv.Itoa(number)
}

// actsOnRevision has each command that takes the revision that someone read, for the app
// blog/web of startsAtRevision2.
var actsOnRevision = map[string][]string{
	"change":       {"app", "change", "blog/web", "--image", "nginx:1.30"},
	"update-image": {"app", "update-image", "blog/web"},
	"go-back":      {"app", "go-back", "blog/web", "1"},
	"remove":       {"app", "remove", "blog/web", "--yes"},
}

// startsAtRevision2 returns an app at its second revision, on a machine whose registry has
// a newer version of its image.
func startsAtRevision2(t *testing.T) (s *server, admin *computer, web app) {
	t.Helper()
	s, admin, machine := startServerWithMachine(t)
	admin.createdApp("blog/web")
	admin.changed("change", "blog/web", "-e", "A=1")
	machine.downloadsVersion(version2, runtime.GOARCH)
	web = admin.appNow()
	return s, admin, web
}

func TestAppChangesAtTheRevisionThatSomeoneRead(t *testing.T) {
	t.Parallel()
	for name, args := range actsOnRevision {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin, read := startsAtRevision2(t)
			start := admin.madeChanges()
			if r := admin.operate(append(slices.Clone(args), read.seen())...); r.exitCode != 0 {
				t.Fatalf("exited with %d: %s", r.exitCode, r.stderr)
			}
			if made := admin.madeChanges() - start; made != 1 {
				t.Errorf("the audit log has %d changes, want 1", made)
			}
			if name == "remove" {
				if apps := admin.apps(); len(apps) != 0 {
					t.Errorf("the server has %+v, want no app", apps)
				}
				return
			}
			if now := admin.appNow(); now.Revision.Number != 3 {
				t.Errorf("the app is at the revision %d, want 3", now.Revision.Number)
			}
		})
	}
}

// relay stands between a computer and a server. Once it is armed, it runs a function before
// the server gets the next request of a command, unless that is the first one of the command.
type relay struct {
	address string
	armed   atomic.Bool
}

func startRelay(t *testing.T, s *server, between func()) *relay {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	r := &relay{address: listener.Addr().String()}
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			go r.connect(client, s.address, between)
		}
	}()
	return r
}

func (r *relay) connect(client net.Conn, address string, between func()) {
	defer client.Close()
	server, err := net.Dial("tcp", address)
	if err != nil {
		return // then the command says that it cannot reach the server
	}
	defer server.Close()
	go io.Copy(client, server) //nolint:errcheck // it ends with the connection
	// TLS puts its type and its length before each record. What a client encrypts is first
	// the end of the handshake, and then each request, all with the same type.
	const encrypted = 23
	header := make([]byte, 5)
	for sent := 0; ; {
		if _, err := io.ReadFull(client, header); err != nil {
			return
		}
		record := make([]byte, int(header[3])<<8|int(header[4]))
		if _, err := io.ReadFull(client, record); err != nil {
			return
		}
		if header[0] == encrypted {
			sent++
		}
		if sent >= 3 && r.armed.CompareAndSwap(true, false) {
			between()
		}
		if _, err := server.Write(append(slices.Clone(header), record...)); err != nil {
			return
		}
	}
}

func TestAppStaysAsItIsIfItIsNotTheOneThatSomeoneRead(t *testing.T) {
	t.Parallel()
	change := func(admin *computer) { admin.changed("change", "blog/web", "-e", "A=2") }
	replace := func(admin *computer) {
		admin.changed("remove", "blog/web")
		admin.createdApp("blog/web")
		change(admin)
	}
	for name, test := range map[string]struct {
		meanwhile func(admin *computer)
		afterRead bool // of the command itself
		revision  int
		error     string
	}{
		"because someone changed it": {
			meanwhile: change, revision: 3,
			error: "the app is at the revision 3 now, and not at 2 anymore, so nothing changed",
		},
		"because someone changes it while the command runs": {
			meanwhile: change, afterRead: true, revision: 3,
			error: "the app is at the revision 3 now, and not at 2 anymore, so nothing changed",
		},
		"because another app has the name and the same revision": {
			meanwhile: replace, revision: 2, error: "another app has this name now, and nothing changed",
		},
		"because another app gets the name while the command runs": {
			meanwhile: replace, afterRead: true, revision: 2, error: "another app has this name now, and nothing changed",
		},
	} {
		for command, args := range actsOnRevision {
			t.Run(command+" "+name, func(t *testing.T) {
				t.Parallel()
				s, admin, read := startsAtRevision2(t)
				reads := newComputer(t)
				var before app
				var changes, refusals int
				connection := startRelay(t, s, func() {
					test.meanwhile(admin)
					before, changes, refusals = admin.appNow(), admin.madeChanges(), len(admin.auditLog())
				})
				reads.signInAt(connection.address, s.token())
				if test.afterRead {
					connection.armed.Store(true)
				} else {
					test.meanwhile(admin)
					before, changes, refusals = admin.appNow(), admin.madeChanges(), len(admin.auditLog())
				}

				r := reads.operate(append(slices.Clone(args), read.seen(), "--json")...)
				if r.exitCode != exitConflict {
					t.Errorf("exited with %d, want %d: %s", r.exitCode, exitConflict, r.stderr)
				}
				if r.stdout != "" {
					t.Errorf("printed %q, want nothing", r.stdout)
				}
				want := fmt.Sprintf(`{"error":%q,"code":"revision-changed","status":409,"detail":%[1]q,"current":{"id":%q,"revision":%d}}`+"\n",
					test.error, before.ID, test.revision)
				if r.stderr != want {
					t.Errorf("printed %s, want %s", r.stderr, want)
				}
				now := admin.appNow()
				if now.ID != before.ID {
					t.Errorf("the app has the ID %s, want %s", now.ID, before.ID)
				}
				if *now.Revision != *before.Revision {
					t.Errorf("the app has the revision %+v, want %+v", *now.Revision, *before.Revision)
				}
				if now.State != "running" {
					t.Errorf("the app is %s, want running", now.State)
				}
				if made := admin.madeChanges() - changes; made != 0 {
					t.Errorf("the audit log has %d more changes", made)
				}
				// Only the server records what it refuses, so this says which of the two checks it was.
				var denied []entry
				if test.afterRead {
					denied = []entry{{User: "admin", AccessTokenName: "first", Action: command + "-app", Target: "blog/web", Result: "denied"}}
				}
				checkEntries(t, admin.auditLog()[refusals:], denied)
			})
		}
	}
}

func TestRemovalOfTheRevisionThatSomeoneReadNeverAsksAgain(t *testing.T) {
	t.Parallel()
	t.Run("if it changed before", func(t *testing.T) {
		t.Parallel()
		_, admin, read := startsAtRevision2(t)
		admin.changed("change", "blog/web", "-e", "A=2")
		term := admin.openTerminal("app", "remove", "blog/web", read.seen())
		if code := term.exitCode(); code != exitConflict {
			t.Errorf("app remove exited with %d, want %d", code, exitConflict)
		}
		if strings.Contains(term.screen.String(), "[y/N]") {
			t.Errorf("app remove asked: %s", term.screen.String())
		}
	})
	t.Run("if it changes while it asks", func(t *testing.T) {
		t.Parallel()
		_, admin, read := startsAtRevision2(t)
		term := admin.openTerminal("app", "remove", "blog/web", read.seen())
		term.waitFor("[y/N] ")
		admin.changed("change", "blog/web", "-e", "A=2")
		term.typeKeys("yes\n")
		if code := term.exitCode(); code != exitConflict {
			t.Errorf("app remove exited with %d, want %d", code, exitConflict)
		}
		if asked := strings.Count(term.screen.String(), "[y/N]"); asked != 1 {
			t.Errorf("app remove asked %d times, want 1: %s", asked, term.screen.String())
		}
		if state := admin.appNow().State; state != "running" {
			t.Errorf("the app is %s, want running", state)
		}
	})
}

func TestRevisionThatNobodyCanHaveReadIsAnInvalidCommand(t *testing.T) {
	t.Parallel()
	const id = "abcdefgh2345"
	c := newComputer(t) // which did not sign in, so nothing asks a server
	for name, given := range map[string][]string{
		"that is empty":              {""},
		"without a number":           {id},
		"with an empty number":       {id + ":"},
		"without an ID":              {":4"},
		"that is only a number":      {"4"},
		"with capitals in the ID":    {"ABCDEFGH2345:4"},
		"with a path in the ID":      {"../secret:4"},
		"with an ID that is long":    {strings.Repeat("a", 65) + ":4"},
		"with a negative number":     {id + ":-4"},
		"with a sign":                {id + ":+4"},
		"with a space":               {id + ": 4"},
		"with a line":                {id + ":4\n"},
		"with a fraction":            {id + ":4.0"},
		"with a number too large":    {id + ":9223372036854775808"},
		"with another colon":         {id + ":4:4"},
		"twice":                      {id + ":4", id + ":4"},
		"twice, and then a good one": {"x", id + ":4"},
	} {
		for command, args := range actsOnRevision {
			t.Run(command+" "+name, func(t *testing.T) {
				t.Parallel()
				args := append(slices.Clone(args), "--json")
				for _, value := range given {
					args = append(args, "--if-revision", value)
				}
				r := c.in(t).nori("", args...)
				if r.exitCode != exitFailure {
					t.Errorf("exited with %d, want %d", r.exitCode, exitFailure)
				}
				want := `{"error":"give --if-revision once as ID:NUMBER from nori app show --json","code":"invalid-command"}` + "\n"
				if r.stderr != want {
					t.Errorf("printed %s, want %s", r.stderr, want)
				}
			})
		}
	}
}

func TestRevisionOfAnAppThatDoesNotExistIsNotFound(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	admin.createProject("blog")
	for command, args := range actsOnRevision {
		t.Run(command, func(t *testing.T) {
			t.Parallel()
			r := admin.in(t).nori("", append(slices.Clone(args), "--if-revision", "abcdefgh2345:0", "--json")...)
			refused := parseFailure(t, r.stderr)
			if r.exitCode != exitFailure {
				t.Errorf("exited with %d, want %d: %s", r.exitCode, exitFailure, r.stderr)
			}
			if refused.Status != http.StatusNotFound {
				t.Errorf("the status is %d, want %d", refused.Status, http.StatusNotFound)
			}
			if refused.Code != "app-not-found" {
				t.Errorf("the code is %q, want app-not-found", refused.Code)
			}
			if want := "the project has no app with this name"; refused.Error != want {
				t.Errorf("printed %q, want %q", refused.Error, want)
			}
		})
	}
}

func TestAppThatIsBeingCreatedHasTheRevisionZero(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	t.Cleanup(web.holdsDownloads())
	admin.waitForStep(admin.startsApp().ID, "downloading")
	read := admin.appNow()
	for command, args := range actsOnRevision {
		if command == "go-back" {
			continue // which finds no revision to go back to
		}
		t.Run(command, func(t *testing.T) {
			t.Parallel()
			admin := admin.in(t)
			busy := parseFailure(t, admin.nori("", append(slices.Clone(args), read.seen(), "--json")...).stderr)
			if want := "operation-running"; busy.Code != want {
				t.Errorf("with the revision 0, the code is %q, want %q", busy.Code, want)
			}
			changed := parseFailure(t, admin.nori("", append(slices.Clone(args), "--if-revision", read.ID+":1", "--json")...).stderr)
			if want := "revision-changed"; changed.Code != want {
				t.Errorf("with the revision 1, the code is %q, want %q", changed.Code, want)
			}
		})
	}
}

func TestSameDocumentAtTheRevisionThatSomeoneRead(t *testing.T) { //nolint:tparallel // as below
	t.Parallel()
	_, admin, _ := startServerWithMachine(t)
	created := admin.createdApp("blog/migrate", "--job")
	same := []string{"app", "change", "blog/migrate", "--image", created.Document.Image, created.seen()}

	t.Run("changes nothing", func(t *testing.T) { //nolint:paralleltest // each case needs the job as the one before left it
		r := admin.in(t).operate(same...)
		if r.exitCode != 0 {
			t.Errorf("exited with %d: %s", r.exitCode, r.stderr)
		}
		if want := "The app blog/migrate is like that already, so nothing changed\n"; r.stdout != want {
			t.Errorf("printed %q, want %q", r.stdout, want)
		}
	})
	t.Run("runs the job if asked", func(t *testing.T) { //nolint:paralleltest // each case needs the job as the one before left it
		admin := admin.in(t)
		r := admin.operate(append(same, "--run")...)
		if r.exitCode != 0 {
			t.Fatalf("exited with %d: %s", r.exitCode, r.stderr)
		}
		now := readJSON[app](admin, "app", "show", "blog/migrate")
		if now.Revision.Number != 1 {
			t.Errorf("the job is at the revision %d, want 1", now.Revision.Number)
		}
		ran := readJSON[appOperation](admin, "operation", "show", now.LastRun.Operation)
		if ran.Action != "run" {
			t.Errorf("the job ran last because of the action %q, want run", ran.Action)
		}
		if ran.Result != "succeeded" {
			t.Errorf("the operation that ran the job has %s (%s), want succeeded", ran.Result, ran.Reason)
		}
	})
	t.Run("is refused after a change", func(t *testing.T) { //nolint:paralleltest // each case needs the job as the one before left it
		admin := admin.in(t)
		admin.changed("change", "blog/migrate", "-e", "A=1")
		refused := parseFailure(t, admin.operate(append(same, "--run", "--json")...).stderr)
		if want := "revision-changed"; refused.Code != want {
			t.Errorf("the code is %q, want %q", refused.Code, want)
		}
	})
}

func TestRevisionThatSomeoneReadIsPartOfTheCommandOfAKey(t *testing.T) {
	t.Parallel()
	for command, args := range actsOnRevision {
		t.Run(command, func(t *testing.T) {
			t.Parallel()
			_, admin, read := startsAtRevision2(t)
			args := append(slices.Clone(args), "--json", "--request-key", "key-1")
			first := readJSON[appOperation](admin, append(args, read.seen())...)
			if command != "remove" {
				admin.changed("remove", "blog/web")
			}
			start := admin.madeChanges()

			again := readJSON[appOperation](admin, append(args, read.seen())...)
			if again.ID != first.ID {
				t.Errorf("the same command answered the ID %s, want %s", again.ID, first.ID)
			}
			if again.Result != "succeeded" {
				t.Errorf("the same command has %s (%s), want succeeded", again.Result, again.Reason)
			}
			for name, other := range map[string][]string{
				"another revision": append(args, "--if-revision", read.ID+":1"),
				"no revision":      args,
			} {
				t.Run("with "+name, func(t *testing.T) {
					admin := admin.in(t)
					r := admin.operate(other...)
					if r.exitCode != exitFailure {
						t.Errorf("exited with %d, want %d: %s", r.exitCode, exitFailure, r.stderr)
					}
					refused := parseFailure(t, r.stderr)
					if want := "request-key-reused"; refused.Code != want {
						t.Errorf("the code is %q, want %q", refused.Code, want)
					}
					if want := http.StatusUnprocessableEntity; refused.Status != want {
						t.Errorf("the status is %d, want %d", refused.Status, want)
					}
				})
			}
			if made := admin.madeChanges() - start; made != 0 {
				t.Errorf("the audit log has %d more changes", made)
			}
		})
	}
}

// guardedCommand is a command of the instructions that sends the revision that was read.
var guardedCommand = regexp.MustCompile("(?:`|(?m:^) *)(nori app [^`\n]*--if-revision \"\\$id:\\$number\"[^`\n]*)")

func TestInstructionsSendTheRevisionThatWasRead(t *testing.T) {
	t.Parallel()
	var commands []string
	for _, found := range guardedCommand.FindAllStringSubmatch(instructions(t), -1) {
		commands = append(commands, found[1])
	}
	for _, action := range []string{"change", "go-back", "remove"} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			at := slices.IndexFunc(commands, func(command string) bool { return strings.HasPrefix(command, "nori app "+action+" ") })
			if at < 0 {
				t.Fatalf("the instructions have no such command among %q", commands)
			}
			_, admin, read := startsAtRevision2(t)
			admin.changed("change", "blog/web", "-e", "A=2") // someone else, after the read
			command := strings.NewReplacer(`"`, "", "$id", read.ID, "$number", strconv.Itoa(read.Revision.Number)).Replace(commands[at])

			r := admin.operate(strings.Fields(command)[1:]...)
			if got, want := parseFailure(t, r.stderr).Code, "revision-changed"; got != want {
				t.Errorf("%q has the code %q, want %q", command, got, want)
			}
			if r.exitCode != exitConflict {
				t.Errorf("%q exited with %d, want %d: %s", command, r.exitCode, exitConflict, r.stderr)
			}
			now := admin.appNow()
			if now.Revision.Number != 3 {
				t.Errorf("the app has the revision %d, want 3", now.Revision.Number)
			}
			if now.State != "running" {
				t.Errorf("the app is %s, want running", now.State)
			}
		})
	}
}
