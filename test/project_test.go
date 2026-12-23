package test

import (
	"encoding/json"
	"net/http"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// project is what the list of projects says about one.
type project struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	IDRange  int      `json:"id_range"`
	State    string   `json:"state"`
	Apps     []string `json:"apps"`
	Machines []string `json:"machines"`
}

// createProject creates a project as the person signed in on the computer.
func (c *computer) createProject(name string) project {
	c.t.Helper()
	r := c.nori("", "project", "create", name, "--json")
	if r.exitCode != 0 {
		c.t.Fatalf("project create exited with %d: %s", r.exitCode, r.stderr)
	}
	var created project
	if err := json.Unmarshal([]byte(r.stdout), &created); err != nil {
		c.t.Fatalf("project create printed %q: %v", r.stdout, err)
	}
	return created
}

// projects returns the projects as the person signed in on the computer sees them.
func (c *computer) projects() []project {
	c.t.Helper()
	r := c.nori("", "project", "list", "--json")
	if r.exitCode != 0 {
		c.t.Fatalf("project list exited with %d: %s", r.exitCode, r.stderr)
	}
	var list struct {
		Projects []project `json:"projects"`
	}
	if err := json.Unmarshal([]byte(r.stdout), &list); err != nil {
		c.t.Fatalf("project list printed %q: %v", r.stdout, err)
	}
	return list.Projects
}

func TestProjectsAreListedByName(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	shop := admin.createProject("shop")
	blog := admin.createProject("blog")

	r := admin.nori("", "project", "list")
	want := "" +
		"NAME  ID            STATE   APPS  MACHINES\n" +
		"blog  " + blog.ID + "  active  -     -\n" +
		"shop  " + shop.ID + "  active  -     -\n"
	if r.stdout != want {
		t.Errorf("project list printed:\n%s\nwant:\n%s%s", r.stdout, want, r.stderr)
	}
}

func TestProjectTakesAnyNameThatFollowsTheRule(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	for _, name := range []string{"a", "7", "blog", "my-shop_2", "0-_", strings.Repeat("a", 63)} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := admin.in(t).nori("", "project", "create", name)
			if r.exitCode != 0 {
				t.Errorf("exited with %d: %s", r.exitCode, r.stderr)
			}
			if want := "Created the project " + name + ".\n"; r.stdout != want {
				t.Errorf("printed %q, want %q", r.stdout, want)
			}
		})
	}
}

func TestProjectIsRefusedAnyOtherNameWithTheRule(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	const characters = "lowercase letters, digits, hyphens and underscores"
	for name, test := range map[string]struct{ name, rule string }{
		"with an uppercase letter": {"Blog", characters},
		"with a dot":               {"blog.example", characters},
		"with a space":             {"my blog", characters},
		"with a slash":             {"blog/web", characters},
		"with another alphabet":    {"café", characters},
		"with a new line":          {"blog\n", characters},
		"with a hyphen first":      {"-blog", "start with a letter or a digit"},
		"with an underscore first": {"_blog", "start with a letter or a digit"},
		"that is empty":            {"", characters},
		"that is too long":         {strings.Repeat("a", 64), "63"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := admin.in(t).nori("", "project", "create", "--json", "--", test.name)
			if r.exitCode != exitFailure {
				t.Errorf("exited with %d, want %d", r.exitCode, exitFailure)
			}
			refused := parseFailure(t, r.stderr)
			if want := "invalid-request"; refused.Code != want {
				t.Errorf("the code is %q, want %q", refused.Code, want)
			}
			if !strings.Contains(refused.Error, test.rule) {
				t.Errorf("printed %q, want it to mention %q", refused.Error, test.rule)
			}
			if projects := admin.in(t).projects(); len(projects) != 0 {
				t.Errorf("there are projects: %+v", projects)
			}
		})
	}
}

func TestProjectIsRefusedANameThatIsTaken(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	first := admin.createProject("blog")

	r := admin.nori("", "project", "create", "blog", "--json")
	if r.exitCode != exitFailure {
		t.Errorf("exited with %d, want %d", r.exitCode, exitFailure)
	}
	refused := parseFailure(t, r.stderr)
	if want := "project-name-taken"; refused.Code != want {
		t.Errorf("the code is %q, want %q", refused.Code, want)
	}
	if want := "another project already has this name"; !strings.Contains(refused.Error, want) {
		t.Errorf("printed %q, want it to say %q", refused.Error, want)
	}
	if projects := admin.projects(); len(projects) != 1 || projects[0].ID != first.ID {
		t.Errorf("the projects are %+v, want only %+v", projects, first)
	}
}

