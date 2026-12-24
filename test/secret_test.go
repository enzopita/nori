package test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// secretValue is the one of the secrets that the tests store, unless another one
// matters. Nothing that Nori writes ever has it.
const secretValue = "walrus-7 \"quoted\" $HOME %s"

// shownSecret is what nori says about a secret.
type shownSecret struct {
	ID        string   `json:"id"`
	Project   string   `json:"project"`
	Name      string   `json:"name"`
	ChangedAt string   `json:"changed_at"`
	Apps      []string `json:"apps"`
	Value     string   `json:"value"`
}

// secrets returns the ones of a project, as the person signed in on the computer sees
// them.
func (c *computer) secrets(project string) []shownSecret {
	c.t.Helper()
	return readJSON[struct {
		Secrets []shownSecret `json:"secrets"`
	}](c, "secret", "list", project).Secrets
}

// secretNames returns only their names.
func (c *computer) secretNames(project string) []string {
	c.t.Helper()
	var names []string
	for _, s := range c.secrets(project) {
		names = append(names, s.Name)
	}
	return names
}

// createSecret stores a value in a project, such as blog/PASSWORD.
func (c *computer) createSecret(name, value string) {
	c.t.Helper()
	if r := c.nori(value, "secret", "create", name); r.exitCode != 0 {
		c.t.Fatalf("secret create exited with %d: %s", r.exitCode, r.stderr)
	}
}

// createSecretExactly stores a value in the project blog with the API, which takes
// nothing out of it.
func (tool *tool) createSecretExactly(token, name, value string) {
	tool.t.Helper()
	searchFor(tool.t, value)
	body, err := json.Marshal(map[string]string{"name": name, "value": value})
	if err != nil {
		tool.t.Fatal(err)
	}
	response := tool.send(http.MethodPost, "/api/v1/projects/blog/secrets", "Bearer "+token, bytes.NewReader(body))
	if response.StatusCode != http.StatusCreated {
		tool.t.Fatalf("the server answered %s: %s", response.Status, readAll(tool.t, response))
	}
}

func TestSecretIsListedWithoutItsValue(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	admin.createProject("blog")
	admin.createProject("shop")
	before := time.Now().Truncate(time.Second)

	r := admin.nori(secretValue+"\n", "secret", "create", "blog/DB_PASSWORD")
	if r.exitCode != 0 {
		t.Fatalf("secret create exited with %d: %s", r.exitCode, r.stderr)
	}
	if want := "Created the secret DB_PASSWORD in the project blog. Its apps use it as ${DB_PASSWORD}.\n"; r.stdout != want {
		t.Errorf("secret create printed %q, want %q", r.stdout, want)
	}
	admin.createSecret("blog/API_KEY", secretValue)

	listed := admin.secrets("blog")
	if got, want := admin.secretNames("blog"), []string{"API_KEY", "DB_PASSWORD"}; !slices.Equal(got, want) {
		t.Fatalf("secret list --json has %q, want %q", got, want)
	}
	for _, s := range listed {
		changed, err := time.Parse(time.RFC3339, s.ChangedAt)
		if err != nil {
			t.Fatal(err)
		}
		if changed.Before(before) {
			t.Errorf("%s changed at %s, before it was created", s.Name, s.ChangedAt)
		}
		if changed.After(time.Now()) {
			t.Errorf("%s changed at %s, which has not come yet", s.Name, s.ChangedAt)
		}
		if s.Project != "blog" {
			t.Errorf("%s is of the project %q, want blog", s.Name, s.Project)
		}
	}
	want := "" +
		"NAME         USED BY  CHANGED\n" +
		"API_KEY      -        " + listed[0].ChangedAt + "\n" +
		"DB_PASSWORD  -        " + listed[1].ChangedAt + "\n"
	if got := admin.nori("", "secret", "list", "blog").stdout; got != want {
		t.Errorf("secret list printed:\n%s\nwant:\n%s", got, want)
	}
	if got := admin.secrets("shop"); len(got) != 0 {
		t.Errorf("another project has %+v, want none", got)
	}
}

