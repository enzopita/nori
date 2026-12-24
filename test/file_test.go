package test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	largestFile     = 256 << 10
	largestFiles    = 1 << 20
	largestDocument = 8 << 20
)

// configurationFile is a file of an app, as its document has it.
type configurationFile struct {
	Path       string `json:"path"`
	Content    string `json:"content"`
	Executable bool   `json:"executable,omitempty"`
}

// largeFiles returns files that have a number of bytes together, which repeat a text.
func largeFiles(repeated string, together int) []configurationFile {
	var files []configurationFile
	for place := byte('a'); together > 0; place++ {
		size := min(together, largestFile)
		files = append(files, configurationFile{Path: "/etc/" + string(place), Content: strings.Repeat(repeated, size/len(repeated)+1)[:size]})
		together -= size
	}
	return files
}

// personFile writes a file on the computer of a person, and returns its path.
func (c *computer) personFile(name, content string, mode os.FileMode) string {
	path := filepath.Join(c.home, "person", name)
	c.write(path, content, mode)
	return path
}

func TestAppHasTheFilesOfAPerson(t *testing.T) {
	t.Parallel()
	s, admin, _ := startServerWithMachine(t)
	const content = "user ${NAME};\r\n# \"100%\" $${x} 日本\n"
	admin.createdApp("blog/web",
		"--file", admin.personFile("a:b.conf", content, 0o600)+":/etc/nginx/nginx.conf",
		"--file", admin.personFile("start.sh", "#!/bin/sh\n", 0o700)+":/start.sh")

	want := `{"image":"nginx:1.29","files":[` +
		`{"path":"/etc/nginx/nginx.conf","content":"user ${NAME};\r\n# \"100%\" $${x} 日本\n"},` +
		`{"path":"/start.sh","content":"#!/bin/sh\n","executable":true}]}`
	if got := newTool(t, s).document("web"); got != want {
		t.Errorf("the API shows the document %s, want %s", got, want)
	}
	shown := admin.nori("", "app", "show", "blog/web").stdout
	if want := "\nOptions:\n  files: /etc/nginx/nginx.conf (37 bytes)\n  files: /start.sh (10 bytes, executable)\n"; !strings.HasSuffix(shown, want) {
		t.Errorf("app show printed %q, want it to end with %q", shown, want)
	}
}

func TestFileThatNoAppCanHaveIsRefused(t *testing.T) {
	t.Parallel()
	s, admin, web := startServerWithMachine(t)
	for name, test := range map[string]struct{ options, location, reason string }{
		"without a place":           {`"files":[{"content":"hunter2"}]`, "files[0]", "expected required property path"},
		"without a content":         {`"files":[{"path":"/hunter2"}]`, "files[0]", "expected required property content"},
		"with a slash at the end":   {`"files":[{"path":"/etc/hunter2/","content":""}]`, "files[0].path", "start with /"},
		"in a folder of the kernel": {`"files":[{"path":"/sys/hunter2","content":""}]`, "files[0].path", "/proc"},
		"twice in a place":          {`"files":[{"path":"/hunter2","content":""},{"path":"/hunter2","content":""}]`, "files[1].path", "something else"},
		"in the place of a tmpfs":   {`"files":[{"path":"/hunter2","content":""}],"tmpfs":[{"folder":"/hunter2"}]`, "files[0].path", "something else"},
		"in the place of a volume":  {`"files":[{"path":"/hunter2","content":""}],"volumes":[{"name":"data","folder":"/hunter2"}]`, "files[0].path", "something else"},
		"in the way of a volume":    {`"files":[{"path":"/hunter2","content":""}],"volumes":[{"name":"data","folder":"/hunter2/x"}]`, "files[0].path", "a file is not a folder"},
		"in another file":           {`"files":[{"path":"/hunter2","content":""},{"path":"/hunter2/x","content":""}]`, "files[1].path", "a file is not a folder"},
		"around another file":       {`"files":[{"path":"/hunter2/x","content":""},{"path":"/hunter2","content":""}]`, "files[1].path", "a file is not a folder"},
		"in the way of a tmpfs":     {`"files":[{"path":"/hunter2","content":""}],"tmpfs":[{"folder":"/hunter2/x"}]`, "files[0].path", "a file is not a folder"},
		"with an unknown option":    {`"files":[{"path":"/hunter2","content":"","mode":"0600"}]`, "files[0].mode", "does not know"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			response := newTool(t, s).createWith("web", `{"image":"nginx:1.29",`+test.options+`}`)
			checkRefusedOption(t, response, "body.document."+test.location, test.reason, "hunter2")
			if apps := admin.in(t).apps(); len(apps) != 0 {
				t.Errorf("the server has the apps %+v, want none", apps)
			}
			if traces := web.in(t).traces(); len(traces) != 0 {
				t.Errorf("the machine has %v, want nothing", traces)
			}
		})
	}
}

