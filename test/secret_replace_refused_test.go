package test

import (
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
)

func TestReplacementShowsTheAppsAndAsks(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		answer   string
		exitCode int
		value    string // that the app receives in the end
	}{
		"and goes on with a yes":    {"y\r", 0, newSecretValue},
		"and stops with a no":       {"n\r", exitFailure, secretValue},
		"and stops with only Enter": {"\r", exitFailure, secretValue},
		"and stops with Ctrl+D":     {"\x04", exitFailure, secretValue},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			admin, db, web := startServerWithTwoMachines(t)
			admin.createSecret("blog/PASSWORD", secretValue)
			admin.createdApp("blog/api", "--machine", "db", "-e", "A="+asSecret("PASSWORD"))
			site := admin.createdApp("blog/web", "--machine", "web", "-e", "A="+asSecret("PASSWORD"))
			admin.createdApp("blog/plain", "--machine", "web")
			admin.changed("stop", "blog/api")
			admin.createdApp("blog/migrate", "--machine", "web", "--job", "-e", "A="+asSecret("PASSWORD"))
			web.holdsJobs()
			admin.waitForStep(readJSON[appOperation](admin, "app", "create", "blog/seed", "--image", "nginx", "--machine", "web", "--job",
				"-e", "A="+asSecret("PASSWORD"), "--no-wait").ID, "running")

			searchFor(t, newSecretValue)
			term := admin.openTerminal("secret", "replace", "blog/PASSWORD")
			term.waitFor("New value of the secret PASSWORD: ")
			if term.showsWhatIsTyped() {
				t.Error("the terminal shows what is typed")
			}
			term.typeKeys(newSecretValue + "\r")
			term.waitFor("[y/N]")
			for _, want := range []string{
				"This replaces the secret PASSWORD of the project blog, in every app that uses it:",
				"api on db: stopped, and gets the new value once it starts",
				"web on web: gets a new container with the new value",
				"migrate on web: a job, and gets the new value the next time that it runs",
				"seed on web: a job that runs now, which goes on with the value from before, and gets the new value the next time that it runs",
				"It does not change the password inside a database",
			} {
				if screen := term.screen.String(); !strings.Contains(screen, want) {
					t.Errorf("the terminal shows:\n%s\nwant it to say %q", screen, want)
				}
			}
			if screen := term.screen.String(); strings.Contains(screen, "plain") {
				t.Errorf("the terminal names an app that does not use the secret:\n%s", screen)
			}
			term.typeKeys(test.answer)
			if code := term.exitCode(); code != test.exitCode {
				t.Errorf("secret replace exited with %d, want %d:\n%s", code, test.exitCode, term.screen.String())
			}
			term.checkGivenBack()
			if got := web.variablesInSecrets(site.ID)["A"]; got != test.value {
				t.Errorf("web receives %q, want %q", got, test.value)
			}
			if got := db.valuesInPodman(); !slices.Equal(got, []string{test.value}) {
				t.Errorf("db has the values %q, want only %q", got, test.value)
			}
		})
	}
}

func TestReplacementAsksAgainIfSomethingElseUsesTheSecret(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	admin.createSecret("blog/PASSWORD", secretValue)
	site := admin.createdApp("blog/web", "-e", "A="+asSecret("PASSWORD"))
	term := admin.openTerminal("secret", "replace", "blog/PASSWORD")
	term.waitFor("New value of the secret PASSWORD: ")
	term.typeKeys(newSecretValue + "\r")
	term.waitFor("[y/N]")
	api := admin.createdApp("blog/api", "-e", "A="+asSecret("PASSWORD"))
	term.typeKeys("y\r")

	term.waitFor("meanwhile, an app began or stopped using the secret")
	term.waitFor("api on web: gets a new container with the new value")
	if got := web.variablesInSecrets(site.ID)["A"]; got != secretValue {
		t.Errorf("before the second answer, web receives %q, want the value from before", got)
	}
	term.typeKeys("y\r")
	if code := term.exitCode(); code != 0 {
		t.Errorf("secret replace exited with %d:\n%s", code, term.screen.String())
	}
	for _, id := range []string{site.ID, api.ID} {
		if got := web.variablesInSecrets(id)["A"]; got != newSecretValue {
			t.Errorf("the app %s receives %q, want the new value", id, got)
		}
	}
}

