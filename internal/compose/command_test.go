package compose_test

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/mattn/go-shellwords"

	"github.com/enzopita/nori/internal/compose"
)

// Compose splits commands with this library, so it says what every command gives.
func TestCommandsAreSplitAsTheLibraryDoes(t *testing.T) {
	t.Parallel()
	pieces := []string{"a", "bc", " ", "  ", "\t", "\n", "'", `"`, `\`, "`", "$", "$(", "(", ")", ";", "&&", "|", ">", "2>", "<", "é", "''", `""`, "=", "9"}
	random := rand.New(rand.NewPCG(3, 4)) // the same texts on every run
	compared := 0
	for range 50_000 {
		var text strings.Builder
		for range 1 + random.IntN(8) {
			text.WriteString(pieces[random.IntN(len(pieces))])
		}
		want, err := shellwords.Parse(text.String())
		got, gotErr := compose.Words(text.String())
		if (err != nil) != (gotErr != nil) {
			t.Fatalf("%q gives the error %v, and the library gives %v", text.String(), gotErr, err)
		}
		if err != nil {
			continue
		}
		compared++
		if !slices.Equal(got, want) {
			t.Fatalf("%q becomes %q, and the library makes it %q", text.String(), got, want)
		}
	}
	if compared < 10_000 {
		t.Errorf("only %d texts had words to compare", compared)
	}
}

func TestCommandsWithVariables(t *testing.T) {
	t.Parallel()
	const values = "WORDS=npm start\nPASSWORD=a b;c\nDEBUG=\n"
	for name, test := range map[string]struct{ command, value, document string }{
		"a value with spaces is split":     {"'${WORDS} now'", `["npm" "start" "now"]`, `["npm" "start" "now"]`},
		"one between quotes is not":        {`'run "${WORDS}"'`, `["run" "npm start"]`, `["run" "npm start"]`},
		"a secret never is":                {"'redis --pass ${PASSWORD}'", `["redis" "--pass" "a b;c"]`, `["redis" "--pass" "${PASSWORD}"]`},
		"a secret is part of a word":       {"'redis --pass=${PASSWORD}!'", `["redis" "--pass=a b;c!"]`, `["redis" "--pass=${PASSWORD}!"]`},
		"an empty value leaves no word":    {"'run ${DEBUG} now'", `["run" "now"]`, `["run" "now"]`},
		"a list is not split":              {"[run, '${WORDS}', '']", `["run" "npm start" ""]`, `["run" "npm start" ""]`},
		"an empty list is there":           {"[]", `[]`, `[]`},
		"a variable of the shell is text":  {"'sh -c \"echo $$HOME\"'", `["sh" "-c" "echo $HOME"]`, `["sh" "-c" "echo $HOME"]`},
		"what a shell would do is ignored": {"'run a && rm b'", `["run" "a"]`, `["run" "a"]`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			plan := planOf(t, compose.Source{File: "services: {web: {image: x, command: " + test.command + "}}", Found: env(values)}, compose.Choices{})
			command := appOf(t, plan, "web").Document.Command
			if command == nil {
				t.Fatalf("the app has the command of the image")
			}
			received, document := []string{}, []string{}
			for _, word := range command {
				received, document = append(received, word.Value()), append(document, word.Document())
			}
			if got := fmt.Sprintf("%q", received); got != test.value {
				t.Errorf("the app gets %s, want %s", got, test.value)
			}
			if got := fmt.Sprintf("%q", document); got != test.document {
				t.Errorf("the document has %s, want %s", got, test.document)
			}
		})
	}
}

// The space before a quote ends a word, and is not the one with which the value of a variable
// between the quotes begins.
func TestCommandWithACopyOfASecretThatBeginsWithASpace(t *testing.T) {
	t.Parallel()
	const file = `services:
  web:
    image: x
    environment:
      PASSWORD: ' sample-value'
    command: 'echo "${GREETING}"'
`
	plan := planOf(t, compose.Source{File: file, Found: env("GREETING=' sample-value'")}, compose.Choices{})
	var document []string
	for _, word := range appOf(t, plan, "web").Document.Command {
		document = append(document, word.Document())
	}
	if got, want := fmt.Sprintf("%q", document), `["echo" "${PASSWORD}"]`; got != want {
		t.Errorf("the document has the command %s, want %s", got, want)
	}
	if want := (finding{"web", "command", "PASSWORD", ""}); !want.isIn(plan.Warnings) {
		t.Errorf("the warnings are %+v, want %+v", plan.Warnings, want)
	}
}

func TestASecretThatDockerWouldSplitIsADifference(t *testing.T) {
	t.Parallel()
	plan := planOf(t, compose.Source{File: "services: {web: {image: x, command: 'run ${PASSWORD}'}}", Found: env("PASSWORD=a b")}, compose.Choices{})
	if want := (finding{"web", "command", "Docker would split the value of PASSWORD", ""}); !want.isIn(plan.Differences) {
		t.Errorf("the differences are %+v, want %+v", plan.Differences, want)
	}
}

func TestHealthChecks(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		check, want string
	}{
		"a text":  {"{test: 'curl a'}", `["CMD-SHELL" "curl a"] disabled false`},
		"a list":  {"{test: [CMD, curl, a]}", `["CMD" "curl" "a"] disabled false`},
		"a shell": {"{test: [CMD-SHELL, curl a]}", `["CMD-SHELL" "curl a"] disabled false`},
		// As in Docker, the shell runs only the first text, and gives it the other ones.
		"a shell with arguments": {"{test: [CMD-SHELL, ready, -d, db]}", `["CMD" "/bin/sh" "-c" "ready" "-d" "db"] disabled false`},
		"none":                   {"{test: [NONE]}", `[] disabled true`},
		"disabled":               {"{disable: true}", `[] disabled true`},
		"disabled with times":    {"{disable: true, interval: 5s}", `[] disabled true`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			plan := planOf(t, source("services: {web: {image: x, healthcheck: "+test.check+"}}", nil), compose.Choices{})
			check := appOf(t, plan, "web").Document.HealthCheck
			if check == nil {
				t.Fatalf("the app has no health check")
			}
			if got := fmt.Sprintf("%q disabled %t", check.Test, check.Disabled.Value); got != test.want {
				t.Errorf("the health check is %s, want %s", got, test.want)
			}
		})
	}
	t.Run("not disabled", func(t *testing.T) {
		t.Parallel()
		plan := planOf(t, source("services: {web: {image: x, healthcheck: {disable: false}}}", nil), compose.Choices{})
		if check := appOf(t, plan, "web").Document.HealthCheck; check != nil {
			t.Errorf("the health check is %+v, want none", check)
		}
	})
	for name, check := range map[string]string{
		"without a test": "{interval: 5s}", "with a test that says nothing": "{test: [curl, a]}",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			plan := convert(t, source("services: {web: {image: x, healthcheck: "+check+"}}", nil), compose.Choices{})
			if want := (finding{"web", "healthcheck.test", "", ""}); !want.isIn(plan.Stops) {
				t.Errorf("the import is stopped by %+v, want %+v", plan.Stops, want)
			}
		})
	}
}

