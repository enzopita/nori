package test

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// importOperation is what "nori operation show --json" prints of an import.
type importOperation struct {
	ID      string       `json:"id"`
	Action  string       `json:"action"`
	Project string       `json:"project"`
	Result  string       `json:"result"`
	Reason  string       `json:"reason"`
	EndedAt string       `json:"ended_at"`
	Parts   []importPart `json:"parts"`
}

// importPart is the download of an import, or the creation of one app.
type importPart struct {
	ID       string `json:"id"`
	Action   string `json:"action"`
	App      string `json:"app"`
	Revision int    `json:"revision"`
	Result   string `json:"result"`
	Reason   string `json:"reason"`
	Image    string `json:"image"`
	Steps    []struct {
		Step string `json:"step"`
	} `json:"steps"`
	Volumes []placedVolume `json:"volumes"`
}

// part returns the part that creates an app, or the download if the name is empty.
func (o importOperation) part(app string) importPart {
	for i := range o.Parts {
		if o.Parts[i].App == app {
			return o.Parts[i]
		}
	}
	return importPart{}
}

// importNow returns an import as it is now.
func (c *computer) importNow(id string) importOperation {
	c.t.Helper()
	return readJSON[importOperation](c, "operation", "show", id)
}

// endedImport waits until an import ends, and returns it.
func (c *computer) endedImport(id string) importOperation {
	c.t.Helper()
	waitUntil(c.t, "the import ends", func() bool { return c.importNow(id).EndedAt != "" })
	return c.importNow(id)
}

// startsImport starts to import a Compose file, and does not wait for it.
func (c *computer) startsImport(text string, beside map[string]string) importOperation {
	c.t.Helper()
	return readJSON[importOperation](c, "import", c.writeCompose(text, beside), "--yes", "--no-wait")
}

// checkNothingImported fails the test if the server or a machine has something of the
// project umami.
func (c *computer) checkNothingImported(web *computer) {
	c.t.Helper()
	if projects := c.projects(); slices.ContainsFunc(projects, func(p project) bool { return p.Name == "umami" }) {
		c.t.Errorf("the projects are %+v, want no umami", projects)
	}
	if traces := web.traces(); len(traces) != 0 {
		c.t.Errorf("the machine has %q, want nothing", traces)
	}
	if volumes := web.keptVolumes(); len(volumes) != 0 {
		c.t.Errorf("the machine has the volumes %q, want none", volumes)
	}
}

// importsCompose imports a Compose file without asking.
func (c *computer) importsCompose(text string, beside map[string]string, args ...string) result {
	c.t.Helper()
	return c.operate(append([]string{"import", c.writeCompose(text, beside), "--yes"}, args...)...)
}

// importsBlog creates the project blog from a Compose file, instead of the empty one that it
// was.
func (c *computer) importsBlog(text string) {
	c.t.Helper()
	if r := c.removeProject("blog", "--yes"); r.exitCode != 0 {
		c.t.Fatalf("project remove exited with %d: %s", r.exitCode, r.stderr)
	}
	if r := c.importsCompose(text, nil, "--project", "blog"); r.exitCode != 0 {
		c.t.Fatalf("import exited with %d: %s", r.exitCode, r.stderr)
	}
}

