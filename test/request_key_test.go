package test

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	// requestKeyHeader is where a request has its key.
	requestKeyHeader = "Request-Key"
	// requestIntentHeader is where a request has what stands for what was wanted.
	requestIntentHeader = "Request-Intent"
)

// change is a request that changes something.
type change struct{ method, path, body string }

// changes makes a request for each operation of the API that changes something, on
// a server with the machine web, which is online, and the project blog. A new
// operation needs a line here.
var changes = map[string]func(t *testing.T, admin, web *computer) change{
	"post /api/v1/projects": func(*testing.T, *computer, *computer) change {
		return change{"POST", "/api/v1/projects", `{"name":"shop"}`}
	},
	"post /api/v1/imports": func(_ *testing.T, admin, _ *computer) change {
		// The mark is of exactly what the command sends.
		const file = "services: {web: {image: nginx}}"
		mark := admin.planOf(admin.writeCompose(file, nil), "--project", "umami").Mark
		return change{"POST", "/api/v1/imports", `{"file":"` + file + `","folder":"umami","choices":{"project":"umami"},"beside":[{"path":".env","kind":"nothing"}],"plan":"` + mark + `"}`}
	},
	"delete /api/v1/projects/{project}": func(_ *testing.T, admin, _ *computer) change {
		admin.createdApp("blog/web")
		return admin.removesProject()
	},
	"post /api/v1/projects/{project}/apps": func(*testing.T, *computer, *computer) change {
		return change{"POST", "/api/v1/projects/blog/apps", `{"name":"web","document":{"image":"nginx","ports":[{"container":80}]}}`}
	},
	"post /api/v1/projects/{project}/apps/{app}/start":   changeOfApp("start"),
	"post /api/v1/projects/{project}/apps/{app}/stop":    changeOfApp("stop"),
	"post /api/v1/projects/{project}/apps/{app}/restart": changeOfApp("restart"),
	"post /api/v1/projects/{project}/apps/{app}/run": func(_ *testing.T, admin, _ *computer) change {
		admin.createdApp("blog/migrate", "--job")
		return change{"POST", "/api/v1/projects/blog/apps/migrate/run", ""}
	},
	"post /api/v1/projects/{project}/apps/{app}/apply": changeOfApp("apply"),
	"post /api/v1/projects/{project}/apps/{app}/go-back": func(_ *testing.T, admin, _ *computer) change {
		created := admin.createdApp("blog/web")
		admin.changed("change", "blog/web", "--port", "80")
		return change{"POST", "/api/v1/projects/blog/apps/web/go-back", `{"id":"` + created.ID + `","revision":2,"back_to":1}`}
	},
	"post /api/v1/projects/{project}/apps/{app}/update-image": func(_ *testing.T, admin, web *computer) change {
		created := admin.createdApp("blog/web")
		web.downloadsVersion(version2, runtime.GOARCH)
		return change{"POST", "/api/v1/projects/blog/apps/web/update-image", `{"id":"` + created.ID + `","revision":1}`}
	},
	"delete /api/v1/projects/{project}/apps/{app}": func(_ *testing.T, admin, _ *computer) change {
		return change{"DELETE", "/api/v1/projects/blog/apps/web?revision=1&id=" + admin.createdApp("blog/web").ID, ""}
	},
	"put /api/v1/projects/{project}/apps/{app}": func(_ *testing.T, admin, _ *computer) change {
		created := admin.createdApp("blog/web")
		return change{"PUT", "/api/v1/projects/blog/apps/web", `{"id":"` + created.ID + `","revision":1,"document":{"image":"nginx:1.30","ports":[{"container":80}]}}`}
	},
	"delete /api/v1/projects/{project}/volumes/{volume}": func(_ *testing.T, admin, _ *computer) change {
		return change{"DELETE", "/api/v1/projects/blog/volumes/data?id=" + admin.leavesVolume(), ""}
	},
	"post /api/v1/projects/{project}/registry-credentials": func(*testing.T, *computer, *computer) change {
		return change{"POST", "/api/v1/projects/blog/registry-credentials", `{"registry":"ghcr.io","user":"octocat","password":"new"}`}
	},
	"put /api/v1/projects/{project}/registry-credentials/{registry}": func(_ *testing.T, admin, _ *computer) change {
		admin.addRegistryCredential("blog", "ghcr.io", "octocat", "old")
		return change{"PUT", "/api/v1/projects/blog/registry-credentials/ghcr.io", `{"password":"new"}`}
	},
	"delete /api/v1/projects/{project}/registry-credentials/{registry}": func(_ *testing.T, admin, _ *computer) change {
		admin.addRegistryCredential("blog", "ghcr.io", "octocat", registryPassword)
		return change{"DELETE", "/api/v1/projects/blog/registry-credentials/ghcr.io", ""}
	},
	"post /api/v1/projects/{project}/secrets": func(*testing.T, *computer, *computer) change {
		return change{"POST", "/api/v1/projects/blog/secrets", `{"name":"PASSWORD","generate":true,"show":true}`}
	},
	"post /api/v1/projects/{project}/secrets/{secret}/replace": func(_ *testing.T, admin, _ *computer) change {
		admin.createSecret("blog/PASSWORD", secretValue)
		admin.createdApp("blog/web", "-e", "A="+asSecret("PASSWORD"))
		return change{"POST", "/api/v1/projects/blog/secrets/PASSWORD/replace", `{"seen":"` + admin.seenUses() + `","generate":true,"show":true}`}
	},
	"delete /api/v1/projects/{project}/secrets/{secret}": func(_ *testing.T, admin, _ *computer) change {
		admin.createSecret("blog/PASSWORD", secretValue)
		return change{"DELETE", "/api/v1/projects/blog/secrets/PASSWORD?id=" + admin.secrets("blog")[0].ID, ""}
	},
	"post /api/v1/operations/{operation}/cancel": func(t *testing.T, admin, web *computer) change {
		t.Helper()
		web.holdsDownloads()
		started := admin.startsApp()
		admin.waitForStep(started.ID, "downloading")
		return change{"POST", "/api/v1/operations/" + started.ID + "/cancel", ""}
	},
	"post /api/v1/access-tokens": func(*testing.T, *computer, *computer) change {
		return change{"POST", "/api/v1/access-tokens", `{"name":"mine","permission":"read","scope":{"kind":"installation"}}`}
	},
	"delete /api/v1/access-tokens/{name}": func(_ *testing.T, admin, _ *computer) change {
		admin.createToken("mine", "read")
		return change{"DELETE", "/api/v1/access-tokens/mine", ""}
	},
	"post /api/v1/join-tokens": func(*testing.T, *computer, *computer) change {
		return change{"POST", "/api/v1/join-tokens", ""}
	},
	"delete /api/v1/machines/{name}": func(*testing.T, *computer, *computer) change {
		return change{"DELETE", "/api/v1/machines/web", ""}
	},
	"post /api/v1/machines/{name}/forget": func(_ *testing.T, admin, _ *computer) change {
		admin.createdApp("blog/web")
		return change{"POST", "/api/v1/machines/web/forget", admin.forgetsMachine()}
	},
	"post /api/v1/machines/{name}/accept": func(t *testing.T, admin, _ *computer) change {
		t.Helper()
		newMachine(t, "5.4.2").refuseRestoredAs(admin, "db")
		for _, machine := range admin.machines() {
			if machine.Refusal != nil {
				return change{"POST", "/api/v1/machines/db/accept", `{"refusal":"` + machine.Refusal.ID + `"}`}
			}
		}
		t.Fatal("the server refused no agent")
		return change{}
	},
}