func TestAnEnvironmentThatComposeDoesNotAcceptStopsTheImport(t *testing.T) {
	t.Parallel()
	for _, value := range []string{"'A=B'", "5", "{A: [b]}", "{A: {b: c}}", "{A: .inf}", "[5]", "[true]", "[null]", "[[a]]", "[{A: b}]"} {
		t.Run(value, func(t *testing.T) {
			t.Parallel()
			plan := convert(t, source(withKey("environment: "+value), nil), compose.Choices{})
			if want := (finding{"web", "environment", notValid, ""}); !want.isIn(plan.Stops) {
				t.Errorf("the import is stopped by %+v, want %+v", plan.Stops, want)
			}
		})
	}
}

func TestValuesOfAnEnvironmentThatAreNotText(t *testing.T) {
	t.Parallel()
	for value, want := range map[string]string{"5": "5", "1.50": "1.5", "true": "true", "0x10": "16", "100000000": "100000000", "'007'": "007", "''": ""} {
		t.Run(value, func(t *testing.T) {
			t.Parallel()
			plan := planOf(t, source(withKey("environment: {A: "+value+"}"), nil), compose.Choices{})
			if got := appOf(t, plan, "web").Document.Variables[0].Value.Value(); got != want {
				t.Errorf("the app gets %q, want %q", got, want)
			}
		})
	}
}

func TestVariablesThatNoAppCanReceiveStopTheImport(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("a", 128<<10)
	for name, test := range map[string]struct {
		environment string
		want        []finding
	}{
		"names, all of them at once": {`{"A B": x, "1C": x, D: x}`, []finding{
			{"web", "environment.A B", "the name of a variable has", ""},
			{"web", "environment.1C", "the name of a variable has", ""},
		}},
		"the character NUL": {`{A: "a\0b"}`, []finding{{"web", "environment.A", "NUL", ""}}},
		"a large value":     {"{A: " + long + "}", []finding{{"web", "environment.A", "more than 128 KiB", ""}}},
		"a large secret":    {"{PASSWORD: " + long + "}", []finding{{"web", "environment.PASSWORD", "more than 128 KiB", ""}}},
		"values that are large together": {
			"{A: x" + manyVariables(9, long[:127<<10]) + "}",
			[]finding{{"web", "environment", "more than 1 MiB together", ""}},
		},
		"too many": {"{A: x" + manyVariables(1000, "x") + "}", []finding{{"web", "environment", "at most 1000 variables", ""}}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			plan := convert(t, compose.Source{File: "services: {web: {image: nginx, environment: " + test.environment + "}}"}, compose.Choices{})
			for _, want := range test.want {
				if !want.isIn(plan.Stops) {
					t.Errorf("the plan does not stop at %s", want.key)
				}
			}
			if len(plan.Stops) != len(test.want) {
				t.Errorf("the plan has %d stops, want %d", len(plan.Stops), len(test.want))
			}
		})
	}
}

// manyVariables returns variables to go on with the ones of a service.
func manyVariables(number int, value string) string {
	var text strings.Builder
	for i := range number {
		fmt.Fprintf(&text, ", B%d: %s", i, value)
	}
	return text.String()
}
