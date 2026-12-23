package test

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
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
	if now.ID != created.ID {
		t.Errorf("the app has the ID %s, want %s", now.ID, created.ID)
	}
	if now.State != "running" {
		t.Errorf("the app is %s, want running", now.State)
	}
	if now.Revision == nil {
		t.Fatal("there is no revision")
	}
	if now.Revision.Number != 2 {
		t.Errorf("the revision is %d, want 2", now.Revision.Number)
	}
	if !now.Revision.Ready {
		t.Error("the revision is not ready")
	}
	if now.Revision.Operation == created.Revision.Operation {
		t.Errorf("the operation of the revision is %q, want another one than %q", now.Revision.Operation, created.Revision.Operation)
	}
	if now.Document.Image != "nginx:1.30" {
		t.Errorf("the document has the image %s, want nginx:1.30", now.Document.Image)
	}
	if want := map[string]string{"KEPT": "2", "NEW": "3"}; !maps.Equal(now.Document.Variables, want) {
		t.Errorf("the document has the variables %v, want %v", now.Document.Variables, want)
	}
	if got := web.containersOf(created.ID); got != 2 {
		t.Errorf("the app had %d containers, want the one from before and the new one", got)
	}
	if !web.startsWithMachine(created.ID) {
		t.Error("the app does not start with the machine")
	}
}

// replace asks the API to give an app of the project blog a document, starting from a
// revision of it.
func (tool *tool) replace(from app, document string) *http.Response {
	tool.t.Helper()
	tool.http.Timeout = answerLimit // as in createWith
	return tool.send(http.MethodPut, "/api/v1/projects/blog/apps/"+from.Name, "Bearer "+tool.server.token(),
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
			if refused.Current.ID != before.ID {
				t.Errorf("the current revision has the ID %s, want %s", refused.Current.ID, before.ID)
			}
			if refused.Current.Revision != test.revision {
				t.Errorf("the current revision is %d, want %d", refused.Current.Revision, test.revision)
			}
			now := admin.appNow()
			if now.Document.Image != before.Document.Image {
				t.Errorf("the app has the image %s, want %s", now.Document.Image, before.Document.Image)
			}
			if *now.Revision != *before.Revision {
				t.Errorf("the app has the revision %+v, want %+v", *now.Revision, *before.Revision)
			}
			checkEntries(t, admin.auditLog()[start:], []entry{
				{User: "admin", AccessTokenName: "first", Action: "change-app", Target: "blog/web", Result: "denied"},
			})
		})
	}
}

func TestTwoChangesFromTheSameRevisionDoNotOverwriteEachOther(t *testing.T) {
	t.Parallel()
	s, admin, web := startServerWithMachine(t)
	read := admin.createdApp("blog/web")
	tool := newTool(t, s)

	const callers = 8
	answers := make([]string, callers)
	statuses := make([]int, callers)
	var calling sync.WaitGroup
	for i := range callers {
		calling.Go(func() {
			response := tool.replace(read, fmt.Sprintf(`{"image":"nginx:1.29","variables":{"CALLER":"%d"}}`, i))
			statuses[i], answers[i] = response.StatusCode, readAll(t, response)
		})
	}
	calling.Wait()
	accepted := slices.Index(statuses, http.StatusAccepted)
	if accepted < 0 {
		t.Fatalf("the server accepted no change: %v", answers)
	}
	waitForSuccess(t, admin, answers[accepted])
	for i := range callers {
		if i == accepted {
			continue
		}
		// It depends on whether the change that was accepted ended before this one came.
		if statuses[i] != http.StatusConflict {
			t.Errorf("the server answered %d to another change, want %d: %s", statuses[i], http.StatusConflict, answers[i])
		}
		if code := parseFailure(t, answers[i]).Code; code != "operation-running" && code != "revision-changed" {
			t.Errorf("the server answered the code %q to another change, want operation-running or revision-changed", code)
		}
	}
	now := admin.appNow()
	if now.Revision.Number != 2 {
		t.Errorf("the app has the revision %d, want 2", now.Revision.Number)
	}
	if want := strconv.Itoa(accepted); now.Document.Variables["CALLER"] != want {
		t.Errorf("the app has CALLER=%q, want %q", now.Document.Variables["CALLER"], want)
	}
	if got := web.containersOf(read.ID); got != 2 {
		t.Errorf("the app had %d containers, want the one from before and the one of the change", got)
	}
}

