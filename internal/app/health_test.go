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
		"after an escaped name":        {[]string{"CMD", "/$${A}/ask", "${A}"}, []string{"/${A}/ask", "one"}},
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

// Podman takes some programs for something else, and writes the name of one that cannot
// run to the journal. The machine does not trust that the server looked.
func TestProgramOfAHealthCheckIsOneThatPodmanRuns(t *testing.T) {
	t.Parallel()
	secrets := map[string]app.Hidden{"WORD": "none", "SPACE": "/hunter2 b"}
	for name, test := range map[string]struct {
		written []string
		refused bool
	}{
		"a word of Podman":              {[]string{"CMD", "None", "a"}, true},
		"a word of Podman in an option": {[]string{"CMD", "/a", "${WORD}"}, false},
		"alone, with a space":           {[]string{"CMD", "/a b"}, true},
		"with an argument, and a space": {[]string{"CMD", "/a b", "${SPACE}"}, false},
		"a secret":                      {[]string{"CMD", "${SPACE}", "c"}, true},
		"alone, with a secret in it":    {[]string{"CMD", "/a/${WORD}"}, true},
		"what looks like a secret":      {[]string{"CMD", "/a/$${WORD}"}, false},
		"the text for a shell":          {[]string{"CMD-SHELL", "${WORD}"}, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			check := app.HealthCheck{Test: test.written}
			err := app.Document{Image: "nginx", HealthCheck: &check}.Check()
			if refused := err != nil; refused != test.refused {
				t.Errorf("the server refuses it: %t (%v), want %t", refused, err, test.refused)
			}
			command, err := check.Command(secrets)
			if refused := err != nil; refused != test.refused {
				t.Errorf("the machine refuses it: %t (%v), want %t", refused, err, test.refused)
			}
			if err == nil {
				return
			}
			if command != nil {
				t.Errorf("the machine runs %q, and also refuses it", command)
			}
			invalid, ok := errors.AsType[app.InvalidError](err)
			if !ok {
				t.Fatalf("the machine says %v, want an error about an option", err)
			}
			if want := "health_check.test"; invalid.Option != want {
				t.Errorf("the machine blames the option %q, want %q", invalid.Option, want)
			}
			if want := "hunter2"; strings.Contains(invalid.Error(), want) {
				t.Errorf("the machine says %q, which has the secret", invalid.Error())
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
	invalid, ok := errors.AsType[app.InvalidError](err)
	if !ok {
		t.Fatalf("with more than 16 KiB, the health check gives %v, want an error about an option", err)
	}
	if want := "health_check.test"; invalid.Option != want {
		t.Errorf("with more than 16 KiB, it blames the option %q, want %q", invalid.Option, want)
	}
	if want := "16 KiB"; !strings.Contains(invalid.Error(), want) {
		t.Errorf("with more than 16 KiB, it says %q, want it to say %q", invalid.Error(), want)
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
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"A", "B", "COMMAND", "ENTRYPOINT", "FILE", "VARIABLE"}; !slices.Equal(all, want) {
		t.Errorf("the document uses %q, want %q", all, want)
	}
}
