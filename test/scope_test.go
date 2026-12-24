package test

import (
	"encoding/json"
	"maps"
	"net/http"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// scope is what an access token covers, as nori says it in JSON.
type scope struct {
	Kind     string         `json:"kind"`
	Projects []scopeProject `json:"projects"`
}

type scopeProject struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

func scopeOver(projects ...project) scope {
	covered := scope{Kind: "projects", Projects: []scopeProject{}}
	for _, p := range projects {
		covered.Projects = append(covered.Projects, scopeProject{p.ID, p.Name})
	}
	return covered
}

// readJSON reads the output of a command in JSON.
func readJSON[T any](c *computer, args ...string) T {
	c.t.Helper()
	end := slices.Index(args, "--") // what follows is for an app
	if end < 0 {
		end = len(args)
	}
	r := c.nori("", slices.Insert(slices.Clone(args), end, "--json")...)
	if r.exitCode != 0 {
		c.t.Fatalf("%v exited with %d: %s", args, r.exitCode, r.stderr)
	}
	var value T
	if err := json.Unmarshal([]byte(r.stdout), &value); err != nil {
		c.t.Fatalf("%v printed %q: %v", args, r.stdout, err)
	}
	return value
}

// scope returns what the access token of the person signed in on the computer
// covers.
func (c *computer) scope() scope {
	c.t.Helper()
	return readJSON[struct {
		Scope scope `json:"scope"`
	}](c, "whoami").Scope
}

// createProjectToken creates an access token that covers only the projects with
// these names, as the person signed in on the computer, and returns it.
func (c *computer) createProjectToken(name, permission string, projects ...string) string {
	c.t.Helper()
	args := []string{"token", "create", name, "--permission", permission, "--json", "--project", ""}
	for _, project := range projects {
		args = append(args, "--project", project)
	}
	r := c.nori("", args...)
	if r.exitCode != 0 {
		c.t.Fatalf("token create exited with %d: %s", r.exitCode, r.stderr)
	}
	return parseJSON(c.t, r.stdout)["access_token"]
}

// signedInWith returns a computer where someone signed in with an access token.
func signedInWith(t *testing.T, token string, s *server) *computer {
	t.Helper()
	c := newComputer(t)
	c.signInWith(token, s)
	return c
}

func TestAccessTokenForSomeProjectsListsOnlyThose(t *testing.T) {
	t.Parallel()
	s, admin := startServerAndSignIn(t)
	blog := admin.createProject("blog")
	admin.createProject("internal")
	shop := admin.createProject("shop")

	client := signedInWith(t, admin.createProjectToken("client", "read", "blog", "shop"), s)
	admin.createProject("later")
	blog.IDRange, shop.IDRange = 0, 0 // the numbers would tell that there are others
	if listed, want := client.projects(), []project{blog, shop}; !reflect.DeepEqual(listed, want) {
		t.Errorf("the projects are %+v, want only %+v", listed, want)
	}
}

// The server gives the ranges in order, so the one of a project tells how many others there
// were before it.
func TestOnlyWhoCoversTheInstallationSeesTheRangeOfAProject(t *testing.T) { //nolint:tparallel // as below
	t.Parallel()
	s, admin := startServerAndSignIn(t)
	admin.createProject("internal")
	admin.createProject("blog")
	reader := signedInWith(t, admin.createToken("reader", "read"), s)
	client := signedInWith(t, admin.createProjectToken("client", "admin", "blog"), s)
	for _, args := range [][]string{{"project", "list", "--json"}, {"project", "show", "blog", "--json"}} { //nolint:paralleltest // the cases share a server
		t.Run(strings.Join(args[:2], " "), func(t *testing.T) {
			if shown := reader.in(t).nori("", args...).stdout; !strings.Contains(shown, `"name":"blog","id_range":1,`) {
				t.Errorf("printed %q to who covers the installation, want the range 1", shown)
			}
			shown := client.in(t).nori("", args...).stdout
			if !strings.Contains(shown, `"name":"blog"`) {
				t.Errorf("printed %q to who covers only the project, want it to have the project", shown)
			}
			if strings.Contains(shown, "id_range") {
				t.Errorf("printed %q to who covers only the project, want it without the range", shown)
			}
		})
	}
}

func TestAccessTokenWithoutAListCoversTheProjectsThatComeLater(t *testing.T) {
	t.Parallel()
	s, admin := startServerAndSignIn(t)
	reader := signedInWith(t, admin.createToken("reader", "read"), s)
	blog := admin.createProject("blog")

	if listed, want := reader.projects(), []project{blog}; !reflect.DeepEqual(listed, want) {
		t.Errorf("the projects are %+v, want %+v", listed, want)
	}
	if covered, want := reader.scope(), (scope{Kind: "installation"}); !reflect.DeepEqual(covered, want) {
		t.Errorf("the access token covers %+v, want %+v", covered, want)
	}
}

func TestEmptyListOfProjectsCoversNothing(t *testing.T) {
	t.Parallel()
	s, admin := startServerAndSignIn(t)
	admin.createProject("blog")
	nobody := signedInWith(t, admin.createProjectToken("nobody", "admin"), s)

	if covered, want := nobody.scope(), scopeOver(); !reflect.DeepEqual(covered, want) {
		t.Errorf("the access token covers %+v, want %+v", covered, want)
	}
	if listed := nobody.projects(); len(listed) != 0 {
		t.Errorf("the projects are %+v, want none", listed)
	}
	if r := nobody.nori("", "project", "create", "mine"); r.exitCode != exitDenied {
		t.Errorf("project create exited with %d, want %d", r.exitCode, exitDenied)
	}
	if text := nobody.nori("", "whoami").stdout; !strings.Contains(text, "Covers:     no project\n") {
		t.Errorf("whoami printed %q, want it to say that no project is covered", text)
	}
}

func TestCommandsShowWhatAnAccessTokenCovers(t *testing.T) {
	t.Parallel()
	s, admin := startServerAndSignIn(t)
	admin.createProject("shop")
	admin.createProject("blog")
	created := admin.nori("", "token", "create", "client", "--project", "shop,blog", "--project", "shop")
	if want := "with read permission over blog, shop, shown only this once"; !strings.Contains(created.stdout, want) {
		t.Errorf("token create printed %q, want it to say %q", created.stdout, want)
	}
	client := newComputer(t)
	client.signInWith(tokenPattern.FindString(created.stdout), s)

	if got, want := client.nori("", "whoami").stdout, "User:       admin\nPermission: read\nCovers:     blog, shop\n"; got != want {
		t.Errorf("whoami printed %q, want %q", got, want)
	}
	want := "" +
		"NAME    ID  USER   PERMISSION  COVERS\n" +
		"client  2   admin  read        blog, shop\n" +
		"first   1   admin  admin       the whole installation\n"
	if got := admin.nori("", "token", "list").stdout; got != want {
		t.Errorf("token list printed:\n%s\nwant:\n%s", got, want)
	}
}

func TestJSONShowsWhatAnAccessTokenCovers(t *testing.T) {
	t.Parallel()
	s, admin := startServerAndSignIn(t)
	blog := admin.createProject("blog")
	client := signedInWith(t, admin.createProjectToken("client", "read", "blog"), s)

	if covered, want := client.scope(), scopeOver(blog); !reflect.DeepEqual(covered, want) {
		t.Errorf("whoami says that the access token covers %+v, want %+v", covered, want)
	}
	listed := map[string]scope{}
	for _, token := range readJSON[struct {
		AccessTokens []struct {
			Name  string `json:"name"`
			Scope scope  `json:"scope"`
		} `json:"access_tokens"`
	}](admin, "token", "list").AccessTokens {
		listed[token.Name] = token.Scope
	}
	if want := map[string]scope{"first": {Kind: "installation"}, "client": scopeOver(blog)}; !reflect.DeepEqual(listed, want) {
		t.Errorf("token list says that they cover %+v, want %+v", listed, want)
	}
}

func TestAuditLogShowsWhatAccessTokensCover(t *testing.T) {
	t.Parallel()
	s, admin := startServerAndSignIn(t)
	blog := admin.createProject("blog")
	client := signedInWith(t, admin.createProjectToken("client", "admin", "blog"), s)
	client.nori("", "project", "create", "mine")

	type shown struct {
		Action  string `json:"action"`
		Covers  *scope `json:"access_token_scope"`
		Granted *scope `json:"granted_scope"`
	}
	got := readJSON[struct {
		Entries []shown `json:"entries"`
	}](admin, "audit", "list").Entries
	whole, onlyBlog := scope{Kind: "installation"}, scopeOver(blog)
	if want := []shown{
		{Action: "create-access-token", Granted: &whole},
		{Action: "create-project", Covers: &whole},
		{Action: "create-access-token", Covers: &whole, Granted: &onlyBlog},
		{Action: "create-project", Covers: &onlyBlog},
	}; !reflect.DeepEqual(got, want) {
		t.Errorf("the audit log says %+v, want %+v", got, want)
	}
	lines := strings.Split(admin.nori("", "audit", "list").stdout, "\n")
	for i, pattern := range map[int]string{
		3: `the whole installation +create-access-token +client \(covers blog\) +success$`,
		4: ` client +2 +blog +create-project +mine +denied$`,
	} {
		if !regexp.MustCompile(pattern).MatchString(lines[i]) {
			t.Errorf("line %d of audit list is %q, want it to match %s", i+1, lines[i], pattern)
		}
	}
}

func TestProjectShowsWhatItHas(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	blog := admin.createProject("blog")

	if shown := readJSON[project](admin, "project", "show", "blog"); !reflect.DeepEqual(shown, blog) {
		t.Errorf("project show answered %+v, want %+v", shown, blog)
	}
	if got, want := admin.nori("", "project", "show", "blog").stdout, "Name:     blog\nID:       "+blog.ID+"\nState:    active\nApps:     -\nMachines: -\n"; got != want {
		t.Errorf("project show printed %q, want %q", got, want)
	}
}

func TestProjectShowRefusesWhatCannotBeAName(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	for _, name := range []string{".", "..", ""} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := admin.in(t).nori("", "project", "show", "--json", "--", name)
			if got, want := parseFailure(t, r.stderr).Code, "invalid-request"; got != want {
				t.Errorf("the code is %q, want %q", got, want)
			}
		})
	}
}

