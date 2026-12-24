package test

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

var secretVariable = regexp.MustCompile(`(?m)^Secret=(\S+),type=env,target=(\S+)$`)

// variablesInSecrets returns the variables that an app receives from the secrets of
// Podman, which have their values.
func (c *computer) variablesInSecrets(appID string) map[string]string {
	c.t.Helper()
	variables := map[string]string{}
	for _, found := range secretVariable.FindAllStringSubmatch(c.unitOfApp(appID), -1) {
		value, err := os.ReadFile(filepath.Join(c.home, "secret-"+found[1]))
		if err != nil {
			c.t.Fatal(err)
		}
		variables[found[2]] = string(value)
	}
	return variables
}

func TestAppReceivesSecretsInItsVariables(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	admin.createSecret("blog/DB_PASSWORD", secretValue)
	admin.createSecret("blog/SALT", "${DB_PASSWORD} $${x}")
	written := map[string]string{
		"DB_URL": "postgres://blog:${DB_PASSWORD}@db/blog",
		"BOTH":   "${SALT}:${DB_PASSWORD} $${DB_PASSWORD}",
		"PLAIN":  "$${DB_PASSWORD}",
	}

	created := admin.createdApp("blog/web", variableArguments(written)...)
	want := map[string]string{
		"DB_URL": "postgres://blog:" + secretValue + "@db/blog",
		"BOTH":   "${DB_PASSWORD} $${x}:" + secretValue + " ${DB_PASSWORD}",
	}
	if got := web.variablesInSecrets(created.ID); !maps.Equal(got, want) {
		t.Errorf("the app receives %q from the secrets of Podman, want %q", got, want)
	}
	if !maps.Equal(created.Document.Variables, written) {
		t.Errorf("the document has the variables %q, want them as they were written: %q", created.Document.Variables, written)
	}
}

// echo and most editors add a line break that nobody wants in a password. A private key
// does not work without its last one.
func TestOnlyASecretOfOneLineLosesItsLineBreak(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	want := map[string]string{}
	var arguments []string
	for name, test := range map[string]struct{ given, stored string }{
		"ECHO":       {"walrus-7\n", "walrus-7"},
		"WINDOWS":    {"walrus-7\r\n", "walrus-7"},
		"PRINTF":     {"walrus-7", "walrus-7"},
		"TWO":        {"walrus-7\n\n", "walrus-7\n\n"},
		"KEY":        {"BEGIN\nwalrus-7\nEND\n", "BEGIN\nwalrus-7\nEND\n"},
		"UNFINISHED": {"BEGIN\nwalrus-7\nEND", "BEGIN\nwalrus-7\nEND"},
		"SPACES":     {"  walrus-7 \t\n", "  walrus-7 \t"},
	} {
		admin.createSecret("blog/"+name, test.given)
		arguments = append(arguments, "-e", name+"="+asSecret(name))
		want[name] = test.stored
	}
	created := admin.createdApp("blog/web", arguments...)
	if got := web.variablesInSecrets(created.ID); !maps.Equal(got, want) {
		t.Errorf("the app receives %q, want %q", got, want)
	}
}

func TestSecretListSaysWhichAppsUseEachOne(t *testing.T) {
	t.Parallel()
	_, admin, _ := startServerWithMachine(t)
	admin.createProject("shop")
	for _, name := range []string{"blog/ONE", "blog/NONE", "blog/TWO", "shop/ONE"} {
		admin.createSecret(name, secretValue)
	}
	admin.createdApp("blog/web", "-e", "A=${TWO}${ONE}", "-e", "B=${TWO}")
	admin.createdApp("blog/admin", "-e", "A=${TWO}")
	admin.createdApp("blog/plain", "-e", "A=$${NONE}")

	want := map[string][]string{"NONE": {}, "ONE": {"web"}, "TWO": {"admin", "web"}}
	for _, s := range admin.secrets("blog") {
		if !slices.Equal(s.Apps, want[s.Name]) {
			t.Errorf("%s has the apps %q, want %q", s.Name, s.Apps, want[s.Name])
		}
		if s.Apps == nil {
			t.Errorf("the apps of %s are null, want a list", s.Name)
		}
	}
	if got := admin.secrets("shop")[0].Apps; len(got) != 0 {
		t.Errorf("the secret of another project is used by %q, want none", got)
	}
	if got, want := admin.nori("", "secret", "list", "blog").stdout, regexp.MustCompile(`(?m)^TWO +admin, web +\S+$`); !want.MatchString(got) {
		t.Errorf("secret list printed:\n%s\nwant a line like %s", got, want)
	}

	admin.changed("remove", "blog/web")
	want = map[string][]string{"NONE": {}, "ONE": {}, "TWO": {"admin"}}
	for _, s := range admin.secrets("blog") {
		if !slices.Equal(s.Apps, want[s.Name]) {
			t.Errorf("without blog/web, %s is used by %q, want %q", s.Name, s.Apps, want[s.Name])
		}
	}
}

