package test

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
)

// umami is a Compose file as the templates of real apps are: an app and its database,
// a password from the .env inside an address, and a file beside it.
const umami = `
services:
  umami:
    image: ghcr.io/umami-software/umami:postgresql-v2.19.0
    ports:
      - "3000:3000"
    environment:
      DATABASE_URL: postgresql://umami:${DB_PASSWORD}@db:5432/umami
      TRACKER: ${TRACKER}
    depends_on:
      db:
        condition: service_healthy
    restart: always
  db:
    image: postgres:16-alpine
    environment:
      POSTGRES_PASSWORD: ${DB_PASSWORD}
    volumes:
      - data:/var/lib/postgresql/data
      - ./conf/init.sql:/docker-entrypoint-initdb.d/init.sql:ro
    healthcheck:
      test: ["CMD-SHELL", "pg_isready -U umami"]
      interval: 5s
      retries: 5
volumes:
  data:
`

// umamiOn returns umami with another port of the machine, for a test that would notice
// if something on this computer had 3000.
func umamiOn(port int) string {
	return strings.Replace(umami, "3000:3000", fmt.Sprintf("%d:3000", port), 1)
}

// besideUmami has values that no plan can show.
var besideUmami = map[string]string{
	".env":          "DB_PASSWORD=correct-horse\nTRACKER=quiet-otter\n",
	"conf/init.sql": "SELECT 'battery-staple';\n",
}

// importPlan is what "nori import --json" prints, or the part of it that the tests use.
type importPlan struct {
	Project    string `json:"project"`
	Machine    string `json:"machine"`
	Importable bool   `json:"importable"`
	Mark       string `json:"mark"`
	Apps       []struct {
		Name     string `json:"name"`
		Document struct {
			Job   bool   `json:"job"`
			Image string `json:"image"`
			Ports []struct {
				Container int `json:"container"`
				Machine   int `json:"machine"`
			} `json:"ports"`
			Variables map[string]string `json:"variables"`
		} `json:"document"`
		Files []struct {
			Path string `json:"path"`
			From string `json:"from"`
		} `json:"files"`
	} `json:"apps"`
	Volumes []struct {
		Name string   `json:"name"`
		Apps []string `json:"apps"`
	} `json:"volumes"`
	Secrets []struct {
		Name string   `json:"name"`
		From string   `json:"from"`
		Apps []string `json:"apps"`
	} `json:"secrets"`
	Missing []struct {
		Name     string   `json:"name"`
		Secret   bool     `json:"secret"`
		Services []string `json:"services"`
	} `json:"missing"`
	Stops       []importFinding `json:"stops"`
	Differences []importFinding `json:"differences"`
	Warnings    []importFinding `json:"warnings"`
	Choices     []importFinding `json:"choices"`
}

type importFinding struct {
	Service string   `json:"service"`
	Option  string   `json:"option"`
	Text    string   `json:"text"`
	Fixes   []string `json:"fixes"`
}

// appNames returns the names of the apps and jobs of a plan, in its order.
func (p importPlan) appNames() []string {
	var names []string
	for i := range p.Apps {
		names = append(names, p.Apps[i].Name)
	}
	return names
}

func (p importPlan) secretNames() []string {
	var names []string
	for _, secret := range p.Secrets {
		names = append(names, secret.Name)
	}
	return names
}

func (p importPlan) missingNames() []string {
	var names []string
	for _, missing := range p.Missing {
		names = append(names, missing.Name)
	}
	return names
}

// placesOf returns which option of which service each finding is about.
func placesOf(findings []importFinding) []string {
	var places []string
	for _, finding := range findings {
		places = append(places, strings.TrimSpace(finding.Service+" "+finding.Option))
	}
	return places
}

// textAbout returns what the first finding about an option of a service says, or nothing
// if there is none.
func textAbout(findings []importFinding, service, option string) string {
	for _, finding := range findings {
		if finding.Service == service && finding.Option == option {
			return finding.Text
		}
	}
	return ""
}

// writeCompose writes a Compose file in a folder umami, with what is beside it, and
// returns its path.
func (c *computer) writeCompose(text string, beside map[string]string) string {
	c.t.Helper()
	folder := filepath.Join(c.home, "umami")
	for name, content := range beside {
		c.write(filepath.Join(folder, name), content, 0o600)
	}
	path := filepath.Join(folder, "compose.yaml")
	c.write(path, text, 0o600)
	return path
}

// planOf returns the plan that nori prints in JSON, whether the import could be done
// or not.
func (c *computer) planOf(args ...string) importPlan {
	c.t.Helper()
	r := c.nori("", append([]string{"import", "--json"}, args...)...)
	var plan importPlan
	if err := json.Unmarshal([]byte(r.stdout), &plan); err != nil {
		c.t.Fatalf("import %v exited with %d and printed %q: %v\n%s", args, r.exitCode, r.stdout, err, r.stderr)
	}
	return plan
}

func TestImportShowsAPlanToAPerson(t *testing.T) {
	t.Parallel()
	_, admin, _ := startServerWithMachine(t)
	port := freePort(t)

	r := admin.nori("", "import", admin.writeCompose(umamiOn(port), besideUmami))
	if r.exitCode != 0 {
		t.Errorf("import exited with %d: %s", r.exitCode, r.stderr)
	}
	shown, afterwards, _ := strings.Cut(r.stdout, "\nNothing was created.\n")
	want := fmt.Sprintf(`Project: umami
Machine: web

App db
Image:    postgres:16-alpine
Health check: CMD-SHELL pg_isready -U umami, every 5s, unhealthy after 5 failures
Variables:
  POSTGRES_PASSWORD=${DB_PASSWORD}
Volumes:
  data:/var/lib/postgresql/data
Files:
  /docker-entrypoint-initdb.d/init.sql, from ./conf/init.sql

App umami
Image:    ghcr.io/umami-software/umami:postgresql-v2.19.0
Ports:    127.0.0.1:%d->3000
Depends on: db (healthy)
Variables:
  DATABASE_URL=postgresql://umami:${DB_PASSWORD}@db:5432/umami
  TRACKER=${TRACKER}

Volumes
  data, of db

Secrets
  DB_PASSWORD, of db, umami, from the .env or a file of env_file

Nori decided
  name: the file does not name the project, so it is umami, as its folder
      --project <name>
  restart: the file does not say whether these end by themselves, so each becomes an app, which runs all the time: db. If one ends, make it a job
      --job db
  secrets: DB_PASSWORD is a secret, because its name looks like the one of a secret
      --not-secret DB_PASSWORD
  secrets: the other variables are not secrets, so whoever can read the project sees their values
      --secret <variable>

Different from Docker
  umami ports: it opens only on 127.0.0.1, and not to the network. An SSH tunnel reaches it
  umami restart: Nori decides when an app starts again: always, unless someone stops it

Before you import
  volumes: every volume starts without the data that you have in Docker. It can start with files of the image, as there
  volumes: an image can declare more folders with data. Nori finds out when it downloads the image, and creates a volume for each of them
`, port)
	if shown != want {
		t.Errorf("import printed:\n%s\nwant:\n%s", shown, want)
	}
	if want := "To create this project, repeat the command with --plan "; !strings.HasPrefix(afterwards, want) {
		t.Errorf("import ended with %q, want it to say that nothing was created, and then %q", afterwards, want)
	}
}