func TestProjectCreateAnswersInJSON(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	r := admin.nori("", "project", "create", "blog", "--json")
	if want := regexp.MustCompile(`^{"id":"[a-z2-7]{12}","name":"blog","id_range":0,"state":"active","apps":\[\],"machines":\[\]}\n$`); !want.MatchString(r.stdout) {
		t.Errorf("project create printed %q, want it to match %s: %s", r.stdout, want, r.stderr)
	}
}

func TestProjectsAreListedInJSON(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	if r := admin.nori("", "project", "list", "--json"); r.stdout != `{"projects":[]}`+"\n" {
		t.Errorf("project list printed %q without projects: %s", r.stdout, r.stderr)
	}
	created := []project{admin.createProject("blog"), admin.createProject("shop")}
	if listed := admin.projects(); !reflect.DeepEqual(listed, created) {
		t.Errorf("the projects are %+v, want %+v", listed, created)
	}
}

func TestEveryPermissionListsTheProjects(t *testing.T) {
	t.Parallel()
	s, admin := startServerAndSignIn(t)
	created := admin.createProject("blog")
	for _, permission := range []string{"read", "operate"} {
		t.Run(permission, func(t *testing.T) {
			t.Parallel()
			c := newComputer(t)
			c.signInWith(admin.in(t).createToken("my-"+permission, permission), s)
			if listed := c.projects(); !reflect.DeepEqual(listed, []project{created}) {
				t.Errorf("the projects are %+v, want only %+v", listed, created)
			}
		})
	}
}

func TestAuditLogShowsWhoCreatedAProject(t *testing.T) {
	t.Parallel()
	s, admin := startServerAndSignIn(t)
	assistant := newComputer(t)
	assistant.signInWith(admin.createToken("assistant", "operate"), s)
	start := len(admin.auditLog())

	admin.createProject("blog")
	admin.nori("", "project", "create", "blog")
	assistant.nori("", "project", "create", "shop")

	checkEntries(t, admin.auditLog()[start:], []entry{
		{User: "admin", AccessTokenName: "first", Action: "create-project", Target: "blog", Result: "success"},
		{User: "admin", AccessTokenName: "first", Action: "create-project", Target: "blog", Result: "denied"},
		{User: "admin", AccessTokenName: "assistant", Action: "create-project", Target: "shop", Result: "denied"},
	})
}

func TestProjectIsNotCreatedWithAnAccessTokenThatWasRevokedMeanwhile(t *testing.T) {
	t.Parallel()
	s, admin := startServerAndSignIn(t)
	leaked := admin.createToken("leaked", "admin")
	start := len(admin.auditLog())

	got := newTool(t, s).postWhile("/api/v1/projects", "Bearer "+leaked, `{"name":"blog"}`, func() {
		if r := admin.nori("", "token", "revoke", "leaked"); r.exitCode != 0 {
			t.Fatalf("token revoke exited with %d: %s", r.exitCode, r.stderr)
		}
	})
	if want := "401 Unauthorized"; got.status != want {
		t.Errorf("the server answered %s, want %s", got.status, want)
	}
	if projects := admin.projects(); len(projects) != 0 {
		t.Errorf("the revoked access token created %+v", projects)
	}
	checkEntries(t, admin.auditLog()[start:], []entry{
		{User: "admin", AccessTokenName: "first", Action: "revoke-access-token", Target: "leaked", Result: "success"},
		{User: "admin", AccessTokenName: "leaked", Action: "create-project", Target: "blog", Result: "denied"},
	})
}

func TestProjectsCreatedAtTheSameTimeGetDifferentRanges(t *testing.T) { //nolint:tparallel // the check at the end needs every command to have ended
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	const amount = 16
	t.Run("create", func(t *testing.T) {
		for i := range amount {
			t.Run(strconv.Itoa(i), func(t *testing.T) {
				t.Parallel()
				admin.in(t).createProject("project-" + strconv.Itoa(i))
			})
		}
	})
	checkDifferentRanges(t, admin.projects(), amount)
}