func TestImportCreatesTheProjectOfItsPlan(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	web.checksAppsWith("true")
	port := freePort(t)

	r := admin.importsCompose(umamiOn(port), besideUmami)
	if r.exitCode != 0 {
		t.Fatalf("import exited with %d: %s", r.exitCode, r.stderr)
	}
	for _, name := range []string{"umami", "db"} {
		if state := readJSON[app](admin, "app", "show", "umami/"+name).State; state != "running" && state != "healthy" {
			t.Errorf("the app %s is %s, want it to run", name, state)
		}
	}
	if data := admin.volumeNamed("umami/data"); !slices.Equal(data.Apps, []string{"db"}) {
		t.Errorf("the volume data is %+v, want it of db", data)
	}
	unit := web.unitOfApp(readJSON[app](admin, "app", "show", "umami/db").ID)
	for _, text := range []string{"POSTGRES_PASSWORD", "--health-cmd="} {
		if !strings.Contains(unit, text) {
			t.Errorf("the unit of db has no %s:\n%s", text, unit)
		}
	}
	if traces := web.secretsOfPodman(); len(traces) == 0 {
		t.Error("the machine has no secret, want the ones with the password")
	}
	if files := web.filesOfApps(); !slices.Equal(files, []string{besideUmami["conf/init.sql"]}) {
		t.Errorf("the machine has config files with %q, want the one beside the Compose file", files)
	}
}

// The plan has the test, or it would say what is in the .env. So the project gets all that the
// plan has.
func TestImportCreatesTheSecretOfATestThatTheEnvTurnsOff(t *testing.T) {
	t.Parallel()
	const file = "services: {web: {image: 'nginx:1.29', healthcheck: {test: 'ping ${PASSWORD:-hunter2hunter2}', disable: '${OFF}'}}}"
	_, admin, _ := startServerWithMachine(t)
	beside := map[string]string{".env": "OFF=true\n"}
	if got, want := admin.planOf(admin.writeCompose(file, beside)).secretNames(), []string{"PASSWORD"}; !slices.Equal(got, want) {
		t.Errorf("the plan has the secrets %q, want %q", got, want)
	}

	if r := admin.importsCompose(file, beside); r.exitCode != 0 {
		t.Fatalf("import exited with %d: %s", r.exitCode, r.stderr)
	}
	secrets := admin.secrets("umami")
	if len(secrets) != 1 || secrets[0].Name != "PASSWORD" {
		t.Fatalf("the project has the secrets %+v, want only PASSWORD", secrets)
	}
	if len(secrets[0].Apps) != 0 {
		t.Errorf("the secret is of the apps %q, want none", secrets[0].Apps)
	}
	check := readJSON[app](admin, "app", "show", "umami/web").Document.Health
	if !check.Disabled || len(check.Test) != 0 {
		t.Errorf("the app has the health check %+v, want one that is off", check)
	}
}

// The images of databases take the path of a file with the password.
func TestImportKeepsThePathOfASecretAsText(t *testing.T) {
	t.Parallel()
	const (
		password = "correct-horse"
		file     = `
services:
  db:
    image: postgres:17
    environment: {POSTGRES_PASSWORD_FILE: /run/secrets/pw}
    secrets: [pw]
secrets: {pw: {file: ./pw.txt}}
`
	)
	_, admin, web := startServerWithMachine(t)
	beside := map[string]string{"pw.txt": password}
	path := admin.writeCompose(file, beside)
	shown := admin.nori("", "import", path)
	if want := "POSTGRES_PASSWORD_FILE=/run/secrets/pw\n"; !strings.Contains(shown.stdout, want) {
		t.Errorf("import printed:\n%s\nwant it to have %s", shown.stdout, want)
	}
	inJSON := admin.nori("", "import", path, "--json")
	if want := `{"name":"POSTGRES_PASSWORD_FILE","value":"/run/secrets/pw"}`; !strings.Contains(inJSON.stdout, want) {
		t.Errorf("import printed %s, want it to have %s", inJSON.stdout, want)
	}
	for _, all := range []string{shown.stdout, inJSON.stdout} {
		if strings.Contains(all, password) {
			t.Errorf("the plan has the password:\n%s", all)
		}
		if strings.Contains(all, "--not-secret POSTGRES_PASSWORD_FILE") {
			t.Errorf("the plan takes the path for a secret:\n%s", all)
		}
	}
	if got, want := admin.planOf(path).secretNames(), []string{"pw"}; !slices.Equal(got, want) {
		t.Errorf("the plan has the secrets %q, want %q", got, want)
	}

	if r := admin.importsCompose(file, beside); r.exitCode != 0 {
		t.Fatalf("import exited with %d: %s", r.exitCode, r.stderr)
	}
	created := readJSON[app](admin, "app", "show", "umami/db")
	if got, want := created.Document.Variables["POSTGRES_PASSWORD_FILE"], "/run/secrets/pw"; got != want {
		t.Errorf("the document has %q, want %q", got, want)
	}
	if got := len(created.Document.Files); got != 1 {
		t.Errorf("the app has %d files with a secret, want one", got)
	}
	if unit := web.unitOfApp(created.ID); !strings.Contains(unit, "POSTGRES_PASSWORD_FILE=/run/secrets/pw") {
		t.Errorf("the app does not receive the path:\n%s", unit)
	}
}

