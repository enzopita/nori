package app_test

import (
	"testing"

	"github.com/enzopita/nori/internal/app"
)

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
			received, err := app.Document{Image: "nginx", Variables: map[string]string{"NAME": written}}.Environment()
			if err != nil {
				t.Fatal(err)
			}
			if got := received["NAME"]; got != want {
				t.Errorf("the app receives %q, want %q", got, want)
			}
		})
	}
}

func TestVariableWithSomethingKeptForSecretsIsRefused(t *testing.T) {
	t.Parallel()
	for _, written := range []string{"${NAME}", "${", "${}", "a ${NAME} b", "$${A} ${B}", "$${${A}", "{${"} {
		t.Run(written, func(t *testing.T) {
			t.Parallel()
			received, err := app.Document{Image: "nginx", Variables: map[string]string{"NAME": written}}.Environment()
			if err == nil {
				t.Errorf("the app receives %q, want it to be refused", received["NAME"])
			}
		})
	}
}