func TestPlanSaysWhichServicesAreJobs(t *testing.T) {
	t.Parallel()
	_, admin, _ := startServerWithMachine(t)
	path := admin.writeCompose(`
services:
  migrate: {image: migrate/migrate, restart: "no"}
  web: {image: nginx, restart: always}
`, nil)

	isJob := map[string]bool{}
	plan := admin.planOf(path)
	for i := range plan.Apps {
		isJob[plan.Apps[i].Name] = plan.Apps[i].Document.Job
	}
	if want := map[string]bool{"migrate": true, "web": false}; !maps.Equal(isJob, want) {
		t.Errorf("the plan says which are jobs with %v, want %v", isJob, want)
	}
	shown := admin.nori("", "import", path).stdout
	for _, want := range []string{"\nJob migrate\n", "\nApp web\n"} {
		if !strings.Contains(shown, want) {
			t.Errorf("import printed:\n%s\nwant it to have %q", shown, want)
		}
	}
}

func TestImportShowsTheFoldersInMemory(t *testing.T) {
	t.Parallel()
	_, admin, _ := startServerWithMachine(t)
	path := admin.writeCompose(`
services:
  web:
    image: nginx
    tmpfs: ["/cache:size=64m,mode=0700", "/hidden:size=${SIZE}", /run]
`, map[string]string{".env": "SIZE=32m\n"})

	r := admin.nori("", "import", path)
	for _, want := range []string{"  tmpfs: /cache:size=64m,mode=0700\n  tmpfs: /hidden\n  tmpfs: /run\n", "\nGiven by the .env:\n  tmpfs.1.size: ${SIZE}\n"} {
		if !strings.Contains(r.stdout, want) {
			t.Errorf("import printed:\n%s\nwant it to have:\n%s", r.stdout, want)
		}
	}
}

func TestImportShowsAPlanToATool(t *testing.T) {
	t.Parallel()
	_, admin, _ := startServerWithMachine(t)
	path := admin.writeCompose(umamiOn(freePort(t)), besideUmami)

	plan := readJSON[importPlan](admin, "import", path)
	if want := "umami"; plan.Project != want {
		t.Errorf("the project is %q, want %q", plan.Project, want)
	}
	if want := "web"; plan.Machine != want {
		t.Errorf("the machine is %q, want %q", plan.Machine, want)
	}
	if !plan.Importable {
		t.Errorf("the plan cannot be imported: %+v", plan.Stops)
	}
	if got, want := plan.appNames(), []string{"db", "umami"}; !slices.Equal(got, want) {
		t.Errorf("the apps are %q, want %q", got, want)
	}
	if got, want := plan.secretNames(), []string{"DB_PASSWORD"}; !slices.Equal(got, want) {
		t.Errorf("the secrets are %q, want %q", got, want)
	}
	if len(plan.Volumes) != 1 {
		t.Errorf("the volumes are %+v, want only data", plan.Volumes)
	}
	if got, want := placesOf(plan.Choices), []string{"name", "restart", "secrets", "secrets"}; !slices.Equal(got, want) {
		t.Errorf("the choices are about %q, want %q", got, want)
	}
}

func TestPlanCreatesNothing(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	start := len(admin.auditLog())

	admin.planOf(admin.writeCompose(umami, besideUmami))
	projects := readJSON[struct {
		Projects []struct {
			Name string `json:"name"`
		} `json:"projects"`
	}](admin, "project", "list").Projects
	if len(projects) != 1 {
		t.Errorf("the server has the projects %+v, want only blog", projects)
	}
	if apps := admin.apps(); len(apps) != 0 {
		t.Errorf("the server has the apps %+v, want none", apps)
	}
	if traces := web.traces(); len(traces) != 0 {
		t.Errorf("the machine has %v, want nothing", traces)
	}
	checkEntries(t, admin.auditLog()[start:], nil)
}

// stopped is a Compose file with several things that Nori does not import, and one
// that is only different.
const stopped = `
name: umami
services:
  web:
    image: nginx:1.29
    privileged: true
    ports: ["8080:80"]
    shiny: new
  agent:
    image: portainer/agent:2.21.0
    network_mode: host
    volumes: ["/var/run/docker.sock:/var/run/docker.sock"]
`

func TestEverythingThatStopsAnImportIsListedAtOnce(t *testing.T) {
	t.Parallel()
	_, admin, _ := startServerWithMachine(t)
	path := admin.writeCompose(stopped, nil)

	t.Run("to a person", func(t *testing.T) {
		t.Parallel()
		r := admin.in(t).nori("", "import", path)
		if r.exitCode != exitFailure {
			t.Errorf("import exited with %d, want %d", r.exitCode, exitFailure)
		}
		_, stops, _ := strings.Cut(r.stdout, "This stops the import\n")
		for _, want := range []string{"  web privileged: ", "  web shiny: ", "  agent network_mode: ", "  agent volumes: "} {
			if !strings.Contains(stops, want) {
				t.Errorf("import printed:\n%s\nwant it to say %q", r.stdout, want)
			}
		}
		if want := "the Compose file cannot be imported as it is"; !strings.Contains(r.stderr, want) {
			t.Errorf("import printed the error %q, want it to say %q", r.stderr, want)
		}
	})
	t.Run("to a tool", func(t *testing.T) {
		t.Parallel()
		r := admin.in(t).nori("", "import", path, "--json")
		if r.exitCode != exitFailure {
			t.Errorf("import exited with %d, want %d", r.exitCode, exitFailure)
		}
		if got, want := parseFailure(t, r.stderr).Code, "import-stopped"; got != want {
			t.Errorf("the code is %q, want %q", got, want)
		}
		plan := admin.in(t).planOf(path)
		places := placesOf(plan.Stops)
		slices.Sort(places)
		if want := []string{"agent network_mode", "agent volumes", "web privileged", "web shiny"}; !slices.Equal(places, want) {
			t.Errorf("the stops are about %q, want %q", places, want)
		}
		if plan.Importable {
			t.Error("the plan says that it can be imported")
		}
		if got, want := placesOf(plan.Differences), []string{"web ports"}; !slices.Equal(got, want) {
			t.Errorf("the differences are about %q, want %q", got, want)
		}
	})
}

// Without its rule, an address is the path of a file that is not there, and a mount of it
// becomes an empty volume.
func TestImportStopsAtFilesOfAnAddress(t *testing.T) {
	t.Parallel()
	_, admin, _ := startServerWithMachine(t)
	path := admin.writeCompose(`
services:
  web:
    image: nginx
    env_file: https://example.com/app.env
    volumes: [{type: bind, source: "https://example.com/nginx.conf", target: /etc/nginx/nginx.conf}]
    configs: [site]
    secrets: [key]
configs: {site: {file: "https://example.com/site.conf"}}
secrets: {key: {file: "https://example.com/key"}}
`, nil)

	plan := admin.planOf(path)
	places := placesOf(plan.Stops)
	slices.Sort(places)
	if want := []string{"web configs.site.file", "web env_file", "web secrets.key.file", "web volumes"}; !slices.Equal(places, want) {
		t.Errorf("the stops are about %q, want %q", places, want)
	}
	for _, stop := range plan.Stops {
		if want := "it is at an address"; !strings.Contains(stop.Text, want) {
			t.Errorf("%s says %q, want it to say %q", stop.Option, stop.Text, want)
		}
	}
	if len(plan.Volumes) != 0 {
		t.Errorf("the plan has the volumes %+v, want none", plan.Volumes)
	}
}

