package test

import (
	"slices"
	"testing"
)

// siteWithSecrets is a Compose file with a database and an app that receive a password from
// the .env, and a job between them that receives another one too.
const siteWithSecrets = `
name: umami
services:
  db:
    image: postgres:16
    environment: {PASSWORD: "${DB_PASSWORD}"}
    volumes: ["./conf/init.sql:/init.sql:ro"]
    healthcheck: {test: [CMD, ready]}
  migrate:
    image: example/site:1
    command: [migrate]
    environment: {TOKEN: "${SEED_TOKEN}"}
    restart: "no"
    depends_on: {db: {condition: service_healthy}}
  web:
    image: example/site:1
    environment: {PASSWORD: "${DB_PASSWORD}"}
    restart: always
    depends_on: {migrate: {condition: service_completed_successfully}}
`

var besideSiteWithSecrets = map[string]string{
	".env":          "DB_PASSWORD=correct-horse\nSEED_TOKEN=quiet-otter\n",
	"conf/init.sql": "SELECT 'battery-staple';\n",
}

// runsJobOfImport imports siteWithSecrets, and returns once its job runs.
func runsJobOfImport(t *testing.T) *siteImport {
	t.Helper()
	s := preparesSite(t)
	s.id = s.admin.startsImport(siteWithSecrets, besideSiteWithSecrets).ID
	s.waitForStep("migrate", "running")
	return s
}

func (s *siteImport) endsItsJob() {
	s.t.Helper()
	s.web.endsJob(s.app("migrate").ID, 0)
	s.checkResults(s.admin.endedImport(s.id), "succeeded", nil)
}

// checkReceives checks which value a variable of an app gets the next time that it starts.
func (s *siteImport) checkReceives(name, variable, want string) {
	s.t.Helper()
	if got := s.web.variablesInSecrets(s.app(name).ID)[variable]; got != want {
		s.t.Errorf("%s receives %q as %s, want %q", name, got, variable, want)
	}
}

func TestReplacedSecretReachesTheAppsOfAnImport(t *testing.T) {
	t.Parallel()
	s := runsJobOfImport(t)
	s.endsItsJob()
	files := s.web.filesOfApps()

	r := s.admin.operateWith(newSecretValue, "secret", "replace", "umami/DB_PASSWORD", "--yes")
	if r.exitCode != 0 {
		t.Errorf("secret replace exited with %d: %s", r.exitCode, r.stderr)
	}
	if want := "Replaced the secret DB_PASSWORD of the project umami:\n" +
		"  db on web: updated, and running with the new value\n" +
		"  web on web: updated, and running with the new value\n"; r.stdout != want {
		t.Errorf("secret replace printed %q, want %q", r.stdout, want)
	}
	r = s.admin.operateWith("another "+newSecretValue, "secret", "replace", "umami/SEED_TOKEN", "--yes")
	if r.exitCode != 0 {
		t.Errorf("for the job, secret replace exited with %d: %s", r.exitCode, r.stderr)
	}
	if want := "Replaced the secret SEED_TOKEN of the project umami:\n" +
		"  migrate on web: prepared: it is a job, and gets the new value the next time that it runs\n"; r.stdout != want {
		t.Errorf("for the job, secret replace printed %q, want %q", r.stdout, want)
	}

	s.checkReceives("db", "PASSWORD", newSecretValue)
	s.checkReceives("web", "PASSWORD", newSecretValue)
	s.checkReceives("migrate", "TOKEN", "another "+newSecretValue)
	if len(files) != 1 {
		t.Errorf("the machine has the files %q, want one", files)
	}
	if got := s.web.filesOfApps(); !slices.Equal(got, files) {
		t.Errorf("the machine has the files %q, want %q", got, files)
	}
	for name, want := range map[string]string{"db": "healthy", "migrate": "finished", "web": "running"} {
		now := s.app(name)
		if now.State != want {
			t.Errorf("%s is %s, want %s", name, now.State, want)
		}
		if len(now.Drift) != 0 {
			t.Errorf("%s has the drift %+v, want none", name, now.Drift)
		}
	}
}