func TestRepeatedChangeOfAnAppAnswersTheSameAfterTheNextOne(t *testing.T) {
	t.Parallel()
	s, admin, _ := startServerWithMachine(t)
	read := admin.createdApp("blog/web")
	replace := func(variable string) change {
		return change{"PUT", "/api/v1/projects/blog/apps/web", fmt.Sprintf(`{"id":%q,"revision":1,"document":{"image":"nginx:1.29","variables":{"A":%q}}}`, read.ID, variable)}
	}
	tool, bearer := newTool(t, s), "Bearer "+s.token()
	first := tool.changeWithKey(replace("1"), bearer)
	waitForSuccess(t, admin, first)
	args := []string{"--variable", "A=2", "--request-key", "key-2"}
	command := admin.change("change", "blog/web", args...)
	admin.changed("change", "blog/web", "--variable", "A=3")

	if again := tool.changeWithKey(replace("1"), bearer); again != first {
		t.Errorf("the second time, the server answered\n%s\nwant\n%s", again, first)
	}
	status, answer := tool.sendWithKey(replace("4"), bearer, "key-1")
	checkRefused(t, status, answer, http.StatusUnprocessableEntity, "request-key-reused")
	again := admin.change("change", "blog/web", args...)
	want := "Changed the app blog/web on web to the revision 3, and it is running\n"
	if command.stdout != want {
		t.Errorf("app change printed %q, want %q", command.stdout, want)
	}
	if again.exitCode != 0 {
		t.Errorf("app change exited with %d: %s", again.exitCode, again.stderr)
	}
	if again.stdout != want {
		t.Errorf("app change printed %q, want %q", again.stdout, want)
	}
	now := admin.appNow()
	if now.Revision.Number != 4 {
		t.Errorf("the app has the revision %d, want 4", now.Revision.Number)
	}
	if now.Document.Variables["A"] != "3" {
		t.Errorf("the app has A=%q, want 3", now.Document.Variables["A"])
	}
}

// checkFailure checks how a command that changed an app says in JSON that the change
// did not work.
func checkFailure(t *testing.T, r result, code string, says ...string) failure {
	t.Helper()
	if r.exitCode != exitNotDone {
		t.Errorf("app change exited with %d, want %d", r.exitCode, exitNotDone)
	}
	refused := parseFailure(t, r.stderr)
	if refused.Code != code {
		t.Errorf("the code is %q, want %q", refused.Code, code)
	}
	for _, want := range says {
		if !strings.Contains(refused.Error, want) {
			t.Errorf("printed %q, want it to say %q", refused.Error, want)
		}
	}
	return refused
}