func TestImportStopsAtTheNameOfAProjectThatExists(t *testing.T) {
	t.Parallel()
	_, admin, _ := startServerWithMachine(t)
	path := admin.writeCompose("name: blog\nservices: {web: {image: nginx}}", nil)

	stops := admin.planOf(path).Stops
	if len(stops) != 1 {
		t.Fatalf("the stops are %+v, want one", stops)
	}
	if want := "another project already has the name blog"; stops[0].Text != want {
		t.Errorf("the plan says %q, want %q", stops[0].Text, want)
	}
	if want := []string{"--project <name>"}; !slices.Equal(stops[0].Fixes, want) {
		t.Errorf("the plan names the options %q, want %q", stops[0].Fixes, want)
	}
	if other := admin.planOf(path, "--project", "shop"); !other.Importable {
		t.Errorf("with another name, the stops are %+v, want none", other.Stops)
	}
}

func TestOptionsOfImportCorrectThePlan(t *testing.T) {
	t.Parallel()
	_, admin, _ := startServerWithMachine(t)
	path := admin.writeCompose(`
services:
  web:
    image: nginx:1.29
    environment: {MONKEY: banana, REGION: north}
    volumes: ["./conf:/etc/nginx/conf.d"]
  migrate:
    image: migrate/migrate
    restart: "no"
  proxy:
    image: traefik:3
    privileged: true
`, map[string]string{"conf/site.conf": "server {}\n"})
	if plan := admin.planOf(path); plan.Importable {
		t.Fatal("without options, the plan can be imported")
	}
	// Without these, a plan stops at the proxy and at the folder.
	usual := []string{path, "--without", "proxy", "--folder", "conf=files"}

	for name, test := range map[string]struct {
		args []string
		want func(t *testing.T, plan importPlan)
	}{
		"--without and --folder": {usual, func(t *testing.T, plan importPlan) {
			t.Helper()
			if !plan.Importable {
				t.Errorf("the stops are %+v, want none", plan.Stops)
			}
			if got, want := plan.appNames(), []string{"migrate", "web"}; !slices.Equal(got, want) {
				t.Errorf("the apps are %q, want %q", got, want)
			}
			if files := plan.Apps[1].Files; len(files) != 1 {
				t.Errorf("web has the files %+v, want the one of the folder", files)
			}
		}},
		"--folder as a volume": {[]string{path, "--without", "proxy", "--folder", "conf=volume"}, func(t *testing.T, plan importPlan) {
			t.Helper()
			if len(plan.Volumes) != 1 {
				t.Errorf("the volumes are %+v, want one", plan.Volumes)
			}
			if files := plan.Apps[1].Files; len(files) != 0 {
				t.Errorf("web has the files %+v, want none", files)
			}
		}},
		"--not-job": {append(slices.Clone(usual), "--not-job", "migrate"), func(t *testing.T, plan importPlan) {
			t.Helper()
			if plan.Apps[0].Document.Job {
				t.Error("migrate is a job")
			}
		}},
		"--job": {append(slices.Clone(usual), "--job", "web"), func(t *testing.T, plan importPlan) {
			t.Helper()
			if !plan.Apps[1].Document.Job {
				t.Error("web is not a job")
			}
		}},
		"--secret and --not-secret": {append(slices.Clone(usual), "--secret", "REGION", "--not-secret", "MONKEY"), func(t *testing.T, plan importPlan) {
			t.Helper()
			if got, want := plan.secretNames(), []string{"REGION"}; !slices.Equal(got, want) {
				t.Errorf("the secrets are %q, want %q", got, want)
			}
		}},
		"--project": {append(slices.Clone(usual), "--project", "shop"), func(t *testing.T, plan importPlan) {
			t.Helper()
			if want := "shop"; plan.Project != want {
				t.Errorf("the project is %q, want %q", plan.Project, want)
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			test.want(t, admin.in(t).planOf(test.args...))
		})
	}
}

func TestPlanKeepsThePortsThatAreFree(t *testing.T) {
	t.Parallel()
	_, admin, _ := startServerWithMachine(t)
	port := freePort(t)
	// The user nori cannot open 22, and only one app can have a port.
	path := admin.writeCompose(fmt.Sprintf(`
services:
  first: {image: nginx, ports: ["%d:80"]}
  second: {image: nginx, ports: ["%[1]d:80"]}
  third: {image: gitea/gitea, ports: ["22:22"]}
`, port), nil)

	plan := admin.planOf(path)
	if !plan.Importable {
		t.Fatalf("the stops are %+v, want none", plan.Stops)
	}
	got := map[string]int{}
	for i := range plan.Apps {
		if len(plan.Apps[i].Document.Ports) != 1 {
			t.Fatalf("%s has the ports %+v, want one", plan.Apps[i].Name, plan.Apps[i].Document.Ports)
		}
		got[plan.Apps[i].Name] = plan.Apps[i].Document.Ports[0].Machine
	}
	if got["first"] != port {
		t.Errorf("first has the port %d, want %d", got["first"], port)
	}
	if got["second"] == got["first"] {
		t.Errorf("two apps have the port %d", got["first"])
	}
	if got["third"] < 80 {
		t.Errorf("third has the port %d, which nori cannot open", got["third"])
	}
	for service, want := range map[string]string{
		"first":  "",
		"second": fmt.Sprintf("it is %d and not %d, because first has it already", got["second"], port),
		"third":  fmt.Sprintf("it is %d and not 22, because the user nori cannot open a port below 80", got["third"]),
	} {
		t.Run(service, func(t *testing.T) {
			t.Parallel()
			if text := textAbout(plan.Choices, service, "ports"); text != want {
				t.Errorf("the plan says about its port %q, want %q", text, want)
			}
		})
	}
}

func TestImportRefusesAnOptionThatSaysNothing(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	path := admin.writeCompose(umami, besideUmami)
	for name, test := range map[string]struct {
		args []string
		code string
	}{
		"a folder without what it becomes":    {[]string{"--folder", "conf"}, "invalid-command"},
		"a folder that becomes something new": {[]string{"--folder", "conf=link"}, "invalid-command"},
		"a folder without a path":             {[]string{"--folder", "=files"}, "invalid-command"},
		"an empty name of a project":          {[]string{"--project", ""}, "invalid-request"},
		"a name that no project can have":     {[]string{"--project", "My Shop"}, "invalid-request"},
		"an empty name of a machine":          {[]string{"--machine", ""}, "invalid-request"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := admin.in(t).nori("", append([]string{"import", path, "--json"}, test.args...)...)
			if r.exitCode == 0 {
				t.Errorf("import printed %s", r.stdout)
			}
			if got := parseFailure(t, r.stderr).Code; got != test.code {
				t.Errorf("the code is %q, want %q", got, test.code)
			}
		})
	}
}

