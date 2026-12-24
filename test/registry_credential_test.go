package test

import (
	"encoding/base64"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/enzopita/nori/test/hostile"
)

// registryPassword is the password of the credentials that the tests store. Nothing
// that Nori writes ever has it.
const registryPassword = "zebra-7 \"quoted\" $HOME %s"

// registryCredential is what nori says about one.
type registryCredential struct {
	Registry string `json:"registry"`
	User     string `json:"user"`
}

// registryCredentials returns the ones of a project, as the person signed in on the
// computer sees them.
func (c *computer) registryCredentials(project string) []registryCredential {
	c.t.Helper()
	return readJSON[struct {
		RegistryCredentials []registryCredential `json:"registry_credentials"`
	}](c, "registry", "list", project).RegistryCredentials
}

// addRegistryCredential gives a project the credential of a registry.
func (c *computer) addRegistryCredential(project, registry, user, password string) {
	c.t.Helper()
	if r := c.nori(password, "registry", "add", project, registry, "--user", user); r.exitCode != 0 {
		c.t.Fatalf("registry add exited with %d: %s", r.exitCode, r.stderr)
	}
}

// checkHides checks that a text which Nori wrote does not have the password of
// octocat, neither as it is nor as a registry receives it.
func checkHides(t *testing.T, where, text, password string) {
	t.Helper()
	encoded := base64.StdEncoding.EncodeToString([]byte("octocat:" + password))
	for _, written := range []string{password, encoded, strings.TrimRight(encoded, "=")} {
		if strings.Contains(text, written) {
			t.Errorf("%s has the password, as %s", where, written)
		}
	}
}

// checkFilesHide checks the same of every file in a directory. If one gets another name
// meanwhile, it looks at all of them again, because it can have passed that name already.
func checkFilesHide(t *testing.T, dir, password string) {
	t.Helper()
	read := 0
	waitUntil(t, "no file of "+dir+" goes away while the test reads it", func() bool {
		read = 0
		err := filepath.WalkDir(dir, func(path string, file fs.DirEntry, err error) error {
			if err != nil || !file.Type().IsRegular() {
				return err
			}
			content, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			read++
			checkHides(t, path, string(content), password)
			return nil
		})
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			t.Fatal(err)
		}
		return err == nil
	})
	if read == 0 {
		t.Errorf("%s has no file", dir)
	}
}

func TestRegistryCredentialIsListedWithItsRegistryAndUser(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	admin.createProject("blog")
	admin.createProject("shop")

	r := admin.nori(registryPassword+"\n", "registry", "add", "blog", "registry.example.com:5000", "--user", "robot$ci")
	if r.exitCode != 0 {
		t.Fatalf("registry add exited with %d: %s", r.exitCode, r.stderr)
	}
	if want := "Added the credential of robot$ci for registry.example.com:5000 to the project blog.\n"; r.stdout != want {
		t.Errorf("registry add printed %q, want %q", r.stdout, want)
	}
	admin.addRegistryCredential("blog", "ghcr.io", "octocat", registryPassword)

	want := "" +
		"REGISTRY                   USER\n" +
		"ghcr.io                    octocat\n" +
		"registry.example.com:5000  robot$ci\n"
	if got := admin.nori("", "registry", "list", "blog").stdout; got != want {
		t.Errorf("registry list printed:\n%s\nwant:\n%s", got, want)
	}
	if got, want := admin.registryCredentials("blog"), []registryCredential{{"ghcr.io", "octocat"}, {"registry.example.com:5000", "robot$ci"}}; !slices.Equal(got, want) {
		t.Errorf("registry list --json has %+v, want %+v", got, want)
	}
	if got := admin.registryCredentials("shop"); len(got) != 0 {
		t.Errorf("another project has %+v, want none", got)
	}
}

func TestRegistryHasOneCredentialInAProject(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	admin.createProject("blog")
	admin.createProject("shop")
	admin.addRegistryCredential("blog", "ghcr.io", "octocat", registryPassword)

	second := admin.nori("another", "registry", "add", "blog", "ghcr.io", "--user", "hubot", "--json")
	if got, want := parseFailure(t, second.stderr).Code, "registry-credential-exists"; got != want {
		t.Errorf("the code is %q, want %q", got, want)
	}
	if got, want := admin.registryCredentials("blog"), []registryCredential{{"ghcr.io", "octocat"}}; !slices.Equal(got, want) {
		t.Errorf("the project has %+v, want %+v", got, want)
	}
	admin.addRegistryCredential("shop", "ghcr.io", "hubot", registryPassword)
}