// changeOfApp asks for an operation on the app blog/web.
func changeOfApp(action string) func(*testing.T, *computer, *computer) change {
	return func(_ *testing.T, admin, _ *computer) change {
		admin.createdApp("blog/web")
		return change{"POST", "/api/v1/projects/blog/apps/web/" + action, ""}
	}
}

// changesWithoutKey are the ones that take no key, with the reason.
var changesWithoutKey = map[string]string{
	"post /api/v1/import-plans": "it changes nothing, and is a post only because it takes files",
	"post /api/v1/join":         "a key belongs to an access token, and a machine joins with a join token, which works once",
}

func TestEveryRequestThatChangesSomethingTakesAKey(t *testing.T) {
	t.Parallel()
	s := newComputer(t).startServer()

	known := maps.Clone(changes)
	for path, operations := range newTool(t, s).openAPIDocument("Bearer " + s.token()).Paths {
		for method, operation := range operations {
			name := method + " " + path
			if method == "get" || changesWithoutKey[name] != "" {
				continue
			}
			if _, found := known[name]; !found {
				t.Errorf("nobody makes the request %s: add it to changes", name)
			}
			delete(known, name)
			if !slices.ContainsFunc(operation.Parameters, func(p parameter) bool { return p.In == "header" && p.Name == requestKeyHeader }) {
				t.Errorf("the API does not say that %s takes a key", name)
			}
		}
	}
	if len(known) != 0 {
		t.Errorf("the API does not have %v", slices.Sorted(maps.Keys(known)))
	}
}

