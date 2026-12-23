package app_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/enzopita/nori/internal/app"
)

func TestSecretIsReplacedOnceInAHealthCheck(t *testing.T) {
	t.Parallel()
	secrets := map[string]app.Hidden{"A": "one", "NESTED": `${A} $(id) "'`}
	for name, test := range map[string]struct{ written, want []string }{
		"in the text for the shell":    {[]string{"CMD-SHELL", "ask ${A}:${NESTED} $${A} $A"}, []string{"/bin/sh", "-c", `ask one:${A} $(id) "' ${A} $A`}},
		"in one argument of a program": {[]string{"CMD", "/ask", "${NESTED}", "a${A}"}, []string{"/ask", `${A} $(id) "'`, "aone"}},
		"as the program":               {[]string{"CMD", "${A}"}, []string{"one"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			command, err := app.HealthCheck{Test: test.written}.Command(secrets)
			if err != nil {
				t.Fatal(err)
			}
			got := make([]string, len(command))
			for i, text := range command {
				got[i] = string(text)
			}
			if !slices.Equal(got, test.want) {
				t.Errorf("the machine runs %q, want %q", got, test.want)
			}
		})
	}
}

func TestSizeOfAHealthCheckCountsItsSecrets(t *testing.T) {
	t.Parallel()
	const most = 16 << 10
	document := app.Document{Image: "nginx", HealthCheck: &app.HealthCheck{Test: []string{"CMD-SHELL", "ask ${A}${A}"}}}
	if err := document.CheckSecrets(map[string]int{"A": (most - len("ask ")) / 2}); err != nil {
		t.Errorf("with 16 KiB, the health check is refused: %v", err)
	}
	err := document.CheckSecrets(map[string]int{"A": (most-len("ask "))/2 + 1})
	if invalid, ok := errors.AsType[app.InvalidError](err); !ok || invalid.Option != "health_check.test" || !strings.Contains(invalid.Error(), "16 KiB") {
		t.Errorf("with more than 16 KiB, the health check gives %v, want it refused for its size", err)
	}
}

func TestExposedSecretsAreTheOnesInArguments(t *testing.T) {
	t.Parallel()
	document := documentWith("${VARIABLE}")
	document.SecretFiles = []app.SecretFile{{Secret: "FILE", Path: "/run/a"}}
	if got := document.ExposedSecrets(); len(got) != 0 {
		t.Errorf("without arguments, every user of the machine sees %q, want none", got)
	}
	document.Entrypoint, document.Command = []string{"/run", "${ENTRYPOINT}"}, []string{"$${VARIABLE}", "${COMMAND} ${B}"}
	if got, want := document.ExposedSecrets(), []string{"B", "COMMAND", "ENTRYPOINT"}; !slices.Equal(got, want) {
		t.Errorf("without a health check, every user of the machine sees %q, want %q", got, want)
	}
	document.HealthCheck = &app.HealthCheck{Test: []string{"CMD", "/ask", "${B} $${VARIABLE}", "${A}${B}"}}
	if got, want := document.ExposedSecrets(), []string{"A", "B", "COMMAND", "ENTRYPOINT"}; !slices.Equal(got, want) {
		t.Errorf("every user of the machine sees %q, want %q", got, want)
	}
	all, err := document.Secrets()
	if want := []string{"A", "B", "COMMAND", "ENTRYPOINT", "FILE", "VARIABLE"}; err != nil || !slices.Equal(all, want) {
		t.Errorf("the document uses %q (%v), want %q", all, err, want)
	}
}