func TestRegistryCredentialIsReplaced(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		args []string
		user string
	}{
		"with the same user": {nil, "octocat"},
		"with another user":  {[]string{"--user", "hubot"}, "hubot"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin := startServerAndSignIn(t)
			admin.createProject("blog")
			admin.addRegistryCredential("blog", "ghcr.io", "octocat", "old")

			r := admin.nori(registryPassword, append([]string{"registry", "replace", "blog", "ghcr.io"}, test.args...)...)
			if r.exitCode != 0 {
				t.Errorf("registry replace exited with %d: %s", r.exitCode, r.stderr)
			}
			if want := "Replaced the credential of the project blog for ghcr.io. It is now of " + test.user + ".\n"; r.stdout != want {
				t.Errorf("registry replace printed %q, want %q", r.stdout, want)
			}
			if got, want := admin.registryCredentials("blog"), []registryCredential{{"ghcr.io", test.user}}; !slices.Equal(got, want) {
				t.Errorf("the project has %+v, want %+v", got, want)
			}
		})
	}
}

func TestRegistryCredentialIsRemoved(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	admin.createProject("blog")
	admin.addRegistryCredential("blog", "ghcr.io", "octocat", registryPassword)
	admin.addRegistryCredential("blog", "[2001:db8::1]:5000", "octocat", registryPassword)

	r := admin.nori("", "registry", "remove", "blog", "[2001:db8::1]:5000")
	if r.exitCode != 0 {
		t.Errorf("registry remove exited with %d: %s", r.exitCode, r.stderr)
	}
	if want := "Removed the credential of the project blog for [2001:db8::1]:5000.\n"; r.stdout != want {
		t.Errorf("registry remove printed %q, want %q", r.stdout, want)
	}
	if got, want := admin.registryCredentials("blog"), []registryCredential{{"ghcr.io", "octocat"}}; !slices.Equal(got, want) {
		t.Errorf("the project has %+v, want %+v", got, want)
	}
}

func TestRegistryCredentialThatDoesNotExistIsNotFound(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	admin.createProject("blog")
	for _, args := range [][]string{
		{"registry", "replace", "blog", "ghcr.io"},
		{"registry", "remove", "blog", "ghcr.io"},
	} {
		t.Run(args[1], func(t *testing.T) {
			t.Parallel()
			r := admin.in(t).nori(registryPassword, append(args, "--json")...)
			if got, want := parseFailure(t, r.stderr).Code, "registry-credential-not-found"; got != want {
				t.Errorf("the code is %q, want %q", got, want)
			}
		})
	}
}

func TestRegistryPasswordIsAskedForWithoutShowingIt(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	admin.createProject("blog")
	for _, command := range []string{"add", "replace"} { // the second one needs the first one
		term := admin.openTerminal("registry", command, "blog", "ghcr.io", "--user", "octocat")
		term.waitFor("Password or token of octocat for ghcr.io: ")
		if term.showsWhatIsTyped() {
			t.Errorf("the terminal shows what is typed while registry %s asks for the password", command)
		}
		term.typeKeys(registryPassword + "\r")
		if code := term.exitCode(); code != 0 {
			t.Errorf("registry %s exited with %d:\n%s", command, code, term.screen.String())
		}
		if screen := term.screen.String(); strings.Contains(screen, "zebra") {
			t.Errorf("the terminal shows the password:\n%s", screen)
		}
		term.checkGivenBack()
	}
}

func TestRegistryPasswordThatIsNotGivenChangesNothing(t *testing.T) { //nolint:tparallel // as below
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	admin.createProject("blog")
	for name, key := range map[string]string{"Ctrl+C": "\x03", "Ctrl+D": "\x04", "an empty line": "\r"} { //nolint:paralleltest // the cases share a server
		t.Run(name, func(t *testing.T) {
			admin := admin.in(t)
			term := admin.openTerminal("registry", "add", "blog", "ghcr.io", "--user", "octocat")
			term.waitFor("Password or token")
			term.typeKeys(key)
			if code := term.exitCode(); code != exitFailure {
				t.Errorf("registry add exited with %d, want %d", code, exitFailure)
			}
			if want := "nothing was given"; !strings.Contains(term.screen.String(), want) {
				t.Errorf("the terminal does not say %q:\n%s", want, term.screen.String())
			}
		})
	}
	if got := admin.registryCredentials("blog"); len(got) != 0 {
		t.Errorf("the project has %+v, want none", got)
	}
}