// sendWithKey makes a request with a key.
func (tool *tool) sendWithKey(c change, authorization, key string) (status int, body string) {
	tool.t.Helper()
	response := tool.sendWith(http.Header{requestKeyHeader: {key}}, c.method, c.path, authorization, strings.NewReader(c.body))
	return response.StatusCode, readAll(tool.t, response)
}

// shownOnce takes what only the first answer to a request has.
var shownOnce = regexp.MustCompile(`,?"(access_token|join_token|value)":"[^"]*",?`)

func TestRepeatedRequestGivesTheSameAnswerAndChangesNothing(t *testing.T) {
	t.Parallel()
	for name, prepare := range changes {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, admin, web := startServerWithMachine(t)
			request, bearer := prepare(t, admin, web), "Bearer "+s.token()
			start := len(admin.auditLog())

			status, first := newTool(t, s).sendWithKey(request, bearer, "key-1")
			if status >= 300 {
				t.Fatalf("the server answered %d: %s", status, first)
			}
			document := newTool(t, s).openAPIDocument(bearer)
			document.checkDescribed(t, name, status, first)
			againStatus, again := newTool(t, s).sendWithKey(request, bearer, "key-1")
			if againStatus != status {
				t.Errorf("the second time, the server answered %d, and %d the first time: %s", againStatus, status, again)
			}
			if want := withoutShownOnce(first); again != want {
				t.Errorf("the second time, the server answered\n%s\nwant\n%s", again, want)
			}
			if token := tokenPattern.FindString(again); token != "" {
				t.Errorf("the second time, the server answered a token again: %s", again)
			}
			made := 0
			for _, entry := range admin.auditLog()[start:] {
				if entry.Result == "success" || entry.Result == "accepted" {
					made++
				}
			}
			if made != 1 {
				t.Errorf("the audit log has %d changes, want 1", made)
			}
			admin.waitForEndOf(first)
		})
	}
}

// Whoever lost an answer can lose the machine too, and still learns what the request did.
func TestRequestAboutAnAppIsRepeatedWhileItsMachineIsAway(t *testing.T) {
	t.Parallel()
	for name, prepare := range changes {
		if !strings.Contains(name, "/apps") {
			continue
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, admin := startServerAndSignIn(t)
			web := newMachine(t, "5.4.2")
			agent := web.join(admin, "web")
			admin.createProject("blog")
			request, bearer := prepare(t, admin, web), "Bearer "+s.token()
			first := newTool(t, s).changeWithKey(request, bearer)
			admin.waitForEndOf(first)
			kill(agent.cmd)
			<-agent.exited
			admin.waitForMachine("web", false)

			if again := newTool(t, s).changeWithKey(request, bearer); again != first {
				t.Errorf("without the machine, the server answered\n%s\nwant\n%s", again, first)
			}
		})
	}
}