func TestChangeThatDoesNotWorkGoesBack(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	before := admin.createdApp("blog/web", "--variable", "A=1")
	unit, start := web.unitOfApp(before.ID), len(admin.auditLog())
	web.failsToRunAppsWith("BAD=1")

	r := admin.change("change", "blog/web", "--image", "nginx:1.30", "--variable", "BAD=1", "--json")
	refused := checkFailure(t, r, "undone",
		"the app blog/web did not become ready, so Nori went back to the revision that it had, and it runs",
		saysWhatGoesBack, "It ended by itself once, with the exit code 3")
	undone := admin.operation(refused.Operation)
	if undone.Result != "undone" {
		t.Errorf("the operation has %s (%s), want undone", undone.Result, undone.Reason)
	}
	if undone.Made != 0 {
		t.Errorf("the operation made the revision %d, want none", undone.Made)
	}
	now := admin.appNow()
	if now.State != "running" {
		t.Errorf("the app is %s, want running", now.State)
	}
	if *now.Revision != *before.Revision {
		t.Errorf("the app has the revision %+v, want %+v", *now.Revision, *before.Revision)
	}
	if now.Image != before.Image {
		t.Errorf("the app has the image %s, want %s", now.Image, before.Image)
	}
	if now.Document.Image != "nginx:1.29" {
		t.Errorf("the document has the image %s, want nginx:1.29", now.Document.Image)
	}
	if want := map[string]string{"A": "1"}; !maps.Equal(now.Document.Variables, want) {
		t.Errorf("the document has the variables %v, want %v", now.Document.Variables, want)
	}
	if got := web.unitOfApp(before.ID); got != unit {
		t.Errorf("the machine has the unit\n%s\nwant\n%s", got, unit)
	}
	if got := web.containersOf(before.ID); got != 3 {
		t.Errorf("the app had %d containers, want the first one, the new one and one more", got)
	}
	checkEntries(t, admin.auditLog()[start:], []entry{
		{User: "admin", AccessTokenName: "first", Action: "change-app", Target: "blog/web", Operation: refused.Operation, Result: "accepted"},
		{User: "admin", AccessTokenName: "first", Action: "change-app", Target: "blog/web", Operation: refused.Operation, Result: "undone"},
	})

	// The next change that stays makes the revision 2, because this one made none.
	admin.changed("change", "blog/web", "--variable", "A=2")
	if number := admin.appNow().Revision.Number; number != 2 {
		t.Errorf("the next revision is %d, want 2", number)
	}
}

func TestChangeThatCannotGoBackFails(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	before := admin.createdApp("blog/web")
	unit := web.unitOfApp(before.ID)
	web.failsToRunApps()

	r := admin.change("change", "blog/web", "--variable", "A=1", "--json")
	refused := checkFailure(t, r, "failed",
		"the app blog/web did not become ready, and the revision that it had did not either after Nori went back to it",
		"Its machine goes on starting it", saysWhatGoesBack)
	failed := admin.operation(refused.Operation)
	if failed.Result != "failed" {
		t.Errorf("the operation has %s (%s), want failed", failed.Result, failed.Reason)
	}
	if failed.Made != 0 {
		t.Errorf("the operation made the revision %d, want none", failed.Made)
	}
	if failed.Unrestored {
		t.Error("the operation says that the app does not have back what it had")
	}
	now := admin.appNow()
	if now.State != "restarting" {
		t.Errorf("the app is %s, want restarting", now.State)
	}
	if *now.Revision != *before.Revision {
		t.Errorf("the app has the revision %+v, want %+v", *now.Revision, *before.Revision)
	}
	if len(now.Document.Variables) != 0 {
		t.Errorf("the app has the variables %v, want none", now.Document.Variables)
	}
	if got := web.unitOfApp(before.ID); got != unit {
		t.Errorf("the machine has the unit\n%s\nwant\n%s", got, unit)
	}
}

func TestChangeThatNeverRanSaysThatTheAppHasWhatItHad(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		breaks func(web *computer)
		stops  bool
		state  string
	}{
		"because its unit cannot be written":        {func(web *computer) { web.keepsUnitsAsTheyAre() }, false, "running"},
		"because systemd does not read it":          {func(web *computer) { web.makesSystemd("reloads-fail") }, false, "running"},
		"because systemd does not read it, stopped": {func(web *computer) { web.makesSystemd("reloads-fail") }, true, "stopped"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin, web := startServerWithMachine(t)
			before := admin.createdApp("blog/web")
			if test.stops {
				admin.changed("stop", "blog/web")
			}
			test.breaks(web)

			refused := checkFailure(t, admin.change("change", "blog/web", "--variable", "A=1", "--json"), "failed")
			if want := "the app blog/web was not changed, and has the configuration and the image that it had: "; !strings.HasPrefix(refused.Error, want) {
				t.Errorf("printed %q, want it to begin with %q", refused.Error, want)
			}
			if admin.operation(refused.Operation).Unrestored {
				t.Error("the operation says that the app does not have back what it had")
			}
			now := admin.appNow()
			if now.State != test.state {
				t.Errorf("the app is %s, want %s", now.State, test.state)
			}
			if *now.Revision != *before.Revision {
				t.Errorf("the app has the revision %+v, want %+v", *now.Revision, *before.Revision)
			}
			if len(now.Drift) != 0 {
				t.Errorf("the app has the drift %+v, want none", now.Drift)
			}
			if got := web.containersOf(before.ID); got != 1 {
				t.Errorf("the app had %d containers, want the one from before", got)
			}
		})
	}
}