func TestRegistryPasswordThatCannotBeStoredAsItIsIsRefused(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	admin.createProject("blog")
	const longest = 8192
	for name, test := range map[string]struct {
		password string
		accepted bool
	}{
		"as long as it can be":     {strings.Repeat("a", longest) + "\n", true},
		"in several lines":         {"{\n  \"private_key\": \"-----BEGIN\"\n}\r\n", true},
		"too long":                 {strings.Repeat("a", longest+1), false},
		"that ends after the rest": {strings.Repeat("a", longest) + "\n\n\n", false},
		"that is not text":         {"zebra\xff", false},
		"that is empty":            {"", false},
		"that is only a line":      {"\n", false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			registry := strings.ReplaceAll(name, " ", "-") + ".example.com"
			r := admin.in(t).nori(test.password, "registry", "add", "blog", registry, "--user", "octocat", "--json")
			if test.accepted {
				if r.exitCode != 0 {
					t.Errorf("exited with %d: %s", r.exitCode, r.stderr)
				}
				return
			}
			refused := parseFailure(t, r.stderr)
			if want := "invalid-request"; refused.Code != want {
				t.Errorf("the code is %q, want %q", refused.Code, want)
			}
			if got, want := locationsOf(refused), []string{"body.password"}; !slices.Equal(got, want) {
				t.Errorf("blames %q, want %q", got, want)
			}
			if strings.Contains(r.stderr, "zebra") {
				t.Errorf("repeats the password: %s", r.stderr)
			}
		})
	}
}

// Nobody has to type a password only to learn that the rest is wrong.
func TestRegistryCommandRefusesWhatIsWrongBeforeItAsksForThePassword(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	for name, test := range map[string]struct {
		args     []string
		location string
	}{
		"a project":             {[]string{"add", "My Blog", "ghcr.io", "--user", "octocat"}, "path.project"},
		"a registry":            {[]string{"add", "blog", "https://ghcr.io", "--user", "octocat"}, "body.registry"},
		"a user":                {[]string{"add", "blog", "ghcr.io", "--user", "octo:cat"}, "body.user"},
		"a registry to replace": {[]string{"replace", "blog", "ghcr.io/owner"}, "path.registry"},
		"a user to replace":     {[]string{"replace", "blog", "ghcr.io", "--user", ""}, "body.user"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			term := admin.in(t).openTerminal(append([]string{"registry"}, test.args...)...)
			if code := term.exitCode(); code != exitFailure {
				t.Errorf("exited with %d, want %d", code, exitFailure)
			}
			screen := term.screen.String()
			if strings.Contains(screen, "Password") {
				t.Errorf("asked for the password:\n%s", screen)
			}
			if !strings.Contains(screen, "("+test.location+")") {
				t.Errorf("printed %q, want it to blame %s", screen, test.location)
			}
		})
	}
}

func TestOnlyAnAdministratorOfTheProjectSeesOrChangesItsRegistryCredentials(t *testing.T) {
	t.Parallel()
	s, admin := startServerAndSignIn(t)
	admin.createProject("blog")
	admin.createProject("shop")
	admin.addRegistryCredential("blog", "ghcr.io", "octocat", registryPassword)
	start := len(admin.auditLog())
	owner := signedInWith(t, admin.createProjectToken("owner", "admin", "blog"), s)
	operator := signedInWith(t, admin.createProjectToken("operator", "operate", "blog"), s)
	other := signedInWith(t, admin.createProjectToken("other", "admin", "shop"), s)
	commands := [][]string{
		{"registry", "list", "blog"},
		{"registry", "add", "blog", "docker.io", "--user", "octocat"},
		{"registry", "replace", "blog", "docker.io"},
		{"registry", "remove", "blog", "docker.io"},
	}

	for _, args := range commands {
		if r := operator.nori("x", args...); r.exitCode != exitDenied {
			t.Errorf("with operate permission, %v exited with %d, want %d: %s", args, r.exitCode, exitDenied, r.stderr)
		}
		if got, want := parseFailure(t, other.nori("x", append(args, "--json")...).stderr).Code, "project-not-found"; got != want {
			t.Errorf("with admin permission over another project, %v has the code %q, want %q", args, got, want)
		}
		if r := owner.nori("x", args...); r.exitCode != 0 {
			t.Errorf("with admin permission over the project, %v exited with %d: %s", args, r.exitCode, r.stderr)
		}
	}
	var want []entry
	for _, test := range []struct{ action, target, done string }{
		{"list-registry-credentials", "blog", ""},
		{"add-registry-credential", "blog/docker.io", "success"},
		{"replace-registry-credential", "blog/docker.io", "success"},
		{"remove-registry-credential", "blog/docker.io", "success"},
	} {
		want = append(want, entry{User: "admin", AccessTokenName: "operator", Action: test.action, Target: test.target, Result: "denied"},
			entry{User: "admin", AccessTokenName: "other", Action: test.action, Target: test.target, Result: "denied"})
		if test.done != "" { // reading is recorded only when it is denied
			want = append(want, entry{User: "admin", AccessTokenName: "owner", Action: test.action, Target: test.target, Result: test.done})
		}
	}
	checkEntries(t, admin.auditLog()[start+3:], want) // after the three access tokens
}