func TestProjectThatIsNotCoveredLooksAsIfItDidNotExist(t *testing.T) {
	t.Parallel()
	s, admin := startServerAndSignIn(t)
	admin.createProject("blog")
	admin.createProject("shop")
	client := signedInWith(t, admin.createProjectToken("client", "admin", "blog"), s)
	start := len(admin.auditLog())

	notCovered := client.nori("", "project", "show", "shop", "--json")
	missing := client.nori("", "project", "show", "nothing", "--json")
	if got, want := parseFailure(t, notCovered.stderr).Code, "project-not-found"; got != want {
		t.Errorf("the code is %q, want %q", got, want)
	}
	if notCovered != missing {
		t.Errorf("a project that is not covered gives %+v, and one that does not exist gives %+v", notCovered, missing)
	}
	// Recording only one of them would tell them apart by how long they take.
	checkEntries(t, admin.auditLog()[start:], []entry{
		{User: "admin", AccessTokenName: "client", Action: "read-project", Target: "shop", Result: "denied"},
		{User: "admin", AccessTokenName: "client", Action: "read-project", Target: "nothing", Result: "denied"},
	})
}

func TestMissingProjectIsNotRecordedAsDeniedToWhoCoversAll(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	start := len(admin.auditLog())
	if got, want := parseFailure(t, admin.nori("", "project", "show", "nothing", "--json").stderr).Code, "project-not-found"; got != want {
		t.Errorf("the code is %q, want %q", got, want)
	}
	checkEntries(t, admin.auditLog()[start:], []entry{})
}

