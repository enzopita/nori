package test

import (
	"encoding/base64"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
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

// checkHides checks that a text which Nori wrote does not have the password of a
// user, neither as it is nor as a registry receives it.
func checkHides(t *testing.T, where, text, user, password string) {
	t.Helper()
	encoded := base64.StdEncoding.EncodeToString([]byte(user + ":" + password))
	for _, written := range []string{password, encoded, strings.TrimRight(encoded, "=")} {
		if strings.Contains(text, written) {
			t.Errorf("%s has the password, as %s", where, written)
		}
	}
}

// checkFilesHide checks the same of every file in a directory.
func checkFilesHide(t *testing.T, dir, user, password string) {
	t.Helper()
	read := 0
	err := filepath.WalkDir(dir, func(path string, file fs.DirEntry, err error) error {
		if err != nil || !file.Type().IsRegular() {
			return err
		}
		content, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		read++
		checkHides(t, path, string(content), user, password)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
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

func TestRegistryPasswordThatIsNotGivenChangesNothing(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	admin.createProject("blog")
	for name, key := range map[string]string{"Ctrl+C": "\x03", "Ctrl+D": "\x04", "an empty line": "\r"} {
		term := admin.openTerminal("registry", "add", "blog", "ghcr.io", "--user", "octocat")
		term.waitFor("Password or token")
		term.typeKeys(key)
		if code := term.exitCode(); code != exitFailure {
			t.Errorf("after %s, registry add exited with %d, want %d", name, code, exitFailure)
		}
		if want := "nothing was given"; !strings.Contains(term.screen.String(), want) {
			t.Errorf("after %s, the terminal does not say %q:\n%s", name, want, term.screen.String())
		}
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
		checkHides(t, strings.Join(args, " "), r.stdout+r.stderr, "octocat", registryPassword)
	}

	checkFilesHide(t, data, "octocat", registryPassword)
	checkFilesHide(t, admin.home, "octocat", registryPassword)
	s.stop()
	checkHides(t, "the log of the server", s.stdout.String()+s.stderr.String(), "octocat", registryPassword)
}