func TestFileThatTheCommandCannotReadIsRefused(t *testing.T) {
	t.Parallel()
	_, admin, _ := startServerWithMachine(t)
	for name, test := range map[string]struct{ file, location, reason string }{
		"without a place":  {admin.personFile("hunter2", "", 0o600), "files[0]", "as in ./nginx.conf:/etc/nginx/nginx.conf"},
		"as Docker has it": {admin.personFile("hunter2-ro", "", 0o600) + ":/x:ro", "files[0]", "as in ./nginx.conf:/etc/nginx/nginx.conf"},
		"that is missing":  {admin.home + "/hunter2-missing:/x", "files[0]", "no such file or directory"},
		"that is a folder": {admin.home + ":/hunter2", "files[0]", "is a directory"},
		"not in Unicode":   {admin.personFile("latin", "hunter2\xe9", 0o600) + ":/x", "files[0].content", "UTF-8"},
		"without an end":   {"/dev/zero:/x", "files[0].content", "256 KiB"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := admin.in(t).createApp("blog/web", "--image", "nginx:1.29", "--json", "--file", test.file)
			refused := parseFailure(t, r.stderr)
			if want := "invalid-request"; refused.Code != want {
				t.Errorf("the code is %q, want %q", refused.Code, want)
			}
			if got, want := strings.Join(locationsOf(refused), " "), "body.document."+test.location; got != want {
				t.Errorf("blames %q, want %q", got, want)
			}
			if !strings.Contains(refused.Error, test.reason) {
				t.Errorf("printed %q, want it to say %q", refused.Error, test.reason)
			}
			if strings.Contains(r.stderr, "hunter2") {
				t.Errorf("repeats what the person wrote: %s", r.stderr)
			}
		})
	}
}

// createLarge creates an app with a large document, and waits until it is ready.
func (tool *tool) createLarge(machine *computer, name, document string) {
	tool.t.Helper()
	tool.waitForLarge(machine, tool.createWith(name, document))
}

// largePatience is how long an operation with a large document can take. With the race
// detector and 4 CPUs, the largest one takes 13 seconds alone, and CI runs other tests too.
var largePatience = longerWithRaces(time.Minute)

// waitForLarge waits until the app of an operation that began is ready with a large
// document, and the machine has nothing left to do for it. It looks for that on the
// machine, because every answer about the operation has the whole document.
func (tool *tool) waitForLarge(machine *computer, response *http.Response) {
	tool.t.Helper()
	answered := readAll(tool.t, response)
	if response.StatusCode != http.StatusAccepted {
		tool.t.Fatalf("the server answered %s: %.300s", response.Status, answered)
	}
	var started appOperation
	if err := json.Unmarshal([]byte(answered), &started); err != nil {
		tool.t.Fatal(err)
	}
	waitAtMost(tool.t, largePatience, "the agent and the server finish the operation", func() bool {
		return strings.Contains(machine.record(started.ID), `"closed":true`)
	})
	if !machine.hasReady(started.AppID) {
		tool.t.Fatalf("the app is not ready: %.1000s", machine.record(started.ID))
	}
}

func TestSizeOfFilesHasALimit(t *testing.T) { //nolint:tparallel // as below
	t.Parallel()
	s, _, web := startServerWithMachine(t)
	one := func(character string, size int) []configurationFile {
		return []configurationFile{{Path: "/x", Content: strings.Repeat(character, size/len(character))}}
	}
	// The server writes one large document at a time, so on a slow computer the last of
	// them would wait too long.
	for name, test := range map[string]struct { //nolint:paralleltest // the comment says why
		files            []configurationFile
		location, reason string // empty if the app can have them
	}{
		"the largest one":                   {one("x", largestFile), "", ""},
		"the largest one that grows":        {one(growsInJSON, largestFile), "", ""},
		"the largest one of long letters":   {one("日", largestFile-largestFile%3), "", ""},
		"one byte more":                     {one("x", largestFile+1), "files[0].content", "256 KiB"},
		"one byte more that grows":          {one(growsInJSON, largestFile+1), "files[0].content", "256 KiB"},
		"the largest ones":                  {largeFiles("x", largestFiles), "", ""},
		"the largest ones that grow":        {largeFiles(growsInJSON, largestFiles), "", ""},
		"one byte more together":            {largeFiles("x", largestFiles+1), "files", "1 MiB"},
		"one byte more together that grows": {largeFiles(growsInJSON, largestFiles+1), "files", "1 MiB"},
	} {
		t.Run(name, func(t *testing.T) {
			called, document := strings.ReplaceAll(name, " ", "-"), encode(t, map[string]any{"image": "nginx:1.29", "files": test.files})
			if test.location == "" {
				newTool(t, s).createLarge(web.in(t), called, document)
				return
			}
			checkRefusedOption(t, newTool(t, s).createWith(called, document), "body.document."+test.location, test.reason, "")
		})
	}
}

