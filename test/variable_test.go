package test

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode"
)

// variableArguments are the ones of nori app create for some variables.
func variableArguments(variables map[string]string) []string {
	var arguments []string
	for _, name := range slices.Sorted(maps.Keys(variables)) {
		arguments = append(arguments, "--variable", name+"="+variables[name])
	}
	return arguments
}

func TestAppHasTheVariablesOfItsDocument(t *testing.T) {
	t.Parallel()
	s, admin, _ := startServerWithMachine(t)
	want := map[string]string{"GREETING": "hello", "discovery.type": "single-node", "_empty": ""}

	created := admin.createdApp("blog/web", variableArguments(want)...)
	if !maps.Equal(created.Document.Variables, want) {
		t.Errorf("the document has the variables %q, want %q", created.Document.Variables, want)
	}
	reader := signedInWith(t, admin.createProjectToken("reader", "read", "blog"), s)
	if seen := readJSON[app](reader, "app", "show", "blog/web").Document.Variables; !maps.Equal(seen, want) {
		t.Errorf("an access token that only reads sees the variables %q, want %q", seen, want)
	}
	if shown, want := reader.nori("", "app", "show", "blog/web").stdout, "\nVariables:\n  GREETING=hello\n  _empty=\n  discovery.type=single-node\n"; !strings.HasSuffix(shown, want) {
		t.Errorf("app show printed %q, want it to end with %q", shown, want)
	}
}

// document returns the document of an app of blog exactly as the API shows it.
func (tool *tool) document(app string) string {
	tool.t.Helper()
	response := tool.call(http.MethodGet, "/api/v1/projects/blog/apps/"+app, "Bearer "+tool.server.token())
	var shown struct {
		Document json.RawMessage `json:"document"`
	}
	if err := json.Unmarshal([]byte(readAll(tool.t, response)), &shown); err != nil {
		tool.t.Fatal(err)
	}
	return string(shown.Document)
}

// documentOf returns the document of an app with an image and some variables.
func documentOf(t *testing.T, image string, variables map[string]string) string {
	t.Helper()
	return encode(t, map[string]any{"image": image, "variables": variables})
}

