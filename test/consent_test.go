package test

import (
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

// startWithoutReason signs in to a server that shows a reason to refuse a change, and
// has it no more when the change arrives: a machine connected again, or an app ended with
// a volume. It returns how many changes it was asked for.
func (c *computer) startWithoutReason(shown string) (changes func() int32) {
	c.t.Helper()
	var asked atomic.Int32
	c.signInToStandIn(func(w http.ResponseWriter, r *http.Request) {
		answer := shown
		if r.Method != http.MethodGet || asked.Load() > 0 {
			asked.Add(1)
			answer = `{"id":"aaaabbbbcccc","result":"succeeded","ended_at":"2026-12-23T10:00:00Z"}`
		}
		io.WriteString(w, answer) //nolint:errcheck // then the command fails in another way
	})
	return asked.Load
}

const (
	usedVolume     = `{"id":"abcdefgh2345","project":"blog","name":"data","machine":"web","apps":["web"]}`
	usedSecret     = `{"id":"abcdefgh2345","project":"blog","name":"KEY","apps":["web"]}`
	offlineProject = `{"apps":[],"volumes":[{"id":"abcdefgh2345","name":"data","machine":"db"}],"secrets":[],"registries":[],` +
		`"machines":[{"name":"db","online":false},{"name":"web","online":true}],"seen":"a"}`
	offlineUser    = `{"apps":[{"id":"abcdefgh2345","name":"api","machine":"db","online":false,"runs":true}],"seen":"a"}`
	replacedSecret = `{"apps":[],"seen":"a","replacement":"bcdefghijk23"}`
)

func TestCommandNeverCountsOnARefusalInsteadOfAsking(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		shown    string
		args     []string
		reason   string // as the server gives it
		exitCode int
	}{
		"to delete a volume": {
			usedVolume,
			[]string{"volume", "delete", "blog/data"},
			"the app web uses the volume, so it cannot be deleted", exitConflict,
		},
		"to delete a secret": {
			usedSecret,
			[]string{"secret", "delete", "blog/KEY"},
			"these apps use the secret, and nothing changed: web", exitConflict,
		},
		"to remove a project": {
			offlineProject,
			[]string{"project", "remove", "blog"},
			"a project is removed only while all of its machines are online, and db is not, so nothing was removed", exitOffline,
		},
		"to remove a project with its volumes": {
			offlineProject,
			[]string{"project", "remove", "blog", "--delete-volumes"},
			"a project is removed only while all of its machines are online, and db is not, so nothing was removed", exitOffline,
		},
		"to replace a secret of an offline machine": {
			offlineUser,
			[]string{"secret", "replace", "blog/KEY", "--generate"},
			"apps on db use the secret, and db is not online, so nothing changed. To leave those apps with the value that they have, use --skip-offline", exitOffline,
		},
		"to replace a secret that is being replaced": {
			replacedSecret,
			[]string{"secret", "replace", "blog/KEY", "--generate"},
			"the secret KEY has another operation that did not end yet, and nothing changed", exitConflict,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := newComputer(t)
			changes := c.startWithoutReason(test.shown)
			term := c.openTerminal(test.args...)
			if code := term.exitCode(); code != test.exitCode {
				t.Errorf("exited with %d, want %d", code, test.exitCode)
			}
			if screen := term.screen.String(); !strings.Contains(screen, test.reason) {
				t.Errorf("the terminal shows:\n%s\nwant it to say %q", screen, test.reason)
			}
			if asked := changes(); asked != 0 {
				t.Errorf("asked the server for %d changes that nobody confirmed", asked)
			}
		})
	}
}
