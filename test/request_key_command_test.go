package test

import (
	"io"
	"maps"
	"net"
	"net/http"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

// changingCommands runs each command that changes something, on a server with the
// machine web, which is online, and the project blog. Each one prepares what its
// command needs, and returns the arguments that are only known then.
var changingCommands = map[string]struct {
	args    []string
	stdin   string
	prepare func(t *testing.T, admin, web *computer) []string
	// shownOnce says that the server shows once what the command prints.
	shownOnce bool
}{
	"project create": {args: []string{"project", "create", "shop"}},
	"import": {
		args: []string{"import", "--yes"},
		prepare: func(_ *testing.T, admin, _ *computer) []string {
			return []string{admin.writeCompose("services: {web: {image: nginx}}", nil)}
		},
	},
	"project remove": {args: []string{"project", "remove", "blog", "--yes"}, prepare: createsWeb},
	"app create":     {args: []string{"app", "create", "blog/web", "--image", "nginx", "--port", "80"}},
	"app change":     {args: []string{"app", "change", "blog/web", "--image", "nginx:1.30", "--port", "80"}, prepare: createsWeb},
	"app start":      {args: []string{"app", "start", "blog/web"}, prepare: createsWeb},
	"app stop":       {args: []string{"app", "stop", "blog/web"}, prepare: createsWeb},
	"app restart":    {args: []string{"app", "restart", "blog/web"}, prepare: createsWeb},
	"app run": {
		args: []string{"app", "run", "blog/migrate"},
		prepare: func(_ *testing.T, admin, _ *computer) []string {
			admin.createdApp("blog/migrate", "--job")
			return nil
		},
	},
	"app apply": {args: []string{"app", "apply", "blog/web"}, prepare: createsWeb},
	"app go-back": {
		args: []string{"app", "go-back", "blog/web", "1"},
		prepare: func(_ *testing.T, admin, _ *computer) []string {
			admin.createdApp("blog/web")
			admin.changed("change", "blog/web", "--port", "80")
			return nil
		},
	},
	"app update-image": {
		args: []string{"app", "update-image", "blog/web"},
		prepare: func(_ *testing.T, admin, web *computer) []string {
			admin.createdApp("blog/web")
			web.downloadsVersion(version2, runtime.GOARCH)
			return nil
		},
	},
	"app remove": {args: []string{"app", "remove", "blog/web", "--yes"}, prepare: createsWeb},
	"volume delete": {
		args: []string{"volume", "delete", "blog/data", "--yes"},
		prepare: func(_ *testing.T, admin, _ *computer) []string {
			admin.leavesVolume()
			return nil
		},
	},
	"registry add": {args: []string{"registry", "add", "blog", "ghcr.io", "--user", "octocat"}, stdin: registryPassword},
	"registry replace": {
		args: []string{"registry", "replace", "blog", "ghcr.io"}, stdin: registryPassword, prepare: addsCredential,
	},
	"registry remove": {args: []string{"registry", "remove", "blog", "ghcr.io"}, prepare: addsCredential},
	"secret create":   {args: []string{"secret", "create", "blog/PASSWORD"}, stdin: secretValue},
	"secret replace": {
		args: []string{"secret", "replace", "blog/PASSWORD", "--yes"}, stdin: newSecretValue,
		prepare: func(_ *testing.T, admin, _ *computer) []string {
			admin.createSecret("blog/PASSWORD", secretValue)
			admin.createdApp("blog/web", "-e", "A="+asSecret("PASSWORD"))
			return nil
		},
	},
	"secret delete": {
		args: []string{"secret", "delete", "blog/PASSWORD", "--yes"},
		prepare: func(_ *testing.T, admin, _ *computer) []string {
			admin.createSecret("blog/PASSWORD", secretValue)
			return nil
		},
	},
	"token create": {args: []string{"token", "create", "mine", "--permission", "operate"}, shownOnce: true},
	"token revoke": {
		args: []string{"token", "revoke", "mine"},
		prepare: func(_ *testing.T, admin, _ *computer) []string {
			admin.createToken("mine", "read")
			return nil
		},
	},
	"machine add": {args: []string{"machine", "add"}, shownOnce: true},
	"machine accept": {
		args: []string{"machine", "accept", "db", "--yes"},
		prepare: func(t *testing.T, admin, _ *computer) []string {
			t.Helper()
			newMachine(t, "5.4.2").refuseRestoredAs(admin, "db")
			return nil
		},
	},
	"machine remove": {args: []string{"machine", "remove", "web"}},
	"machine forget": {args: []string{"machine", "forget", "web", "--yes"}, prepare: createsWeb},
	"operation cancel": {
		args: []string{"operation", "cancel"},
		prepare: func(_ *testing.T, admin, web *computer) []string {
			web.holdsDownloads()
			started := admin.startsApp()
			admin.waitForStep(started.ID, "downloading")
			return []string{started.ID}
		},
	},
}

func createsWeb(_ *testing.T, admin, _ *computer) []string {
	admin.createdApp("blog/web")
	return nil
}

func addsCredential(_ *testing.T, admin, _ *computer) []string {
	admin.addRegistryCredential("blog", "ghcr.io", "octocat", "old")
	return nil
}

// madeChanges returns how many changes the audit log has.
func (c *computer) madeChanges() int {
	c.t.Helper()
	return len(slices.DeleteFunc(c.auditLog(), func(e entry) bool {
		return e.Result != "accepted" && (e.Result != "success" || e.Operation != "")
	}))
}

func TestCommandRepeatedWithItsKeyAnswersTheSameAndChangesNothing(t *testing.T) {
	t.Parallel()
	for name, test := range changingCommands {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin, web := startServerWithMachine(t)
			args := append(slices.Clone(test.args), "--request-key", "key-1")
			if test.prepare != nil {
				args = append(args, test.prepare(t, admin, web)...)
			}
			start := admin.madeChanges()

			// Nothing used the key yet, so the command does it now.
			first := admin.nori(test.stdin, args...)
			if first.exitCode != 0 {
				t.Fatalf("exited with %d: %s", first.exitCode, first.stderr)
			}
			again := admin.nori(test.stdin, args...)
			if made := admin.madeChanges() - start; made != 1 {
				t.Errorf("the audit log has %d changes, want 1", made)
			}
			if test.shownOnce {
				checkTokenLost(t, again)
				return
			}
			if again.exitCode != 0 {
				t.Errorf("the second time, it exited with %d: %s", again.exitCode, again.stderr)
			}
			if again.stdout != first.stdout {
				t.Errorf("the second time, it printed %q, and %q the first time", again.stdout, first.stdout)
			}
			if want := "nothing changes now"; !strings.Contains(again.stderr, want) {
				t.Errorf("the second time, it printed %q, want it to say %q", again.stderr, want)
			}
		})
	}
}