func TestAccessTokenIsRefusedAProjectThatDoesNotExist(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	admin.createProject("blog")

	refused := parseFailure(t, admin.nori("", "token", "create", "client", "--project", "blog,nothing", "--json").stderr)
	if want := "project-not-found"; refused.Code != want {
		t.Errorf("the code is %q, want %q", refused.Code, want)
	}
	if want := "no project has the name in position 2 of the list"; !strings.Contains(refused.Error, want) {
		t.Errorf("printed %q, want it to say %q", refused.Error, want)
	}
	if list := admin.nori("", "token", "list").stdout; strings.Contains(list, "client") {
		t.Errorf("the access token was created:\n%s", list)
	}
}

func TestAPIRefusesAnUnclearScope(t *testing.T) {
	t.Parallel()
	s, admin := startServerAndSignIn(t)
	for name, test := range map[string]struct{ scope, location string }{
		"that is missing":                       {``, "body"},
		"without its kind":                      {`,"scope":{"projects":[]}`, "body.scope"},
		"of projects without a list":            {`,"scope":{"kind":"projects"}`, "body.scope.projects"},
		"of projects with null as the list":     {`,"scope":{"kind":"projects","projects":null}`, "body.scope.projects"},
		"of the installation with a list":       {`,"scope":{"kind":"installation","projects":["blog"]}`, "body.scope.projects"},
		"of the installation with an empty one": {`,"scope":{"kind":"installation","projects":[]}`, "body.scope.projects"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			body := strings.NewReader(`{"name":"unclear","permission":"admin"` + test.scope + `}`)
			response := newTool(t, s).send(http.MethodPost, "/api/v1/access-tokens", "Bearer "+s.token(), body)
			refused := parseFailure(t, readAll(t, response))
			if want := "invalid-request"; refused.Code != want {
				t.Errorf("the code is %q, want %q", refused.Code, want)
			}
			if got, want := locationsOf(refused), []string{test.location}; !slices.Equal(got, want) {
				t.Errorf("the errors are about %q, want %q", got, want)
			}
			if list := admin.in(t).nori("", "token", "list").stdout; strings.Contains(list, "unclear") {
				t.Errorf("the access token was created:\n%s", list)
			}
		})
	}
}