func TestImportFindsTheComposeFileOfItsFolder(t *testing.T) {
	t.Parallel()
	_, admin, _ := startServerWithMachine(t)
	const web = "services: {web: {image: nginx}}"
	importIn := func(t *testing.T, files map[string]string) result {
		t.Helper()
		folder := filepath.Join(t.TempDir(), "shop")
		if err := os.Mkdir(folder, 0o700); err != nil {
			t.Fatal(err)
		}
		for name, text := range files {
			admin.in(t).write(filepath.Join(folder, name), text, 0o600)
		}
		command := admin.command(t.Context(), "import", "--json")
		command.Dir = folder
		return runToEnd(t.Context(), t, command)
	}

	for name, files := range map[string]map[string]string{
		"compose.yaml":                {"compose.yaml": web},
		"compose.yml":                 {"compose.yml": web},
		"docker-compose.yml":          {"docker-compose.yml": web},
		"docker-compose.yaml":         {"docker-compose.yaml": web},
		"compose.yaml before another": {"compose.yaml": web, "docker-compose.yml": "services: {other: {image: nginx}}"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := importIn(t, files)
			var plan importPlan
			if err := json.Unmarshal([]byte(r.stdout), &plan); err != nil {
				t.Fatalf("import printed %q: %v\n%s", r.stdout, err, r.stderr)
			}
			if got, want := plan.appNames(), []string{"web"}; !slices.Equal(got, want) {
				t.Errorf("the apps are %q, want %q", got, want)
			}
			if want := "shop"; plan.Project != want {
				t.Errorf("the project is %q, want the name of the folder, %q", plan.Project, want)
			}
		})
	}
	t.Run("and says that Docker would read another one too", func(t *testing.T) {
		t.Parallel()
		r := importIn(t, map[string]string{"compose.yaml": web, "compose.override.yaml": web})
		if want := "compose.override.yaml"; !strings.Contains(r.stdout, want) {
			t.Errorf("import printed %s, want it to say %q", r.stdout, want)
		}
	})
	t.Run("or says that there is none", func(t *testing.T) {
		t.Parallel()
		r := importIn(t, nil)
		if want := "this folder has no Compose file"; !strings.Contains(r.stderr, want) {
			t.Errorf("import printed %q, want it to say %q", r.stderr, want)
		}
	})
}

// incomplete is a Compose file with two variables that have no value. One looks like a
// secret.
const incomplete = `
services:
  web:
    image: nginx
    environment:
      SITE: ${SITE_NAME}
      ADMIN_PASSWORD: ${ADMIN_PASSWORD}
  worker:
    image: busybox
    environment: [SITE_NAME]
`

func TestImportNamesEveryValueThatIsMissing(t *testing.T) {
	t.Parallel()
	_, admin, _ := startServerWithMachine(t)
	path := admin.writeCompose(incomplete, nil)

	r := admin.nori("", "import", path, "--json")
	if r.exitCode != exitFailure {
		t.Errorf("import exited with %d, want %d", r.exitCode, exitFailure)
	}
	refused := parseFailure(t, r.stderr)
	if want := "missing-values"; refused.Code != want {
		t.Errorf("the code is %q, want %q", refused.Code, want)
	}
	if want := "ADMIN_PASSWORD, SITE_NAME"; !strings.Contains(refused.Error, want) {
		t.Errorf("the error is %q, want it to name %s", refused.Error, want)
	}
	plan := admin.planOf(path)
	if got, want := plan.missingNames(), []string{"ADMIN_PASSWORD", "SITE_NAME"}; !slices.Equal(got, want) {
		t.Errorf("the plan misses %q, want %q", got, want)
	}
	if plan.Importable {
		t.Error("the plan says that it can be imported")
	}
}

func TestImportAsksForTheValuesThatAreMissing(t *testing.T) {
	t.Parallel()
	_, admin, _ := startServerWithMachine(t)
	path := admin.writeCompose(incomplete, nil)
	// askedForSite answers the first question, and waits for the second one.
	askedForSite := func(t *testing.T, password string) *terminal {
		t.Helper()
		term := admin.in(t).openTerminal("import", path)
		term.waitFor("ADMIN_PASSWORD (web), hidden, or Enter for a new password: ")
		term.typeKeys(password + "\r")
		term.waitFor("SITE_NAME (web, worker): ")
		return term
	}

	t.Run("and hides only the secret", func(t *testing.T) {
		t.Parallel()
		term := admin.in(t).openTerminal("import", path)
		term.waitFor("ADMIN_PASSWORD (web), hidden, or Enter for a new password: ")
		if term.showsWhatIsTyped() {
			t.Error("the terminal shows what is typed while it asks for a secret")
		}
		term.typeKeys("\r")
		term.waitFor("SITE_NAME (web, worker): ")
		if !term.showsWhatIsTyped() {
			t.Error("the terminal hides what is typed while it asks for what is not a secret")
		}
	})
	t.Run("and makes the plan with them", func(t *testing.T) {
		t.Parallel()
		term := askedForSite(t, "correct-horse")
		term.typeKeys("My site\r")
		term.waitFor("[y/N] ")
		term.typeKeys("no\r")
		if code := term.exitCode(); code != exitFailure {
			t.Errorf("import exited with %d, want %d", code, exitFailure)
		}
		screen := term.screen.String()
		if strings.Contains(screen, "correct-horse") {
			t.Errorf("the terminal shows the secret:\n%s", screen)
		}
		if want := "ADMIN_PASSWORD, of web, which you typed"; !strings.Contains(screen, want) {
			t.Errorf("the terminal shows:\n%s\nwant it to say %q", screen, want)
		}
	})
	t.Run("and creates a password for whoever wants one", func(t *testing.T) {
		t.Parallel()
		term := askedForSite(t, "")
		term.typeKeys("My site\r")
		term.waitFor("[y/N] ")
		term.typeKeys("no\r")
		if code := term.exitCode(); code != exitFailure {
			t.Errorf("import exited with %d, want %d", code, exitFailure)
		}
		if screen, want := term.screen.String(), "ADMIN_PASSWORD, of web, a new password"; !strings.Contains(screen, want) {
			t.Errorf("the terminal shows:\n%s\nwant it to say %q", screen, want)
		}
	})
	for name, key := range map[string]string{"Ctrl+C": "\x03", "Ctrl+D": "\x04"} {
		t.Run("until "+name, func(t *testing.T) {
			t.Parallel()
			term := admin.in(t).openTerminal("import", path)
			term.waitFor("ADMIN_PASSWORD")
			term.typeKeys(key)
			if code := term.exitCode(); code != exitFailure {
				t.Errorf("import exited with %d, want %d", code, exitFailure)
			}
			term.checkGivenBack()
		})
	}
	t.Run("and refuses one that the terminal cut", func(t *testing.T) {
		t.Parallel()
		term := admin.in(t).openTerminal("import", path)
		term.waitFor("ADMIN_PASSWORD")
		term.typeKeys(strings.Repeat("a", 5000) + "\r")
		if code := term.exitCode(); code != exitFailure {
			t.Errorf("import exited with %d, want %d", code, exitFailure)
		}
		if screen, want := term.screen.String(), "too long to type"; !strings.Contains(screen, want) {
			t.Errorf("the terminal shows:\n%s\nwant it to say %q", screen, want)
		}
	})
	t.Run("but not before the person solves what stops the import", func(t *testing.T) {
		t.Parallel()
		other := filepath.Join(t.TempDir(), "compose.yaml")
		admin.in(t).write(other, incomplete+"    privileged: true\n", 0o600)
		term := admin.in(t).openTerminal("import", other)
		if code := term.exitCode(); code != exitFailure {
			t.Errorf("import exited with %d, want %d", code, exitFailure)
		}
		if screen := term.screen.String(); strings.Contains(screen, "hidden, or Enter") {
			t.Errorf("import asked for a value:\n%s", screen)
		}
	})
	t.Run("but not whoever wants JSON", func(t *testing.T) {
		t.Parallel()
		term := admin.in(t).openTerminal("import", path, "--json")
		if code := term.exitCode(); code != exitFailure {
			t.Errorf("import exited with %d, want %d", code, exitFailure)
		}
	})
}