func TestImportAsksInATerminal(t *testing.T) {
	t.Parallel()
	for answer, isCreated := range map[string]bool{"yes": true, "no": false, "": false} {
		t.Run("and the answer is "+strconv.Quote(answer), func(t *testing.T) {
			t.Parallel()
			_, admin, web := startServerWithMachine(t)
			web.checksAppsWith("true")
			term := admin.openTerminal("import", admin.writeCompose(umamiOn(freePort(t)), besideUmami))
			term.waitFor("Create this project? [y/N] ")
			admin.checkNothingImported(web)

			term.typeKeys(answer + "\r")
			if code := term.exitCode(); (code == 0) != isCreated {
				t.Errorf("import exited with %d, want 0 only if it created the project (%t)", code, isCreated)
			}
			if !isCreated {
				admin.checkNothingImported(web)
				return
			}
			if state := readJSON[app](admin, "app", "show", "umami/umami").State; state != "running" {
				t.Errorf("the app umami is %s, want running", state)
			}
		})
	}
}

func TestImportCreatesNothingOutsideATerminalWithoutBeingTold(t *testing.T) { //nolint:tparallel // as below
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	path := admin.writeCompose(umamiOn(freePort(t)), besideUmami)
	for _, args := range [][]string{{"import", path}, {"import", path, "--json"}} { //nolint:paralleltest // the cases share a server
		t.Run("nori import "+strings.Join(args[2:], ""), func(t *testing.T) {
			admin := admin.in(t)
			if r := admin.nori("", args...); r.exitCode != 0 {
				t.Errorf("%v exited with %d: %s", args, r.exitCode, r.stderr)
			}
			admin.checkNothingImported(web)
		})
	}
}

func TestImportOfTheMarkOfAPlan(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	web.checksAppsWith("true")
	path := admin.writeCompose(umamiOn(freePort(t)), besideUmami)

	r := admin.nori("", "import", path, "--plan", admin.planOf(path).Mark)
	if r.exitCode != 0 {
		t.Errorf("import exited with %d: %s", r.exitCode, r.stderr)
	}
	if want := "Created the project umami on web"; !strings.Contains(r.stdout, want) {
		t.Errorf("import printed %q, want it to say %q", r.stdout, want)
	}
}