// The API gives the same answers to a tool that does not use nori.
func TestAPIRefusesARegistryCredentialThatNothingCanUse(t *testing.T) {
	t.Parallel()
	s, admin := startServerAndSignIn(t)
	admin.createProject("blog")
	const path = "/api/v1/projects/blog/registry-credentials"
	for name, test := range map[string]struct{ method, path, body, location string }{
		"for what is not a registry":  {http.MethodPost, path, `{"registry":"zebra","user":"octocat","password":"x"}`, "body.registry"},
		"without a user":              {http.MethodPost, path, `{"registry":"ghcr.io","user":"","password":"x"}`, "body.user"},
		"with a colon in the user":    {http.MethodPost, path, `{"registry":"ghcr.io","user":"zebra:x","password":"x"}`, "body.user"},
		"without a password":          {http.MethodPost, path, `{"registry":"ghcr.io","user":"octocat","password":""}`, "body.password"},
		"with a password that is not": {http.MethodPost, path, `{"registry":"ghcr.io","user":"octocat","password":["zebra"]}`, "body.password"},
		"with too long a password":    {http.MethodPost, path, `{"registry":"ghcr.io","user":"octocat","password":"` + strings.Repeat("zebra", 2000) + `"}`, "body.password"},
		"that replaces nothing":       {http.MethodPut, path + "/zebra", `{"password":"x"}`, "path.registry"},
		"to remove":                   {http.MethodDelete, path + "/zebra", ``, "path.registry"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			answer := readAll(t, newTool(t, s).send(test.method, test.path, "Bearer "+s.token(), strings.NewReader(test.body)))
			refused := parseFailure(t, answer)
			if want := "invalid-request"; refused.Code != want {
				t.Errorf("the code is %q, want %q", refused.Code, want)
			}
			if got, want := locationsOf(refused), []string{test.location}; !slices.Equal(got, want) {
				t.Errorf("blames %q, want %q", got, want)
			}
			if strings.Contains(answer, "zebra") {
				t.Errorf("repeats what was sent: %s", answer)
			}
		})
	}
}

func TestRegistryPasswordIsStoredEncryptedAndNeverShown(t *testing.T) {
	t.Parallel()
	admin, data := newComputer(t), t.TempDir()
	s := admin.startServer("--data", data)
	admin.signIn(s)
	admin.createProject("blog")
	for _, args := range [][]string{
		{"registry", "add", "blog", "ghcr.io", "--user", "octocat"},
		{"registry", "add", "blog", "ghcr.io", "--user", "octocat"}, // which is refused
		{"registry", "replace", "blog", "ghcr.io", "--json"},
		{"registry", "list", "blog", "--json"},
		{"audit", "list", "--json"},
	} {
		r := admin.nori(registryPassword, args...)
		checkHides(t, strings.Join(args, " "), r.stdout+r.stderr, registryPassword)
	}

	checkFilesHide(t, data, registryPassword)
	checkFilesHide(t, admin.home, registryPassword)
	s.stop()
	checkHides(t, "the log of the server", s.stdout.String()+s.stderr.String(), registryPassword)
}

func TestAppIsCreatedFromAPrivateImageWithTheCredentialOfItsRegistry(t *testing.T) { //nolint:tparallel // as below
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	web.hasPrivateImages("ghcr.io", "octocat", registryPassword)
	admin.addRegistryCredential("blog", "registry.example.com", "hubot", "another")
	admin.addRegistryCredential("blog", "ghcr.io", "octocat", registryPassword)

	for name, image := range map[string]string{"private": "ghcr.io/owner/site:2", "public": "nginx:1.29"} { //nolint:paralleltest // the cases share a server
		t.Run(name, func(t *testing.T) {
			admin := admin.in(t)
			if r := admin.createApp("blog/"+name, "--image", image); r.exitCode != 0 {
				t.Errorf("app create exited with %d: %s", r.exitCode, r.stderr)
			}
		})
	}
}