func TestSecretThatDoesNotExistIsRefusedBeforeAnythingChanges(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	admin.createProject("shop")
	admin.createSecret("blog/PASSWORD", secretValue)
	admin.createSecret("shop/OTHER", secretValue)
	for name, written := range map[string]string{
		"that nobody has":         "zebra${NOBODY}",
		"of another project":      "zebra${OTHER}",
		"with another case":       "zebra${password}",
		"beside one that exists":  "zebra${PASSWORD}${NOBODY}",
		"in the middle of a text": "zebra${NOBODY}zebra",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := admin.in(t).createApp("blog/web", "--image", "nginx:1.29", "-e", "A=x", "-e", "B="+written, "--json")
			refused := parseFailure(t, r.stderr)
			if want := "secret-not-found"; refused.Code != want {
				t.Errorf("the code is %q, want %q", refused.Code, want)
			}
			if got, want := locationsOf(refused), []string{"body.document.variables.B"}; !slices.Equal(got, want) {
				t.Errorf("blames %q, want %q", got, want)
			}
			if strings.Contains(r.stderr, "zebra") {
				t.Errorf("repeats the value: %s", r.stderr)
			}
			if apps := admin.in(t).apps(); len(apps) != 0 {
				t.Errorf("the server has the apps %+v, want none", apps)
			}
			if traces := web.in(t).traces(); len(traces) != 0 {
				t.Errorf("the machine has %v, want nothing", traces)
			}
		})
	}
}

func TestSizeOfSecretsInVariablesHasALimit(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	// Linux counts NAME= before the value, and a byte that ends it.
	largest := strings.Repeat("walrus-7", largestVariable/8)[:largestVariable-len("NAME=")-1]
	admin.createSecret("blog/LARGEST", largest)
	admin.createSecret("blog/LARGER", largest+"x")
	admin.createSecret("blog/PART", largest[:largestVariable-pointerSize-len("NAME=")-1])
	together := func(last string) []string {
		var arguments []string
		for i := range 8 {
			arguments = append(arguments, "-e", fmt.Sprintf("NAM%d=${PART}", i))
		}
		arguments[len(arguments)-1] += last
		return arguments
	}
	for name, test := range map[string]struct {
		arguments        []string
		location, reason string // empty if the app is created
	}{
		"the largest one":           {[]string{"-e", "NAME=${LARGEST}"}, "", ""},
		"one byte more in one":      {[]string{"-e", "NAME=${LARGER}"}, "body.document.variables.NAME", "128 KiB"},
		"one byte more around it":   {[]string{"-e", "NAME=${LARGEST}x"}, "body.document.variables.NAME", "128 KiB"},
		"the largest ones together": {together(""), "", ""},
		"one byte more together":    {together("x"), "body.document.variables", "1 MiB"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := admin.in(t).createApp(append([]string{"blog/" + strings.ReplaceAll(name, " ", "-"), "--image", "nginx:1.29", "--json"}, test.arguments...)...)
			if test.reason == "" {
				if r.exitCode != 0 {
					t.Fatalf("app create exited with %d: %s", r.exitCode, r.stderr)
				}
				created := readJSON[app](admin.in(t), "app", "show", "blog/"+strings.ReplaceAll(name, " ", "-"))
				for name, value := range web.in(t).variablesInSecrets(created.ID) {
					if value != largest && value != largest[:len(largest)-pointerSize] {
						t.Errorf("%s has %d bytes, and not the ones of its secret", name, len(value))
					}
				}
				return
			}
			refused := parseFailure(t, r.stderr)
			if want := "invalid-request"; refused.Code != want {
				t.Errorf("the code is %q, want %q", refused.Code, want)
			}
			if got, want := locationsOf(refused), []string{test.location}; !slices.Equal(got, want) {
				t.Errorf("blames %q, want %q", got, want)
			}
			if !strings.Contains(r.stderr, test.reason) {
				t.Errorf("printed %q, want it to say %q", r.stderr, test.reason)
			}
		})
	}
}