// Whoever repeats a request asks what it did, and not how the app is now.
func TestRepeatedRequestForTheSameDocumentTellsTheDriftOfThen(t *testing.T) {
	t.Parallel()
	s, admin, web := startServerWithMachine(t)
	created := admin.createdApp("blog/web")
	web.editsUnit(created.ID, "RestartSec=1", "RestartSec=9")
	request := change{"PUT", "/api/v1/projects/blog/apps/web", `{"id":"` + created.ID + `","revision":1,"document":{"image":"nginx:1.29"}}`}
	first := newTool(t, s).changeWithKey(request, "Bearer "+s.token())
	var answered appOperation
	if err := json.Unmarshal([]byte(first), &answered); err != nil {
		t.Fatal(err)
	}
	if got, want := kindsOf(answered.Drift), []string{"unit-changed"}; !slices.Equal(got, want) {
		t.Fatalf("the answer has the drift %v, want %v", got, want)
	}

	admin.changed("apply", "blog/web")
	if again := newTool(t, s).changeWithKey(request, "Bearer "+s.token()); again != first {
		t.Errorf("the second time, the server answered\n%s\nwant\n%s", again, first)
	}
}

// waitForEndOf waits until the operation in an answer ends, if it has one. Otherwise, what
// its machine still does would outlive the test.
func (c *computer) waitForEndOf(answer string) {
	c.t.Helper()
	var started appOperation
	if err := json.Unmarshal([]byte(answer), &started); err != nil || started.Result == "" {
		return
	}
	waitUntil(c.t, "the operation ends", func() bool { return c.operation(started.ID).EndedAt != "" })
}

func withoutShownOnce(answer string) string { return shownOnce.ReplaceAllString(answer, "") }

func TestKeyIsRefusedToAnotherRequest(t *testing.T) {
	t.Parallel()
	for name, prepare := range changes {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, admin, web := startServerWithMachine(t)
			request, bearer := prepare(t, admin, web), "Bearer "+s.token()
			status, first := newTool(t, s).sendWithKey(request, bearer, "key-1")
			if status >= 300 {
				t.Fatalf("the server answered %d: %s", status, first)
			}

			other := change{"POST", "/api/v1/projects", `{"name":"another"}`}
			status, answer := newTool(t, s).sendWithKey(other, bearer, "key-1")
			if status != http.StatusUnprocessableEntity {
				t.Errorf("the server answered %d, want 422", status)
			}
			if got, want := parseFailure(t, answer).Code, "request-key-reused"; got != want {
				t.Errorf("the code is %q, want %q", got, want)
			}
			if strings.Contains(answer, "another") {
				t.Errorf("the answer repeats what was asked: %s", answer)
			}
			if slices.ContainsFunc(admin.projects(), func(p project) bool { return p.Name == "another" }) {
				t.Error("the project was created")
			}
			admin.waitForEndOf(first)
		})
	}
}

// changeWithKey makes a change that the server accepts, with the key key-1.
func (tool *tool) changeWithKey(c change, authorization string) (answer string) {
	tool.t.Helper()
	status, answer := tool.sendWithKey(c, authorization, "key-1")
	if status >= 300 {
		tool.t.Fatalf("the server answered %d: %s", status, answer)
	}
	return answer
}

// checkRefused checks the status and the code of a refusal.
func checkRefused(t *testing.T, status int, answer string, wantStatus int, wantCode string) {
	t.Helper()
	if status != wantStatus {
		t.Errorf("the server answered %d, want %d: %s", status, wantStatus, answer)
	}
	if got := parseFailure(t, answer).Code; got != wantCode {
		t.Errorf("the code is %q, want %q", got, wantCode)
	}
}