func TestStoppedAppStaysStoppedThroughAChange(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	created := admin.createdApp("blog/web")
	admin.changed("stop", "blog/web")

	r := admin.change("change", "blog/web", "--image", "nginx:1.30", "--variable", "A=1")
	if r.exitCode != 0 {
		t.Fatalf("app change exited with %d: %s", r.exitCode, r.stderr)
	}
	if want := "Changed the app blog/web on web to the revision 2. It is stopped, so nobody tried that revision yet\n"; r.stdout != want {
		t.Errorf("app change printed %q, want %q", r.stdout, want)
	}
	now := admin.appNow()
	if now.State != "stopped" {
		t.Errorf("the app is %s, want stopped", now.State)
	}
	if now.Document.Image != "nginx:1.30" {
		t.Errorf("the app has the image %s, want nginx:1.30", now.Document.Image)
	}
	if now.Revision.Number != 2 {
		t.Errorf("the revision is %d, want 2", now.Revision.Number)
	}
	if now.Revision.Tried {
		t.Error("someone tried the revision")
	}
	if now.Revision.Ready {
		t.Error("the revision is ready")
	}
	if text := admin.nori("", "app", "show", "blog/web").stdout; !strings.Contains(text, "Revision: 2 (not tried yet)\n") {
		t.Errorf("app show printed %q, want it to say that nobody tried the revision", text)
	}
	if got := web.containersOf(created.ID); got != 1 {
		t.Errorf("the app had %d containers, want only the first one", got)
	}
	if web.startsWithMachine(created.ID) {
		t.Error("the app starts with the machine")
	}

	admin.changed("start", "blog/web")
	shown := admin.appNow()
	if shown.State != "running" {
		t.Errorf("the app that was started is %s, want running", shown.State)
	}
	if !shown.Revision.Tried {
		t.Error("nobody tried the revision of the app that was started")
	}
	if !shown.Revision.Ready {
		t.Error("the revision of the app that was started is not ready")
	}
	if unit := web.unitOfApp(created.ID); !strings.Contains(unit, `"A=1"`) {
		t.Errorf("the app was started with the unit\n%s\nwant the one of the new revision", unit)
	}
}

func TestAppWhoseFirstRevisionFailedStartsWithTheNextOne(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	web.failsToRunAppsWith("BAD=1")
	if r := admin.createApp("blog/web", "--image", "nginx:1.29", "--variable", "BAD=1"); r.exitCode != exitNotDone {
		t.Fatalf("app create exited with %d, want %d", r.exitCode, exitNotDone)
	}

	admin.changed("change", "blog/web", "--remove-variable", "BAD")
	now := admin.appNow()
	if now.State != "running" {
		t.Errorf("the app is %s, want running", now.State)
	}
	if now.Revision.Number != 2 {
		t.Errorf("the app has the revision %d, want 2", now.Revision.Number)
	}
	if !now.Revision.Ready {
		t.Error("the revision of the app is not ready")
	}
	if !web.startsWithMachine(now.ID) {
		t.Error("the app does not start with the machine")
	}
}