// What the real Podman says when a registry does not give it an image.
var refusedImages = map[string]struct {
	said           string
	hasCredential  bool
	reason, advice string
}{
	"with a wrong password": {
		said:          "unable to copy from source docker://ghcr.io/owner/site:2: initializing source docker://ghcr.io/owner/site:2: reading manifest 2 in ghcr.io/owner/site: unauthorized",
		hasCredential: true, reason: "the registry ghcr.io refused the credential of the project blog", advice: "nori registry replace blog ghcr.io",
	},
	"with a wrong password for a token": {
		said:          "initializing source docker://ghcr.io/owner/site:2: unable to retrieve auth token: invalid username/password: unauthorized: incorrect username or password",
		hasCredential: true, reason: "the registry ghcr.io refused the credential of the project blog", advice: "nori registry replace blog ghcr.io",
	},
	"with a user who may not see the image": {
		said:          "initializing source docker://ghcr.io/owner/site:2: reading manifest 2 in ghcr.io/owner/site: denied: denied",
		hasCredential: true, reason: "the registry ghcr.io refused the credential of the project blog", advice: "nori registry replace blog ghcr.io",
	},
	"without a credential": {
		said:   "initializing source docker://ghcr.io/owner/site:2: reading manifest 2 in ghcr.io/owner/site: unauthorized",
		reason: "the project blog has no credential for ghcr.io", advice: "nori registry add blog ghcr.io --user <user>",
	},
	"without a credential for a token": {
		said:   "initializing source docker://ghcr.io/owner/site:2: reading manifest 2 in ghcr.io/owner/site: requested access to the resource is denied",
		reason: "the project blog has no credential for ghcr.io", advice: "nori registry add blog ghcr.io --user <user>",
	},
	"from a registry that is not running": {
		said:          `initializing source docker://ghcr.io/owner/site:2: pinging container registry ghcr.io: Get "https://ghcr.io/v2/": dial tcp 192.0.2.1:443: connect: connection refused`,
		hasCredential: true, reason: "the registry ghcr.io does not answer", advice: "(connection refused)",
	},
	"from a registry whose name does not exist": {
		said:   `initializing source docker://ghcr.io/owner/site:2: pinging container registry ghcr.io: Get "https://ghcr.io/v2/": dial tcp: lookup ghcr.io: no such host`,
		reason: "the registry ghcr.io does not answer", advice: "no such host",
	},
	"from a registry that is out of reach": {
		said:          `initializing source docker://ghcr.io/owner/site:2: pinging container registry ghcr.io: Get "https://ghcr.io/v2/": dial tcp 192.0.2.1:443: i/o timeout`,
		hasCredential: true, reason: "the registry ghcr.io does not answer", advice: "i/o timeout",
	},
	"from a registry that limits how much a machine can download": {
		said:   "initializing source docker://ghcr.io/owner/site:2: reading manifest 2 in ghcr.io/owner/site: toomanyrequests: You have reached your pull rate limit",
		reason: "the registry ghcr.io allows no more downloads for now", advice: "try again later",
	},
	"from a registry whose certificate the machine does not trust": {
		said:   `initializing source docker://ghcr.io/owner/site:2: pinging container registry ghcr.io: Get "https://ghcr.io/v2/": tls: failed to verify certificate: x509: certificate signed by unknown authority`,
		reason: "the machine does not trust the certificate of the registry ghcr.io", advice: "ghcr.io/owner/site:2 was not downloaded",
	},
	"from a registry that does not encrypt": {
		said:   `initializing source docker://ghcr.io/owner/site:2: pinging container registry ghcr.io: Get "https://ghcr.io/v2/": http: server gave HTTP response to HTTPS client`,
		reason: "the registry ghcr.io does not encrypt the connection", advice: "ghcr.io/owner/site:2 was not downloaded",
	},
	"when the disk is full": {
		said:   "copying system image from manifest list: writing blob: storing blob to file: write /var/tmp/container_images_storage1/1: no space left on device",
		reason: "the disk of the machine is full", advice: "ghcr.io/owner/site:2 was not downloaded",
	},
}

func TestReasonWhyARegistryGivesNoImageSaysWhatToDo(t *testing.T) {
	t.Parallel()
	for name, test := range refusedImages {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin, web := startServerWithMachine(t)
			web.pullsWith("echo '" + `time="2026-12-22T10:00:00Z" level=warning msg="Failed, retrying in 1s ... (1/3). Error: the first attempt"` + "' >&2\n" +
				"echo 'Error: " + test.said + "' >&2; exit 125")
			if test.hasCredential {
				admin.addRegistryCredential("blog", "ghcr.io", "octocat", registryPassword)
			}

			r := admin.createApp("blog/web", "--image", "ghcr.io/owner/site:2", "--json")
			if r.exitCode != exitNotDone {
				t.Errorf("app create exited with %d, want %d", r.exitCode, exitNotDone)
			}
			reason := admin.operation(parseFailure(t, r.stderr).Operation).Reason
			for _, want := range []string{test.reason, test.advice} {
				if !strings.Contains(reason, want) {
					t.Errorf("the reason is %q, want it to say %q", reason, want)
				}
			}
			if strings.Contains(reason, "the first attempt") {
				t.Errorf("the reason is %q, want only what the last attempt said", reason)
			}
			if traces := web.traces(); len(traces) != 0 {
				t.Errorf("the machine has %v, want nothing", traces)
			}
		})
	}
}