// The apps that wait for the job receive their secrets later, so nobody replaces those then.
func TestSecretIsReplacedWhileTheJobOfAnImportRuns(t *testing.T) {
	t.Parallel()
	s := runsJobOfImport(t)

	refused := s.admin.operateWith(newSecretValue, "secret", "replace", "umami/DB_PASSWORD", "--yes", "--json")
	f := parseFailure(t, refused.stderr)
	if refused.exitCode != exitConflict {
		t.Errorf("secret replace exited with %d, want %d: %s", refused.exitCode, exitConflict, refused.stderr)
	}
	if f.Code != "operation-running" {
		t.Errorf("secret replace printed the code %q, want operation-running", f.Code)
	}
	if f.Operation != s.id {
		t.Errorf("secret replace printed the operation %q, want %q", f.Operation, s.id)
	}
	r := s.admin.operateWith(newSecretValue, "secret", "replace", "umami/SEED_TOKEN", "--yes")
	if r.exitCode != 0 {
		t.Errorf("for the job, secret replace exited with %d: %s", r.exitCode, r.stderr)
	}
	if want := "Replaced the secret SEED_TOKEN of the project umami:\n" +
		"  migrate on web: prepared: it is a job that runs now with the value from before, and gets the new value the next time that it runs\n"; r.stdout != want {
		t.Errorf("for the job, secret replace printed %q, want %q", r.stdout, want)
	}
	s.checkReceives("migrate", "TOKEN", "quiet-otter")
	s.endsItsJob()
	s.checkReceives("web", "PASSWORD", "correct-horse")

	next := readJSON[appOperation](s.admin, "app", "run", "umami/migrate", "--no-wait")
	s.admin.waitForStep(next.ID, "running")
	s.checkReceives("migrate", "TOKEN", newSecretValue)
	s.web.endsJob(s.app("migrate").ID, 0)
	s.admin.waitForResult(next.ID, "succeeded")
}

func TestJobOfACancelledImportRunsWithTheNewValue(t *testing.T) {
	t.Parallel()
	replaces := func(s *siteImport) {
		s.t.Helper()
		if r := s.admin.operateWith(newSecretValue, "secret", "replace", "umami/SEED_TOKEN", "--yes"); r.exitCode != 0 {
			s.t.Fatalf("secret replace exited with %d: %s", r.exitCode, r.stderr)
		}
	}
	cancels := func(s *siteImport) {
		s.t.Helper()
		if r := s.admin.cancel(s.id); r.exitCode != 0 {
			s.t.Fatalf("operation cancel exited with %d: %s", r.exitCode, r.stderr)
		}
		s.checkResults(s.admin.endedImport(s.id), "cancelled", nil)
	}
	for name, test := range map[string]struct {
		leaves   func(t *testing.T) *siteImport
		receives string // what the job has until it runs again
	}{
		"if the job ran": {func(t *testing.T) *siteImport {
			t.Helper()
			s := runsJobOfImport(t)
			replaces(s)
			cancels(s)
			return s
		}, "quiet-otter"},
		"if the job never ran": {func(t *testing.T) *siteImport {
			t.Helper()
			s := preparesSite(t)
			s.web.checksAppsWith("false")
			s.id = s.admin.startsImport(siteWithSecrets, besideSiteWithSecrets).ID
			s.waitForStep("migrate", "waiting")
			cancels(s)
			replaces(s)
			s.web.checksAppsWith("true")
			s.admin.changed("start", "umami/db")
			return s
		}, newSecretValue},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := test.leaves(t)
			s.checkReceives("migrate", "TOKEN", test.receives)

			next := readJSON[appOperation](s.admin, "app", "run", "umami/migrate", "--no-wait")
			s.admin.waitForStep(next.ID, "running")
			s.checkReceives("migrate", "TOKEN", newSecretValue)
			if got := s.web.valuesInPodman(); slices.Contains(got, "quiet-otter") {
				t.Errorf("Podman has the values %q, want none from before", got)
			}
			s.web.endsJob(s.app("migrate").ID, 0)
			s.admin.waitForResult(next.ID, "succeeded")
		})
	}
}

func TestReplacementDownloadsAgainAnImageThatPodmanCannotRead(t *testing.T) {
	t.Parallel()
	for name, replaces := range map[string]func(admin, web *computer) (appID string){
		"for an app": func(admin, web *computer) string {
			site := admin.createdApp("blog/web", "-e", "A="+asSecret("PASSWORD"))
			web.damagesImage(version1, unreadable)
			if r := admin.replaceSecret("PASSWORD", newSecretValue); r.exitCode != 0 {
				admin.t.Errorf("secret replace exited with %d: %s", r.exitCode, r.stderr)
			}
			return site.ID
		},
		"for a job that ran meanwhile": func(admin, web *computer) string {
			started, job := admin.startsJobWithSecret(web, "run")
			if r := admin.replaceSecret("PASSWORD", newSecretValue); r.exitCode != 0 {
				admin.t.Errorf("secret replace exited with %d: %s", r.exitCode, r.stderr)
			}
			web.endsJob(job.ID, 0)
			admin.waitForResult(started.ID, "succeeded")
			web.damagesImage(version1, unreadable)
			next := readJSON[appOperation](admin, "app", "run", "blog/migrate", "--no-wait")
			admin.waitForStep(next.ID, "running")
			web.endsJob(job.ID, 0)
			admin.waitForResult(next.ID, "succeeded")
			return job.ID
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin, web := startServerWithMachine(t)
			admin.createSecret("blog/PASSWORD", secretValue)
			id := replaces(admin, web)

			if got := web.variablesInSecrets(id)["A"]; got != newSecretValue {
				t.Errorf("the app receives %q, want the new value", got)
			}
			if web.isDamaged(version1) {
				t.Error("the machine still has the damaged image")
			}
			if !web.hasImage(version1) {
				t.Error("the machine does not have the image")
			}
		})
	}
}
