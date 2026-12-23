package test

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"strings"
	"testing"
)

func TestAppChangesInSeveralOptionsWithOneInterruption(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	created := admin.createdApp("blog/web", "--variable", "OLD=1", "--variable", "KEPT=2")

	r := admin.change("change", "blog/web", "--image", "nginx:1.30", "--variable", "NEW=3", "--remove-variable", "OLD")
	if r.exitCode != 0 {
		t.Fatalf("app change exited with %d: %s", r.exitCode, r.stderr)
	}
	if want := "Changed the app blog/web on web to the revision 2, and it is running\n"; r.stdout != want {
		t.Errorf("app change printed %q, want %q", r.stdout, want)
	}
	if want := "Downloading nginx:1.30 on web\nStopping the container\nStarting the container\nWaiting until the app is ready\n"; r.stderr != want {
		t.Errorf("app change showed the progress %q, want %q", r.stderr, want)
	}
	now := admin.appNow()
	if now.ID != created.ID || now.State != "running" {
		t.Errorf("the app is %+v, want the same one, running", now)
	}
	if now.Revision == nil || now.Revision.Number != 2 || !now.Revision.Ready || now.Revision.Operation == created.Revision.Operation {
		t.Errorf("the revision is %+v, want the second one, ready and of another operation", now.Revision)
	}
	if want := map[string]string{"KEPT": "2", "NEW": "3"}; now.Document.Image != "nginx:1.30" || !maps.Equal(now.Document.Variables, want) {
		t.Errorf("the document is %+v, want nginx:1.30 with %v", now.Document, want)
	}
	if got := web.containersOf(created.ID); got != 2 {
		t.Errorf("the app had %d containers, want the one from before and the new one", got)
	}
	if !web.startsWithMachine(created.ID) {
		t.Error("the app does not start with the machine")
	}
}

// replace asks the API to give the app blog/web a document, starting from a revision
// of an app.
func (tool *tool) replace(from app, document string) *http.Response {
	tool.t.Helper()
	return tool.send(http.MethodPut, "/api/v1/projects/blog/apps/web", "Bearer "+tool.server.token(),
		strings.NewReader(fmt.Sprintf(`{"id":%q,"revision":%d,"document":%s}`, from.ID, from.Revision.Number, document)))
}

func TestAPIReplacesTheWholeDocument(t *testing.T) {
	t.Parallel()
	s, admin, _ := startServerWithMachine(t)
	created := admin.createdApp("blog/web", "--variable", "OLD=1")
	tool := newTool(t, s)

	response := tool.replace(created, `{"image":"nginx:1.29"}`)
	answered := readAll(t, response)
	if response.StatusCode != http.StatusAccepted {
		t.Fatalf("the server answered %s: %s", response.Status, answered)
	}
	waitForSuccess(t, admin, answered)
	if got, want := tool.document("web"), `{"image":"nginx:1.29"}`; got != want {
		t.Errorf("the document is %s, want %s", got, want)
	}
}

func TestChangeFromAnOldRevisionIsRefused(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		meanwhile func(admin *computer)
		revision  int
	}{
		"when someone changed the app": {
			func(admin *computer) { admin.changed("change", "blog/web", "--variable", "A=1") }, 2,
		},
		"when the app was removed and created again": {
			func(admin *computer) {
				admin.changed("remove", "blog/web")
				admin.createdApp("blog/web")
			}, 1,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, admin, _ := startServerWithMachine(t)
			read := admin.createdApp("blog/web")
			test.meanwhile(admin)
			before, start := admin.appNow(), len(admin.auditLog())

			response := newTool(t, s).replace(read, `{"image":"nginx:1.30"}`)
			if response.StatusCode != http.StatusConflict {
				t.Errorf("the server answered %s, want 409", response.Status)
			}
			var refused struct {
				Code    string `json:"code"`
				Current struct {
					ID       string `json:"id"`
					Revision int    `json:"revision"`
				} `json:"current"`
			}
			if err := json.Unmarshal([]byte(readAll(t, response)), &refused); err != nil {
				t.Fatal(err)
			}
			if want := "revision-changed"; refused.Code != want {
				t.Errorf("the code is %q, want %q", refused.Code, want)
			}
			if refused.Current.ID != before.ID || refused.Current.Revision != test.revision {
				t.Errorf("the current revision is %+v, want %d of %s", refused.Current, test.revision, before.ID)
			}
			if now := admin.appNow(); now.Document.Image != before.Document.Image || *now.Revision != *before.Revision {
				t.Errorf("the app is %+v, want %+v", now, before)
			}
			checkEntries(t, admin.auditLog()[start:], []entry{
				{User: "admin", AccessTokenName: "first", Action: "change-app", Target: "blog/web", Result: "denied"},
			})
		})
	}
}