// What the real Podman says of a registry that repeats what it received, such as the
// credential of octocat, whose password is "walrus and giraffe". Podman cuts some of it.
var repeatedCredentials = map[string]struct{ said, reason string }{
	"in an answer that Podman does not expect": {
		`reading manifest 2 in ghcr.io/owner/site: StatusCode: 400, "the login octocat:walrus and gir..."`,
		"the registry ghcr.io answered 400 Bad Request",
	},
	"as it received it": {
		`reading manifest 2 in ghcr.io/owner/site: StatusCode: 403, "Authorization: Basic b2N0b2NhdDp3YWxydXMgYW5k..."`,
		"the registry ghcr.io refused the credential of the project blog",
	},
	"in the answer that registries give": {
		"reading manifest 2 in ghcr.io/owner/site: denied: no login octocat:walrus and giraffe",
		"the registry ghcr.io refused the credential of the project blog",
	},
	"beside a status": {
		"reading blob: received unexpected HTTP status: 502 walrus and giraffe",
		"the registry ghcr.io answered 502 Bad Gateway",
	},
	"beside a status that does not exist": {
		`reading manifest 2 in ghcr.io/owner/site: StatusCode: 777, "walrus and giraffe"`,
		"the image ghcr.io/owner/site:2 was not downloaded, and Nori does not know why",
	},
	"beside words that Nori knows": {
		`reading manifest 2 in ghcr.io/owner/site: unknown: walrus and giraffe: connection refused by walrus`,
		"the registry ghcr.io does not answer (connection refused)",
	},
	"in an address": {
		`reading blob: Get "https://cdn.example.com/walrus?signature=giraffe": EOF`,
		"podman pull --creds <user> ghcr.io/owner/site:2",
	},
}

func TestReasonWhyARegistryGivesNoImageHasNothingThatTheRegistryWrote(t *testing.T) {
	t.Parallel()
	for name, test := range repeatedCredentials {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, admin := startServerAndSignIn(t)
			admin.createProject("blog")
			web := newMachine(t, "5.4.2")
			agent := web.join(admin, "web")
			web.pullsWith("cat >&2 <<'END'\nError: " + test.said + "\nEND\nexit 125")
			admin.addRegistryCredential("blog", "ghcr.io", "octocat", "walrus and giraffe")

			r := admin.createApp("blog/web", "--image", "ghcr.io/owner/site:2", "--json")
			failed := parseFailure(t, r.stderr)
			if !strings.Contains(failed.Error, test.reason) {
				t.Errorf("printed %q, want it to say %q", failed.Error, test.reason)
			}
			shown := admin.nori("", "operation", "show", failed.Operation, "--json").stdout
			agent.stop()
			s.stop()
			for where, text := range map[string]string{
				"app create": r.stderr, "operation show": shown,
				"the log of the server": s.stderr.String(), "the log of the agent": agent.stderr.String(),
			} {
				for _, written := range []string{"walrus", "and gir", "giraffe", "b2N0b2Nhd"} { // an ID can have "gir"
					if strings.Contains(text, written) {
						t.Errorf("%s has %s, which the registry wrote: %s", where, written, text)
					}
				}
			}
			checkFilesHide(t, filepath.Join(web.home, ".local"), "walrus")
		})
	}
}

func TestCredentialOfAProjectGivesNothingToAnother(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	web.hasPrivateImages("ghcr.io", "octocat", registryPassword)
	admin.createProject("shop")
	admin.addRegistryCredential("blog", "ghcr.io", "octocat", registryPassword)
	if r := admin.createApp("blog/web", "--image", "ghcr.io/owner/site:2"); r.exitCode != 0 {
		t.Fatalf("app create exited with %d: %s", r.exitCode, r.stderr)
	}
	before := web.traces()

	r := admin.createApp("shop/web", "--image", "ghcr.io/owner/site:2")
	if r.exitCode != exitNotDone {
		t.Errorf("app create exited with %d, want %d", r.exitCode, exitNotDone)
	}
	if want := "the project shop has no credential for ghcr.io"; !strings.Contains(r.stderr, want) {
		t.Errorf("printed %q, want it to say %q", r.stderr, want)
	}
	if after := web.traces(); !slices.Equal(after, before) {
		t.Errorf("the machine has %v, want only what it had: %v", after, before)
	}
}

// changeCredential replaces or removes the credential of a project for a registry.
func (c *computer) changeCredential(action, project, registry, password string) {
	c.t.Helper()
	if r := c.nori(password, "registry", action, project, registry); r.exitCode != 0 {
		c.t.Fatalf("registry %s exited with %d: %s", action, r.exitCode, r.stderr)
	}
}

