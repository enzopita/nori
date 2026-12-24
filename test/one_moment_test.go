package test

import (
	"database/sql"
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
	removeAndBringBack(t, data)

	for path, has := range map[string]string{
		"apps":                 `"name":"api"`,
		"secrets":              `"name":"PASSWORD"`,
		"registry-credentials": `"registry":"ghcr.io"`,
		"contents":             `"PASSWORD"`,
		"apps/api":             `"name":"api"`,
		"apps/api/revisions":   `"revisions"`,
		"secrets/PASSWORD":     `"name":"PASSWORD"`,
		"volumes/files":        `"name":"files"`,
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

// removeAndBringBack removes the project blog with all that it has, and brings everything
// back, again and again until the test ends. Each one is a single change of the data.
func removeAndBringBack(t *testing.T, data string) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(data, "nori.db")+"?_pragma=busy_timeout(5000)&_pragma=synchronous(OFF)")
	if err != nil {
		t.Fatal(err)
	}
	change := func(removedAt, owner string) string {
		return `BEGIN IMMEDIATE;
			UPDATE projects SET removed_at = ` + removedAt + ` WHERE name = 'blog';
			UPDATE apps SET removed_at = ` + removedAt + `;
			UPDATE secrets SET removed_at = ` + removedAt + `;
			UPDATE volumes SET removed_at = ` + removedAt + `;
			UPDATE registry_credentials SET project_id = (SELECT id FROM projects WHERE name = '` + owner + `');
			COMMIT`
	}
	stop, stopped := make(chan struct{}), make(chan error, 1)
	go func() {
		for {
			for _, statement := range []string{change("1", "attic"), change("NULL", "blog")} {
				if _, err := db.Exec(statement); err != nil {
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