func newProjectNamed(name string) change {
	return change{"POST", "/api/v1/projects", `{"name":"` + name + `"}`}
}

func TestKeyBelongsToItsAccessToken(t *testing.T) {
	t.Parallel()
	s, admin := startServerAndSignIn(t)
	tool := newTool(t, s)
	tool.changeWithKey(newProjectNamed("blog"), "Bearer "+s.token())

	other := "Bearer " + admin.createToken("other", "admin")
	tool.changeWithKey(newProjectNamed("shop"), other)
	status, answer := tool.sendWithKey(newProjectNamed("blog"), other, "key-2")
	checkRefused(t, status, answer, http.StatusConflict, "project-name-taken")
}

func TestPermissionIsCheckedBeforeARequestIsRepeated(t *testing.T) {
	t.Parallel()
	s, admin := startServerAndSignIn(t)
	tool := newTool(t, s)
	leaked := "Bearer " + admin.createToken("leaked", "admin")
	tool.changeWithKey(newProjectNamed("blog"), leaked)
	if r := admin.nori("", "token", "revoke", "leaked"); r.exitCode != 0 {
		t.Fatalf("token revoke exited with %d: %s", r.exitCode, r.stderr)
	}

	status, answer := tool.sendWithKey(newProjectNamed("blog"), leaked, "key-1")
	checkRefused(t, status, answer, http.StatusUnauthorized, "unauthenticated")
}

func TestRequestThatWasRefusedDoesNotUseItsKey(t *testing.T) {
	t.Parallel()
	s, admin := startServerAndSignIn(t)
	tool, bearer := newTool(t, s), "Bearer "+s.token()
	admin.createToken("mine", "read")
	again := change{"POST", "/api/v1/access-tokens", `{"name":"mine","permission":"read","scope":{"kind":"installation"}}`}
	status, answer := tool.sendWithKey(again, bearer, "key-1")
	checkRefused(t, status, answer, http.StatusConflict, "access-token-name-taken")
	if r := admin.nori("", "token", "revoke", "mine"); r.exitCode != 0 {
		t.Fatalf("token revoke exited with %d: %s", r.exitCode, r.stderr)
	}

	if answer := tool.changeWithKey(again, bearer); !tokenPattern.MatchString(answer) {
		t.Errorf("the server created the access token and did not answer it: %s", answer)
	}
}

func TestSameRequestTwiceAtOnceIsDoneOnce(t *testing.T) {
	t.Parallel()
	s, admin := startServerAndSignIn(t)
	tool, bearer := newTool(t, s), "Bearer "+s.token()
	const times = 8
	answers := make([]string, times)
	var requests sync.WaitGroup
	for i := range answers {
		requests.Go(func() {
			status, answer := tool.sendWithKey(newProjectNamed("blog"), bearer, "key-1")
			if status != http.StatusCreated {
				t.Errorf("the server answered %d, want 201: %s", status, answer)
			}
			answers[i] = answer
		})
	}
	requests.Wait()

	if different := slices.Compact(answers); len(different) != 1 {
		t.Errorf("the server gave different answers: %v", different)
	}
	if created := admin.projects(); len(created) != 1 {
		t.Errorf("the projects are %+v, want one", created)
	}
}