// Whatever comes in stdin is no answer to a question that nobody saw.
func TestCommandThatAsksNeedsYesOutsideATerminal(t *testing.T) {
	t.Parallel()
	commands := maps.Clone(changingCommands)
	withVolumes := commands["project remove"]
	withVolumes.args = append(slices.Clone(withVolumes.args), "--delete-volumes") // which confirms nothing
	commands["project remove --delete-volumes"] = withVolumes
	for name, test := range commands {
		if !slices.Contains(test.args, "--yes") || name == "import" { // which then only shows its plan
			continue
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin, web := startServerWithMachine(t)
			args := append(slices.Clone(test.args), "--json")
			args = slices.DeleteFunc(args, func(arg string) bool { return arg == "--yes" })
			if test.prepare != nil {
				args = append(args, test.prepare(t, admin, web)...)
			}
			start := len(admin.auditLog())

			r := admin.nori("yes\n", args...)
			if r.exitCode != exitFailure {
				t.Errorf("exited with %d, want %d", r.exitCode, exitFailure)
			}
			refused := parseFailure(t, r.stderr)
			if want := "confirmation-needed"; refused.Code != want {
				t.Errorf("the code is %q, want %q", refused.Code, want)
			}
			if want := "--yes"; !strings.Contains(refused.Error, want) {
				t.Errorf("printed %q, want it to say %q", refused.Error, want)
			}
			checkEntries(t, admin.auditLog()[start:], nil)
		})
	}
}

// checkTokenLost checks what a command says when it created a token that nobody has.
func checkTokenLost(t *testing.T, r result) {
	t.Helper()
	if r.exitCode != exitFailure {
		t.Errorf("exited with %d, want %d", r.exitCode, exitFailure)
	}
	if token := tokenPattern.FindString(r.stdout + r.stderr); token != "" {
		t.Errorf("printed a token again: %s", token)
	}
	if !regexp.MustCompile("nori token revoke mine|expires by itself").MatchString(r.stderr) {
		t.Errorf("printed %q, want it to say what to do about the one that was lost", r.stderr)
	}
}

