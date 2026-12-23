package app_test

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/enzopita/nori/internal/app"
)

// documentWith returns a document with a variable NAME.
func documentWith(written string) app.Document {
	return app.Document{Image: "nginx", Variables: map[string]string{"NAME": written}}
}

func TestVariableHasTheTextThatWasWritten(t *testing.T) {
	t.Parallel()
	for written, want := range map[string]string{
		"":                  "",
		"plain":             "plain",
		"$":                 "$",
		"$$":                "$$",
		"$NAME $(id) }{":    "$NAME $(id) }{",
		"$ {NAME}":          "$ {NAME}",
		"$${NAME}":          "${NAME}",
		"$${":               "${",
		"$$${":              "$${",
		"$$$$${A}":          "$$$${A}",
		"$${$${A}}":         "${${A}}",
		"a $${A} b $${B} c": "a ${A} b ${B} c",
	} {
		t.Run(written, func(t *testing.T) {
			t.Parallel()
			received, err := documentWith(written).Environment(nil)
			if err != nil {
				t.Fatal(err)
			}
			if got := string(received["NAME"].Text); got != want {
				t.Errorf("the app receives %q, want %q", got, want)
			}
			if received["NAME"].HasSecret {
				t.Error("the value has a secret, want none")
			}
		})
	}
}

func TestSecretIsReplacedOnceInAVariable(t *testing.T) {
	t.Parallel()
	secrets := map[string]app.Hidden{"A": "one", "_b2": "two", "NESTED": "${A} $${A} }$", "LINES": "x\ny\n"}
	for written, want := range map[string]string{
		"${A}":                          "one",
		"${A}${_b2}${A}":                "onetwoone",
		"postgres://me:${A}@db/x?y=$1}": "postgres://me:one@db/x?y=$1}",
		"$${A}${A}$${_b2}":              "${A}one${_b2}",
		"${NESTED}":                     "${A} $${A} }$",
		"${NESTED}{A}":                  "${A} $${A} }${A}",
		"{${A}}":                        "{one}",
		"${LINES}":                      "x\ny\n",
	} {
		t.Run(written, func(t *testing.T) {
			t.Parallel()
			received, err := documentWith(written).Environment(secrets)
			if err != nil {
				t.Fatal(err)
			}
			if got := string(received["NAME"].Text); got != want {
				t.Errorf("the app receives %q, want %q", got, want)
			}
			if !received["NAME"].HasSecret {
				t.Error("nothing says that the value has a secret")
			}
		})
	}
}

func TestOtherUseOfWhatNamesASecretIsRefused(t *testing.T) {
	t.Parallel()
	for _, written := range []string{
		"${", "${}", "${NAME", "{${", "${1NAME}", "${MY-NAME}", "${ NAME }", "${NAME:-default}", "${NAME?}", "${${NAME}}", "$${A} ${", "$${${A", "${NOME_É}",
		"${" + strings.Repeat("N", 256) + "}",
	} {
		t.Run(written, func(t *testing.T) {
			t.Parallel()
			err := documentWith(written).Check()
			if err == nil {
				t.Fatal("the document is accepted, want it to be refused")
			}
			if want := "Write $${"; !strings.Contains(err.Error(), want) {
				t.Errorf("the reason is %q, want it to say %q", err, want)
			}
		})
	}
}

func TestDocumentSaysWhichSecretsItUses(t *testing.T) {
	t.Parallel()
	document := app.Document{Image: "nginx", Variables: map[string]string{"X": "${B} $${C} ${A}", "Y": "${B}", "Z": "plain"}}
	names, err := document.Secrets()
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"A", "B"}; !slices.Equal(names, want) {
		t.Errorf("the document uses %q, want %q", names, want)
	}
}

func TestSecretsHaveToExistAndToFitInTheVariables(t *testing.T) {
	t.Parallel()
	// Linux counts NAME=value with a byte that ends it, and takes 128 KiB.
	const largest = 131072 - 6
	eight := map[string]string{} // each one takes a pointer of 8 bytes too, and all of them 1 MiB
	for i := range 8 {
		eight[fmt.Sprintf("NAM%d", i)] = "${A}"
	}
	for name, test := range map[string]struct {
		variables map[string]string
		sizes     map[string]int
		option    string // empty if everything is right
	}{
		"that exist":                {map[string]string{"NAME": "${A}${B}"}, map[string]int{"A": 1, "B": 2}, ""},
		"with one that does not":    {map[string]string{"X": "${A}", "NAME": "${A}${B}"}, map[string]int{"A": 1}, "variables.NAME"},
		"of the largest size":       {map[string]string{"NAME": "a${A}"}, map[string]int{"A": largest - 1}, ""},
		"with a byte too many":      {map[string]string{"NAME": "aa${A}"}, map[string]int{"A": largest - 1}, "variables.NAME"},
		"that fill what there is":   {eight, map[string]int{"A": largest - 8}, ""},
		"that are too much in all":  {eight, map[string]int{"A": largest - 7}, "variables"},
		"that are too much by far":  {map[string]string{"NAME": strings.Repeat("${A}", 20000)}, map[string]int{"A": 256 << 10}, "variables.NAME"},
		"that nobody uses are fine": {map[string]string{"NAME": "x"}, map[string]int{"A": 256 << 10}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			document := app.Document{Image: "nginx", Variables: test.variables}
			secrets := map[string]app.Hidden{}
			for name, size := range test.sizes {
				secrets[name] = app.Hidden(strings.Repeat("x", size))
			}
			_, withValues := document.Environment(secrets)
			for who, err := range map[string]error{"the server": document.CheckSecrets(test.sizes), "the agent": withValues} {
				t.Run(who, func(t *testing.T) {
					t.Parallel()
					option := ""
					if invalid, ok := errors.AsType[app.InvalidError](err); ok {
						option = invalid.Option
					}
					if option != test.option {
						t.Errorf("it blames %q, want %q: %v", option, test.option, err)
					}
				})
			}
		})
	}
}

func TestSecretWithWhatNoVariableCanHaveIsRefused(t *testing.T) {
	t.Parallel()
	received, err := documentWith("a${A}").Environment(map[string]app.Hidden{"A": "x\x00y"})
	if err == nil {
		t.Errorf("the app receives %d bytes, want the value to be refused", len(received["NAME"].Text))
	}
}