func TestAccessTokenForSomeProjectsSeesEveryMachineAndOnlyItsContainers(t *testing.T) {
	t.Parallel()
	s, admin := startServerAndSignIn(t)
	web := newMachine(t, "5.4.2")
	web.hasContainers(podmanContainer{"site", "nginx", "running", 0})
	web.join(admin, "web")
	admin.createProject("blog")
	client := signedInWith(t, admin.createProjectToken("client", "admin", "blog"), s)

	machines := client.machines()
	if len(machines) != 1 {
		t.Fatalf("the machines are %+v, want one", machines)
	}
	if machines[0].Name != "web" {
		t.Errorf("the machine has the name %q, want web", machines[0].Name)
	}
	if !machines[0].Online {
		t.Errorf("the machine is %+v, want it online", machines[0])
	}
	// Nori did not create the container, so it belongs to no project.
	list := client.containers()
	if len(list.Containers) != 0 {
		t.Errorf("the access token sees the containers %+v, want none", list.Containers)
	}
	if len(list.MissingMachines) != 0 {
		t.Errorf("the access token misses the machines %q, want none", list.MissingMachines)
	}
}

func TestLastAccessTokenThatManagesTheInstallationCannotBeRevoked(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	admin.createProject("blog")
	admin.createProjectToken("client", "admin", "blog")

	refused := parseFailure(t, admin.nori("", "token", "revoke", "first", "--json").stderr)
	if want := "last-admin-token"; refused.Code != want {
		t.Errorf("the code is %q, want %q", refused.Code, want)
	}
	if r := admin.nori("", "token", "revoke", "client"); r.exitCode != 0 {
		t.Errorf("revoking the one over a project exited with %d: %s", r.exitCode, r.stderr)
	}
}

func TestAccessTokenForSomeProjectsIsNotCreatedWithOneThatWasRevokedMeanwhile(t *testing.T) {
	t.Parallel()
	s, admin := startServerAndSignIn(t)
	admin.createProject("blog")
	leaked := admin.createToken("leaked", "admin")
	start := len(admin.auditLog())

	body := `{"name":"another","permission":"admin","scope":{"kind":"projects","projects":["blog"]}}`
	got := newTool(t, s).postWhile("/api/v1/access-tokens", "Bearer "+leaked, body, func() {
		if r := admin.nori("", "token", "revoke", "leaked"); r.exitCode != 0 {
			t.Fatalf("token revoke exited with %d: %s", r.exitCode, r.stderr)
		}
	})
	if want := "401 Unauthorized"; got.status != want {
		t.Errorf("the server answered %s, want %s", got.status, want)
	}
	checkEntries(t, admin.auditLog()[start:], []entry{
		{User: "admin", AccessTokenName: "first", Action: "revoke-access-token", Target: "leaked", Result: "success"},
		{User: "admin", AccessTokenName: "leaked", Action: "create-access-token", Target: "another", Result: "denied"},
	})
}