func TestCommandRepeatedWithAnotherPasswordIsRefused(t *testing.T) {
	t.Parallel()
	for name, args := range map[string][]string{
		"registry add":  {"registry", "add", "blog", "ghcr.io", "--user", "octocat"},
		"secret create": {"secret", "create", "blog/PASSWORD"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin := startServerAndSignIn(t)
			admin.createProject("blog")
			add := func(password string) result {
				return admin.nori(password, append(slices.Clone(args), "--json", "--request-key", "key-1")...)
			}
			if r := add(registryPassword); r.exitCode != 0 {
				t.Fatalf("exited with %d: %s", r.exitCode, r.stderr)
			}

			r := add("another-password")
			if got, want := parseFailure(t, r.stderr).Code, "request-key-reused"; got != want {
				t.Errorf("the code is %q, want %q: %s", got, want, r.stderr)
			}
			for _, password := range []string{registryPassword, "another-password"} {
				if strings.Contains(r.stdout+r.stderr, password) {
					t.Errorf("the refusal has a password: %s", r.stdout+r.stderr)
				}
			}
			if again := add(registryPassword); again.exitCode != 0 {
				t.Errorf("with the password of the first time, it exited with %d: %s", again.exitCode, again.stderr)
			}
		})
	}
}

// The person wants what a config file has, and the command only says where it is.
func TestAppCommandRepeatedWithSomethingElseIsRefused(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(admin *computer, args []string) []string{
		"another content of a config file": func(admin *computer, args []string) []string {
			admin.personFile("x.conf", "new", 0o600)
			return args
		},
		"a command that is empty": func(_ *computer, args []string) []string { return append(args, "--") },
	} {
		for _, action := range []string{"create", "change"} {
			t.Run(action+" with "+name, func(t *testing.T) {
				t.Parallel()
				_, admin, web := startServerWithMachine(t)
				if action == "change" {
					admin.createdApp("blog/web")
				}
				args := []string{
					"app", action, "blog/web", "--image", "nginx:1.30", "--file", admin.personFile("x.conf", "old", 0o600) + ":/x",
					"--json", "--request-key", "key-1",
				}
				first := readJSON[appOperation](admin, args...)

				r := admin.nori("", change(admin, slices.Clone(args))...)
				if got, want := parseFailure(t, r.stderr).Code, "request-key-reused"; got != want {
					t.Errorf("the code is %q, want %q: %s", got, want, r.stderr)
				}
				admin.personFile("x.conf", "old", 0o600)
				if again := readJSON[appOperation](admin, args...); again.ID != first.ID {
					t.Errorf("the same command answered with the operation %s, want %s", again.ID, first.ID)
				}
				if got, want := web.filesOfApps(), []string{"old"}; !slices.Equal(got, want) {
					t.Errorf("the machine has files with %q, want %q", got, want)
				}
			})
		}
	}
}

// Apps can use the secret, so the command says that it is there, and never its value.
func TestGeneratedSecretIsNotShownAgain(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	admin.createProject("blog")
	create := func(args ...string) result {
		return admin.nori("", append([]string{"secret", "create", "blog/PASSWORD", "--generate", "--show", "--request-key", "key-1"}, args...)...)
	}
	if r := create(); r.exitCode != 0 {
		t.Fatalf("secret create exited with %d: %s", r.exitCode, r.stderr)
	}

	// Whatever a command of the test prints is searched for the value.
	again := create()
	if again.exitCode != exitFailure {
		t.Errorf("the second time, it exited with %d, want %d: %s", again.exitCode, exitFailure, again.stderr)
	}
	if again.stdout != "" {
		t.Errorf("the second time, it printed %q, want nothing", again.stdout)
	}
	if want := "nori secret replace blog/PASSWORD --generate --show"; !strings.Contains(again.stderr, want) {
		t.Errorf("printed %q, want it to say %q", again.stderr, want)
	}
	if got, want := parseFailure(t, create("--json").stderr).Code, "secret-lost"; got != want {
		t.Errorf("the code is %q, want %q", got, want)
	}
	if got := admin.secretNames("blog"); !slices.Equal(got, []string{"PASSWORD"}) {
		t.Errorf("the project has the secrets %q, want the one from the first time", got)
	}
}

