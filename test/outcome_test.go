package test

import (
	"net/http"
	"strings"
	"testing"
)

// A tool that calls the API without nori is refused with the code of the command.
func TestToolIsRefusedAsTheCommand(t *testing.T) {
	t.Parallel()
	const onApp = "/api/v1/projects/blog/apps/web/"
	for code, test := range map[string]struct {
		before       func(i *interruption, created app)
		args         []string
		method, path string
		exitCode     int
	}{
		"operation-running": {
			func(i *interruption, _ app) {
				i.web.holdsDownloads()
				started := readJSON[appOperation](i.admin, "app", "change", "blog/web", "--image", "nginx:1.30", "--no-wait")
				i.admin.waitForStep(started.ID, "downloading")
			}, []string{"app", "restart", "blog/web"}, http.MethodPost, onApp + "restart", exitConflict,
		},
		"drift": {
			func(i *interruption, created app) {
				i.web.editsUnit(created.ID, "[Container]\n", "[Container]\nEnvironment=BY_HAND=1\n")
			}, []string{"app", "restart", "blog/web"}, http.MethodPost, onApp + "restart", exitConflict,
		},
		"in-use": {
			func(*interruption, app) {},
			[]string{"volume", "delete", "blog/data", "--yes"},
			http.MethodDelete, "/api/v1/projects/blog/volumes/data?id=", exitConflict,
		},
		"machine-offline": {
			func(i *interruption, _ app) {
				kill(i.agent.cmd)
				i.admin.waitForMachine("web", false)
			}, []string{"app", "restart", "blog/web"}, http.MethodPost, onApp + "restart", exitOffline,
		},
	} {
		t.Run(code, func(t *testing.T) {
			t.Parallel()
			i := startsInterruption(t)
			test.before(i, i.admin.createdApp("blog/web", "--volume", "data:/data"))

			r := i.admin.nori("", append(test.args, "--json")...)
			if r.exitCode != test.exitCode {
				t.Errorf("the command exited with %d, want %d", r.exitCode, test.exitCode)
			}
			if got := parseFailure(t, r.stderr).Code; got != code {
				t.Errorf("the code of the command is %q, want %q", got, code)
			}
			path := test.path
			if strings.HasSuffix(path, "?id=") {
				path += i.admin.volumeNamed("blog/data").ID
			}
			response := newTool(t, i.server).send(test.method, path, "Bearer "+i.server.token(), http.NoBody)
			if got := parseFailure(t, readAll(t, response)).Code; got != code {
				t.Errorf("the code of the API is %q, want %q", got, code)
			}
		})
	}
}

func TestToolIsRefusedAPlanThatChanged(t *testing.T) {
	t.Parallel()
	s, admin, web := startServerWithMachine(t)
	planned := changes["post /api/v1/imports"](t, admin, web)
	admin.createProject("umami") // which has the name of the planned one

	response := newTool(t, s).send(planned.method, planned.path, "Bearer "+s.token(), strings.NewReader(planned.body))
	if got, want := parseFailure(t, readAll(t, response)).Code, "plan-changed"; got != want {
		t.Errorf("the code of the API is %q, want %q", got, want)
	}
}

// The API answers before an operation ends, so a tool reads its result.
func TestToolReadsTheResultThatTheCommandFailsWith(t *testing.T) {
	t.Parallel()
	for result, test := range map[string]struct {
		document string // of the change that the tool asks for
		ends     func(i *interruption, id string)
		exitCode int
	}{
		"undone": {`{"image":"nginx:1.29","variables":{"FAILS":"1"}}`, func(i *interruption, id string) {
			i.admin.ended(id)
		}, exitNotDone},
		"failed": {`{"image":"nginx:1.29","variables":{"FAILS":"1"},"stay_after_failure":true}`, func(i *interruption, id string) {
			i.admin.ended(id)
		}, exitNotDone},
		"cancelled": {`{"image":"nginx:1.30"}`, func(i *interruption, id string) {
			i.admin.waitForStep(id, "downloading")
			i.admin.cancel(id)
		}, exitNotDone},
		"unknown": {`{"image":"nginx:1.30"}`, func(i *interruption, id string) {
			i.admin.waitForStep(id, "downloading")
			kill(i.agent.cmd)
			i.admin.waitForMachine("web", false)
		}, exitNotKnown},
		"abandoned": {`{"image":"nginx:1.30"}`, func(i *interruption, id string) {
			i.admin.waitForStep(id, "downloading")
			i.admin.forgetMachine()
		}, exitNotDone},
	} {
		t.Run(result, func(t *testing.T) {
			t.Parallel()
			i := startsInterruption(t)
			created := i.admin.createdApp("blog/web")
			i.web.failsToRunAppsWith("FAILS")
			if strings.Contains(test.document, "nginx:1.30") {
				i.web.holdsDownloads()
			}
			tool := newTool(t, i.server)
			answered := readAll(t, tool.replace(created, test.document))
			id := parseJSON(t, answered)["id"]
			if id == "" {
				t.Fatalf("the API answered %s, want an operation", answered)
			}
			test.ends(i, id)

			document := tool.openAPIDocument("Bearer " + i.server.token())
			document.readWith(tool, "/api/v1/audit-log", "/api/v1/audit-log") // which has the result too
			read := parseJSON(t, document.readWith(tool, "/api/v1/operations/{operation}", "/api/v1/operations/"+id))
			if read["result"] != result {
				t.Errorf("the tool reads the result %q, want %q", read["result"], result)
			}
			r := i.admin.nori("", "operation", "watch", id, "--json")
			if r.exitCode != test.exitCode {
				t.Errorf("operation watch exited with %d, want %d", r.exitCode, test.exitCode)
			}
			if got := parseFailure(t, r.stderr).Code; got != result {
				t.Errorf("the code of operation watch is %q, want %q", got, result)
			}
		})
	}
}