func TestReplacementRefusesWhatIsWrongBeforeItAsksForTheValue(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	admin.createProject("blog")
	admin.createSecret("blog/PASSWORD", secretValue)
	changed := admin.secrets("blog")[0].ChangedAt
	for name, test := range map[string]struct {
		args []string
		want string
	}{
		"without a project":           {[]string{"PASSWORD", "--yes"}, "PASSWORD"},
		"with --show and no generate": {[]string{"blog/PASSWORD", "--yes", "--show"}, "--generate"},
		"without --yes":               {[]string{"blog/PASSWORD"}, "--yes"},
		"with the value beside it":    {[]string{"blog/PASSWORD", "walrus-7", "--yes"}, "accepts 1 arg"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := admin.in(t).nori("", append([]string{"secret", "replace"}, test.args...)...)
			if r.exitCode != exitFailure || !strings.Contains(r.stderr, test.want) || strings.Contains(r.stderr, "nothing was given") {
				t.Errorf("exited with %d and printed %q, want %d and %q before it reads the value", r.exitCode, r.stderr, exitFailure, test.want)
			}
		})
	}
	if r := admin.replaceSecret("PASSWORD", ""); r.exitCode != exitFailure || !strings.Contains(r.stderr, "nothing was given") {
		t.Errorf("without a value, exited with %d and printed %q", r.exitCode, r.stderr)
	}
	if got := admin.secrets("blog")[0].ChangedAt; got != changed {
		t.Errorf("the secret changed at %s, want it as it was since %s", got, changed)
	}
}

func TestSecretThatNoAppUsesIsReplacedAtOnce(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	admin.createSecret("blog/PASSWORD", secretValue)
	r := admin.replaceSecret("PASSWORD", newSecretValue)
	if want := "Replaced the secret PASSWORD of the project blog, which no app uses\n"; r.exitCode != 0 || r.stdout != want {
		t.Errorf("secret replace exited with %d and printed %q, want 0 and %q", r.exitCode, r.stdout+r.stderr, want)
	}
	o := admin.operation(admin.lastReplacement())
	if o.Result != "succeeded" || o.EndedAt == "" || len(o.Apps) != 0 || o.Secret != "PASSWORD" || o.Project != "blog" {
		t.Errorf("the operation is %+v, want it to have replaced PASSWORD for no app", o)
	}
	site := admin.createdApp("blog/web", "-e", "A="+asSecret("PASSWORD"))
	if got := web.variablesInSecrets(site.ID)["A"]; got != newSecretValue {
		t.Errorf("an app that uses it later receives %q, want the new value", got)
	}
}

func TestSecretOfAnAppWithDriftIsNotReplaced(t *testing.T) {
	t.Parallel()
	admin, db, web := startServerWithTwoMachines(t)
	admin.createSecret("blog/PASSWORD", secretValue)
	api := admin.createdApp("blog/api", "--machine", "db", "-e", "A="+asSecret("PASSWORD"))
	admin.createdApp("blog/web", "--machine", "web", "-e", "A="+asSecret("PASSWORD"))
	db.editsUnit(api.ID, ",type=env,target=A", ",type=env,target=B")

	r := admin.replaceSecret("PASSWORD", newSecretValue, "--json")
	var refused struct {
		Text  string  `json:"error"`
		Code  string  `json:"code"`
		Drift []drift `json:"drift"`
	}
	if err := json.Unmarshal([]byte(r.stderr), &refused); err != nil {
		t.Fatal(err)
	}
	if r.exitCode != exitConflict || refused.Code != "drift" || !strings.Contains(refused.Text, "nori app apply blog/api") {
		t.Errorf("secret replace exited with %d and %+v, want %d and the code drift with what to do about blog/api", r.exitCode, refused, exitConflict)
	}
	if len(refused.Drift) != 1 || !slices.Equal(refused.Drift[0].Options, []string{"Secret A", "Secret B"}) {
		t.Errorf("the drift is %+v, want it to name where the secret goes", refused.Drift)
	}
	for name, machine := range map[string]*computer{"db": db, "web": web} {
		if got := machine.valuesInPodman(); !slices.Equal(got, []string{secretValue}) {
			t.Errorf("%s has the values %q, want nothing to have changed", name, got)
		}
	}
	admin.changed("apply", "blog/api")
	if r := admin.replaceSecret("PASSWORD", newSecretValue); r.exitCode != 0 {
		t.Errorf("without drift, secret replace exited with %d: %s", r.exitCode, r.stderr)
	}
}