func TestImportRefusesAPlanThatChanged(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(i *plannedImport){
		"because of the Compose file": func(i *plannedImport) {
			i.replaces("compose.yaml", "postgres:16-alpine", "postgres:17-alpine")
		},
		"because of a file that the plan does not show": func(i *plannedImport) {
			i.replaces("conf/init.sql", ";", "; ")
		},
		"because of a value that the plan hides": func(i *plannedImport) {
			i.replaces(".env", "DB_PASSWORD=", "DB_PASSWORD=x")
		},
		"because of a choice": func(i *plannedImport) { i.args = append(i.args, "--job", "db") },
		"because of the choice of a port": func(i *plannedImport) {
			i.args = append(i.args, "--port", fmt.Sprintf("umami=%d:3000", freePort(i.t)))
		},
		"because of the choice of the same port": func(i *plannedImport) { // which stays if the file changes
			i.args = append(i.args, "--port", fmt.Sprintf("umami=%d:3000", i.port))
		},
		"because something took a port": func(i *plannedImport) {
			listener, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(i.port))
			if err != nil {
				i.t.Fatal(err)
			}
			i.t.Cleanup(func() { _ = listener.Close() })
		},
		"because another project has the name": func(i *plannedImport) { i.admin.createProject("umami") },
		"because it never existed":             func(i *plannedImport) { i.mark = strings.Repeat("0", len(i.mark)) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			i := plansImport(t)
			change(i)
			r := i.admin.nori("", append([]string{"import", i.path, "--plan", i.mark, "--json"}, i.args...)...)
			if r.exitCode != exitConflict {
				t.Errorf("import exited with %d, want %d", r.exitCode, exitConflict)
			}
			checkFailureSays(t, r, "plan-changed", "Ask for a new plan")
			if apps := i.admin.apps(); len(apps) != 0 {
				t.Errorf("the server has the apps %+v, want none", apps)
			}
			if traces := i.web.traces(); len(traces) != 0 {
				t.Errorf("the machine has %q, want nothing", traces)
			}
		})
	}
}

// plannedImport is a plan of umami that was shown.
type plannedImport struct {
	t          *testing.T
	admin, web *computer
	port       int
	path, mark string
	args       []string // for the import, besides the ones of the plan
}

func plansImport(t *testing.T) *plannedImport {
	t.Helper()
	_, admin, web := startServerWithMachine(t)
	i := &plannedImport{t: t, admin: admin, web: web, port: freePort(t)}
	i.path = admin.writeCompose(umamiOn(i.port), besideUmami)
	i.mark = admin.planOf(i.path).Mark
	return i
}

// replaces changes a text of the Compose file or of a file beside it.
func (i *plannedImport) replaces(name, before, after string) {
	i.t.Helper()
	path := filepath.Join(filepath.Dir(i.path), name)
	content, err := os.ReadFile(path)
	if err != nil {
		i.t.Fatal(err)
	}
	changed := strings.Replace(string(content), before, after, 1)
	if changed == string(content) {
		i.t.Fatalf("%s has no %q", name, before)
	}
	if err := os.WriteFile(path, []byte(changed), 0o600); err != nil {
		i.t.Fatal(err)
	}
}

func TestImportShowsThePlanAgainIfItChangedWhileThePersonRead(t *testing.T) {
	t.Parallel()
	i := plansImport(t)
	term := i.admin.openTerminal("import", i.path)
	term.waitFor("[y/N] ")
	i.replaces("compose.yaml", "postgres:16-alpine", "postgres:17-alpine")

	term.typeKeys("yes\r")
	asks := regexp.MustCompile(`(?s)\[y/N\] .*Nothing was created.*postgres:17-alpine.*\[y/N\] $`)
	waitUntil(t, "it asks again", func() bool { return asks.MatchString(term.screen.String()) })
	term.typeKeys("no\r")
	if code := term.exitCode(); code == 0 {
		t.Error("import exited with 0, although the answer was no")
	}
	i.admin.checkNothingImported(i.web)
}

// checkKeyIsOf checks that the command with the key finds the import that it started only
// with the files that were imported, and not with the ones that it began with.
func (i *plannedImport) checkKeyIsOf(imported, begunWith []byte) {
	i.t.Helper()
	repeats := func(content []byte) result {
		if err := os.WriteFile(i.path, content, 0o600); err != nil {
			i.t.Fatal(err)
		}
		return i.admin.nori("", append([]string{"import", i.path, "--no-wait", "--json", "--request-key", "key-1"}, i.args...)...)
	}
	checkFailureSays(i.t, repeats(begunWith), "request-key-reused", "")
	again := repeats(imported)
	if again.exitCode != 0 {
		i.t.Fatalf("the same command exited with %d: %s", again.exitCode, again.stderr)
	}
	if o := parseJSON(i.t, again.stdout); o["action"] != "import" {
		i.t.Errorf("the same command printed %s, want the operation that it started", again.stdout)
	}
}