func TestChangeThatFailsBeforeItStopsTheAppLeavesItAsItWas(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		breaks func(web *computer)
		reason string
	}{
		"because the image does not exist": {
			func(web *computer) { web.pullsWith("echo 'Error: manifest unknown' >&2; exit 125") }, "the image docker.io/library/nginx:1.30 does not exist",
		},
		"because the image is for another architecture": {
			func(web *computer) { web.downloadsVersion(digestOfImage, "riscv64") }, "has no version for " + runtime.GOARCH,
		},
		"because Podman does not keep a variable": {
			func(web *computer) { web.keepsSecretsWith("echo 'Error: no space left on device' >&2; exit 125") }, "cannot keep the variable A",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin, web := startServerWithMachine(t)
			before := admin.createdApp("blog/web", "--variable", "A=x\uffff")
			traces, unit := web.traces(), web.unitOfApp(before.ID)
			test.breaks(web)

			r := admin.change("change", "blog/web", "--image", "nginx:1.30", "--variable", "A=y\uffff", "--json")
			refused := checkFailure(t, r, "failed", "the app blog/web was not changed, and is as it was", test.reason)
			if steps := admin.operation(refused.Operation).steps(); !slices.Equal(steps, []string{"downloading"}) {
				t.Errorf("the operation began %v, want only downloading", steps)
			}
			if got := web.containersOf(before.ID); got != 1 {
				t.Errorf("the app had %d containers, want the one from before", got)
			}
			if got := web.traces(); !slices.Equal(got, traces) {
				t.Errorf("the machine has %v, want %v", got, traces)
			}
			if got := web.unitOfApp(before.ID); got != unit {
				t.Errorf("the machine has the unit\n%s\nwant\n%s", got, unit)
			}
			now := admin.appNow()
			if now.State != "running" {
				t.Errorf("the app is %s, want running", now.State)
			}
			if now.Image != before.Image {
				t.Errorf("the app has the image %s, want %s", now.Image, before.Image)
			}
			if *now.Revision != *before.Revision {
				t.Errorf("the app has the revision %+v, want %+v", *now.Revision, *before.Revision)
			}
		})
	}
}

func TestDocumentThatIsNotValidChangesNothing(t *testing.T) { //nolint:tparallel // as below
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	before := admin.createdApp("blog/web")
	start := len(admin.auditLog())
	for name, arguments := range map[string][]string{ //nolint:paralleltest // the cases share a server
		"with an image that is no image": {"--image", "NGINX"},
		"with a variable without a name": {"--variable", "=x"},
	} {
		t.Run(name, func(t *testing.T) {
			admin := admin.in(t)
			if refused := parseFailure(t, admin.change("change", "blog/web", append(arguments, "--json")...).stderr); refused.Code != "invalid-request" {
				t.Errorf("the code is %q, want invalid-request: %s", refused.Code, refused.Error)
			}
		})
	}
	r := admin.change("change", "blog/web", "--remove-variable", "A", "--json")
	failed := parseFailure(t, r.stderr)
	if failed.Code != "invalid-command" {
		t.Errorf("removing a variable that is not there printed the code %q, want invalid-command", failed.Code)
	}
	if want := "--remove-variable names a variable that the app does not have"; !strings.Contains(failed.Error, want) {
		t.Errorf("removing a variable that is not there printed the error %q, want it to say %q", failed.Error, want)
	}
	if got := web.containersOf(before.ID); got != 1 {
		t.Errorf("the app had %d containers, want the one from before", got)
	}
	checkEntries(t, admin.auditLog()[start:], nil)
}

func TestAppKeepsTheExactVersionOfItsImage(t *testing.T) { //nolint:tparallel // as below
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	const moved = "sha256:bb0fa572d0630601cc88d8f42cd617c4703cef2448bef4a1dbfdcd7c64c39e8a"
	before := admin.createdApp("blog/web")
	web.downloadsVersion(moved, runtime.GOARCH)

	for _, arguments := range [][]string{ //nolint:paralleltest // each step begins where the one before ended
		{"--variable", "A=1"},
		{"--variable", "A=2", "--image", "docker.io/library/nginx:1.29"}, // the same image, with its whole name
	} {
		t.Run(strings.Join(arguments, " "), func(t *testing.T) {
			admin := admin.in(t)
			web := web.in(t)
			admin.changed("change", "blog/web", arguments...)
			if now := admin.appNow(); now.Image != before.Image {
				t.Errorf("the app has %s, want the version from before, %s", now.Image, before.Image)
			}
			if unit := web.unitOfApp(before.ID); !strings.Contains(unit, "\nImage="+before.Image+"\n") {
				t.Errorf("the machine has the unit\n%s\nwant the image %s", unit, before.Image)
			}
		})
	}
	// The registry says each time whether the project can still have it.
	if got, want := web.downloaded()[1:], []string{before.Image, before.Image}; !slices.Equal(got, want) {
		t.Errorf("Podman downloaded %v, want %v", got, want)
	}

	admin.changed("change", "blog/web", "--image", "nginx")
	if now, want := admin.appNow(), "docker.io/library/nginx@"+moved; now.Image != want {
		t.Errorf("after another image, the app has %s, want %s", now.Image, want)
	}
}