func TestKeyThatTheServerWouldNotKeepIsRefused(t *testing.T) {
	t.Parallel()
	s, admin := startServerAndSignIn(t)
	tool, bearer := newTool(t, s), "Bearer "+s.token()
	long := strings.Repeat("k", 65)
	for name, headers := range map[string]http.Header{
		"empty":                {requestKeyHeader: {""}},
		"too long":             {requestKeyHeader: {long}},
		"with a space":         {requestKeyHeader: {"my key"}},
		"like a path":          {requestKeyHeader: {".."}},
		"twice":                {requestKeyHeader: {"key-1", "key-2"}},
		"an intent without it": {requestIntentHeader: {"a"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			response := tool.sendWith(headers, "POST", "/api/v1/projects", bearer, strings.NewReader(`{"name":"blog"}`))
			answer := readAll(t, response)
			checkRefused(t, response.StatusCode, answer, http.StatusUnprocessableEntity, "invalid-request")
			for _, values := range headers {
				if len(values[0]) > 1 && strings.Contains(answer, values[0]) {
					t.Errorf("the answer repeats the key: %s", answer)
				}
			}
			if created := admin.projects(); len(created) != 0 {
				t.Errorf("the server created %+v", created)
			}
		})
	}
}

func TestKeyIsForgottenAfterSevenDays(t *testing.T) {
	t.Parallel()
	const day = 24 * 60 * 60
	for name, test := range map[string]struct {
		age    int // in seconds
		status int
	}{
		"just before": {7*day - 60, http.StatusCreated},
		"after":       {7 * day, http.StatusConflict},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := newComputer(t)
			data := filepath.Join(t.TempDir(), "data")
			s := c.startServer("--data", data)
			bearer := "Bearer " + s.token()
			newTool(t, s).changeWithKey(newProjectNamed("blog"), bearer)
			s.stop()
			changeData(t, data, fmt.Sprintf("UPDATE request_keys SET used_at = used_at - %d", test.age))

			status, answer := newTool(t, c.startServer("--data", data)).sendWithKey(newProjectNamed("blog"), bearer, "key-1")
			if status != test.status {
				t.Errorf("the server answered %d, want %d: %s", status, test.status, answer)
			}
		})
	}
}

// usedKey is what the API says that a request with a key did.
type usedKey struct {
	RequestKey string    `json:"request_key"`
	Action     string    `json:"action"`
	Target     string    `json:"target"`
	Operation  string    `json:"operation"`
	Answer     any       `json:"answer"`
	UsedAt     time.Time `json:"used_at"`
	ExpiresAt  time.Time `json:"expires_at"`
}

// askAboutKey asks what a key did, for someone who wanted this.
func (tool *tool) askAboutKey(authorization, key, intent string) (status int, answer string) {
	tool.t.Helper()
	headers := http.Header{}
	if intent != "" {
		headers.Set(requestIntentHeader, intent)
	}
	response := tool.sendWith(headers, "GET", "/api/v1/request-keys/"+key, authorization, http.NoBody)
	return response.StatusCode, readAll(tool.t, response)
}

func TestKeySaysWhatItsRequestDid(t *testing.T) {
	t.Parallel()
	for name, prepare := range changes {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, admin, web := startServerWithMachine(t)
			request, bearer := prepare(t, admin, web), "Bearer "+s.token()
			first := newTool(t, s).changeWithKey(request, bearer)
			made := admin.auditLog()

			status, answer := newTool(t, s).askAboutKey(bearer, "key-1", "")
			if status != http.StatusOK {
				t.Fatalf("the server answered %d: %s", status, answer)
			}
			var used usedKey
			decode(t, answer, &used)
			if want := "key-1"; used.RequestKey != want {
				t.Errorf("the key is %q, want %q", used.RequestKey, want)
			}
			if !slices.ContainsFunc(made, func(e entry) bool {
				return e.Action == used.Action && e.Target == used.Target && e.Operation == used.Operation
			}) {
				t.Errorf("the key did %q to %q in the operation %q, which is not in the audit log: %+v", used.Action, used.Target, used.Operation, made)
			}
			if first != "" {
				var want any
				decode(t, withoutShownOnce(first), &want)
				if !reflect.DeepEqual(used.Answer, want) {
					t.Errorf("the answer was %v, want %v", used.Answer, want)
				}
			} else if used.Answer != nil {
				t.Errorf("the answer was %v, want none", used.Answer)
			}
			if token := tokenPattern.FindString(answer); token != "" {
				t.Errorf("the server answered a token again: %s", answer)
			}
			if got, want := used.ExpiresAt.Sub(used.UsedAt), 7*24*time.Hour; got != want {
				t.Errorf("the key lasts %v, want %v", got, want)
			}
		})
	}
}