// Someone can change an app after the server asked its machine how it is.
func TestMachineDoesNotReplaceASecretOverDrift(t *testing.T) {
	t.Parallel()
	i := startsInterruption(t)
	i.admin.createSecret("blog/PASSWORD", secretValue)
	created := i.admin.createdApp("blog/web", "-e", "A="+asSecret("PASSWORD"))
	release := i.web.holdsChecks()
	started := i.admin.startsReplacement()
	i.web.waitForRecord(started.partOf("web"), `"allowed":true`)
	i.web.editsUnit(created.ID, "RestartSec=1", "RestartSec=9")
	unit := i.web.unitOfApp(created.ID)
	release()

	i.admin.waitForResult(started.ID, "failed")
	o := i.admin.operation(started.ID)
	if want := "for web on web, the app is not as Nori recorded it, so nothing changed"; !strings.Contains(o.Reason, want) || o.results()["web"] != "outdated" {
		t.Errorf("the operation failed because %q with %v, want %q and web to be outdated", o.Reason, o.results(), want)
	}
	if got := i.web.unitOfApp(created.ID); got != unit {
		t.Errorf("the unit is\n%s\nwant it as someone left it:\n%s", got, unit)
	}
	if got := i.web.valuesInPodman(); !slices.Equal(got, []string{secretValue}) {
		t.Errorf("the machine has the values %q, want only the one from before", got)
	}
	i.admin.changed("apply", "blog/web")
	if got := i.web.variablesInSecrets(created.ID)["A"]; got != newSecretValue {
		t.Errorf("once it is applied again, the app receives %q, want the new value", got)
	}
}

func TestValueThatAnAppCannotHaveReplacesNothing(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	admin.createSecret("blog/PASSWORD", secretValue)
	created := admin.createdApp("blog/web", "--", "run", asSecret("PASSWORD"))
	exposesSecrets(t, created.ID)

	refused := parseFailure(t, admin.replaceSecret("PASSWORD", argumentOf("x", largestCommand+1), "--json").stderr)
	if refused.Code != "invalid-request" || !strings.Contains(refused.Error, "the app blog/web cannot have it") {
		t.Errorf("the code is %q and the text %q, want invalid-request, and blog/web to be named", refused.Code, refused.Error)
	}
	if got, want := locationsOf(refused), []string{"body.value"}; !slices.Equal(got, want) {
		t.Errorf("blames %q, want %q", got, want)
	}
	if got := admin.secrets("blog")[0]; len(got.Apps) != 1 || got.ChangedAt == "" || web.containersOf(created.ID) != 1 {
		t.Errorf("the secret is %+v and the app had %d containers, want both as they were", got, web.containersOf(created.ID))
	}
	if r := admin.replaceSecret("PASSWORD", newSecretValue); r.exitCode != 0 {
		t.Errorf("with another value, secret replace exited with %d: %s", r.exitCode, r.stderr)
	}
}

// A job that runs gets the value the next time, and then with what the change gives it.
func TestValueThatAJobThatRunsCannotHaveReplacesNothing(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"run", "change"} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			_, admin, web := startServerWithMachine(t)
			admin.createSecret("blog/PASSWORD", secretValue)
			admin.startsJobWithSecret(web, action)

			refused := parseFailure(t, admin.replaceSecret("PASSWORD", argumentOf("x", largestVariable+1), "--json").stderr)
			if refused.Code != "invalid-request" || !strings.Contains(refused.Error, "the app blog/migrate cannot have it") {
				t.Errorf("the code is %q and the text %q, want invalid-request, and blog/migrate to be named", refused.Code, refused.Error)
			}
		})
	}
}