// checkDifferentRanges checks that there are this many projects, and that each has
// a range that no other has.
func checkDifferentRanges(t *testing.T, projects []project, amount int) {
	t.Helper()
	if len(projects) != amount {
		t.Errorf("there are %d projects, want %d", len(projects), amount)
	}
	owners := map[int]string{}
	for _, p := range projects {
		if p.IDRange < 0 || p.IDRange > 255 {
			t.Errorf("%s has the range %d, which no machine has", p.Name, p.IDRange)
		}
		if owner, taken := owners[p.IDRange]; taken {
			t.Errorf("%s and %s have the range %d", owner, p.Name, p.IDRange)
		}
		owners[p.IDRange] = p.Name
	}
}

func TestInstallationHasAtMost256Projects(t *testing.T) {
	t.Parallel()
	s, admin := startServerAndSignIn(t)
	tool := newTool(t, s)
	for i := range 256 {
		body := strings.NewReader(`{"name":"project-` + strconv.Itoa(i) + `"}`)
		if response := tool.send(http.MethodPost, "/api/v1/projects", "Bearer "+s.token(), body); response.StatusCode != http.StatusCreated {
			t.Fatalf("the server answered %s to project %d", response.Status, i+1)
		}
	}
	checkDifferentRanges(t, admin.projects(), 256)
	start := len(admin.auditLog("--limit", "1000"))

	r := admin.nori("", "project", "create", "one-more", "--json")
	if r.exitCode != exitFailure {
		t.Errorf("exited with %d, want %d", r.exitCode, exitFailure)
	}
	refused := parseFailure(t, r.stderr)
	if want := "too-many-projects"; refused.Code != want {
		t.Errorf("the code is %q, want %q", refused.Code, want)
	}
	if want := "at most 256 projects, because each one has its own range of user IDs"; !strings.Contains(refused.Error, want) {
		t.Errorf("printed %q, want it to say %q", refused.Error, want)
	}
	if projects := admin.projects(); len(projects) != 256 {
		t.Errorf("there are %d projects, want 256", len(projects))
	}
	checkEntries(t, admin.auditLog("--limit", "1000")[start:], []entry{
		{User: "admin", AccessTokenName: "first", Action: "create-project", Target: "one-more", Result: "denied"},
	})
}

// startServerWithProjects starts a server whose data a statement changed, because
// no command removes a project yet. It returns it with the computer of an
// administrator.
func startServerWithProjects(t *testing.T, statement string) (s *server, admin *computer) {
	t.Helper()
	admin = newComputer(t)
	data := t.TempDir()
	s = admin.startServer("--data", data, "--listen", ownAddress())
	admin.signIn(s)
	s.stop()
	changeData(t, data, statement)
	s = admin.startServer("--data", data, "--listen", s.address)
	return s, admin
}

func TestNewProjectHasNothingOfTheOneThatHadItsName(t *testing.T) {
	t.Parallel()
	_, admin := startServerWithProjects(t, `INSERT INTO projects (id, name, id_range, removed_at) VALUES ('old', 'blog', 0, 100)`)
	if projects := admin.projects(); len(projects) != 0 {
		t.Errorf("a project that was removed is listed: %+v", projects)
	}

	created := admin.createProject("blog")
	if created.ID == "old" {
		t.Error("the new project has the ID of the one that was removed")
	}
	if created.IDRange == 0 {
		t.Error("the new project has the range of the one that was removed, although others had no project")
	}
}

func TestNewProjectGetsTheRangeThatIsFreeForLongestOnceAllHadOne(t *testing.T) {
	t.Parallel()
	_, admin := startServerWithProjects(t, `WITH RECURSIVE numbers (n) AS (SELECT 0 UNION ALL SELECT n + 1 FROM numbers WHERE n < 255)
		INSERT INTO projects (id, name, id_range, removed_at)
			SELECT n, 'project-' || n, n, CASE n WHEN 7 THEN 200 WHEN 9 THEN 100 END FROM numbers
			UNION ALL SELECT 'older', 'older', 7, 50`)

	for i, want := range []int{9, 7} {
		if got := admin.createProject("new-" + strconv.Itoa(i)).IDRange; got != want {
			t.Errorf("the new project has the range %d, want %d", got, want)
		}
	}
	checkDifferentRanges(t, admin.projects(), 256)
}
