package test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
)

// sharing is a Compose file with two apps that have the same volume, and need nothing of
// each other.
const sharing = `
name: umami
services:
  api: {image: example/api:1, restart: always, volumes: [files:/files]}
  web: {image: example/web:1, restart: always, volumes: [files:/files]}
volumes: {files: }
`

// Until its images are downloaded, the project can still turn out not to exist.
func TestNothingElseChangesAProjectWhileItsImagesAreDownloaded(t *testing.T) { //nolint:tparallel // as below
	t.Parallel()
	s := preparesSite(t)
	release := s.web.holdsDownloads()
	s.starts()
	s.waitForStep("", "downloading")

	for name, args := range map[string][]string{ //nolint:paralleltest // the cases share a server
		"app create":     {"app", "create", "umami/other", "--image", "nginx:1.29"},
		"app change":     {"app", "change", "umami/cache", "--image", "nginx:1.29"},
		"app remove":     {"app", "remove", "umami/cache", "--yes"},
		"secret create":  {"secret", "create", "umami/PASSWORD"},
		"registry add":   {"registry", "add", "umami", "ghcr.io", "--user", "octocat"},
		"project remove": {"project", "remove", "umami", "--yes"},
	} {
		t.Run(name, func(t *testing.T) {
			r := s.admin.in(t).nori("secret", append(args, "--json")...)
			if r.exitCode != exitConflict {
				t.Errorf("exited with %d, want %d: %s", r.exitCode, exitConflict, r.stderr)
			}
			refused := parseFailure(t, r.stderr)
			if refused.Code != "operation-running" {
				t.Errorf("the code is %q, want operation-running", refused.Code)
			}
			if refused.Operation != s.id {
				t.Errorf("the operation is %q, want %s", refused.Operation, s.id)
			}
		})
	}
	if r := s.admin.importsCompose(site, nil); !strings.Contains(r.stderr+r.stdout, "another project already has the name umami") {
		t.Errorf("importing the same project printed:\n%s%s\nwant it to say that the name is taken", r.stdout, r.stderr)
	}

	release()
	s.waitForStep("migrate", "running")
	s.admin.createdApp("umami/other")
	s.web.endsJob(s.app("migrate").ID, 0)
	s.checkResults(s.admin.endedImport(s.id), "succeeded", nil)
}

func TestImportIsInTheAuditLog(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	start := len(admin.auditLog())
	r := admin.importsCompose(site, nil, "--json")
	if r.exitCode != exitNotDone {
		t.Fatalf("import exited with %d, want %d because no health check passes: %s", r.exitCode, exitNotDone, r.stderr)
	}
	failed := parseFailure(t, r.stderr).Operation
	if r := admin.removeProject("umami", "--yes"); r.exitCode != 0 {
		t.Fatalf("project remove exited with %d: %s", r.exitCode, r.stderr)
	}
	web.checksAppsWith("true")
	r = admin.importsCompose(site, nil, "--json")
	if r.exitCode != 0 {
		t.Fatalf("import exited with %d: %s", r.exitCode, r.stderr)
	}

	entries := slices.DeleteFunc(admin.auditLog()[start:], func(e entry) bool { return e.Action == "remove-project" })
	checkEntries(t, entries, []entry{
		{User: "admin", AccessTokenName: "first", Action: "import-project", Target: "umami", Operation: failed, Result: "accepted"},
		{User: "admin", AccessTokenName: "first", Action: "import-project", Target: "umami", Operation: failed, Result: "failed"},
		{User: "admin", AccessTokenName: "first", Action: "import-project", Target: "umami", Operation: parseJSON(t, r.stdout)["id"], Result: "accepted"},
		{User: "admin", AccessTokenName: "first", Action: "import-project", Target: "umami", Operation: parseJSON(t, r.stdout)["id"], Result: "succeeded"},
	})
}