// Nobody saw this value, so the test learns it from the app that receives it.
func TestGeneratedSecretThatNobodyAskedToSeeIsNotKept(t *testing.T) {
	t.Parallel()
	s, admin, web := startServerWithMachine(t)
	create := []string{"secret", "create", "blog/PASSWORD", "--generate", "--json", "--request-key", "key-1"}
	first := admin.nori("", create...)
	if first.exitCode != 0 {
		t.Fatalf("secret create exited with %d: %s", first.exitCode, first.stderr)
	}
	created := admin.createdApp("blog/web", "--variable", "PASSWORD="+asSecret("PASSWORD"), "--request-key", "key-2")
	value := web.variablesInSecrets(created.ID)["PASSWORD"]
	if !generatedPattern.MatchString(value) {
		t.Fatalf("the app receives a value of %d bytes, want 32 letters and digits", len(value))
	}
	// From now on, whatever a command prints and the data of the server are searched for it.
	searchFor(t, value)

	if again := admin.nori("", create...); again.stdout != first.stdout {
		t.Errorf("the second time, it printed %q, want %q", again.stdout, first.stdout)
	}
	for _, key := range []string{"key-1", "key-2"} {
		status, answer := newTool(t, s).askAboutKey("Bearer "+s.token(), key, "")
		if status != http.StatusOK {
			t.Errorf("the server answered %d about %s: %s", status, key, answer)
		}
		checkNoSecret(t, "what the server says about "+key, []byte(answer))
	}
}

func TestLostTokenHasACode(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	for _, args := range [][]string{{"token", "create", "mine"}, {"machine", "add"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			t.Parallel()
			args := append(slices.Clone(args), "--json", "--request-key", "key-"+args[0])
			on := admin.in(t)
			if r := on.nori("", args...); r.exitCode != 0 {
				t.Fatalf("exited with %d: %s", r.exitCode, r.stderr)
			}
			if got, want := parseFailure(t, on.nori("", args...).stderr).Code, "token-lost"; got != want {
				t.Errorf("the code is %q, want %q", got, want)
			}
		})
	}
}

func TestKeyOfAnotherCommandIsRefused(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	admin.createProject("blog")
	if r := admin.nori("", "token", "create", "mine", "--project", "blog", "--permission", "operate", "--request-key", "key-1"); r.exitCode != 0 {
		t.Fatalf("token create exited with %d: %s", r.exitCode, r.stderr)
	}
	start := admin.madeChanges()

	for name, args := range map[string][]string{
		"another command":              {"project", "create", "mine"},
		"another argument":             {"token", "create", secret, "--project", "blog", "--permission", "operate"},
		"another value of a flag":      {"token", "create", "mine", "--project", "blog", "--permission", "admin"},
		"a flag that is missing":       {"token", "create", "mine", "--permission", "operate"},
		"a list that is empty":         {"token", "create", "mine", "--permission", "operate", "--project", ""},
		"a command on the same target": {"token", "revoke", "mine"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := admin.in(t).nori("", append(args, "--json", "--request-key", "key-1")...)
			if r.exitCode != exitFailure {
				t.Errorf("exited with %d, want %d", r.exitCode, exitFailure)
			}
			if got, want := parseFailure(t, r.stderr).Code, "request-key-reused"; got != want {
				t.Errorf("the code is %q, want %q: %s", got, want, r.stderr)
			}
			for _, value := range append(strings.Fields(secret), "mine", "blog", "operate", "key-1") {
				if strings.Contains(r.stderr, value) {
					t.Errorf("the refusal repeats %q: %s", value, r.stderr)
				}
			}
			if made := admin.in(t).madeChanges() - start; made != 0 {
				t.Errorf("the audit log has %d more changes", made)
			}
		})
	}
	t.Run("the same in another order", func(t *testing.T) {
		t.Parallel()
		r := admin.in(t).nori("", "token", "create", "--request-key", "key-1", "--permission=operate", "mine", "--json", "--project", "blog")
		if got, want := parseFailure(t, r.stderr).Code, "token-lost"; got != want {
			t.Errorf("the code is %q, want %q: %s", got, want, r.stderr)
		}
	})
}

func TestKeyThatIsNotOneIsRefused(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	for _, key := range []string{"", "..", secret} {
		t.Run(key, func(t *testing.T) {
			t.Parallel()
			on := admin.in(t)
			r := on.nori("", "project", "create", "blog", "--json", "--request-key", key)
			if got, want := parseFailure(t, r.stderr).Code, "invalid-request"; got != want {
				t.Errorf("the code is %q, want %q: %s", got, want, r.stderr)
			}
			if strings.Contains(r.stderr, secret) {
				t.Errorf("printed the key: %s", r.stderr)
			}
			if created := on.projects(); len(created) != 0 {
				t.Errorf("it created %+v", created)
			}
		})
	}
}