// largestDocumentOf returns a document that has exactly the size of the largest one in
// JSON. The files take 6 MiB of it, the variables most of the rest, and spaces what is
// left.
func largestDocumentOf(t *testing.T) string {
	t.Helper()
	document := encode(t, map[string]any{
		"image": "nginx:1.29", "files": largeFiles(growsInJSON, largestFiles), "variables": largeVariables(growsInJSON, 300<<10),
	})
	if len(document) > largestDocument {
		t.Fatalf("the document has %d bytes, want at most %d", len(document), largestDocument)
	}
	return document + strings.Repeat(" ", largestDocument-len(document))
}

func TestAPITakesTheLargestDocument(t *testing.T) {
	t.Parallel()
	s, admin, web := startServerWithMachine(t)
	created, tool := admin.createdApp("blog/web"), newTool(t, s)
	document := largestDocumentOf(t)

	tool.waitForLarge(web, tool.replace(created, document))
	tool.createLarge(web, "copy", document)
}

func TestAPIRefusesADocumentThatIsTooLarge(t *testing.T) {
	t.Parallel()
	s, admin, _ := startServerWithMachine(t)
	response := newTool(t, s).createWith("web", `{"image":"nginx:1.29"`+strings.Repeat(" ", largestDocument*5/4)+"}")
	if got, want := parseFailure(t, readAll(t, response)).Code, "request-too-large"; got != want {
		t.Errorf("the code is %q, want %q", got, want)
	}
	if apps := admin.apps(); len(apps) != 0 {
		t.Errorf("the server has the apps %+v, want none", apps)
	}
}

// slowBody is a request that stops halfway for a while.
type slowBody struct {
	before, after io.Reader
	pause         time.Duration
}

func (b *slowBody) Read(p []byte) (int, error) {
	n, err := b.before.Read(p)
	if !errors.Is(err, io.EOF) {
		return n, err
	}
	time.Sleep(b.pause)
	b.pause = 0
	return b.after.Read(p)
}

// A document of 8 MiB takes 13 seconds from a home that sends 5 Mbit/s.
func TestAPIWaitsForALargeDocument(t *testing.T) {
	t.Parallel()
	s, admin, web := startServerWithMachine(t)
	created := admin.createdApp("blog/web")
	for name, test := range map[string]change{
		"of a new app": {http.MethodPost, "/api/v1/projects/blog/apps", `{"name":"slow","document":{"image":"nginx:1.29"}}`},
		"of a change": {
			http.MethodPut, "/api/v1/projects/blog/apps/web", fmt.Sprintf(`{"id":%q,"revision":1,"document":{"image":"nginx:1.30"}}`, created.ID),
		},
		"of a plan":    {http.MethodPost, "/api/v1/import-plans", `{"file":"services: {web: {image: nginx}}","folder":"shop"}`},
		"of an import": changes["post /api/v1/imports"](t, admin, web),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			// Nothing tells that the server still waits, except for what it does after the pause.
			request, err := http.NewRequestWithContext(ctx, test.method, "https://"+s.address+test.path,
				&slowBody{strings.NewReader(test.body[:20]), strings.NewReader(test.body[20:]), 13 * time.Second})
			if err != nil {
				t.Fatal(err)
			}
			request.Header.Set("Authorization", "Bearer "+s.token())
			request.Header.Set("Content-Type", "application/json")
			transport := newHTTP2Transport()
			defer transport.CloseIdleConnections()

			response, err := transport.RoundTrip(request)
			if err != nil {
				t.Fatal(err)
			}
			defer response.Body.Close()
			answered := readAll(t, response)
			switch response.StatusCode {
			case http.StatusOK: // a plan starts nothing
			case http.StatusAccepted:
				waitForSuccess(t, admin.in(t), answered)
			default:
				t.Errorf("the server answered %s: %s", response.Status, answered)
			}
		})
	}
}

func TestFilesGoWithTheirApp(t *testing.T) {
	t.Parallel()
	for name, end := range map[string]func(t *testing.T, admin, web *computer, file string){
		"that is removed": func(t *testing.T, admin, _ *computer, file string) {
			t.Helper()
			admin.createdApp("blog/web", "--file", file+":/x")
			if r := admin.nori("", "app", "remove", "blog/web", "--yes"); r.exitCode != 0 {
				t.Fatalf("app remove exited with %d: %s", r.exitCode, r.stderr)
			}
		},
		"that is not created": func(t *testing.T, admin, web *computer, file string) {
			t.Helper()
			// Podman fails with the last thing that comes before the unit.
			web.keepsSecretsWith("echo no >&2; exit 125")
			if r := admin.createApp("blog/web", "--image", "nginx:1.29", "--file", file+":/x", "--variable", "SECRET=a\r\nb"); r.exitCode != exitNotDone {
				t.Fatalf("app create exited with %d, want %d: %s", r.exitCode, exitNotDone, r.stderr)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin, web := startServerWithMachine(t)
			end(t, admin, web, admin.personFile("x.conf", "x", 0o600))
			if traces := web.traces(); len(traces) != 0 {
				t.Errorf("the machine has %v, want nothing", traces)
			}
		})
	}
}
