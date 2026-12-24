package test

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
)

// A project disappears together with what it has. So whoever asks for something of it sees
// both or nothing, and never a project that has lost everything.
func TestProjectIsNeverSeenWithoutWhatItHad(t *testing.T) {
	t.Parallel()
	admin := newComputer(t)
	data := t.TempDir()
	s := admin.startServer("--data", data)
	admin.signIn(s)
	admin.joinByHand(s, "web")
	admin.createProject("blog")
	admin.createProject("attic")
	admin.createSecret("blog/PASSWORD", "hunter2hunter2")
	admin.addRegistryCredential("blog", "ghcr.io", "octocat", "hunter2hunter2")
	changeData(t, data, `INSERT INTO apps (id, project_id, machine_id, name, should_run)
		SELECT 'abcdefgh2345', projects.id, machines.id, 'api', TRUE FROM projects, machines WHERE projects.name = 'blog'`)
	changeData(t, data, `INSERT INTO volumes (id, project_id, machine_id, name)
		SELECT 'bcdefgh23456', project_id, machine_id, 'files' FROM apps`)
	changeData(t, data, `INSERT INTO operations (id, app_id, action, steps, result, reason, unrestored, created_at)
		SELECT 'cdefgh234567', id, 'create', '[]', 'running', '', 0, 1 FROM apps`)
	changeData(t, data, `INSERT INTO operation_secrets (operation_id, secret_id, version)
		SELECT operations.id, secrets.id, secrets.version FROM operations, secrets`)
	removeAndBringBack(t, data)

	for path, has := range map[string]string{
		"apps":                  `"name":"api"`,
		"secrets":               `"name":"PASSWORD"`,
		"registry-credentials":  `"registry":"ghcr.io"`,
		"contents":              `"PASSWORD"`,
		"apps/api":              `"name":"api"`,
		"apps/api/revisions":    `"revisions"`,
		"secrets/PASSWORD":      `"name":"PASSWORD"`,
		"secrets/PASSWORD/uses": `"name":"api"`,
		"volumes/files":         `"name":"files"`,
	} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			tool, token := newTool(t, s), "Bearer "+s.token()
			seen := map[int]int{} // how many answers had each status
			for range 300 {
				response := tool.call(http.MethodGet, "/api/v1/projects/blog/"+path, token)
				answer := readAll(t, response)
				seen[response.StatusCode]++
				if response.StatusCode == http.StatusOK && !strings.Contains(answer, has) {
					t.Fatalf("the project exists without %s: %s", has, answer)
				}
				if response.StatusCode == http.StatusNotFound && !strings.Contains(answer, `"code":"project-not-found"`) {
					t.Fatalf("the project exists without what was asked for: %s", answer)
				}
			}
			if seen[http.StatusOK] == 0 {
				t.Errorf("the answers had the statuses %v, want some with the project", seen)
			}
			if seen[http.StatusNotFound] == 0 {
				t.Errorf("the answers had the statuses %v, want some without the project", seen)
			}
		})
	}
}

// A secret disappears together with the app that uses it when their project is removed. So
// the operation that replaced it says that both are gone, or that none is.
func TestOperationSaysWhatIsGoneAsItWasAtOneMoment(t *testing.T) {
	t.Parallel()
	admin, web, data := newComputer(t), newMachine(t, "5.4.2"), t.TempDir()
	s := admin.startServer("--data", data)
	admin.signIn(s)
	web.join(admin, "web")
	admin.createProject("blog")
	admin.createSecret("blog/PASSWORD", secretValue)
	admin.createdApp("blog/api", "-e", "PASSWORD="+asSecret("PASSWORD"))
	if r := admin.replaceSecret("PASSWORD", newSecretValue); r.exitCode != 0 {
		t.Fatalf("secret replace exited with %d: %s", r.exitCode, r.stderr)
	}
	replacement := admin.lastReplacement()
	removeAndBringBack(t, data)

	tool, token := newTool(t, s), "Bearer "+s.token()
	seen := map[bool]int{} // how many answers said that the secret is gone, and how many did not
	for range 300 {
		var operation struct {
			Gone bool `json:"gone"`
			Apps []struct {
				Gone bool `json:"gone"`
			} `json:"apps"`
		}
		answer := readAll(t, tool.call(http.MethodGet, "/api/v1/operations/"+replacement, token))
		if err := json.Unmarshal([]byte(answer), &operation); err != nil {
			t.Fatal(err)
		}
		if len(operation.Apps) != 1 {
			t.Fatalf("the operation has %d apps, want the only one that uses the secret: %s", len(operation.Apps), answer)
		}
		if operation.Gone != operation.Apps[0].Gone {
			t.Fatalf("the secret is gone: %t, and the app that uses it is gone: %t", operation.Gone, operation.Apps[0].Gone)
		}
		seen[operation.Gone]++
	}
	if seen[true] == 0 {
		t.Error("no answer said that the secret is gone")
	}
	if seen[false] == 0 {
		t.Error("every answer said that the secret is gone")
	}
}