// Who can use an operation of the API.
const (
	forAnyone       = "any access token"
	forInstallation = "admin over the whole installation"
	forJoinToken    = "a join token"
	// forProject is for whoever has an access token that covers the {project} of the path.
	forProject = "an access token that covers the project"
	// forOperation is for whoever has one that covers the project of the operation.
	forOperation = "an access token that covers the project of the operation"
	forKeyOwner  = "the access token that used the key"
)

// level is what an access token can do with what it covers, each one also what the ones
// before can. The operations that have none do not ask for it, or ask for the one that
// started an operation, as the tests of canceling say.
type level int

const (
	canRead level = iota + 1
	canOperate
	canAdminister
	canAdministerAll // the whole installation
)

// permission is the one that a person gives an access token for a level.
func (l level) permission() string {
	return map[level]string{canRead: "read", canOperate: "operate", canAdminister: "admin", canAdministerAll: "admin"}[l]
}

// operationUsers says who can use each operation of the API. A new operation needs
// a line here, and a new one about a project has {project} in its path. The body is
// one that the operation takes, if it takes any. After a question mark, it is what the
// operation takes in the query.
var operationUsers = map[string]struct {
	who    string
	needs  level
	denied string // the action and the target in the audit log, if it can be refused
	body   string
}{
	"get /api/v1/whoami":                                 {forAnyone, canRead, "", ""},
	"get /api/v1/certificate-authority":                  {forAnyone, canRead, "", ""},
	"get /api/v1/machines":                               {forAnyone, canRead, "", ""},
	"get /api/v1/containers":                             {forAnyone, canRead, "", ""}, // only the ones of its projects
	"get /api/v1/projects":                               {forAnyone, canRead, "", ""}, // only its projects
	"get /api/v1/projects/{project}":                     {forProject, canRead, "", ""},
	"get /api/v1/projects/{project}/contents":            {forProject, canAdministerAll, "remove-project blog", ""},
	"delete /api/v1/projects/{project}":                  {forProject, canAdministerAll, "remove-project blog", "?seen=" + strings.Repeat("0", 64)},
	"get /api/v1/apps":                                   {forAnyone, canRead, "", ""}, // only the ones of its projects
	"get /api/v1/projects/{project}/apps":                {forProject, canRead, "", ""},
	"post /api/v1/projects/{project}/apps":               {forProject, canAdminister, "create-app blog/mine", `{"name":"mine","document":{"image":"nginx"}}`},
	"get /api/v1/projects/{project}/apps/{app}":          {forProject, canRead, "", ""},
	"put /api/v1/projects/{project}/apps/{app}":          {forProject, canAdminister, "change-app blog/nothing", `{"id":"aaaaaaaaaaaa","revision":1,"document":{"image":"nginx"}}`},
	"post /api/v1/projects/{project}/apps/{app}/start":   {forProject, canOperate, "start-app blog/nothing", ""},
	"post /api/v1/projects/{project}/apps/{app}/stop":    {forProject, canOperate, "stop-app blog/nothing", ""},
	"post /api/v1/projects/{project}/apps/{app}/restart": {forProject, canOperate, "restart-app blog/nothing", ""},
	"post /api/v1/projects/{project}/apps/{app}/run":     {forProject, canOperate, "run-app blog/nothing", ""},
	"post /api/v1/projects/{project}/apps/{app}/apply":   {forProject, canOperate, "apply-app blog/nothing", ""},
	"delete /api/v1/projects/{project}/apps/{app}":       {forProject, canAdminister, "remove-app blog/nothing", "?id=aaaaaaaaaaaa&revision=1"},
	"post /api/v1/projects/{project}/apps/{app}/go-back": {forProject, canAdminister, "go-back-app blog/nothing", `{"id":"aaaaaaaaaaaa","revision":2,"back_to":1}`},

	"post /api/v1/projects/{project}/apps/{app}/update-image": {forProject, canAdminister, "update-image-app blog/nothing", `{"id":"aaaaaaaaaaaa","revision":1}`},

	"get /api/v1/projects/{project}/apps/{app}/revisions":                        {forProject, canRead, "", ""},
	"get /api/v1/projects/{project}/apps/{app}/revisions/{revision}":             {forProject, canRead, "", ""},
	"get /api/v1/projects/{project}/apps/{app}/revisions/{revision}/differences": {forProject, canRead, "", "?from=1"},

	"get /api/v1/projects/{project}/apps/{app}/logs":                    {forProject, canRead, "", ""},
	"get /api/v1/projects/{project}/apps/{app}/logs/follow":             {forProject, canRead, "", ""},
	"get /api/v1/operations/{operation}":                                {forOperation, 0, "", ""},
	"get /api/v1/projects/{project}/registry-credentials":               {forProject, canAdminister, "list-registry-credentials blog", ""},
	"post /api/v1/projects/{project}/registry-credentials":              {forProject, canAdminister, "add-registry-credential blog/ghcr.io", `{"registry":"ghcr.io","user":"octocat","password":"x"}`},
	"put /api/v1/projects/{project}/registry-credentials/{registry}":    {forProject, canAdminister, "replace-registry-credential blog/ghcr.io", `{"password":"x"}`},
	"delete /api/v1/projects/{project}/registry-credentials/{registry}": {forProject, canAdminister, "remove-registry-credential blog/ghcr.io", ""},
	"get /api/v1/projects/{project}/secrets":                            {forProject, canRead, "", ""},
	"post /api/v1/projects/{project}/secrets":                           {forProject, canAdminister, "create-secret blog/PASSWORD", `{"name":"PASSWORD","value":"x"}`},
	"get /api/v1/projects/{project}/secrets/{secret}":                   {forProject, canRead, "", ""},
	"get /api/v1/projects/{project}/secrets/{secret}/uses":              {forProject, canAdminister, "replace-secret blog/nothing", ""},
	"post /api/v1/projects/{project}/secrets/{secret}/replace":          {forProject, canAdminister, "replace-secret blog/nothing", `{"seen":"` + strings.Repeat("0", 64) + `","value":"x"}`},
	"delete /api/v1/projects/{project}/secrets/{secret}":                {forProject, canAdminister, "delete-secret blog/nothing", "?id=aaaaaaaaaaaa"},
	"get /api/v1/volumes":                                               {forAnyone, canRead, "", ""}, // only the ones of its projects
	"get /api/v1/projects/{project}/volumes/{volume}":                   {forProject, canRead, "", ""},
	"delete /api/v1/projects/{project}/volumes/{volume}":                {forProject, canAdminister, "delete-volume blog/nothing", "?id=aaaaaaaaaaaa"},
	"post /api/v1/projects":                                             {forInstallation, canAdministerAll, "create-project mine", `{"name":"mine"}`},
	"post /api/v1/imports":                                              {forInstallation, canAdministerAll, "import-project mine", `{"file":"x","choices":{"project":"mine"},"plan":"0"}`},
	"post /api/v1/import-plans":                                         {forInstallation, canAdministerAll, "plan-import mine", `{"file":"x","choices":{"project":"mine"}}`},
	"post /api/v1/machines/{name}/accept":                               {forInstallation, canAdministerAll, "accept-machine nothing", `{"refusal":"x"}`},
	"delete /api/v1/machines/{name}":                                    {forInstallation, canAdministerAll, "remove-machine nothing", ""},
	"get /api/v1/machines/{name}/contents":                              {forInstallation, canAdministerAll, "forget-machine nothing", ""},
	"post /api/v1/machines/{name}/forget":                               {forInstallation, canAdministerAll, "forget-machine nothing", `{"seen":"` + strings.Repeat("0", 64) + `"}`},
	"post /api/v1/join-tokens":                                          {forInstallation, canAdministerAll, "add-machine", ""},
	"post /api/v1/join":                                                 {forJoinToken, 0, "", `{}`},
	"get /api/v1/access-tokens":                                         {forInstallation, canAdministerAll, "list-access-tokens", ""},
	"post /api/v1/access-tokens":                                        {forInstallation, canAdministerAll, "create-access-token mine", `{"name":"mine","permission":"admin","scope":{"kind":"installation"}}`},
	"delete /api/v1/access-tokens/{name}":                               {forInstallation, canAdministerAll, "revoke-access-token nothing", ""},
	"get /api/v1/audit-log":                                             {forInstallation, canAdministerAll, "list-audit-log", ""},
	"post /api/v1/operations/{operation}/cancel":                        {forOperation, 0, "", ""},
	"get /api/v1/request-keys/{key}":                                    {forKeyOwner, 0, "", ""},
}