func (i *plannedImport) content() []byte {
	i.t.Helper()
	content, err := os.ReadFile(i.path)
	if err != nil {
		i.t.Fatal(err)
	}
	return content
}

func TestRequestKeyIsOfTheFilesOfThePlanThatThePersonAccepted(t *testing.T) {
	t.Parallel()
	i := plansImport(t)
	begunWith := i.content()
	term := i.admin.openTerminal("import", i.path, "--no-wait", "--request-key", "key-1")
	term.waitFor("[y/N] ")
	i.replaces("compose.yaml", "postgres:16-alpine", "postgres:17-alpine")
	term.typeKeys("yes\r")
	asksAgain := regexp.MustCompile(`(?s)Nothing was created.*\[y/N\] $`)
	waitUntil(t, "it asks again", func() bool { return asksAgain.MatchString(term.screen.String()) })
	term.typeKeys("yes\r")
	if code := term.exitCode(); code != 0 {
		t.Fatalf("import exited with %d: %s", code, term.screen.String())
	}
	i.checkKeyIsOf(i.content(), begunWith)
}

func TestRequestKeyIsOfTheFilesAfterThePersonTypedTheValues(t *testing.T) {
	t.Parallel()
	i := plansImport(t)
	begunWith := []byte("services:\n  web:\n    image: nginx:1\n    volumes: [\"./${SITE_NAME}.conf:/etc/nginx/nginx.conf\"]\n")
	i.path = i.admin.writeCompose(string(begunWith), map[string]string{"blog.conf": "events {}"})
	term := i.admin.openTerminal("import", i.path, "--no-wait", "--request-key", "key-1")
	term.waitFor("SITE_NAME (web): ")
	i.replaces("compose.yaml", "nginx:1", "nginx:2")
	term.typeKeys("blog\r")
	term.waitFor("[y/N] ")
	term.typeKeys("yes\r")
	if code := term.exitCode(); code != 0 {
		t.Fatalf("import exited with %d: %s", code, term.screen.String())
	}
	i.checkKeyIsOf(i.content(), begunWith)
}

func TestRequestKeyIsOfTheFilesThatTheServerGot(t *testing.T) {
	t.Parallel()
	s, _, web := startServerWithMachine(t)
	i := &plannedImport{t: t, admin: newComputer(t), web: web, args: []string{"--folder", "conf=files"}}
	i.path = i.admin.writeCompose(
		"services:\n  web:\n    image: nginx:1\n    volumes: [\"./${SITE_NAME}.conf:/etc/nginx/nginx.conf\", \"./conf:/etc/nginx/conf.d\"]\n",
		map[string]string{"blog.conf": "events {}", "conf/a.conf": "# a", "conf/b/c.conf": "# c"})
	imported := i.content()
	connection := startRelay(t, s, func() { i.replaces("compose.yaml", "nginx:1", "nginx:2") })
	i.admin.signInAt(connection.address, s.token())

	term := i.admin.openTerminal(append([]string{"import", i.path, "--yes", "--no-wait", "--request-key", "key-1"}, i.args...)...)
	term.waitFor("SITE_NAME (web): ")
	connection.armed.Store(true) // so the file changes once nori sent it with the value, to get the plan
	term.typeKeys("blog\r")
	if code := term.exitCode(); code != 0 {
		t.Fatalf("import exited with %d: %s", code, term.screen.String())
	}
	i.checkKeyIsOf(imported, i.content())
}