// encode returns the JSON of a value.
func encode(t *testing.T, value any) string {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

// createWith asks the API for the app blog/<name> with a document.
func (tool *tool) createWith(name, document string) *http.Response {
	tool.t.Helper()
	return tool.send(http.MethodPost, "/api/v1/projects/blog/apps", "Bearer "+tool.server.token(),
		strings.NewReader(`{"name":"`+name+`","document":`+document+`}`))
}

// waitForSuccess waits until the operation that the API answered with succeeds.
func waitForSuccess(t *testing.T, admin *computer, answered string) {
	t.Helper()
	var started appOperation
	if err := json.Unmarshal([]byte(answered), &started); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the operation ends", func() bool { return admin.operation(started.ID).Result != "running" })
	if ended := admin.operation(started.ID); ended.Result != "succeeded" {
		t.Fatalf("the operation has %s: %s", ended.Result, ended.Reason)
	}
}

func TestDocumentThatTheAPIShowsIsTheOneThatItAccepts(t *testing.T) {
	t.Parallel()
	s, admin, _ := startServerWithMachine(t)
	want := map[string]string{"ESCAPED": "$${NAME}", "LINES": "a\nb\u009b", "EMPTY": ""}
	admin.createdApp("blog/web", variableArguments(want)...)
	tool := newTool(t, s)
	shown := tool.document("web")

	response := tool.createWith("copy", shown)
	answered := readAll(t, response)
	if response.StatusCode != http.StatusAccepted {
		t.Fatalf("the server answered %s: %s", response.Status, answered)
	}
	waitForSuccess(t, admin, answered)
	if copied := tool.document("copy"); copied != shown {
		t.Errorf("the copy has the document %s, want %s", copied, shown)
	}
	if got := readJSON[app](admin, "app", "show", "blog/copy").Document.Variables; !maps.Equal(got, want) {
		t.Errorf("the copy has the variables %q, want %q", got, want)
	}
}

// hostileValues are values that would do something else if Nori wrote them as they
// are in a unit, in a command or in a terminal.
var hostileValues = map[string]string{
	"NOTHING":        "",
	"UNIT_LINES":     "x\nNetwork=host\n[Service]\nExecStartPre=/bin/false",
	"JOINED_LINES":   "x\\\nNetwork=host",
	"RETURNS":        "x\rNetwork=host\r\n",
	"DOUBLE_QUOTES":  `"x" "y`,
	"SINGLE_QUOTES":  `'x' 'y`,
	"BACKSLASHES":    `\ \\ \n \x41 \u0041 C:\new\`,
	"SPECIFIERS":     "%h %% %n 100%",
	"DOLLARS":        "$HOME $$ $(id) `id` $",
	"SPACES":         "  between  and around  ",
	"COMMENTS":       "#x ;x # ; x",
	"JSON":           "{\n\t\"a\": \"b\\\"c\",\n\t\"d\": [1, 2]\n}\n",
	"CONTROL":        "\x01\x02\x03\x04\x05\x06\a\b\t\n\v\f\r\x0e\x0f\x10\x11\x12\x13\x14\x15\x16\x17\x18\x19\x1a\x1b\x1c\x1d\x1e\x1f\x7f",
	"TERMINAL":       "\x1b[2J\x1b]0;title\x07\u009b31m\b\b",
	"LANGUAGES":      "não há versão, 日本語, 👩‍👩‍👧",
	"HIDDEN":         "a\u202egpj.exe\u200b\u2028\u2029\ufeff\u0085",
	"NOT_CHARACTERS": "\u0080\ufdd0\ufffe\uffff\U0010ffff\ufffd",
	"FLAGS":          "--privileged --volume=/:/host",
	"EQUALS":         "a=b=c==",
}

func TestVariableCanHaveAnyText(t *testing.T) {
	t.Parallel()
	_, admin, _ := startServerWithMachine(t)
	created := admin.createdApp("blog/web", variableArguments(hostileValues)...)
	for name, want := range hostileValues {
		if got := created.Document.Variables[name]; got != want {
			t.Errorf("%s is %q, want %q", name, got, want)
		}
	}
}

func TestVariablesNeverControlATerminal(t *testing.T) {
	t.Parallel()
	_, admin, _ := startServerWithMachine(t)
	admin.createdApp("blog/web", variableArguments(hostileValues)...)
	for name, args := range map[string][]string{
		"for a person": {"app", "show", "blog/web"},
		"for a tool":   {"app", "show", "blog/web", "--json"},
		"in the list":  {"app", "list", "--json"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := admin.in(t).nori("", args...)
			if r.exitCode != 0 {
				t.Fatalf("exited with %d: %s", r.exitCode, r.stderr)
			}
			if i := strings.IndexFunc(r.stdout, func(r rune) bool { return r != '\n' && !unicode.IsPrint(r) }); i >= 0 {
				t.Errorf("printed %q", r.stdout[max(0, i-20):min(len(r.stdout), i+20)])
			}
		})
	}
}

func TestVariableCanHaveTheNamesThatImagesUse(t *testing.T) {
	t.Parallel()
	_, admin, _ := startServerWithMachine(t)
	want := map[string]string{"NAME": "1", "_name_2": "2", "xpack.security.enabled": "3", "with-hyphen": "4", strings.Repeat("N", 255): "5"}
	if created := admin.createdApp("blog/web", variableArguments(want)...); !maps.Equal(created.Document.Variables, want) {
		t.Errorf("the variables are %q, want %q", created.Document.Variables, want)
	}
}

func TestVariableWithANameThatIsNotValidIsRefused(t *testing.T) {
	t.Parallel()
	_, admin, _ := startServerWithMachine(t)
	for _, name := range []string{
		"", "2NAME", ".name", "-name", "MY NAME", "NAME ", "NAME*", "NAME,type=mount", "NOME_É", "NAME\nNetwork", "NAME\x1b[2J", "$NAME", `"NAME"`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			name, value, _ := strings.Cut(name+"=hunter2", "=")
			r := admin.in(t).createApp("blog/web", "--image", "nginx:1.29", "--variable", name+"="+value, "--json")
			refused := parseFailure(t, r.stderr)
			if want := "invalid-request"; refused.Code != want {
				t.Errorf("the code is %q, want %q", refused.Code, want)
			}
			if got, want := locationsOf(refused), []string{"body.document.variables." + name}; !slices.Equal(got, want) {
				t.Errorf("blames %q, want %q", got, want)
			}
			if want := "up to 255 letters, digits, _, . and -, and starts with a letter or _"; !strings.Contains(refused.Error, want) {
				t.Errorf("printed %q, want it to say the rule: %q", refused.Error, want)
			}
			if strings.Contains(r.stderr, "hunter2") {
				t.Errorf("repeats the value: %s", r.stderr)
			}
		})
	}
}

func TestLongNameOfAVariableIsCutInTheRefusal(t *testing.T) {
	t.Parallel()
	_, admin, _ := startServerWithMachine(t)
	name := strings.Repeat("N", 256)
	refused := parseFailure(t, admin.createApp("blog/web", "--image", "nginx:1.29", "--variable", name+"=x", "--json").stderr)
	if got, want := locationsOf(refused), []string{"body.document.variables." + name[:255] + "…"}; !slices.Equal(got, want) {
		t.Errorf("blames %q, want %q", got, want)
	}
}

func TestVariableThatNoAppCanReceiveIsRefused(t *testing.T) {
	t.Parallel()
	s, admin, web := startServerWithMachine(t)
	for name, test := range map[string]struct{ variables, location, reason string }{
		"with a NUL":                        {`{"A":"x","B":"hunter2\u0000"}`, "body.document.variables.B", "NUL"},
		"with a secret that does not exist": {`{"B":"hunter2${NAME}"}`, "body.document.variables.B", "kept for secrets"},
		"with half of a secret":             {`{"B":"hunter2${"}`, "body.document.variables.B", "Write $${"},
		"that is a number":                  {`{"B":2}`, "body.document.variables.B", "expected string"},
		"that is missing":                   {`{"B":null}`, "body.document.variables.B", "expected string"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			response := newTool(t, s).createWith("web", `{"image":"nginx:1.29","variables":`+test.variables+`}`)
			answered := readAll(t, response)
			refused := parseFailure(t, answered)
			if want := "invalid-request"; refused.Code != want {
				t.Errorf("the code is %q, want %q", refused.Code, want)
			}
			if got, want := locationsOf(refused), []string{test.location}; !slices.Equal(got, want) {
				t.Errorf("blames %q, want %q", got, want)
			}
			if !strings.Contains(answered, test.reason) {
				t.Errorf("answered %q, want it to say %q", answered, test.reason)
			}
			if strings.Contains(answered, "hunter2") {
				t.Errorf("repeats the value: %s", answered)
			}
			if apps := admin.in(t).apps(); len(apps) != 0 {
				t.Errorf("the server has the apps %+v, want none", apps)
			}
			if traces := web.in(t).traces(); len(traces) != 0 {
				t.Errorf("the machine has %v, want nothing", traces)
			}
		})
	}
}

// JSON that is not in Unicode, or that repeats a name, does not say which text the
// app has to receive. Most programs that read JSON choose one and say nothing.
func TestAPIRefusesATextThatItWouldChange(t *testing.T) {
	t.Parallel()
	s, admin, _ := startServerWithMachine(t)
	for name, variables := range map[string]string{
		"with half of a character":     `{"B":"hunter2\ud800"}`,
		"with bytes that are not text": "{\"B\":\"hunter2\xff\"}",
		"that is there twice":          `{"B":"hunter2","B":"hunter2"}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			answered := readAll(t, newTool(t, s).createWith("web", `{"image":"nginx:1.29","variables":`+variables+`}`))
			refused := parseFailure(t, answered)
			if want := "malformed-request"; refused.Code != want {
				t.Errorf("the code is %q, want %q", refused.Code, want)
			}
			if want := "its text in Unicode, and no name twice"; !strings.Contains(refused.Detail, want) {
				t.Errorf("answered %q, want it to say %q", refused.Detail, want)
			}
			if strings.Contains(answered, "hunter2") {
				t.Errorf("repeats the value: %s", answered)
			}
			if apps := admin.in(t).apps(); len(apps) != 0 {
				t.Errorf("the server has the apps %+v, want none", apps)
			}
		})
	}
}