// A removal that a machine began stays unfinished while that machine is offline, and ends as
// abandoned once someone forgets the machine. The project was removed in part before and after
// that, so nobody ever sees that it is being removed.
func TestProjectRemovedInPartIsNeverSeenAsBeingRemoved(t *testing.T) {
	t.Parallel()
	admin, data := newComputer(t), t.TempDir()
	s := admin.startServer("--data", data)
	admin.signIn(s)
	admin.joinByHand(s, "web") // which has no agent, so it is offline
	admin.createProject("blog")
	changeData(t, data, `INSERT INTO operations (id, project_id, action, steps, result, reason, unrestored, created_at)
		SELECT 'abcdefgh2345', id, 'remove-project', '[]', 'running', '', 0, 1 FROM projects`)
	changeData(t, data, `INSERT INTO operations (id, part_of, project_id, machine_id, action, steps, result, reason, unrestored, created_at, allowed_at)
		SELECT 'bcdefgh23456', 'abcdefgh2345', projects.id, machines.id, 'remove-project', '[{"step":"deleting","at":1}]', 'running', '', 0, 1, 1 FROM projects, machines`)
	changeBackAndForth(t, data, `UPDATE operations SET result = 'abandoned', ended_at = 1`, `UPDATE operations SET result = 'running', ended_at = NULL`)

	for name, path := range map[string]string{"show": "/api/v1/projects/blog", "list": "/api/v1/projects"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tool, token := newTool(t, s), "Bearer "+s.token()
			for range 300 {
				if answer := readAll(t, tool.call(http.MethodGet, path, token)); !strings.Contains(answer, `"state":"partly-removed"`) {
					t.Fatalf("the project is not partly-removed: %s", answer)
				}
			}
		})
	}
}

// removeAndBringBack removes the project blog with all that it has, and brings everything
// back, again and again until the test ends.
func removeAndBringBack(t *testing.T, data string) {
	t.Helper()
	change := func(removedAt, owner string) string {
		return `UPDATE projects SET removed_at = ` + removedAt + ` WHERE name = 'blog';
			UPDATE apps SET removed_at = ` + removedAt + `;
			UPDATE secrets SET removed_at = ` + removedAt + `;
			UPDATE volumes SET removed_at = ` + removedAt + `;
			UPDATE registry_credentials SET project_id = (SELECT id FROM projects WHERE name = '` + owner + `')`
	}
	changeBackAndForth(t, data, change("1", "attic"), change("NULL", "blog"))
}

// changeBackAndForth changes the data of a server in two ways, one after the other, again and
// again until the test ends. Each one is a single change of the data.
func changeBackAndForth(t *testing.T, data, there, back string) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(data, "nori.db")+"?_pragma=busy_timeout(5000)&_pragma=synchronous(OFF)")
	if err != nil {
		t.Fatal(err)
	}
	stop, stopped := make(chan struct{}), make(chan error, 1)
	go func() {
		for {
			for _, statements := range []string{there, back} {
				if _, err := db.Exec("BEGIN IMMEDIATE; " + statements + "; COMMIT"); err != nil {
					stopped <- err
					return
				}
			}
			select {
			case <-stop:
				stopped <- nil
				return
			default:
			}
		}
	}()
	t.Cleanup(func() {
		close(stop)
		if err := <-stopped; err != nil {
			t.Error(err)
		}
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
}