func TestOnlyTheServerCanMakeTheMarkOfAPlan(t *testing.T) {
	t.Parallel()
	first, second := plansImport(t), plansImport(t)
	path := first.admin.writeCompose(umamiOn(first.port), besideUmami)
	if again := first.admin.planOf(path).Mark; again != first.mark {
		t.Errorf("the same plan has the marks %q and %q, want one", first.mark, again)
	}
	if other := second.admin.planOf(second.admin.writeCompose(umamiOn(first.port), besideUmami)).Mark; other == first.mark {
		t.Errorf("two servers give the mark %q to the same plan, so whoever has it can try passwords", other)
	}
	if missing := first.admin.planOf(first.admin.writeCompose(incomplete, nil)).Mark; missing != "" {
		t.Errorf("a plan that is not possible has the mark %q, want none", missing)
	}
}

func TestImportCreatesNothingIfAnImageIsNotDownloaded(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	web.pullsWith(`case "$5" in ghcr.io/*) echo 'Error: reading manifest: manifest unknown' >&2; exit 125 ;; esac`)

	started := admin.startsImport(umamiOn(freePort(t)), besideUmami)
	o := admin.endedImport(started.ID)
	if o.Result != "failed" {
		t.Errorf("the import has %s, want failed", o.Result)
	}
	if want := "ghcr.io/umami-software/umami:postgresql-v2.19.0"; !strings.Contains(o.Reason, want) {
		t.Errorf("the reason is %q, want it to name %s", o.Reason, want)
	}
	admin.checkNothingImported(web)
	if apps := admin.apps(); len(apps) != 0 {
		t.Errorf("the server has the apps %+v, want none", apps)
	}
	web.pullsWith("")
	web.checksAppsWith("true")
	if r := admin.importsCompose(umamiOn(freePort(t)), besideUmami); r.exitCode != 0 {
		t.Errorf("importing it again exited with %d: %s", r.exitCode, r.stderr)
	}
}

// privateSite is a Compose file with an image that only a user of ghcr.io can download.
const privateSite = `
name: umami
services:
  web:
    image: ghcr.io/octocat/site:1
  cache:
    image: redis:8
`

func TestImportDownloadsPrivateImages(t *testing.T) {
	t.Parallel()
	const says = "nori import --registry ghcr.io=<user>"
	for name, test := range map[string]struct {
		file     string
		password string // that the person gives, if any
		result   string
		reason   string
	}{
		"with the right credential":                         {privateSite, registryPassword, "succeeded", ""},
		"of a registry that the file names in another case": {strings.Replace(privateSite, "ghcr.io", "GHCR.io", 1), registryPassword, "succeeded", ""},
		"but not with a wrong one":                          {privateSite, "another-password", "failed", "the registry ghcr.io refused the credential"},
		"but not without one":                               {privateSite, "", "failed", "the import has no credential for ghcr.io"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin, web := startServerWithMachine(t)
			web.hasPrivateImages("ghcr.io", "octocat", registryPassword)
			args := []string{"import", admin.writeCompose(test.file, nil), "--yes", "--no-wait", "--json"}
			if test.password != "" {
				args = append(args, "--registry", "ghcr.io=octocat")
			}
			r := admin.nori(test.password, args...)
			if r.exitCode != 0 {
				t.Fatalf("import exited with %d: %s", r.exitCode, r.stderr)
			}

			o := admin.endedImport(parseJSON(t, r.stdout)["id"])
			if o.Result != test.result {
				t.Errorf("the import has %s (%s), want %s", o.Result, o.Reason, test.result)
			}
			if !strings.Contains(o.Reason, test.reason) {
				t.Errorf("the import has the reason %q, want it to say %q", o.Reason, test.reason)
			}
			if test.result == "succeeded" {
				if got, want := admin.registryCredentials("umami"), (registryCredential{Registry: "ghcr.io", User: "octocat"}); !slices.Equal(got, []registryCredential{want}) {
					t.Errorf("the project has the credentials %+v, want %+v", got, want)
				}
				return
			}
			if !strings.Contains(o.Reason, says) {
				t.Errorf("the reason is %q, want it to say %q", o.Reason, says)
			}
			admin.checkNothingImported(web)
		})
	}
}

