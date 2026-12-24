package test

import (
	"net/http"
	"slices"
	"strings"
	"testing"
)

func TestAppHasTheEntrypointAndTheCommandOfItsDocument(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		args                []string
		entrypoint, command []string // nil if the document has none
		document            string
	}{
		"none": {nil, nil, nil, `{"image":"nginx:1.29"}`},
		"a command": {
			[]string{"--", "nginx", "-g", "daemon off;", "--json", ""},
			nil,
			[]string{"nginx", "-g", "daemon off;", "--json", ""},
			`{"image":"nginx:1.29","command":["nginx","-g","daemon off;","--json",""]}`,
		},
		"an entrypoint": {[]string{"--entrypoint", "/bin/date"}, []string{"/bin/date"}, nil, `{"image":"nginx:1.29","entrypoint":["/bin/date"]}`},
		"both": {
			[]string{"--entrypoint", "/bin/sh", "--entrypoint", "-c", "--", "echo hi"},
			[]string{"/bin/sh", "-c"},
			[]string{"echo hi"},
			`{"image":"nginx:1.29","entrypoint":["/bin/sh","-c"],"command":["echo hi"]}`,
		},
		"an empty command":    {[]string{"--"}, nil, []string{}, `{"image":"nginx:1.29","command":[]}`},
		"an empty entrypoint": {[]string{"--entrypoint", "", "--", "date"}, []string{}, []string{"date"}, `{"image":"nginx:1.29","entrypoint":[],"command":["date"]}`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, admin, _ := startServerWithMachine(t)
			created := admin.createdApp("blog/web", test.args...)
			got := created.Document.Entrypoint
			if !slices.Equal(got, test.entrypoint) {
				t.Errorf("the entrypoint is %q, want %q", got, test.entrypoint)
			}
			if (got == nil) != (test.entrypoint == nil) {
				t.Errorf("that the entrypoint is missing is %t, want %t", got == nil, test.entrypoint == nil)
			}
			found := created.Document.Command
			if !slices.Equal(found, test.command) {
				t.Errorf("the command is %q, want %q", found, test.command)
			}
			if (found == nil) != (test.command == nil) {
				t.Errorf("that the command is missing is %t, want %t", found == nil, test.command == nil)
			}
			if got := newTool(t, s).document("web"); got != test.document {
				t.Errorf("the API shows the document %s, want %s", got, test.document)
			}
		})
	}
}

func TestArgumentThatNoAppCanReceiveIsRefused(t *testing.T) {
	t.Parallel()
	s, admin, web := startServerWithMachine(t)
	for name, test := range map[string]struct{ options, location, reason string }{
		"with a NUL":                     {`"command":["x","hunter2\u0000"]`, "body.document.command[1]", "NUL"},
		"with a noncharacter":            {`"command":["hunter2\uffff"]`, "body.document.command[0]", "U+FFFF"},
		"with a character that is lost":  {`"command":["hunter2\u0080"]`, "body.document.command[0]", "U+0080"},
		"with half the name of a secret": {`"command":["hunter2${NAME"]`, "body.document.command[0]", "Write $${"},
		"with no name in the entrypoint": {`"entrypoint":["x","hunter2${}"]`, "body.document.entrypoint[1]", "Write $${"},
		"that has to be a program":       {`"entrypoint":["","hunter2"]`, "body.document.entrypoint[0]", "program"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			response := newTool(t, s).createWith("web", `{"image":"nginx:1.29",`+test.options+`}`)
			checkRefusedOption(t, response, test.location, test.reason, "hunter2")
			if apps := admin.in(t).apps(); len(apps) != 0 {
				t.Errorf("the server has the apps %+v, want none", apps)
			}
			if traces := web.in(t).traces(); len(traces) != 0 {
				t.Errorf("the machine has %v, want nothing", traces)
			}
		})
	}
}