func TestSecretWithANameThatIsTakenIsNotStored(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	admin.createProject("shop")
	admin.createSecret("blog/PASSWORD", secretValue)
	before := admin.secrets("blog")

	second := admin.nori("another", "secret", "create", "blog/PASSWORD", "--json")
	if got, want := parseFailure(t, second.stderr).Code, "secret-name-taken"; got != want {
		t.Errorf("the code is %q, want %q", got, want)
	}
	if after := admin.secrets("blog"); len(after) != 1 {
		t.Fatalf("the project has the secrets %+v, want one", after)
	} else if after[0].ID != before[0].ID {
		t.Errorf("the project has the secret %+v, want %+v", after[0], before[0])
	}
	created := admin.createdApp("blog/web", "-e", "A="+asSecret("PASSWORD"))
	if got := web.variablesInSecrets(created.ID)["A"]; got != secretValue {
		t.Errorf("an app receives %q, want the first value: %q", got, secretValue)
	}
	admin.createSecret("blog/password", secretValue) // another name
	admin.createSecret("shop/PASSWORD", secretValue)
	if got, want := admin.secretNames("shop"), []string{"PASSWORD"}; !slices.Equal(got, want) {
		t.Errorf("another project has the secrets %q, want %q", got, want)
	}
}

func TestSecretIsAskedForWithoutShowingIt(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)

	term := admin.openTerminal("secret", "create", "blog/PASSWORD")
	term.waitFor("Value of the secret PASSWORD: ")
	if term.showsWhatIsTyped() {
		t.Error("the terminal shows what is typed")
	}
	term.typeKeys(secretValue + "\r")
	if code := term.exitCode(); code != 0 {
		t.Errorf("secret create exited with %d:\n%s", code, term.screen.String())
	}
	if screen := term.screen.String(); strings.Contains(screen, "walrus") {
		t.Errorf("the terminal shows the value:\n%s", screen)
	}
	term.checkGivenBack()
	if got, want := admin.secretNames("blog"), []string{"PASSWORD"}; !slices.Equal(got, want) {
		t.Errorf("the project has the secrets %q, want %q", got, want)
	}
	created := admin.createdApp("blog/web", "-e", "A="+asSecret("PASSWORD"))
	if got := web.variablesInSecrets(created.ID)["A"]; got != secretValue {
		t.Errorf("an app receives %q, want what was typed: %q", got, secretValue)
	}
}

func TestSecretIsGenerated(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	admin.createProject("blog")

	r := admin.nori("not the value", "secret", "create", "blog/SILENT", "--generate")
	if want := "Created the secret SILENT in the project blog. Its apps use it as ${SILENT}.\n"; r.stdout != want {
		t.Errorf("secret create printed %q, want %q", r.stdout, want)
	}
	created := readJSON[map[string]any](admin, "secret", "create", "blog/SILENT_TOO", "--generate")
	if value, shown := created["value"]; shown {
		t.Errorf("secret create --json shows the value %v, and nobody asked for it", value)
	}

	shown := readJSON[shownSecret](admin, "secret", "create", "blog/FIRST", "--generate", "--show").Value
	r = admin.nori("", "secret", "create", "blog/SECOND", "--generate", "--show")
	printed := regexp.MustCompile(`^Created the secret SECOND in the project blog\. Its apps use it as \$\{SECOND\}\.\nIts value, shown only this once:\n\n  (\S+)\n$`).
		FindStringSubmatch(r.stdout)
	if printed == nil {
		t.Fatalf("secret create --show printed %q", r.stdout)
	}
	for _, value := range []string{shown, printed[1]} {
		if !regexp.MustCompile(`^[A-Za-z0-9]{32}$`).MatchString(value) {
			t.Errorf("the value has %d characters, want 32 letters and digits", len(value))
		}
	}
	if shown == printed[1] {
		t.Error("two secrets have the same value")
	}
}

func TestOnlyAGeneratedSecretIsShown(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	admin.createProject("blog")
	r := admin.nori(secretValue, "secret", "create", "blog/PASSWORD", "--show", "--json")
	if got, want := parseFailure(t, r.stderr).Code, "invalid-command"; got != want {
		t.Errorf("secret create --show failed with %q, want %q", got, want)
	}
	if got := admin.secrets("blog"); len(got) != 0 {
		t.Errorf("the project has %+v, want none", got)
	}
}