// asks makes the request of an operation in operationUsers, about a project and about
// other things that do not exist.
func (tool *tool) asks(name, project, authorization string) *http.Response {
	tool.t.Helper()
	method, path, _ := strings.Cut(name, " ")
	url := strings.NewReplacer("{project}", project, "{registry}", "ghcr.io", "{revision}", "1").Replace(path)
	url = regexp.MustCompile(`{\w+}`).ReplaceAllString(url, "nothing")
	body := operationUsers[name].body
	if strings.HasPrefix(body, "?") {
		url, body = url+body, ""
	}
	return tool.send(strings.ToUpper(method), url, authorization, strings.NewReader(body))
}

func TestEveryOperationAsksForItsPermission(t *testing.T) {
	t.Parallel()
	s, admin := startServerAndSignIn(t)
	admin.createProject("blog")
	tokens := map[string]struct {
		can   level
		value string
	}{
		"reader":          {canRead, admin.createProjectToken("reader", "read", "blog")},
		"operator":        {canOperate, admin.createProjectToken("operator", "operate", "blog")},
		"operator-of-all": {canOperate, admin.createToken("operator-of-all", "operate")},
		"owner":           {canAdminister, admin.createProjectToken("owner", "admin", "blog")},
		"admin-of-all":    {canAdministerAll, admin.createToken("admin-of-all", "admin")},
	}
	for name, operation := range operationUsers {
		if operation.needs == 0 {
			continue
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var refused []string
			for token, holder := range tokens {
				response := newTool(t, s).asks(name, "blog", "Bearer "+holder.value)
				answer := readAll(t, response)
				if holder.can >= operation.needs {
					if response.StatusCode == http.StatusForbidden {
						t.Errorf("the server refused %s: %s", token, answer)
					}
					continue
				}
				refused = append(refused, token)
				checkRefused(t, response.StatusCode, answer, http.StatusForbidden, "permission-denied")
				if want := "needs " + operation.needs.permission() + " permission"; !strings.Contains(answer, want) {
					t.Errorf("the server refused %s with %s, want it to say %q", token, answer, want)
				}
			}
			log := admin.in(t).auditLog()
			for _, token := range refused {
				if !slices.ContainsFunc(log, func(e entry) bool {
					return e.AccessTokenName == token && strings.TrimSpace(e.Action+" "+e.Target) == operation.denied && e.Result == "denied"
				}) {
					t.Errorf("the audit log does not say that %q was denied to %s", operation.denied, token)
				}
			}
		})
	}
}