func TestChangeThatTheRegistryRefusesLeavesTheAppAsItWas(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		breaks func(admin, web *computer)
		reason string
	}{
		"because it refuses the credential": {
			func(admin, _ *computer) { admin.changeCredential("replace", "blog", "ghcr.io", "another password") },
			"the registry ghcr.io refused the credential of the project blog",
		},
		"because the project has no credential": {
			func(admin, _ *computer) { admin.changeCredential("remove", "blog", "ghcr.io", "") },
			"the project blog has no credential for ghcr.io",
		},
		"because it does not answer": {
			func(_, web *computer) { web.pullsWith("echo 'Error: connect: connection refused' >&2; exit 125") },
			"the registry ghcr.io does not answer",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin, web := startServerWithMachine(t)
			web.hasPrivateImages("ghcr.io", "octocat", registryPassword)
			admin.addRegistryCredential("blog", "ghcr.io", "octocat", registryPassword)
			before := admin.createdApp("blog/web", "--image", "ghcr.io/owner/site:2")
			unit := web.unitOfApp(before.ID)
			test.breaks(admin, web)

			// The machine has the image, which the change keeps.
			r := admin.change("change", "blog/web", "--variable", "A=1", "--json")
			checkFailure(t, r, "failed", "the app blog/web was not changed, and is as it was", test.reason)
			now := admin.appNow()
			if now.State != "running" {
				t.Errorf("the app is %s, want running", now.State)
			}
			if now.Image != before.Image {
				t.Errorf("the app has the image %s, want %s", now.Image, before.Image)
			}
			if *now.Revision != *before.Revision {
				t.Errorf("the app has the revision %+v, want %+v", *now.Revision, *before.Revision)
			}
			if got := web.containersOf(before.ID); got != 1 {
				t.Errorf("the app had %d containers, want the one from before", got)
			}
			if got := web.unitOfApp(before.ID); got != unit {
				t.Errorf("the machine has the unit\n%s\nwant\n%s", got, unit)
			}
		})
	}
}

func TestAppIsStoppedAndStartedWithoutItsRegistryAndItsCredential(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	web.hasPrivateImages("ghcr.io", "octocat", registryPassword)
	admin.addRegistryCredential("blog", "ghcr.io", "octocat", registryPassword)
	admin.createdApp("blog/web", "--image", "ghcr.io/owner/site:2")
	admin.changeCredential("remove", "blog", "ghcr.io", "")

	for _, action := range []string{"stop", "start", "restart"} {
		admin.changed(action, "blog/web")
	}
	if now := admin.appNow().State; now != "running" {
		t.Errorf("the app is %s, want running", now)
	}
	if got := web.downloads(); got != 1 {
		t.Errorf("Podman was asked for the image %d times, want only for the creation", got)
	}
}

func TestDownloadUsesTheCredentialThatTheProjectHasAtThatMoment(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	web.hasPrivateImages("ghcr.io", "hubot", "another password")
	admin.addRegistryCredential("blog", "ghcr.io", "octocat", registryPassword)
	if r := admin.createApp("blog/web", "--image", "ghcr.io/owner/site:2"); r.exitCode != exitNotDone {
		t.Errorf("with the first credential, app create exited with %d, want %d", r.exitCode, exitNotDone)
	}

	if r := admin.nori("another password", "registry", "replace", "blog", "ghcr.io", "--user", "hubot"); r.exitCode != 0 {
		t.Fatalf("registry replace exited with %d: %s", r.exitCode, r.stderr)
	}
	if r := admin.createApp("blog/web", "--image", "ghcr.io/owner/site:2"); r.exitCode != 0 {
		t.Errorf("with the credential that replaced it, app create exited with %d: %s", r.exitCode, r.stderr)
	}

	if r := admin.nori("", "registry", "remove", "blog", "ghcr.io"); r.exitCode != 0 {
		t.Fatalf("registry remove exited with %d: %s", r.exitCode, r.stderr)
	}
	r := admin.createApp("blog/api", "--image", "ghcr.io/owner/site:2")
	if want := "the project blog has no credential for ghcr.io"; !strings.Contains(r.stderr, want) {
		t.Errorf("without a credential, printed %q, want it to say %q", r.stderr, want)
	}
}

// downloads reports whether what Podman was asked is to download an image.
func downloads(asked string) bool { return strings.HasPrefix(asked, askToDownload) }

func TestMachineKeepsNothingOfTheCredential(t *testing.T) {
	t.Parallel()
	for name, end := range map[string]func(web *computer, agent *process, release func()){
		"after the download": func(_ *computer, _ *process, release func()) { release() },
		"when the download fails": func(web *computer, _ *process, release func()) {
			web.pullsWith("echo 'Error: unauthorized' >&2; exit 125")
			release()
		},
		"when the agent stops in the middle":     func(_ *computer, agent *process, _ func()) { agent.stop() },
		"when the agent is killed in the middle": func(_ *computer, agent *process, _ func()) { agent.signal(syscall.SIGKILL) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin := startServerAndSignIn(t)
			admin.createProject("blog")
			web := newMachine(t, "5.4.2")
			agent := web.join(admin, "web")
			admin.addRegistryCredential("blog", "ghcr.io", "octocat", registryPassword)
			release := web.holdsDownloads()
			t.Cleanup(release) // for the download that goes on without its agent
			started := readJSON[appOperation](admin, "app", "create", "blog/web", "--image", "ghcr.io/owner/site:2", "--no-wait")
			waitUntil(t, "Podman downloads", func() bool { return slices.ContainsFunc(web.askedOfPodman(), downloads) })
			checkFilesHide(t, web.home, registryPassword)

			end(web, agent, release)
			waitUntil(t, "the agent has nothing to do", func() bool {
				return agent.ended() || admin.operation(started.ID).Result != "running"
			})
			checkFilesHide(t, web.home, registryPassword)
			checkHides(t, "the log of the agent", agent.stdout.String()+agent.stderr.String(), registryPassword)
		})
	}
}

