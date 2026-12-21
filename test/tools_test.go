package test

import (
	"encoding/json"
	"maps"
	"path/filepath"
	"strings"
	"testing"
)

// parseJSON reads the only JSON object in the output of a command.
func parseJSON(t *testing.T, output string) map[string]string {
	t.Helper()
	var object map[string]string
	if err := json.Unmarshal([]byte(output), &object); err != nil {
		t.Fatalf("%q is not a JSON object: %v", output, err)
	}
	return object
}

func TestServerAnswersInJSON(t *testing.T) {
	t.Parallel()
	c := newComputer(t)
	data := filepath.Join(t.TempDir(), "data")

	s := c.startServer("--data", data, "--json")
	first := parseJSON(t, s.stdout.String())
	if r := c.nori(first["access_token"], "login", first["address"]); r.exitCode != 0 {
		t.Errorf("login exited with %d: %s", r.exitCode, r.stderr)
	}
	if first["fingerprint"] == "" || !strings.Contains(first["access_token"], first["fingerprint"]) {
		t.Errorf("the access token does not carry the fingerprint of the server: %v", first)
	}
	s.stop()

	second := parseJSON(t, c.startServer("--data", data, "--json").stdout.String())
	if token, printed := second["access_token"]; printed {
		t.Errorf("second start printed the access token %q", token)
	}
	if second["fingerprint"] != first["fingerprint"] {
		t.Errorf("fingerprint changed from %s to %s", first["fingerprint"], second["fingerprint"])
	}
}

func TestCommandsAnswerInJSON(t *testing.T) {
	t.Parallel()
	c := newComputer(t)
	s := c.startServer()

	r := c.nori("", "whoami", "--json")
	if r.exitCode != exitUnauthenticated || r.stdout != "" || parseJSON(t, r.stderr)["error"] == "" {
		t.Errorf("whoami before signing in: %+v", r)
	}

	r = c.nori(s.token(), "login", s.address, "--json")
	want := map[string]string{"address": s.address, "user": "admin", "permission": "admin"}
	if got := parseJSON(t, r.stdout); !maps.Equal(got, want) {
		t.Errorf("login answered %v, want %v", got, want)
	}

	r = c.nori("", "whoami", "--json")
	want = map[string]string{"user": "admin", "permission": "admin"}
	if got := parseJSON(t, r.stdout); !maps.Equal(got, want) {
		t.Errorf("whoami answered %v, want %v", got, want)
	}
}