// Each app starts only once the ones that it needs work with the new value.
func TestAppsReceiveANewValueInTheOrderOfTheirDependencies(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	web.checksAppsWith("true")
	admin.createSecret("blog/PASSWORD", secretValue)
	db := admin.createdApp("blog/db", "--health-cmd", "ready", "--ready-timeout", "1m", "-e", "A="+asSecret("PASSWORD"))
	api := admin.createdApp("blog/api", "--depends-on", "db=healthy", "-e", "A="+asSecret("PASSWORD"))
	web.passesChecksOfOthers(db.ID)

	started := admin.startsReplacement()
	admin.waitForPartOf(started.ID, "db", "checking")
	admin.waitForPartOf(started.ID, "api", "waiting")
	if got := web.containersOf(api.ID); got != 1 {
		t.Errorf("before db works with the new value, api had %d containers in all, want only the one from before", got)
	}
	web.checksAppsWith("true")
	admin.waitForResult(started.ID, "succeeded")
	if got, want := admin.operation(started.ID).results(), map[string]string{"api": "updated", "db": "updated"}; !maps.Equal(got, want) {
		t.Errorf("the apps are %v, want %v", got, want)
	}
}

func TestReplacingASecretNeedsAdminAndIsInTheAuditLogOnce(t *testing.T) {
	t.Parallel()
	s, admin, _ := startServerWithMachine(t)
	admin.createProject("shop")
	admin.createSecret("blog/PASSWORD", secretValue)
	admin.createdApp("blog/web", "-e", "A="+asSecret("PASSWORD"))
	admin.createdApp("blog/api", "-e", "A="+asSecret("PASSWORD"))
	owner := signedInWith(t, admin.createProjectToken("owner", "admin", "blog"), s)
	operatorToken := admin.createProjectToken("operator", "operate", "blog")
	operator := signedInWith(t, operatorToken, s)
	other := signedInWith(t, admin.createProjectToken("other", "admin", "shop"), s)
	seen, start := admin.seenUses(), len(admin.auditLog())

	if r := operator.replaceSecret("PASSWORD", newSecretValue); r.exitCode != exitDenied {
		t.Errorf("without admin permission, secret replace exited with %d, want %d: %s", r.exitCode, exitDenied, r.stderr)
	}
	if got, want := parseFailure(t, other.replaceSecret("PASSWORD", newSecretValue, "--json").stderr).Code, "project-not-found"; got != want {
		t.Errorf("with admin permission over another project, the code is %q, want %q", got, want)
	}
	// Whoever does not ask first is denied too.
	response := newTool(t, s).send("POST", "/api/v1/projects/blog/secrets/PASSWORD/replace", "Bearer "+operatorToken, strings.NewReader(replacement(seen, "x").body))
	checkRefused(t, response.StatusCode, readAll(t, response), http.StatusForbidden, "permission-denied")
	if r := owner.replaceSecret("PASSWORD", newSecretValue); r.exitCode != 0 {
		t.Errorf("with admin permission, secret replace exited with %d: %s", r.exitCode, r.stderr)
	}

	id := admin.lastReplacement()
	by := func(token, result, operation string) entry {
		return entry{User: "admin", AccessTokenName: token, Action: "replace-secret", Target: "blog/PASSWORD", Operation: operation, Result: result}
	}
	checkEntries(t, admin.auditLog()[start:], []entry{
		by("operator", "denied", ""), by("other", "denied", ""), by("operator", "denied", ""), by("owner", "accepted", id), by("owner", "succeeded", id),
	})
	if r := operator.cancel(id); r.exitCode != exitDenied {
		t.Errorf("without admin permission, operation cancel exited with %d, want %d: %s", r.exitCode, exitDenied, r.stderr)
	}
}