func TestSameDocumentAgainChangesNothing(t *testing.T) {
	t.Parallel()
	s, admin, web := startServerWithMachine(t)
	before := admin.createdApp("blog/web", "--variable", "A=1")
	tool, start := newTool(t, s), len(admin.auditLog())

	response := tool.replace(before, tool.document("web"))
	if response.StatusCode != http.StatusAccepted {
		t.Errorf("the server answered %s, want 202", response.Status)
	}
	var answered appOperation
	if err := json.Unmarshal([]byte(readAll(t, response)), &answered); err != nil {
		t.Fatal(err)
	}
	if answered.Result != "succeeded" {
		t.Errorf("the operation has %s (%s), want succeeded", answered.Result, answered.Reason)
	}
	if len(answered.Steps) != 0 {
		t.Errorf("the operation has the steps %+v, want none", answered.Steps)
	}
	if answered.Made != 0 {
		t.Errorf("the operation made the revision %d, want none", answered.Made)
	}
	if answered.EndedAt == "" {
		t.Error("the operation did not end")
	}
	r := admin.change("change", "blog/web", "--image", "nginx:1.29", "--variable", "A=1")
	if r.exitCode != 0 {
		t.Errorf("app change exited with %d: %s", r.exitCode, r.stderr)
	}
	if want := "The app blog/web is like that already, so nothing changed\n"; r.stdout != want {
		t.Errorf("app change printed %q, want %q", r.stdout, want)
	}

	now := admin.appNow()
	if *now.Revision != *before.Revision {
		t.Errorf("the app has the revision %+v, want %+v", *now.Revision, *before.Revision)
	}
	if now.State != "running" {
		t.Errorf("the app is %s, want running", now.State)
	}
	if got := web.containersOf(before.ID); got != 1 {
		t.Errorf("the app had %d containers, want the one from before", got)
	}
	if got := web.downloads(); got != 1 {
		t.Errorf("Podman was asked for %d images, want the one of the creation", got)
	}
	var results []string
	for _, e := range admin.auditLog()[start:] {
		results = append(results, e.Action+" "+e.Result)
	}
	if want := []string{"change-app succeeded", "change-app succeeded"}; !slices.Equal(results, want) {
		t.Errorf("the audit log has %v, want %v", results, want)
	}
}

func TestEveryChangeAsksTheRegistryWhetherTheProjectCanHaveTheImage(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	web.hasPrivateImages("ghcr.io", "octocat", registryPassword)
	admin.addRegistryCredential("blog", "ghcr.io", "octocat", registryPassword)
	if r := admin.createApp("blog/web", "--image", "ghcr.io/owner/site:2"); r.exitCode != 0 {
		t.Fatalf("app create exited with %d: %s", r.exitCode, r.stderr)
	}
	admin.changed("change", "blog/web", "--variable", "A=1")

	if r := admin.nori("", "registry", "remove", "blog", "ghcr.io"); r.exitCode != 0 {
		t.Fatalf("registry remove exited with %d: %s", r.exitCode, r.stderr)
	}
	before := admin.appNow()
	r := admin.change("change", "blog/web", "--variable", "A=2", "--json")
	checkFailure(t, r, "failed", "the app blog/web was not changed, and is as it was", "the project blog has no credential for ghcr.io")
	if got := web.containersOf(before.ID); got != 2 {
		t.Errorf("the app had %d containers, want 2: the first one and the one of the first change", got)
	}
	now := admin.appNow()
	if now.State != "running" {
		t.Errorf("the app is %s, want running", now.State)
	}
	if *now.Revision != *before.Revision {
		t.Errorf("the app has the revision %+v, want %+v", *now.Revision, *before.Revision)
	}
}