// Only a terminal can give more than one: standard input has a single password.
func TestImportAsksForThePasswordOfEachRegistry(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	const otherPassword = "yak-of-another-registry"
	web.pullsWith(`case "$5" in
ghcr.io/*) needs='` + authFile("ghcr.io", "octocat", registryPassword) + `' ;;
quay.io/*) needs='` + authFile("quay.io", "hubot", otherPassword) + `' ;;
esac
if [ "$(cat "$4")" != "$needs" ]; then echo 'Error: reading manifest: unauthorized' >&2; exit 125; fi`)
	path := admin.writeCompose(`
name: umami
services:
  web: {image: "ghcr.io/octocat/site:1"}
  worker: {image: "quay.io/hubot/worker:1"}
`, nil)

	term := admin.openTerminal("import", path, "--registry", "ghcr.io=octocat", "--registry", "quay.io=hubot")
	for _, asked := range []struct{ question, password string }{
		{"Password or token of octocat for ghcr.io: ", registryPassword},
		{"Password or token of hubot for quay.io: ", otherPassword},
	} {
		term.waitFor(asked.question)
		if term.showsWhatIsTyped() {
			t.Errorf("the terminal shows what is typed after %q", asked.question)
		}
		term.typeKeys(asked.password + "\r")
	}
	term.waitFor("Create this project? [y/N] ")
	term.typeKeys("yes\r")
	code, screen := term.exitCode(), term.screen.String()
	if code != 0 {
		t.Errorf("import exited with %d:\n%s", code, screen)
	}
	if strings.Contains(screen, registryPassword) {
		t.Errorf("the terminal shows %q:\n%s", registryPassword, screen)
	}
	if strings.Contains(screen, otherPassword) {
		t.Errorf("the terminal shows %q:\n%s", otherPassword, screen)
	}
	want := []registryCredential{{Registry: "ghcr.io", User: "octocat"}, {Registry: "quay.io", User: "hubot"}}
	if got := admin.registryCredentials("umami"); !slices.Equal(got, want) {
		t.Errorf("the project has the credentials %+v, want %+v", got, want)
	}
}

func TestPlanNamesTheRegistriesWithACredential(t *testing.T) {
	t.Parallel()
	_, admin, _ := startServerWithMachine(t)
	path := admin.writeCompose(privateSite, nil)
	args := []string{"import", path, "--registry", "ghcr.io=octocat"}

	shown := admin.nori(registryPassword, args...)
	if want := "\nRegistry credentials\n  ghcr.io, with the user octocat, of web\n"; !strings.Contains(shown.stdout, want) {
		t.Errorf("import printed:\n%s\nwant it to have:%s", shown.stdout, want)
	}
	inJSON := admin.nori(registryPassword, append(args, "--json")...)
	if want := `"registries":[{"registry":"ghcr.io","user":"octocat","apps":["web"]}]`; !strings.Contains(inJSON.stdout, want) {
		t.Errorf("import printed %s, want it to have %s", inJSON.stdout, want)
	}
	if all := shown.stdout + shown.stderr + inJSON.stdout + inJSON.stderr; strings.Contains(all, registryPassword) {
		t.Errorf("the plan has the password:\n%s", all)
	}
}

func TestPlanRefusesACredentialForARegistryOfNoImage(t *testing.T) {
	t.Parallel()
	_, admin, _ := startServerWithMachine(t)
	r := admin.nori(registryPassword, "import", admin.writeCompose(privateSite, nil), "--registry", "quay.io=octocat")
	if r.exitCode != exitFailure {
		t.Errorf("import exited with %d, want %d: %s", r.exitCode, exitFailure, r.stderr)
	}
	if want := "--registry names a registry that no image is from"; !strings.Contains(r.stdout, want) {
		t.Errorf("import printed:\n%s\nwant it to have %q", r.stdout, want)
	}
}