// The agent never writes a secret down, so the server sends it again.
func TestAgentThatStopsInTheMiddleReceivesTheSecretsAgain(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	admin.createProject("blog")
	web := newMachine(t, "5.4.2")
	agent := web.join(admin, "web")
	admin.createSecret("blog/PASSWORD", secretValue)
	release := web.holdsDownloads()
	t.Cleanup(release) // for the download that goes on without its agent
	started := readJSON[appOperation](admin, "app", "create", "blog/web", "--image", "nginx:1.29", "--no-wait", "-e", "PASSWORD="+asSecret("PASSWORD"))
	waitUntil(t, "Podman downloads", func() bool { return slices.ContainsFunc(web.askedOfPodman(), downloads) })
	agent.stop()
	checkNoSecretIn(t, web.home)
	release()

	web.startAgent("agent")
	waitUntil(t, "the operation ends", func() bool {
		return admin.operation(started.ID).Result != "running" && admin.operation(started.ID).Result != "unknown"
	})
	if ended := admin.operation(started.ID); ended.Result != "succeeded" {
		t.Fatalf("the operation has %s: %s", ended.Result, ended.Reason)
	}
	if got, want := web.variablesInSecrets(started.AppID), map[string]string{"PASSWORD": secretValue}; !maps.Equal(got, want) {
		t.Errorf("the app receives %q, want %q", got, want)
	}
}

// Someone who can only write to the database must not learn a secret with an app of
// their own.
func TestSecretMovedToAnotherPlaceIsNotSent(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]string{
		"to another name":    `UPDATE secrets SET name = 'MINE' WHERE name = 'PASSWORD'`,
		"to another project": `UPDATE secrets SET project_id = (SELECT id FROM projects WHERE name = 'blog'), name = 'MINE' WHERE name = 'OTHER'`,
		"to another version": `UPDATE secrets SET version = 2, name = 'MINE' WHERE name = 'PASSWORD'`,
		"in its value":       `UPDATE secrets SET name = 'MINE', sealed_value = zeroblob(60) WHERE name = 'PASSWORD'`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			admin, data := newComputer(t), t.TempDir()
			s := admin.startServer("--data", data, "--listen", ownAddress())
			admin.signIn(s)
			admin.createProject("blog")
			admin.createProject("shop")
			admin.createSecret("blog/PASSWORD", secretValue)
			admin.createSecret("shop/OTHER", secretValue)
			s.stop()
			changeData(t, data, change)
			admin.startServer("--data", data, "--listen", s.address)
			web := newMachine(t, "5.4.2")
			web.join(admin, "web")

			r := admin.createApp("blog/web", "--image", "nginx:1.29", "-e", "A="+asSecret("MINE"))
			if r.exitCode != exitNotDone {
				t.Errorf("app create exited with %d, want %d", r.exitCode, exitNotDone)
			}
			if want := "the server cannot read the secret MINE of the project blog, so the machine did not begin, and nothing changed"; !strings.Contains(r.stderr, want) {
				t.Errorf("printed %q, want it to say %q", r.stderr, want)
			}
			if traces := web.traces(); len(traces) != 0 {
				t.Errorf("the machine has %v, want nothing", traces)
			}
		})
	}
}

// asSecret is how a document refers to a secret.
func asSecret(name string) string { return "$" + "{" + name + "}" }