func TestVariableThatTheCommandCannotSendIsRefused(t *testing.T) {
	t.Parallel()
	_, admin, _ := startServerWithMachine(t)
	for name, test := range map[string]struct {
		args         []string
		code, reason string
	}{
		"with bytes that are not text": {[]string{"-e", "A=hunter2\xff"}, "invalid-request", "UTF-8"},
		"that is there twice":          {[]string{"-e", "A=hunter2", "-e", "A=hunter2"}, "invalid-command", `the variable "A" is there twice`},
		"without a value":              {[]string{"-e", "hunter2"}, "invalid-command", "NAME=value"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := admin.in(t).createApp(append([]string{"blog/web", "--image", "nginx:1.29", "--json"}, test.args...)...)
			refused := parseFailure(t, r.stderr)
			if refused.Code != test.code {
				t.Errorf("the code is %q, want %q", refused.Code, test.code)
			}
			if !strings.Contains(refused.Error, test.reason) {
				t.Errorf("printed %q, want it to say %q", refused.Error, test.reason)
			}
			if strings.Contains(r.stderr, "hunter2") {
				t.Errorf("repeats the value: %s", r.stderr)
			}
		})
	}
}

// The limits of the variables of an app, in bytes. Linux counts a variable as
// name=value with a byte that ends it, and a pointer for each one in the sum.
const (
	largestVariable  = 128 * 1024
	largestVariables = 1024 * 1024
	pointerSize      = 8
)

