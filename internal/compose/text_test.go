package compose_test

import (
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/compose-spec/compose-go/v2/template"

	"github.com/enzopita/nori/internal/compose"
)

// convert returns the plan of a Compose file for a machine where every port is free.
func convert(t *testing.T, source compose.Source, choices compose.Choices) compose.Plan {
	t.Helper()
	if source.Folder == "" {
		source.Folder = "blog"
	}
	return compose.Convert(source, choices, compose.Machine{})
}

// envFile is a file of variables beside a Compose file.
func envFile(text string) compose.Found { return compose.Found{Kind: compose.FoundFile, Content: text} }

// env returns what is beside a Compose file: only an .env with a text.
func env(text string) map[string]compose.Found {
	return map[string]compose.Found{".env": envFile(text)}
}

// envAnd returns the same, and what kind of thing is at another path.
func envAnd(text, path string, kind compose.FoundKind) map[string]compose.Found {
	return map[string]compose.Found{".env": envFile(text), path: {Kind: kind}}
}

// planOf returns the plan of a Compose file that nothing stops.
func planOf(t *testing.T, source compose.Source, choices compose.Choices) compose.Plan {
	t.Helper()
	plan := convert(t, source, choices)
	if len(plan.Stops) != 0 {
		t.Fatalf("this stops the import: %+v", plan.Stops)
	}
	if len(plan.Missing) != 0 {
		t.Fatalf("these have no value: %+v", plan.Missing)
	}
	return plan
}

// appOf returns the app of a plan with a name.
func appOf(t *testing.T, plan compose.Plan, name string) compose.App {
	t.Helper()
	for i := range plan.Apps {
		if plan.Apps[i].Name == name {
			return plan.Apps[i]
		}
	}
	t.Fatalf("the plan has no app %s: %+v", name, plan.Apps)
	return compose.App{}
}

// variable returns the value of a variable of an app of a plan.
func variable(t *testing.T, plan compose.Plan, app, name string) compose.Text {
	t.Helper()
	for _, v := range appOf(t, plan, app).Document.Variables {
		if v.Name == name {
			return v.Value
		}
	}
	t.Fatalf("the app %s has no variable %s", app, name)
	return compose.Text{}
}

func TestVariablesAreReplacedAsComposeDoes(t *testing.T) {
	t.Parallel()
	const values = "FULL=value\nEMPTY=\nOTHER=a b\n"
	for text, want := range map[string]string{
		"plain":                      "plain",
		"$FULL":                      "value",
		"${FULL}":                    "value",
		"a-${FULL}-b-$OTHER":         "a-value-b-a b",
		"${EMPTY}":                   "",
		"${EMPTY:-default}":          "default",
		"${EMPTY-default}":           "",
		"${NONE:-default}":           "default",
		"${NONE-default}":            "default",
		"${NONE:-}":                  "",
		"${NONE:-${FULL}}":           "value",
		"${NONE:-a${OTHER:-x}b}-end": "aa bb-end",
		"${FULL:+present}":           "present",
		"${NONE:+present}":           "",
		"${EMPTY:+present}":          "",
		"${EMPTY+present}":           "present",
		"${FULL:?it is needed}":      "value",
		"${EMPTY?it is needed}":      "",
		"$$FULL":                     "$FULL",
		"$${FULL}":                   "${FULL}",
		"$$$FULL":                    "$value",
		"100$":                       "100$",
		"$1 $ 2":                     "$1 $ 2",
	} {
		t.Run(text, func(t *testing.T) {
			t.Parallel()
			file := fmt.Sprintf("services: {web: {image: nginx, environment: {TEXT: %q}}}", text)
			plan := planOf(t, compose.Source{File: file, Found: env(values)}, compose.Choices{})
			if got := variable(t, plan, "web", "TEXT").Value(); got != want {
				t.Errorf("the app gets %q, want %q", got, want)
			}
		})
	}
}

// The library is what Docker uses, so it says what every other text gives.
func TestVariablesAreReplacedAsTheLibraryDoes(t *testing.T) {
	t.Parallel()
	pieces := []string{"$", "$$", "{", "}", "${", "${A}", "$A", "${B", ":-", "-", ":+", "+", "?", ":?", "x", " ", "_", "1", "${C:-", "${A:-", "é", "\n", "${N:-${A}}"}
	values := map[string]string{"A": "one", "B": "", "C": "$A ${B} }"}
	random := rand.New(rand.NewPCG(1, 2)) // the same texts on every run
	var compared int
	for range 20_000 {
		var text strings.Builder
		for range 1 + random.IntN(7) {
			text.WriteString(pieces[random.IntN(len(pieces))])
		}
		want, err := template.SubstituteWithOptions(text.String(), func(name string) (string, bool) {
			value, found := values[name]
			return value, found
		}, template.WithoutLogging)
		got, names, gotErr := compose.Expand(text.String(), values)
		missing := len(names) != 0
		// The library guesses what a text means when its braces do not close, or close in
		// another line. Nori refuses it.
		isBroken := staysOpen(text.String()) || strings.Contains(text.String(), "\n")
		if (err != nil) != (gotErr != nil) && !missing && !isBroken {
			t.Fatalf("%q gives the error %v, and the library gives %v", text.String(), gotErr, err)
		}
		if err != nil || gotErr != nil {
			continue
		}
		compared++
		if got != want {
			t.Fatalf("%q becomes %q, and the library makes it %q", text.String(), got, want)
		}
	}
	if compared < 5_000 {
		t.Errorf("only %d texts had a value to compare", compared)
	}
}

// staysOpen reports whether a text has a { without its }. The library takes the } of {}
// for a part of a name.
func staysOpen(text string) bool {
	open := 0
	text = strings.ReplaceAll(text, "{}", "{")
	for _, r := range text {
		switch {
		case r == '{':
			open++
		case r == '}' && open > 0:
			open--
		}
	}
	return open != 0
}