func TestImportNeedsAdminOverTheInstallation(t *testing.T) {
	t.Parallel()
	for name, create := range map[string]func(admin *computer) (token string){
		"and not operate":                     func(admin *computer) string { return admin.createToken("other", "operate") },
		"and not only admin over one project": func(admin *computer) string { return admin.createProjectToken("other", "admin", "blog") },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, admin, web := startServerWithMachine(t)
			token := create(admin)
			start := len(admin.auditLog())
			if r := signedInWith(t, token, s).importsCompose(site, nil); r.exitCode != exitDenied {
				t.Errorf("import exited with %d, want %d: %s", r.exitCode, exitDenied, r.stderr)
			}
			response := newTool(t, s).send("POST", "/api/v1/imports", "Bearer "+token, strings.NewReader(`{"file":"services: {web: {image: x}}","choices":{"project":"umami"},"plan":"x"}`))
			if response.StatusCode != http.StatusForbidden {
				t.Errorf("importing without the command answered %d, want %d: %s", response.StatusCode, http.StatusForbidden, readAll(t, response))
			}
			admin.checkNothingImported(web)
			checkEntries(t, admin.auditLog()[start:], []entry{
				{User: "admin", AccessTokenName: "other", Action: "plan-import", Result: "denied"},
				{User: "admin", AccessTokenName: "other", Action: "import-project", Target: "umami", Result: "denied"},
			})
		})
	}
}

func TestImportThatItsMachineCannotDoIsInTheAuditLog(t *testing.T) {
	t.Parallel()
	i := startsInterruption(t)
	i.agent.stop()
	i.admin.waitForMachine("web", false)
	start := len(i.admin.auditLog())

	response := newTool(t, i.server).send("POST", "/api/v1/imports", "Bearer "+i.server.token(), strings.NewReader(`{"file":"services: {web: {image: x}}","choices":{"project":"umami"},"plan":"x"}`))
	if got, want := parseFailure(t, readAll(t, response)).Code, "machine-offline"; got != want {
		t.Errorf("the code is %q, want %q", got, want)
	}
	checkEntries(t, i.admin.auditLog()[start:], []entry{
		{User: "admin", AccessTokenName: "first", Action: "import-project", Target: "umami", Result: "denied"},
	})
}

func TestAppsOfAnImportShareAVolume(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	r := admin.importsCompose(sharing, nil, "--json")
	if r.exitCode != 0 {
		t.Fatalf("import exited with %d: %s", r.exitCode, r.stderr)
	}

	shared := admin.volumeNamed("umami/files")
	if !slices.Equal(shared.Apps, []string{"api", "web"}) {
		t.Errorf("the volume is of the apps %q, want both", shared.Apps)
	}
	o := admin.importNow(parseJSON(t, r.stdout)["id"])
	for _, name := range []string{"api", "web"} {
		if volumes := o.part(name).Volumes; len(volumes) != 1 {
			t.Fatalf("the import says that %s has the volumes %+v, want one", name, volumes)
		} else if volumes[0].ID != shared.ID {
			t.Errorf("the import says that %s has the volume %+v, want %s", name, volumes[0], shared.ID)
		}
	}
	if volumes := web.keptVolumes(); len(volumes) != 1 {
		t.Errorf("the machine has the volumes %q, want one", volumes)
	}
	text := admin.nori("", "operation", "show", o.ID).stdout
	if count := strings.Count(text, "Created the volume files"); count > 1 {
		t.Errorf("operation show says %d times that it created the volume, want it once at most:\n%s", count, text)
	}
}

// Whoever only sees the project of an import can follow it.
func TestImportIsSeenByWhoeverSeesItsProject(t *testing.T) {
	t.Parallel()
	s := preparesSite(t)
	s.starts()
	s.waitForStep("migrate", "running")
	reader := signedInWith(t, s.admin.createProjectToken("reader", "read", "umami"), s.server)
	stranger := signedInWith(t, s.admin.createProjectToken("stranger", "admin", "blog"), s.server)

	var seen importOperation
	r := reader.nori("", "operation", "show", s.id, "--json")
	if err := json.Unmarshal([]byte(r.stdout), &seen); err != nil {
		t.Fatalf("whoever reads the project does not see the import: %v, %s", err, r.stderr)
	}
	if len(seen.Parts) != 5 {
		t.Errorf("whoever reads the project sees %+v, want the five parts", seen)
	}
	checkFailureSays(t, stranger.nori("", "operation", "show", s.id, "--json"), "operation-not-found", "")
}