func decode(t *testing.T, text string, into any) {
	t.Helper()
	if err := json.Unmarshal([]byte(text), into); err != nil {
		t.Fatalf("%q is not the JSON that it should be: %v", text, err)
	}
}

// The operation and its revision each have the document. With a third one, many large
// requests in a row would take half as much space again.
func TestDocumentIsNotKeptAgainWithTheKey(t *testing.T) {
	t.Parallel()
	data, admin, web := t.TempDir(), newComputer(t), newMachine(t, "5.4.2")
	s := admin.startServer("--data", data)
	admin.signIn(s)
	web.join(admin, "web")
	admin.createProject("blog")
	document := encode(t, map[string]any{"image": "nginx:1.29", "files": largeFiles("x", largestFiles)})
	tool := newTool(t, s)
	tool.http.Timeout = answerLimit // as in createWith
	tool.waitForLarge(web, tool.sendWith(http.Header{requestKeyHeader: {"key-1"}}, http.MethodPost, "/api/v1/projects/blog/apps",
		"Bearer "+s.token(), strings.NewReader(`{"name":"web","document":`+document+`}`)))
	s.stop()
	changeData(t, data, "VACUUM") // without the space that SQLite would use again

	kept, err := os.Stat(filepath.Join(data, "nori.db"))
	if err != nil {
		t.Fatal(err)
	}
	if got, limit := kept.Size(), int64(len(document)*5/2); got > limit {
		t.Errorf("the server keeps %d bytes for a document of %d, want at most %d", got, len(document), limit)
	}
}

func TestKeyThatDidNothingIsNotFound(t *testing.T) {
	t.Parallel()
	s, admin := startServerAndSignIn(t)
	admin.createProject("blog")
	tool := newTool(t, s)
	tool.changeWithKey(newProjectNamed("shop"), "Bearer "+s.token())
	for name, test := range map[string]struct{ token, key string }{
		"that nobody used":                              {s.token(), "key-2"},
		"of another access token":                       {admin.createToken("other", "admin"), "key-1"},
		"of another access token that covers a project": {admin.createProjectToken("client", "admin", "blog"), "key-1"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			status, answer := tool.askAboutKey("Bearer "+test.token, test.key, "")
			checkRefused(t, status, answer, http.StatusNotFound, "request-key-not-found")
		})
	}
}

func TestKeyIsComparedWithWhatWasWanted(t *testing.T) {
	t.Parallel()
	s := newComputer(t).startServer()
	tool, bearer := newTool(t, s), "Bearer "+s.token()
	headers := http.Header{requestKeyHeader: {"key-1"}, requestIntentHeader: {"a-project"}}
	if response := tool.sendWith(headers, "POST", "/api/v1/projects", bearer, strings.NewReader(`{"name":"blog"}`)); response.StatusCode != http.StatusCreated {
		t.Fatalf("the server answered %s", response.Status)
	}

	if status, answer := tool.askAboutKey(bearer, "key-1", "a-project"); status != http.StatusOK {
		t.Errorf("the server answered %d to the same: %s", status, answer)
	}
	status, answer := tool.askAboutKey(bearer, "key-1", "another-project")
	checkRefused(t, status, answer, http.StatusUnprocessableEntity, "request-key-reused")
	if want := "blog"; strings.Contains(answer, want) {
		t.Errorf("the refusal says %q, want it not to say %q", answer, want)
	}
	if want := "a-project"; strings.Contains(answer, want) {
		t.Errorf("the refusal says %q, want it not to say %q", answer, want)
	}
}
