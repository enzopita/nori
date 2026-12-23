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

// Podman takes some programs for something else. The server cannot see that if a secret
// has the name, so the machine looks once it has the value.
func TestProgramOfAHealthCheckIsOneThatPodmanRuns(t *testing.T) {
	t.Parallel()
	secrets := map[string]app.Hidden{"WORD": "none", "SPACE": "/hunter2 b", "REST": "check"}
	for name, test := range map[string]struct {
		written                   []string
		serverRefuses, agentTakes bool
	}{
		"a word of Podman":                       {[]string{"CMD", "None", "a"}, true, false},
		"a word of Podman in a secret":           {[]string{"CMD", "${WORD}", "a"}, false, false},
		"a word of Podman before a secret":       {[]string{"CMD", "cmd${REST}"}, false, true},
		"alone, with a space":                    {[]string{"CMD", "/a b"}, true, false},
		"alone, with a space in a secret":        {[]string{"CMD", "${SPACE}"}, false, false},
		"with an argument, and a space":          {[]string{"CMD", "/a b", "c"}, false, true},
		"with an argument, a space and a secret": {[]string{"CMD", "${SPACE}", "c"}, false, true},
		"the text for a shell":                   {[]string{"CMD-SHELL", "none ${WORD}"}, false, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			check := app.HealthCheck{Test: test.written}
			err := app.Document{Image: "nginx", HealthCheck: &check}.Check()
			if refused := err != nil; refused != test.serverRefuses {
				t.Errorf("the server refuses it: %t (%v), want %t", refused, err, test.serverRefuses)
			}
			command, err := check.Command(secrets)
			if takes := err == nil; takes != test.agentTakes {
				t.Errorf("the machine runs it: %t (%v), want %t", takes, err, test.agentTakes)
			}
			if err == nil {
				return
			}
			if command != nil {
				t.Errorf("the machine runs %q, and also refuses it", command)
			}
			if invalid, ok := errors.AsType[app.InvalidError](err); !ok || invalid.Option != "health_check.test" || strings.Contains(invalid.Error(), "hunter2") {
				t.Errorf("the machine says %v, want it to name the option and not the secret", err)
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