// needsPaths is a Compose file with a password that has no value, and two paths of files
// without one. Only the last path cannot be empty.
const needsPaths = `
services:
  db:
    image: postgres
    environment:
      ADMIN_PASSWORD: ${ADMIN_PASSWORD}
      POSTGRES_PASSWORD_FILE: ${POSTGRES_PASSWORD_FILE}
      SIGNING_KEY_FILE: ${WHERE:?say where}
    secrets: [pw]
secrets: {pw: {file: ./pw.txt}}
`

func TestImportAsksForAPathWithoutOfferingAPassword(t *testing.T) {
	t.Parallel()
	const offer = "ADMIN_PASSWORD (db), hidden, or Enter for a new password: "
	_, admin, _ := startServerWithMachine(t)
	path := admin.writeCompose(needsPaths, map[string]string{"pw.txt": "correct-horse"})

	for name, typed := range map[string]string{"and hides one that is no file": "/nowhere/to-be-seen", "which can be empty": ""} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			term := admin.in(t).openTerminal("import", path)
			term.waitFor(offer)
			term.typeKeys("\r")
			term.waitFor("POSTGRES_PASSWORD_FILE (db), hidden: ")
			if term.showsWhatIsTyped() {
				t.Error("the terminal shows what is typed while it asks for a path that can be a secret")
			}
			term.typeKeys(typed + "\r")
			term.waitFor("WHERE (db), hidden: ")
			term.typeKeys("\r")
			term.waitFor("WHERE (db), hidden: \r\nWHERE (db), hidden: ") // it cannot be empty
			if term.showsWhatIsTyped() {
				t.Error("the terminal shows what is typed while it asks again")
			}
			term.typeKeys("/run/secrets/pw\r")
			term.waitFor("[y/N] ")
			term.typeKeys("no\r")
			if code := term.exitCode(); code != exitFailure {
				t.Errorf("import exited with %d, want %d", code, exitFailure)
			}

			screen := term.screen.String()
			for _, want := range []string{"ADMIN_PASSWORD, of db, a new password", "SIGNING_KEY_FILE=${WHERE}"} {
				if !strings.Contains(screen, want) {
					t.Errorf("the terminal shows:\n%s\nwant it to say %q", screen, want)
				}
			}
			if isSecret := strings.Contains(screen, "POSTGRES_PASSWORD_FILE, of db, which you typed"); isSecret != (typed != "") {
				t.Errorf("what the person typed is a secret: %t, want %t. The terminal shows:\n%s", isSecret, typed != "", screen)
			}
			for _, unwanted := range []string{"to-be-seen", "WHERE, of db", "POSTGRES_PASSWORD_FILE, of db, a new password"} {
				if strings.Contains(screen, unwanted) {
					t.Errorf("the terminal shows:\n%s\nwant it not to say %q", screen, unwanted)
				}
			}
		})
	}
	t.Run("also with --secret", func(t *testing.T) {
		t.Parallel()
		term := admin.in(t).openTerminal("import", path, "--secret", "POSTGRES_PASSWORD_FILE")
		term.waitFor(offer)
		term.typeKeys("\r")
		term.waitFor("POSTGRES_PASSWORD_FILE (db), hidden: ")
	})
	t.Run("and shows one that is no secret", func(t *testing.T) {
		t.Parallel()
		term := admin.in(t).openTerminal("import", path, "--not-secret", "POSTGRES_PASSWORD_FILE")
		term.waitFor(offer)
		term.typeKeys("\r")
		term.waitFor("POSTGRES_PASSWORD_FILE (db): ")
		if !term.showsWhatIsTyped() {
			t.Error("the terminal hides what is typed while it asks for what is not a secret")
		}
	})
}

func TestImportNamesAMissingPathWithoutATerminal(t *testing.T) {
	t.Parallel()
	_, admin, _ := startServerWithMachine(t)
	const names = "these variables have no value: ADMIN_PASSWORD, POSTGRES_PASSWORD_FILE, WHERE. " +
		"Give them one in the .env beside the Compose file, or run the command in a terminal"
	beside := map[string]string{"pw.txt": "correct-horse"}
	path := admin.writeCompose(needsPaths, beside)

	inJSON := admin.nori("", "import", path, "--json")
	if inJSON.exitCode != exitFailure {
		t.Errorf("import exited with %d, want %d", inJSON.exitCode, exitFailure)
	}
	for _, want := range []string{
		`"importable":false`,
		`{"name":"ADMIN_PASSWORD","secret":true,"services":["db"]}`,
		`{"name":"POSTGRES_PASSWORD_FILE","secret":true,"services":["db"],"may_be_path":true}`,
		`{"name":"WHERE","secret":true,"services":["db"],"may_be_path":true}`,
	} {
		if !strings.Contains(inJSON.stdout, want) {
			t.Errorf("import printed %s, want it to have %s", inJSON.stdout, want)
		}
	}
	refused := parseFailure(t, inJSON.stderr)
	if refused.Code != "missing-values" {
		t.Errorf("import printed the code %q, want missing-values", refused.Code)
	}
	if refused.Error != names {
		t.Errorf("import printed the error %q, want %q", refused.Error, names)
	}
	confirmed := admin.nori("", "import", path, "--yes")
	if confirmed.exitCode != exitFailure {
		t.Errorf("import --yes exited with %d, want %d", confirmed.exitCode, exitFailure)
	}
	if !strings.Contains(confirmed.stderr, names) {
		t.Errorf("import --yes printed %q, want it to say %q", confirmed.stderr, names)
	}

	stopped := admin.nori("", "import", admin.writeCompose(strings.Replace(needsPaths, "image: postgres", "image: postgres\n    privileged: true", 1), beside), "--json")
	if stopped.exitCode != exitFailure {
		t.Errorf("with something else that stops it, import exited with %d, want %d", stopped.exitCode, exitFailure)
	}
	if code := parseFailure(t, stopped.stderr).Code; code != "import-stopped" {
		t.Errorf("with something else that stops it, the code is %q, want import-stopped", code)
	}
	if projects := admin.projects(); len(projects) != 1 {
		t.Errorf("the server has the projects %+v, want only the one from before", projects)
	}
}

// sentFile is a file that nori sends with a Compose file.
type sentFile struct {
	Path       string `json:"path"`
	Kind       string `json:"kind"`
	Content    string `json:"content"`
	Executable bool   `json:"executable"`
}

// importTrap is a server that keeps what nori sends it to import.
func (c *computer) importTrap() (sent func() []sentFile) {
	c.t.Helper()
	requests := make(chan []byte, 1)
	c.signInToStandIn(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			c.t.Error(err)
		}
		requests <- body
		http.Error(w, "{}", http.StatusTeapot)
	})
	return func() []sentFile {
		c.t.Helper()
		var source struct {
			Beside []sentFile `json:"beside"`
		}
		select {
		case body := <-requests:
			if err := json.Unmarshal(body, &source); err != nil {
				c.t.Fatalf("nori sent %q: %v", body, err)
			}
		default:
			c.t.Fatal("nori sent nothing")
		}
		return source.Beside
	}
}

