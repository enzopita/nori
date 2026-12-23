package podman

import (
	"strings"
	"testing"

	"github.com/enzopita/nori/internal/app"
)

// The tests of nori app create cover what a unit says. This one covers what no
// command can send, because the server and the agent check it before.
func TestUnitHasNoValueThatCouldSayMore(t *testing.T) {
	t.Parallel()
	for name, value := range map[string]string{
		"with a line":        "nginx\nNetwork=host",
		"with a return":      "nginx\rNetwork=host",
		"with a space":       "nginx --privileged",
		"with a quote":       `nginx"`,
		"with a specifier":   "nginx%h",
		"with a variable":    "nginx$HOME",
		"that joins lines":   `nginx\`,
		"that nobody sees":   "nginx\x00",
		"that empties lists": "",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			of := app.App{ID: "abcdefghijkl", Name: "web", Project: app.Project{ID: "mnopqrstuvwx", Name: "blog"}}
			if content, err := (configuration{app: of, operation: "abcdefghijkl", image: image{exact: value}}).unit(); err == nil {
				t.Errorf("wrote this unit, want it to be refused:\n%s", content)
			} else if value != "" && strings.Contains(err.Error(), value) {
				t.Errorf("the error repeats the value: %v", err)
			}
		})
	}
}

// The nori that the other tests drive has another limit. A change of this line would be drift
// for every app from before.
func TestUnitGivesAStartFifteenMinutes(t *testing.T) {
	t.Parallel()
	of := app.App{ID: "abcdefghijkl", Name: "web", Project: app.Project{ID: "mnopqrstuvwx", Name: "blog"}}
	content, err := (configuration{app: of, operation: "abcdefghijkl", image: image{exact: "docker.io/library/nginx@sha256:" + strings.Repeat("a", 64)}}).unit()
	if err != nil {
		t.Fatal(err)
	}
	if want := "\nTimeoutStartSec=900\n"; !strings.Contains(string(content), want) {
		t.Errorf("the unit does not have %q:\n%s", want, content)
	}
}