// forgetful lets a computer reach a server through a connection that loses the answers
// once it is told to.
type forgetful struct {
	address string
	loses   atomic.Bool
	mu      sync.Mutex
	clients []net.Conn
}

func startForgetful(t *testing.T, s *server) *forgetful {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	f := &forgetful{address: listener.Addr().String()}
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			go f.connect(client, s.address)
		}
	}()
	return f
}

// connect takes the bytes between a client and a server, in both directions. The ones
// of the TLS handshake pass even when it loses answers, and only those: the client
// sends nothing before that ends.
func (f *forgetful) connect(client net.Conn, address string) {
	defer client.Close()
	server, err := net.Dial("tcp", address)
	if err != nil {
		return // then the command says that it cannot reach the server
	}
	defer server.Close()
	f.mu.Lock()
	f.clients = append(f.clients, client)
	f.mu.Unlock()
	var asked atomic.Int32
	go func() {
		buffer := make([]byte, 64<<10)
		for {
			n, err := server.Read(buffer)
			if err != nil {
				client.Close()
				return
			}
			if f.loses.Load() && asked.Load() > 1 {
				continue // the first message of the client starts the handshake
			}
			if _, err := client.Write(buffer[:n]); err != nil {
				return
			}
		}
	}()
	buffer := make([]byte, 64<<10)
	for {
		n, err := client.Read(buffer)
		if err != nil {
			return
		}
		asked.Add(1)
		if _, err := server.Write(buffer[:n]); err != nil {
			return
		}
	}
}

// hangUp ends every connection, also the one to the server, so it comes after the server
// did what it was asked.
func (f *forgetful) hangUp() {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, client := range f.clients {
		client.Close()
	}
	f.clients = nil
}

var printedKey = regexp.MustCompile(`--request-key ([a-z0-9]+)`)

func TestCommandWhoseAnswerWasLostSaysHowToFindOut(t *testing.T) {
	t.Parallel()
	s, admin := startServerAndSignIn(t)
	connection := startForgetful(t, s)
	c := newComputer(t)
	c.signInAt(connection.address, s.token())
	connection.loses.Store(true)
	ran := make(chan result, 1)
	go func() { ran <- c.nori("", "project", "create", "blog") }()
	waitUntil(t, "the server created the project", func() bool { return len(admin.projects()) == 1 })
	connection.hangUp()
	lost := <-ran
	connection.loses.Store(false)

	if lost.exitCode != exitNotKnown {
		t.Errorf("exited with %d, want %d: %s", lost.exitCode, exitNotKnown, lost.stderr)
	}
	if want := "nori project create ... --request-key "; !strings.Contains(lost.stderr, want) {
		t.Errorf("printed %q, want it to have %q", lost.stderr, want)
	}
	if strings.Contains(lost.stderr, "blog") {
		t.Errorf("printed an argument: %s", lost.stderr)
	}
	key := printedKey.FindStringSubmatch(lost.stderr)
	if key == nil {
		t.Fatal("printed no key")
	}
	again := c.nori("", "project", "create", "blog", "--request-key", key[1])
	if again.exitCode != 0 {
		t.Errorf("with the key, it exited with %d: %s", again.exitCode, again.stderr)
	}
	if want := "Created the project blog.\n"; again.stdout != want {
		t.Errorf("with the key, it printed %q, want %q", again.stdout, want)
	}
}

func TestEveryChangeHasAnotherKey(t *testing.T) {
	t.Parallel()
	c := newComputer(t)
	keys := make(chan string, 2)
	c.signInToStandIn(func(w http.ResponseWriter, r *http.Request) {
		keys <- r.Header.Get(requestKeyHeader)
		w.WriteHeader(http.StatusBadGateway)
		io.WriteString(w, "<html>") //nolint:errcheck // the test looks at what nori does with it
	})

	last := ""
	for range 2 {
		r := c.nori("", "project", "create", "blog", "--json")
		if r.exitCode != exitNotKnown {
			t.Errorf("exited with %d, want %d", r.exitCode, exitNotKnown)
		}
		f := parseFailure(t, r.stderr)
		if want := "answer-lost"; f.Code != want {
			t.Errorf("the code is %q, want %q", f.Code, want)
		}
		used := <-keys
		if f.RequestKey != used {
			t.Errorf("the error has the key %q, and the request had %q", f.RequestKey, used)
		}
		if used == last {
			t.Errorf("the request had the key %q, as the one before", used)
		}
		last = used
	}
}