func TestImportSendsOnlyFilesOfTheFolderOfTheComposeFile(t *testing.T) {
	t.Parallel()
	link := func(target, name string) func(*testing.T, string) {
		return func(t *testing.T, folder string) {
			t.Helper()
			if err := os.Symlink(target, filepath.Join(folder, name)); err != nil {
				t.Fatal(err)
			}
		}
	}
	for name, test := range map[string]struct {
		prepare func(t *testing.T, folder string) // the folder has file.conf, and private.key is beside it
		source  string                            // of a mount
		options []string
		want    []sentFile // besides the .env
	}{
		"a file": {nil, "./file.conf", nil, []sentFile{{"file.conf", "file", "public", false}}},
		"a program": {func(t *testing.T, folder string) {
			t.Helper()
			if err := os.Chmod(filepath.Join(folder, "file.conf"), 0o700); err != nil {
				t.Fatal(err)
			}
		}, "./file.conf", nil, []sentFile{{"file.conf", "file", "public", true}}},
		"a link to a file inside":            {link("file.conf", "link"), "./link", nil, []sentFile{{"link", "file", "public", false}}},
		"a link to a file outside":           {link("../private.key", "link"), "./link", nil, []sentFile{{"link", "outside", "", false}}},
		"a link to a folder outside":         {link("..", "link"), "./link", nil, []sentFile{{"link", "outside", "", false}}},
		"a file through a link outside":      {link("..", "link"), "./link/private.key", nil, []sentFile{{"link/private.key", "outside", "", false}}},
		"a link to nothing outside":          {link("../nothing", "link"), "./link", nil, []sentFile{{"link", "outside", "", false}}},
		"a path outside":                     {nil, "../private.key", nil, nil},
		"a path that comes back":             {nil, "./conf/../file.conf", nil, []sentFile{{"file.conf", "file", "public", false}}},
		"an absolute path":                   {nil, "/etc/passwd", nil, nil},
		"a path of the home of the person":   {nil, "~/private.key", nil, nil},
		"a file that is not there":           {nil, "./other.conf", nil, []sentFile{{"other.conf", "nothing", "", false}}},
		"a file that is not text":            {writes("binary", "\x00\xff"), "./binary", nil, []sentFile{{"binary", "not-text", "", false}}},
		"a pipe, which would never end":      {pipe("pipe"), "./pipe", nil, []sentFile{{"pipe", "special", "", false}}},
		"a folder, without what it has":      {writes("conf/a.conf", "a"), "./conf", nil, []sentFile{{"conf", "folder", "", false}}},
		"a folder that becomes a volume":     {writes("conf/a.conf", "a"), "./conf", []string{"--folder", "conf=volume"}, []sentFile{{"conf", "folder", "", false}}},
		"the files of a folder, when wanted": {writes("conf/sub/a.conf", "a"), "./conf", []string{"--folder", "conf=files"}, []sentFile{{"conf", "folder", "", false}, {"conf/sub/a.conf", "file", "a", false}}},
		"a name that is not text":            {writes("conf/\xff.conf", "a"), "./conf", []string{"--folder", "conf=files"}, []sentFile{{"conf", "folder", "", false}, {"conf/\ufffd.conf", "not-text", "", false}}},
		"no link that leaves a folder": {func(t *testing.T, folder string) {
			t.Helper()
			writes("conf/a.conf", "a")(t, folder)
			link("../../private.key", "conf/b.conf")(t, folder)
		}, "./conf", []string{"--folder", "conf=files"}, []sentFile{{"conf", "folder", "", false}, {"conf/a.conf", "file", "a", false}, {"conf/b.conf", "outside", "", false}}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := newComputer(t)
			sent := c.importTrap()
			path := c.writeCompose("services: {web: {image: nginx, volumes: ['"+test.source+":/mnt']}}", map[string]string{"file.conf": "public"})
			c.write(filepath.Join(c.home, "private.key"), "private", 0o600)
			if test.prepare != nil {
				test.prepare(t, filepath.Dir(path))
			}

			c.nori("", append([]string{"import", path}, test.options...)...)
			want := append([]sentFile{{".env", "nothing", "", false}}, test.want...)
			if got := sent(); !slices.Equal(got, want) {
				t.Errorf("nori sent %+v, want %+v", got, want)
			}
		})
	}
}

// The command reads the Compose file to find what to send, and the server reads it again.
// Each option that changes a path has to mean the same for both.
func TestImportFindsTheFilesThatItsOptionsDecide(t *testing.T) {
	t.Parallel()
	_, admin, _ := startServerWithMachine(t)
	path := admin.writeCompose(`
services:
  folder: {image: nginx, volumes: ["./${DIR}:/mnt"]}
  file: {image: nginx, volumes: ["./${PASSWORD_PATH}:/mnt"]}
`, map[string]string{".env": "DIR=conf\nPASSWORD_PATH=conf/a\n", "conf/a": "text"})
	for name, test := range map[string]struct {
		options []string
		want    string // path of the only file of the only app
	}{
		"a folder by the name that the plan shows": {[]string{"--without", "file", "--folder", "${DIR}=files"}, "/mnt/a"},
		"a folder by the name that it has":         {[]string{"--without", "file", "--folder", "conf=files"}, "/mnt/a"},
		"a path that is no secret":                 {[]string{"--without", "folder", "--not-secret", "PASSWORD_PATH"}, "/mnt"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			plan := admin.in(t).planOf(append([]string{path}, test.options...)...)
			if len(plan.Stops) != 0 {
				t.Errorf("the import is stopped by %+v", plan.Stops)
			}
			var got []string
			for _, file := range plan.Apps[0].Files {
				got = append(got, file.Path)
			}
			if want := []string{test.want}; !slices.Equal(got, want) {
				t.Errorf("the app has the files %q, want %q", got, want)
			}
		})
	}
}

func TestFolderThatWouldBecomeTwoThingsStopsTheImport(t *testing.T) {
	t.Parallel()
	_, admin, _ := startServerWithMachine(t)
	path := admin.writeCompose("services: {web: {image: nginx, volumes: ['./conf:/mnt']}}", map[string]string{"conf/a": "text"})
	plan := admin.planOf(path, "--folder", "conf=files", "--folder", "./conf=volume")
	if want := "--folder says two things about ./conf"; !strings.Contains(textAbout(plan.Stops, "web", "volumes"), want) {
		t.Errorf("the import is stopped by %+v, want %q", plan.Stops, want)
	}
}

func TestFolderWithoutAnyFileStopsTheImport(t *testing.T) {
	t.Parallel()
	_, admin, _ := startServerWithMachine(t)
	path := admin.writeCompose("services: {web: {image: nginx, volumes: ['./conf:/mnt']}}", nil)
	if err := os.MkdirAll(filepath.Join(filepath.Dir(path), "conf", "empty"), 0o700); err != nil {
		t.Fatal(err)
	}
	plan := admin.planOf(path, "--folder", "conf=files")
	if want := "there is no file in ./conf"; !strings.Contains(textAbout(plan.Stops, "web", "volumes"), want) {
		t.Errorf("the import is stopped by %+v, want %q", plan.Stops, want)
	}
}

// writes returns what writes a file in a folder.
func writes(name, content string) func(*testing.T, string) {
	return func(t *testing.T, folder string) {
		t.Helper()
		newComputer(t).write(filepath.Join(folder, name), content, 0o600)
	}
}