// checkRefusedOption checks that the API refuses a document because of one option,
// for a reason, and without a value that it must not repeat.
func checkRefusedOption(t *testing.T, response *http.Response, location, reason, hidden string) {
	t.Helper()
	answered := readAll(t, response)
	refused := parseFailure(t, answered)
	if want := "invalid-request"; refused.Code != want {
		t.Errorf("the code is %q, want %q: %s", refused.Code, want, answered)
	}
	if got, want := locationsOf(refused), []string{location}; !slices.Equal(got, want) {
		t.Errorf("blames %q, want %q", got, want)
	}
	if !strings.Contains(answered, reason) {
		t.Errorf("answered %q, want it to say %q", answered, reason)
	}
	if hidden != "" && strings.Contains(answered, hidden) {
		t.Errorf("repeats the value: %s", answered)
	}
}

func TestCommandNeedsTwoHyphensBeforeIt(t *testing.T) {
	t.Parallel()
	_, admin, _ := startServerWithMachine(t)
	r := admin.createApp("blog/web", "--image", "nginx:1.29", "date")
	if r.exitCode != 1 {
		t.Errorf("app create exited with %d, want 1", r.exitCode)
	}
	if want := "after --"; !strings.Contains(r.stderr, want) {
		t.Errorf("app create printed %q, want it to say %q", r.stderr, want)
	}
}

// largestCommand is how many bytes the entrypoint and the command can have together.
const largestCommand = 128 * 1024

// argumentOf returns an argument that takes a number of bytes, as Linux counts it.
func argumentOf(character string, size int) string { return strings.Repeat(character, size-1) }

// documentWith returns the document of an app with a command and some variables.
func documentWith(t *testing.T, command []string, variables map[string]string) string {
	t.Helper()
	return encode(t, map[string]any{"image": "nginx:1.29", "command": command, "variables": variables})
}

func TestSizeOfTheCommandHasALimit(t *testing.T) {
	t.Parallel()
	s, _, web := startServerWithMachine(t)
	const reason = "A larger value has to be a file"
	beside := largeVariables("x", largestVariables-1000-pointerSize) // a command with one argument of 1000 bytes
	for name, test := range map[string]struct {
		document         string
		location, reason string // empty if the command is accepted
	}{
		"the largest argument": {documentWith(t, []string{argumentOf(growsInJSON, largestCommand)}, nil), "", ""},
		"one byte more in one": {documentWith(t, []string{"x", argumentOf(growsInJSON, largestCommand+1)}, nil), "body.document.command[1]", reason},
		"the largest command":  {documentWith(t, []string{argumentOf(" ", largestCommand/2), argumentOf(" ", largestCommand/2)}, nil), "", ""},
		"one byte more in all": {documentWith(t, []string{argumentOf(" ", largestCommand/2), argumentOf(" ", largestCommand/2+1)}, nil), "body.document.command", reason},
		"with the entrypoint": {
			encode(t, map[string]any{"image": "nginx", "entrypoint": []string{"x"}, "command": []string{argumentOf("x", largestCommand)}}), "body.document.command", reason,
		},
		"the largest with variables":    {documentWith(t, []string{argumentOf("x", 1000)}, beside), "", ""},
		"one byte more with variables":  {documentWith(t, []string{argumentOf("x", 1001)}, beside), "body.document.variables", "Larger values have to be files"},
		"as many as an app can have":    {documentWith(t, slices.Repeat([]string{""}, 1000), nil), "", ""},
		"one more than an app can have": {documentWith(t, slices.Repeat([]string{""}, 1001), nil), "body.document.command", "1000"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			called := strings.ReplaceAll(name, " ", "-")
			if test.reason == "" {
				newTool(t, s).createLarge(web.in(t), called, test.document)
				return
			}
			checkRefusedOption(t, newTool(t, s).createWith(called, test.document), test.location, test.reason, "")
		})
	}
}

func TestAppShowPrintsTheCommandForAPerson(t *testing.T) {
	t.Parallel()
	_, admin, _ := startServerWithMachine(t)
	admin.createdApp("blog/web", "--entrypoint", "/bin/sh", "--entrypoint", "-c", "--", "echo 'a b'\n\x1b[2J", "", "x")
	want := "\nOptions:\n  entrypoint: /bin/sh -c\n  command: \"echo 'a b'\\n\\x1b[2J\" \"\" x\n"
	if shown := admin.nori("", "app", "show", "blog/web").stdout; !strings.HasSuffix(shown, want) {
		t.Errorf("app show printed %q, want it to end with %q", shown, want)
	}
}