func TestSecretThatCannotBeStoredAsItIsIsRefused(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	admin.createProject("blog")
	for name, value := range map[string]string{
		"nothing":                "",
		"only a line break":      "\n",
		"more than 256 KiB":      strings.Repeat("walrus-7", 32<<10) + "x",
		"bytes that are no text": "walrus-7\xff",
		"a NUL":                  "walrus-7\x00",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := admin.in(t).nori(value, "secret", "create", "blog/PASSWORD", "--json")
			refused := parseFailure(t, r.stderr)
			if got, want := refused.Code, "invalid-request"; got != want {
				t.Errorf("the code is %q, want %q", got, want)
			}
			if got, want := locationsOf(refused), []string{"body.value"}; !slices.Equal(got, want) {
				t.Errorf("blames %q, want %q", got, want)
			}
			if strings.Contains(r.stderr, "walrus") {
				t.Errorf("the error repeats the value: %s", r.stderr)
			}
		})
	}
}

func TestSecretOfAnySizeIsStored(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	admin.createProject("blog")
	admin.createSecret("blog/SMALLEST", "x")
	admin.createSecret("blog/LARGEST", strings.Repeat("walrus-7", 32<<10))
	admin.createSecret("blog/LARGEST_IN_JSON", strings.Repeat("\x01", 256<<10))
	if got, want := admin.secretNames("blog"), []string{"LARGEST", "LARGEST_IN_JSON", "SMALLEST"}; !slices.Equal(got, want) {
		t.Errorf("the project has the secrets %q, want %q", got, want)
	}
}

func TestSecretCommandRefusesWhatIsWrongBeforeItAsksForTheValue(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	admin.createProject("blog")
	for name, args := range map[string][]string{
		"without a project":          {"PASSWORD"},
		"with an impossible project": {"Blog!/PASSWORD"},
		"with an impossible name":    {"blog/PASS-WORD"},
		"with a digit first":         {"blog/1PASSWORD"},
		"with too long a name":       {"blog/" + strings.Repeat("A", 256)},
		"with the value beside it":   {"blog/PASSWORD", "walrus-7"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			// Without anything to read, a command that asks first says so.
			r := admin.in(t).nori("", append([]string{"secret", "create"}, args...)...)
			if r.exitCode != 1 {
				t.Errorf("exited with %d, want 1: %s", r.exitCode, r.stderr)
			}
			if strings.Contains(r.stderr, "nothing was given") {
				t.Errorf("asked for the value first: %s", r.stderr)
			}
		})
	}
	if got := admin.secrets("blog"); len(got) != 0 {
		t.Errorf("the project has %+v, want none", got)
	}
}

// The API gives the same answers to a tool that does not use nori.
func TestAPIRefusesASecretThatNothingCanUse(t *testing.T) {
	t.Parallel()
	s, admin := startServerAndSignIn(t)
	admin.createProject("blog")
	for name, test := range map[string]struct{ body, location string }{
		"without a value":             {`{"name":"PASSWORD"}`, "body.value"},
		"with an empty value":         {`{"name":"PASSWORD","value":""}`, "body.value"},
		"with a value that is not":    {`{"name":"PASSWORD","value":["zebra"]}`, "body.value"},
		"with too large a value":      {`{"name":"PASSWORD","value":"` + strings.Repeat("é", 128<<10) + `zebra"}`, "body.value"},
		"with a NUL":                  {`{"name":"PASSWORD","value":"zebra\u0000"}`, "body.value"},
		"with a value and a new one":  {`{"name":"PASSWORD","value":"zebra","generate":true}`, "body.value"},
		"that shows what it was sent": {`{"name":"PASSWORD","value":"zebra","show":true}`, "body.show"},
		"with an impossible name":     {`{"name":"zebra-1","value":"x"}`, "body.name"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			answer := readAll(t, newTool(t, s).send(http.MethodPost, "/api/v1/projects/blog/secrets", "Bearer "+s.token(), strings.NewReader(test.body)))
			refused := parseFailure(t, answer)
			if want := "invalid-request"; refused.Code != want {
				t.Errorf("the code is %q, want %q", refused.Code, want)
			}
			if got, want := locationsOf(refused), []string{test.location}; !slices.Equal(got, want) {
				t.Errorf("blames %q, want %q", got, want)
			}
			if strings.Contains(answer, "zebra") {
				t.Errorf("the answer repeats a value: %s", answer)
			}
		})
	}
}