// pipe returns what creates a pipe in a folder. Whoever opens it waits forever.
func pipe(name string) func(*testing.T, string) {
	return func(t *testing.T, folder string) {
		t.Helper()
		if err := syscall.Mkfifo(filepath.Join(folder, name), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestImportSendsAtMost4MiB(t *testing.T) {
	t.Parallel()
	const text = "services: {web: {image: nginx, volumes: ['./large:/large']}}"
	for name, test := range map[string]struct {
		size int
		want string
	}{
		"all that fits":         {4<<20 - len(text), "file"},
		"but not one byte more": {4<<20 - len(text) + 1, "too-large"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := newComputer(t)
			sent := c.importTrap()
			c.nori("", "import", c.writeCompose(text, map[string]string{"large": strings.Repeat("a", test.size)}))
			files := sent()
			if len(files) != 2 {
				t.Fatalf("nori sent %d files, want the .env and the large one", len(files))
			}
			if got := files[1].Kind; got != test.want {
				t.Errorf("nori sent the file as %q, want %q", got, test.want)
			}
		})
	}
	t.Run("and the server takes that much", func(t *testing.T) {
		t.Parallel()
		_, admin, _ := startServerWithMachine(t)
		// Text grows the most in JSON when each byte is the end of a line.
		path := admin.writeCompose(text, map[string]string{"large": strings.Repeat("\n", 4<<20-len(text))})
		plan := admin.planOf(path)
		if len(plan.Stops) == 0 {
			t.Fatal("nothing stops the import")
		}
		if want := "/large: a config file can have at most 256 KiB"; !strings.HasPrefix(plan.Stops[0].Text, want) {
			t.Errorf("the plan says %q, want %q", plan.Stops[0].Text, want)
		}
	})
}

func TestImportSendsAtMost1000Files(t *testing.T) {
	t.Parallel()
	c := newComputer(t)
	sent := c.importTrap()
	path := c.writeCompose("services: {web: {image: nginx, volumes: ['./conf:/conf']}}", nil)
	for i := range 1100 {
		c.write(filepath.Join(filepath.Dir(path), "conf", fmt.Sprintf("%04d", i)), "a", 0o600)
	}

	c.nori("", "import", path, "--folder", "conf=files")
	files := sent()
	if len(files) > 1001 {
		t.Errorf("nori sent %d files, want at most 1000 and the one that is too many", len(files))
	}
	if got, want := files[len(files)-1].Kind, "too-large"; got != want {
		t.Errorf("nori sent the last file as %q, want %q", got, want)
	}
}

// planRequest asks the API for a plan, as a tool that is not nori does.
func planRequest(t *testing.T, s *server, source map[string]any) *http.Response {
	t.Helper()
	body, err := json.Marshal(source)
	if err != nil {
		t.Fatal(err)
	}
	return newTool(t, s).send(http.MethodPost, "/api/v1/import-plans", "Bearer "+s.token(), strings.NewReader(string(body)))
}

func TestServerRefusesMoreThan4MiBToImport(t *testing.T) {
	t.Parallel()
	s, _, _ := startServerWithMachine(t)
	half := strings.Repeat("a", 2<<20)

	response := planRequest(t, s, map[string]any{"file": "services: {}", "beside": []sentFile{
		{Path: "a", Kind: "file", Content: half}, {Path: "b", Kind: "file", Content: half},
	}})
	if got, want := response.StatusCode, http.StatusUnprocessableEntity; got != want {
		t.Errorf("the status is %d, want %d", got, want)
	}
	if got, want := locationsOf(parseFailure(t, readAll(t, response))), []string{"body.beside"}; !slices.Equal(got, want) {
		t.Errorf("blames %q, want %q", got, want)
	}
}

func TestServerOpensNothingThatAComposeFileNames(t *testing.T) {
	t.Parallel()
	s, admin, _ := startServerWithMachine(t)
	planted := filepath.Join(admin.home, "planted")
	admin.write(planted, "PLANTED=correct-horse\n", 0o600)
	// The server would wait forever if it opened this.
	trap := filepath.Join(admin.home, "trap")
	pipe("trap")(t, admin.home)

	for name, option := range map[string]string{
		"env_file":            "env_file: %",
		"env_file, optional":  "env_file: [{path: %, required: false}]",
		"label_file":          "label_file: %",
		"extends":             "extends: {file: %, service: web}",
		"a mount":             "volumes: ['%:/mnt']",
		"a mount of a folder": "volumes: [{type: bind, source: %, target: /mnt}]",
		"a configuration":     "configs: [mine]}}\nconfigs: {mine: {file: %}}\nx-rest: {a: {b: 1",
		"a secret":            "secrets: [mine]}}\nsecrets: {mine: {file: %}}\nx-rest: {a: {b: 1",
		"include":             "scale: 1}}\ninclude: [%]\nx-rest: {a: {b: 1",
		"an address":          "scale: 1}}\ninclude: ['http://127.0.0.1:1/compose.yaml', %]\nx-rest: {a: {b: 1",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for _, path := range []string{planted, trap} {
				file := "services: {web: {image: nginx, " + strings.ReplaceAll(option, "%", path) + "}}"
				response := planRequest(t, s, map[string]any{"file": file})
				answer := readAll(t, response)
				if got, want := response.StatusCode, http.StatusOK; got != want {
					t.Fatalf("the status is %d, want %d: %s", got, want, answer)
				}
				for _, line := range []string{"PLANTED", "correct-horse"} {
					if strings.Contains(answer, line) {
						t.Errorf("the plan has %q from the file of the server: %s", line, answer)
					}
				}
				var plan importPlan
				if err := json.Unmarshal([]byte(answer), &plan); err != nil {
					t.Fatal(err)
				}
				if len(plan.Stops) == 0 {
					t.Errorf("nothing stops the import: %s", answer)
				}
			}
		})
	}
}

func TestPlanUsesNoVariableOfAnyEnvironment(t *testing.T) {
	t.Parallel()
	computer := newComputer(t)
	command := computer.command(t.Context(), "server", "--listen", "127.0.0.1:0")
	command.Env = append(command.Env, "SITE_NAME=planted-in-the-server", "COMPOSE_PROJECT_NAME=planted", "COMPOSE_PROFILES=planted")
	p := start(t, command)
	s := &server{process: p, address: p.waitFor(readyPattern)[1]}
	computer.signIn(s)
	newMachine(t, "5.4.2").join(computer, "web")
	path := computer.writeCompose(incomplete, nil)

	inShell := computer.command(t.Context(), "import", path, "--json")
	inShell.Env = append(inShell.Env, "SITE_NAME=planted-in-the-shell", "ADMIN_PASSWORD=planted", "COMPOSE_PROJECT_NAME=planted")
	r := runToEnd(t.Context(), t, inShell)
	if strings.Contains(r.stdout, "planted") {
		t.Errorf("the plan has a variable of an environment: %s", r.stdout)
	}
	var plan importPlan
	if err := json.Unmarshal([]byte(r.stdout), &plan); err != nil {
		t.Fatalf("import printed %q: %v\n%s", r.stdout, err, r.stderr)
	}
	if got, want := plan.missingNames(), []string{"ADMIN_PASSWORD", "SITE_NAME"}; !slices.Equal(got, want) {
		t.Errorf("the plan misses %q, want %q", got, want)
	}
}