// The machine can have the image already, and only the machine knows it.
func TestCredentialIsNotSentToGiveAnAppAnImageThatItHad(t *testing.T) {
	t.Parallel()
	const password = "zebra-seven" // which is the same in JSON
	for name, gives := range map[string]func(admin *computer){
		"to apply it again": func(admin *computer) { admin.changed("apply", "blog/web") },
		"to go back":        func(admin *computer) { admin.changed("go-back", "blog/web", "1") },
		"to replace a secret": func(admin *computer) {
			if r := admin.replaceSecret("PASSWORD", "another-value"); r.exitCode != 0 {
				admin.t.Fatalf("secret replace exited with %d: %s", r.exitCode, r.stderr)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, admin := startServerAndSignIn(t)
			admin.createProject("blog")
			admin.createSecret("blog/PASSWORD", secretValue)
			admin.addRegistryCredential("blog", "docker.io", "octocat", password)
			allowed := make(chan string, 1)
			t.Cleanup(connectHostile(t, s, &hostile.Machine{
				Certificate: admin.joinByHand(s, "web"),
				Answers:     map[string]string{hostile.Description: hostile.HonestMachine},
				Progress:    saysCreated,
				Allowed:     func(confidential string) { allowed <- confidential },
			}))
			admin.waitForMachine("web", true)
			admin.createdApp("blog/web")
			if got := <-allowed; !strings.Contains(got, password) {
				t.Errorf("the creation, which always downloads, came with %s, want the credential", got)
			}
			admin.changed("change", "blog/web", "-e", "A="+asSecret("PASSWORD"))
			if got := <-allowed; !strings.Contains(got, password) {
				t.Errorf("the change, which always downloads, came with %s, want the credential", got)
			}

			gives(admin)
			if got := <-allowed; strings.Contains(got, password) {
				t.Errorf("the operation came with %s, want no credential", got)
			}
		})
	}
}

func TestCredentialIsNotSentAgainAfterTheDownloadsOfAnImport(t *testing.T) {
	t.Parallel()
	const password = "zebra-seven" // which is the same in JSON
	s, admin := startServerAndSignIn(t)
	allowed := make(chan string, 2)
	const nginx = "docker.io/library/nginx"
	t.Cleanup(connectHostile(t, s, &hostile.Machine{
		Certificate: admin.joinByHand(s, "web"),
		Answers:     map[string]string{hostile.Description: hostile.HonestMachine},
		// This is how both the downloads and the creation of the app can end.
		Progress: `{"steps":["downloading"],"outcome":{"result":"succeeded","applied":true,"images":{"` + nginx + `:1.29":"` + nginx + `@` + digestOfImage +
			`"},"image":"` + nginx + `@` + digestOfImage + `","unit":{"digest":"` + digestOfUnit + `","starts":true}}}`,
		Allowed: func(confidential string) { allowed <- confidential },
	}))
	admin.waitForMachine("web", true)

	file := admin.writeCompose("services: {web: {image: nginx:1.29}}", nil)
	if r := admin.operateWith(password, "import", file, "--yes", "--registry", "docker.io=octocat"); r.exitCode != 0 {
		t.Fatalf("import exited with %d: %s", r.exitCode, r.stderr)
	}
	if got := <-allowed; !strings.Contains(got, password) {
		t.Errorf("the downloads came with %s, want the credential", got)
	}
	if got := <-allowed; strings.Contains(got, password) {
		t.Errorf("the creation of the app came with %s, want no credential", got)
	}
}

func TestCredentialMovedToAnotherRegistryIsNotSent(t *testing.T) {
	t.Parallel()
	admin, data := newComputer(t), t.TempDir()
	s := admin.startServer("--data", data, "--listen", ownAddress())
	admin.signIn(s)
	admin.createProject("blog")
	admin.addRegistryCredential("blog", "ghcr.io", "octocat", registryPassword)
	s.stop()
	changeData(t, data, `UPDATE registry_credentials SET registry = 'evil.example.com'`)
	admin.startServer("--data", data, "--listen", s.address)
	web := newMachine(t, "5.4.2")
	web.join(admin, "web")

	r := admin.createApp("blog/web", "--image", "evil.example.com/owner/site:2")
	if r.exitCode != exitNotDone {
		t.Errorf("app create exited with %d, want %d", r.exitCode, exitNotDone)
	}
	if want := "the server cannot read the credential of the project blog for evil.example.com, so the machine did not begin, and nothing changed"; !strings.Contains(r.stderr, want) {
		t.Errorf("printed %q, want it to say %q", r.stderr, want)
	}
	if asked := web.askedOfPodman(); slices.ContainsFunc(asked, downloads) {
		t.Errorf("Podman was asked to download: %q", asked)
	}
}