// growsInJSON is a character that takes six bytes in JSON, which is the most.
const growsInJSON = "\x01"

// variableOf returns the value with which the variable with a name takes a number of
// bytes. It repeats a character.
func variableOf(name, character string, size int) string {
	return strings.Repeat(character, size-len(name)-len("=")-1)
}

// largeVariables returns variables that take a number of bytes together, with as many of
// the largest size as fit. They repeat a character.
func largeVariables(character string, together int) map[string]string {
	variables := map[string]string{}
	for i := 0; together > 0; i++ {
		name, size := fmt.Sprintf("LARGE_%d", i), min(largestVariable, together-pointerSize)
		together -= size + pointerSize
		variables[name] = variableOf(name, character, size)
	}
	return variables
}

func TestSizeOfVariablesHasALimit(t *testing.T) {
	t.Parallel()
	s, _, web := startServerWithMachine(t)
	many := func(amount int) map[string]string {
		variables := map[string]string{}
		for i := range amount {
			variables[fmt.Sprintf("V%d", i)] = "x"
		}
		return variables
	}
	for name, test := range map[string]struct {
		variables        map[string]string
		location, reason string // empty if the variables are accepted
	}{
		"the largest one":               {map[string]string{"LARGE": variableOf("LARGE", growsInJSON, largestVariable)}, "", ""},
		"one byte more in one":          {map[string]string{"LARGE": variableOf("LARGE", growsInJSON, largestVariable+1)}, "body.document.variables.LARGE", "128 KiB"},
		"the largest ones together":     {largeVariables("x", largestVariables), "", ""},
		"one byte more together":        {largeVariables(growsInJSON, largestVariables+1), "body.document.variables", "1 MiB"},
		"as many as an app can have":    {many(1000), "", ""},
		"one more than an app can have": {many(1001), "body.document.variables", "1000"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tool := newTool(t, s)
			tool.http.Timeout = answerLimit // a large document is slow if nori looks for data races
			response := tool.createWith(strings.ReplaceAll(name, " ", "-"), documentOf(t, "nginx:1.29", test.variables))
			answered := readAll(t, response)
			if test.reason == "" {
				if response.StatusCode != http.StatusAccepted {
					t.Fatalf("the server answered %s: %s", response.Status, answered)
				}
				var started appOperation
				if err := json.Unmarshal([]byte(answered), &started); err != nil {
					t.Fatal(err)
				}
				// Each answer about the operation would have the whole document.
				waitAtMost(t, answerLimit, "the app is ready", func() bool { return web.in(t).hasReady(started.AppID) })
				return
			}
			refused := parseFailure(t, answered)
			if want := "invalid-request"; refused.Code != want {
				t.Errorf("the code is %q, want %q", refused.Code, want)
			}
			if got, want := locationsOf(refused), []string{test.location}; !slices.Equal(got, want) {
				t.Errorf("blames %q, want %q", got, want)
			}
			if !strings.Contains(answered, test.reason) {
				t.Errorf("answered %q, want it to say %q", answered, test.reason)
			}
		})
	}
}

func TestAppThatIsNotCreatedLeavesNoVariable(t *testing.T) {
	t.Parallel()
	for name, breaks := range map[string]func(*computer){
		"because podman keeps only some of them": func(web *computer) {
			web.keepsSecretsWith(`[ -e "$HOME/kept" ] && { echo "Error: no space left on device" >&2; exit 125; }; : >"$HOME/kept"`)
		},
		"because systemd does not answer": func(web *computer) { web.write(web.systemd().state("stopped"), "", 0o600) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin, web := startServerWithMachine(t)
			breaks(web)

			// A unit cannot have a text with U+FFFF, so these are secrets of Podman.
			r := admin.createApp("blog/web", "--image", "nginx:1.29", "-e", "A=hunter2\uffff", "-e", "B=hunter2\uffff", "--json")
			if r.exitCode != exitNotDone {
				t.Errorf("app create exited with %d, want %d: %s", r.exitCode, exitNotDone, r.stderr)
			}
			if strings.Contains(r.stderr, "hunter2") {
				t.Errorf("repeats the value: %s", r.stderr)
			}
			if _, err := os.Stat(filepath.Join(web.home, "kept")); err != nil && strings.Contains(name, "podman") {
				t.Errorf("podman was asked to keep nothing: %v", err)
			}
			if traces := web.traces(); len(traces) != 0 {
				t.Errorf("the machine has %v, want nothing", traces)
			}
		})
	}
}