func TestNothingShowsAValueOfTheEnv(t *testing.T) { //nolint:tparallel // as below
	t.Parallel()
	s, admin, _ := startServerWithMachine(t)
	// The values reach every kind of option, and some of them stop the import.
	path := admin.writeCompose(`
services:
  web:
    image: "busybox:${TRACKER}"
    command: ["serve", "--name", "${TRACKER}", "--port", "${PORT}"]
    user: ${TRACKER}
    working_dir: /${TRACKER}
    ports: ["${PORT}:${PORT}"]
    mem_limit: ${PORT}m
    tmpfs: ["/cache:size=${PORT}k", "/run:mode=${PORT}"]
    extra_hosts: ["host:${ADDRESS}"]
    network_mode: ${TRACKER}
    pid: ${TRACKER}
    restart: ${TRACKER}
    stop_grace_period: ${TRACKER}
    volumes: ["${TRACKER}:/data", "/${TRACKER}:/mnt", "./${TRACKER}:/conf"]
    labels: {name: "${TRACKER}"}
    environment: {PASSWORD: "${DB_PASSWORD}", ADDRESS: "${ADDRESS}"}
    healthcheck: {test: "ping ${DB_PASSWORD} ${TRACKER}"}
`, map[string]string{".env": "DB_PASSWORD=correct-horse\nTRACKER=quiet-otter\nPORT=4242\nADDRESS=77.77.77.77\n"})

	shown := map[string]string{}
	for name, args := range map[string][]string{
		"the plan":                          {"import", path},
		"the plan in JSON":                  {"import", path, "--json"},
		"the plan with a password in clear": {"import", path, "--not-secret", "PASSWORD", "--not-secret", "DB_PASSWORD"},
		"the audit log":                     {"audit", "list", "--json"},
	} {
		t.Run(name, func(t *testing.T) {
			admin := admin.in(t)
			r := admin.nori("", args...)
			if r.stdout == "" {
				t.Errorf("it is empty: %s", r.stderr)
			}
			shown[name] = r.stdout + r.stderr
		})
	}
	shown["the log of the server"] = s.stdout.String() + s.stderr.String()
	for where, text := range shown { //nolint:paralleltest // the cases above share a server
		for _, value := range []string{"correct-horse", "quiet-otter", "4242", "77.77.77.77"} {
			if strings.Contains(text, value) {
				t.Errorf("%s has %q:\n%s", where, value, text)
			}
		}
	}
}

func TestPlanSaysThatTheEnvDecidesAnOption(t *testing.T) {
	t.Parallel()
	const file = `
services:
  web:
    image: nginx
    init: ${FLAG}
    read_only: ${FLAG}
    security_opt: ["no-new-privileges:${PROTECTED}"]
    healthcheck: {disable: "${FLAG}"}
  db:
    image: postgres
    healthcheck: {test: pg_isready, interval: 5s, retries: 3, disable: "${FLAG}"}
`
	for name, env := range map[string]string{
		"with one value":     "FLAG=true\nPROTECTED=false\n",
		"with the other one": "FLAG=false\nPROTECTED=true\n",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin, _ := startServerWithMachine(t)
			shown := admin.nori("", "import", admin.writeCompose(file, map[string]string{".env": env})).stdout
			for _, want := range []string{
				"  init: ${FLAG}\n", "  read_only: ${FLAG}\n", "  gain_new_privileges: ${PROTECTED}\n", "  health_check.disabled: ${FLAG}\n",
				"Health check: CMD-SHELL pg_isready, every 5s, unhealthy after 3 failures\n",
			} {
				if !strings.Contains(shown, want) {
					t.Errorf("import printed:\n%s\nwant it to have %q", shown, want)
				}
			}
		})
	}
}

func TestPlanCannotControlATerminal(t *testing.T) {
	t.Parallel()
	_, admin, _ := startServerWithMachine(t)
	path := admin.writeCompose(`
services:
  "web\e[2J":
    image: "nginx\e]0;title\a"
    environment: {"A\e[1A": "\e[31mred"}
    "shiny\e[2K": yes
  site:
    image: nginx
    entrypoint: ["/entry\e[1A"]
    command: ["serve\e[1A"]
    user: "me\e[1A"
    working_dir: "/app\e[1A"
    stop_signal: "INT\e[1A"
    cap_add: ["CHOWN\e[1A"]
    cap_drop: ["KILL\e[1A"]
    tmpfs: ["/run\e[1A:mode=700"]
    extra_hosts: {"other\e[1A": "10.0.0.1\e[1A"}
    volumes: ["data:/data\e[1A", "./app.conf:/etc/app\e[1A.conf:ro"]
    healthcheck: {test: ["CMD", "check\e[1A"]}
    secrets: [{source: key, target: "/etc/key\e[1A"}]
volumes: {data: }
secrets: {key: {file: ./key}}
`, map[string]string{"app.conf": "a", "key": "the key"})

	r := admin.nori("", "import", path)
	if shown := r.stdout + r.stderr; strings.ContainsAny(shown, "\x1b\x07") {
		t.Errorf("import printed %q", shown)
	}
	if want := `"shiny\x1b[2K"`; !strings.Contains(r.stdout, want) {
		t.Errorf("import printed %s, want it to show %s", r.stdout, want)
	}
}

func TestPlanNeedsAdminOverTheInstallation(t *testing.T) {
	t.Parallel()
	for name, createToken := range map[string]func(admin *computer) string{
		"and not read":    func(admin *computer) string { return admin.createToken("assistant", "read") },
		"and not operate": func(admin *computer) string { return admin.createToken("assistant", "operate") },
		"over the installation, and not only over a project": func(admin *computer) string {
			return admin.createProjectToken("assistant", "admin", "blog")
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, admin, _ := startServerWithMachine(t)
			assistant := signedInWith(t, createToken(admin), s)
			path := assistant.writeCompose(umami, besideUmami)
			start := len(admin.auditLog())

			r := assistant.nori("", "import", path, "--project", "shop", "--json")
			if r.exitCode != exitDenied {
				t.Errorf("import exited with %d, want %d: %s", r.exitCode, exitDenied, r.stderr)
			}
			if r.stdout != "" {
				t.Errorf("import printed %s", r.stdout)
			}
			checkEntries(t, admin.auditLog()[start:], []entry{
				{User: "admin", AccessTokenName: "assistant", Action: "plan-import", Target: "shop", Result: "denied"},
			})
		})
	}
}

func TestImportNeedsAMachineThatTheServerCanTell(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	path := admin.writeCompose(umami, besideUmami)
	codeOf := func(args ...string) string {
		return parseFailure(t, admin.nori("", append([]string{"import", path, "--json"}, args...)...).stderr).Code
	}

	if got, want := codeOf(), "machine-required"; got != want {
		t.Errorf("without a machine, the code is %q, want %q", got, want)
	}
	newMachine(t, "5.4.2").join(admin, "web")
	db := newMachine(t, "5.4.2").join(admin, "db")
	if got, want := codeOf(), "machine-required"; got != want {
		t.Errorf("with two machines, the code is %q, want %q", got, want)
	}
	if got, want := codeOf("--machine", "nothing"), "machine-not-found"; got != want {
		t.Errorf("with an unknown machine, the code is %q, want %q", got, want)
	}
	if got, want := admin.planOf(path, "--machine", "db").Machine, "db"; got != want {
		t.Errorf("the machine is %q, want %q", got, want)
	}
	db.stop()
	admin.waitForMachine("db", false)
	if r := admin.nori("", "import", path, "--machine", "db"); r.exitCode != exitOffline {
		t.Errorf("with an offline machine, import exited with %d, want %d: %s", r.exitCode, exitOffline, r.stderr)
	}
}

func TestImportStopsAtAnEnvThatItCannotRead(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root can read every file")
	}
	_, admin, _ := startServerWithMachine(t)
	path := admin.writeCompose(umami, besideUmami)
	if err := os.Chmod(filepath.Join(filepath.Dir(path), ".env"), 0); err != nil {
		t.Fatal(err)
	}

	stops := admin.planOf(path).Stops
	if len(stops) != 1 {
		t.Fatalf("the stops are %+v, want one", stops)
	}
	if want := ".env"; !strings.Contains(stops[0].Text, want) {
		t.Errorf("the plan says %q, want it to name the %s", stops[0].Text, want)
	}
}