func TestImportRefusesACredentialThatNoRegistryTakes(t *testing.T) {
	t.Parallel()
	_, admin, _ := startServerWithMachine(t)
	path := admin.writeCompose(privateSite, nil)
	for name, test := range map[string]struct {
		args []string
		says string
	}{
		"without a user":     {[]string{"--registry", "ghcr.io"}, "as in ghcr.io=octocat"},
		"with an address":    {[]string{"--registry", "https://ghcr.io=octocat"}, "as in ghcr.io=octocat"},
		"twice":              {[]string{"--registry", "ghcr.io=octocat", "--registry", "ghcr.io=hubot"}, "names ghcr.io twice"},
		"with two passwords": {[]string{"--registry", "ghcr.io=octocat", "--registry", "docker.io=octocat"}, "standard input has only one password"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := admin.in(t).nori(registryPassword, append([]string{"import", path, "--json"}, test.args...)...)
			checkFailureSays(t, r, "invalid-command", test.says)
		})
	}
}

func TestImportRepeatedWithSomethingElseIsRefused(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	web.hasPrivateImages("ghcr.io", "octocat", registryPassword)
	path := admin.writeCompose(privateSite, nil)
	imports := func(password string) result {
		return admin.nori(password, "import", path, "--yes", "--no-wait", "--json", "--registry", "ghcr.io=octocat", "--request-key", "key-1")
	}
	first := imports(registryPassword)
	if first.exitCode != 0 {
		t.Fatalf("import exited with %d: %s", first.exitCode, first.stderr)
	}

	checkFailureSays(t, imports("another-password"), "request-key-reused", "")
	if again := imports(registryPassword); parseJSON(t, again.stdout)["id"] != parseJSON(t, first.stdout)["id"] {
		t.Errorf("the same command printed %s, want the operation of the first time: %s", again.stdout, first.stdout)
	}
	if err := os.WriteFile(path, []byte(strings.Replace(privateSite, "redis:8", "redis:7", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	checkFailureSays(t, imports(registryPassword), "request-key-reused", "")
}

func TestAuditLogShowsWhichProtectionsAnImportRelaxes(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	web.checksAppsWith("true")
	start := len(admin.auditLog())
	r := admin.importsCompose(`
name: umami
services:
  db: {image: postgres:16, cap_add: [NET_ADMIN, SYS_TIME]}
  web: {image: example/web:1, cap_add: [NET_ADMIN], security_opt: ["no-new-privileges:false"]}
  cache: {image: redis:8}
`, nil, "--json")
	if r.exitCode != 0 {
		t.Fatalf("import exited with %d: %s", r.exitCode, r.stderr)
	}
	id := parseJSON(t, r.stdout)["id"]
	const relaxed = `{"add_capabilities":["NET_ADMIN","SYS_TIME"],"gain_new_privileges":true,` +
		`"apps":{"db":{"add_capabilities":["NET_ADMIN","SYS_TIME"]},"web":{"add_capabilities":["NET_ADMIN"],"gain_new_privileges":true}}}`
	checkEntries(t, admin.auditLog()[start:], []entry{
		{User: "admin", AccessTokenName: "first", Action: "import-project", Target: "umami", Operation: id, Relaxed: relaxed, Result: "accepted"},
		{User: "admin", AccessTokenName: "first", Action: "import-project", Target: "umami", Operation: id, Relaxed: relaxed, Result: "succeeded"},
	})

	shown := admin.nori("", "audit", "list").stdout
	if want := "umami (relaxes add_capabilities=NET_ADMIN,SYS_TIME in db, add_capabilities=NET_ADMIN and gain_new_privileges in web) (operation " + id + ")"; !strings.Contains(shown, want) {
		t.Errorf("audit list printed\n%s\nwant it to say %q", shown, want)
	}
}