func TestSecretNeedsReadToSeeItAndAdminToChangeIt(t *testing.T) {
	t.Parallel()
	s, admin := startServerAndSignIn(t)
	admin.createProject("blog")
	admin.createProject("shop")
	start := len(admin.auditLog())
	owner := signedInWith(t, admin.createProjectToken("owner", "admin", "blog"), s)
	operator := signedInWith(t, admin.createProjectToken("operator", "operate", "blog"), s)
	reader := signedInWith(t, admin.createProjectToken("reader", "read", "blog"), s)
	other := signedInWith(t, admin.createProjectToken("other", "admin", "shop"), s)

	create := []string{"secret", "create", "blog/PASSWORD", "--json"}
	remove := []string{"secret", "delete", "blog/PASSWORD", "--yes", "--json"}
	for _, denied := range []*computer{operator, reader} {
		r := denied.nori(secretValue, create...)
		if r.exitCode != exitDenied {
			t.Errorf("without admin permission, secret create exited with %d, want %d: %s", r.exitCode, exitDenied, r.stderr)
		}
	}
	for _, args := range [][]string{create, {"secret", "list", "blog", "--json"}, remove} {
		if got, want := parseFailure(t, other.nori(secretValue, args...).stderr).Code, "project-not-found"; got != want {
			t.Errorf("with admin permission over another project, %v has the code %q, want %q", args, got, want)
		}
	}
	owner.createSecret("blog/PASSWORD", secretValue)
	if got, want := reader.secretNames("blog"), []string{"PASSWORD"}; !slices.Equal(got, want) {
		t.Errorf("with read permission, secret list has %q, want %q", got, want)
	}
	owner.nori(secretValue, create...) // whose name is taken
	if r := operator.nori("", remove...); r.exitCode != exitDenied {
		t.Errorf("without admin permission, secret delete exited with %d, want %d: %s", r.exitCode, exitDenied, r.stderr)
	}
	if r := owner.nori("", remove...); r.exitCode != 0 {
		t.Errorf("with admin permission, secret delete exited with %d: %s", r.exitCode, r.stderr)
	}

	by := func(token, action, target, result string) entry {
		return entry{User: "admin", AccessTokenName: token, Action: action, Target: target, Result: result}
	}
	checkEntries(t, admin.auditLog()[start+4:], []entry{ // after the four access tokens
		by("operator", "create-secret", "blog/PASSWORD", "denied"),
		by("reader", "create-secret", "blog/PASSWORD", "denied"),
		by("other", "create-secret", "blog/PASSWORD", "denied"),
		by("other", "list-secrets", "blog", "denied"),
		by("other", "read-secret", "blog/PASSWORD", "denied"),
		by("owner", "create-secret", "blog/PASSWORD", "success"),
		by("owner", "create-secret", "blog/PASSWORD", "denied"),
		by("operator", "delete-secret", "blog/PASSWORD", "denied"),
		by("owner", "delete-secret", "blog/PASSWORD", "success"),
	})
}

// A backup of the data often goes where the key does not.
func TestCopyOfTheDataWithoutTheKeyRevealsNoSecret(t *testing.T) {
	t.Parallel()
	admin, data := newComputer(t), t.TempDir()
	s := admin.startServer("--data", data)
	admin.signIn(s)
	admin.createProject("blog")
	admin.createSecret("blog/PASSWORD", secretValue)
	generated := readJSON[shownSecret](admin, "secret", "create", "blog/TOKEN", "--generate", "--show").Value
	checkFilesHide(t, data, secretValue) // while the server writes there, and with the key
	checkFilesHide(t, data, generated)
	s.stop()

	if err := os.Remove(filepath.Join(data, "nori.key")); err != nil {
		t.Fatal(err)
	}
	checkFilesHide(t, data, secretValue)
	checkFilesHide(t, data, generated)
	r := admin.nori("", "server", "--data", data, "--listen", "127.0.0.1:0")
	if r.exitCode == 0 {
		t.Error("the server started without the key")
	}
	if want := "nori.key is missing"; !strings.Contains(r.stderr, want) {
		t.Errorf("the server printed %q, want it to say %q", r.stderr, want)
	}
}