// The other tests of what an access token can do ask about things that do not exist. Here the
// same request works in the end, so the ones before were about what is there.
func TestDeniedRequestChangesNothing(t *testing.T) {
	t.Parallel()
	for name, prepare := range changes {
		operation := operationUsers[name]
		if operation.needs == 0 {
			continue
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, admin, web := startServerWithMachine(t)
			request := prepare(t, admin, web)
			almost := map[level]func() string{
				canOperate:       func() string { return admin.createToken("almost", "read") },
				canAdminister:    func() string { return admin.createToken("almost", "operate") },
				canAdministerAll: func() string { return admin.createProjectToken("almost", "admin", "blog") },
			}[operation.needs]()
			admin.createProject("internal")
			another := admin.createProjectToken("of-another-project", "admin", "internal")
			traces, lives, start := web.traces(), web.livesOfApps(), len(admin.auditLog())

			status, answer := newTool(t, s).sendWithKey(request, "Bearer "+almost, "key-1")
			checkRefused(t, status, answer, http.StatusForbidden, "permission-denied")
			status, answer = newTool(t, s).sendWithKey(request, "Bearer "+another, "key-1")
			if operation.who == forProject {
				checkRefused(t, status, answer, http.StatusNotFound, "project-not-found")
			} else {
				checkRefused(t, status, answer, http.StatusForbidden, "permission-denied")
			}
			if now := web.traces(); !slices.Equal(now, traces) {
				t.Errorf("the machine has %v, want what it had: %v", now, traces)
			}
			if now := web.livesOfApps(); !maps.Equal(now, lives) {
				t.Errorf("the apps are %+v, want them as they were: %+v", now, lives)
			}
			denied := admin.auditLog()[start:]

			admin.waitForEndOf(newTool(t, s).changeWithKey(request, "Bearer "+s.token()))
			done := admin.auditLog()[start+len(denied)]
			checkEntries(t, denied, []entry{
				{User: "admin", AccessTokenName: "almost", Action: done.Action, Target: done.Target, Result: "denied"},
				{User: "admin", AccessTokenName: "of-another-project", Action: done.Action, Target: done.Target, Result: "denied"},
			})
		})
	}
}

func TestEveryOperationAsksWhatTheAccessTokenCovers(t *testing.T) {
	t.Parallel()
	s, admin := startServerAndSignIn(t)
	admin.createProject("blog")
	admin.createProject("shop")
	client := "Bearer " + admin.createProjectToken("client", "admin", "blog")

	known := maps.Clone(operationUsers)
	for path, operations := range newTool(t, s).openAPIDocument("Bearer " + s.token()).Paths {
		for method := range operations {
			name := method + " " + path
			operation, found := known[name]
			delete(known, name)
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				if !found {
					t.Fatal("nobody says who can use it: add it to operationUsers")
				}
				if about := strings.Contains(path, "{project}"); about != (operation.who == forProject) {
					t.Errorf("it is for %s, which the path does not say", operation.who)
				}
				want := map[string]struct {
					status int
					code   string
				}{
					forAnyone:       {200, ""},
					forInstallation: {403, "permission-denied"},
					forJoinToken:    {401, "unauthenticated"},
					forProject:      {404, "project-not-found"},
					forOperation:    {404, "operation-not-found"},
					forKeyOwner:     {404, "request-key-not-found"},
				}[operation.who]
				response := newTool(t, s).asks(name, "shop", client)
				if response.StatusCode != want.status {
					t.Errorf("the server answered %s, want %d", response.Status, want.status)
				}
				if got := parseFailure(t, readAll(t, response)).Code; got != want.code {
					t.Errorf("the code is %q, want %q", got, want.code)
				}
			})
		}
	}
	if len(known) != 0 {
		t.Errorf("the API does not have %v", slices.Sorted(maps.Keys(known)))
	}
}

func TestAdminOverSomeProjectsDoesNotManageTheInstallation(t *testing.T) {
	t.Parallel()
	s, admin := startServerAndSignIn(t)
	admin.createProject("blog")
	client := signedInWith(t, admin.createProjectToken("client", "admin", "blog"), s)
	other := signedInWith(t, admin.createToken("other", "admin"), s)
	for _, args := range [][]string{
		{"project", "create", "mine"},
		{"token", "create", "mine"},
		{"token", "list"},
		{"machine", "add"},
		{"audit", "list"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			t.Parallel()
			r := client.in(t).nori("", args...)
			if r.exitCode != exitDenied {
				t.Errorf("exited with %d, want %d", r.exitCode, exitDenied)
			}
			const want = "this needs admin permission over the whole installation, and the access token has admin permission, only over some projects"
			if !strings.Contains(r.stderr, want) {
				t.Errorf("printed %q, want it to say %q", r.stderr, want)
			}
			if r := other.in(t).nori("", args...); r.exitCode != 0 {
				t.Errorf("with admin permission over the installation, it exited with %d: %s", r.exitCode, r.stderr)
			}
		})
	}
}
