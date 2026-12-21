package test

import (
	"encoding/json"
	"maps"
	"strings"
	"testing"
)

// createToken creates an access token as the person signed in on the computer.
func (c *computer) createToken(name, permission string) string {
	c.t.Helper()
	r := c.nori("", "token", "create", name, "--permission", permission, "--json")
	created := parseJSON(c.t, r.stdout)
	want := map[string]string{"name": name, "user": "admin", "permission": permission, "access_token": created["access_token"]}
	if r.exitCode != 0 || !maps.Equal(created, want) || !tokenPattern.MatchString(created["access_token"]) {
		c.t.Fatalf("token create exited with %d and answered %v: %s", r.exitCode, created, r.stderr)
	}
	return created["access_token"]
}

// startServerAndSignIn starts a server on the computer of an administrator, who
// signs in to it.
func startServerAndSignIn(t *testing.T) (*server, *computer) {
	t.Helper()
	c := newComputer(t)
	s := c.startServer()
	c.signIn(s)
	return s, c
}

func TestCreatedAccessTokenHasTheChosenPermission(t *testing.T) {
	t.Parallel()
	s, admin := startServerAndSignIn(t)

	for _, permission := range []string{"read", "operate", "admin"} {
		token := admin.createToken("my-"+permission, permission)
		c := newComputer(t)
		c.signInWith(token, s)
		if got := parseJSON(t, c.nori("", "whoami", "--json").stdout); got["user"] != "admin" || got["permission"] != permission {
			t.Errorf("the token with %s permission belongs to %v", permission, got)
		}
	}
}

func TestPermissionThatIsNotEnoughIsRefused(t *testing.T) {
	t.Parallel()
	s, admin := startServerAndSignIn(t)

	for _, permission := range []string{"read", "operate"} {
		c := newComputer(t)
		c.signInWith(admin.createToken("my-"+permission, permission), s)
		for _, args := range [][]string{
			{"token", "create", "mine", "--permission", "read"},
			{"token", "list"},
			{"token", "revoke", "first"},
			{"audit", "list"},
		} {
			r := c.nori("", args...)
			if r.exitCode != exitDenied {
				t.Errorf("%v with %s permission exited with %d, want %d", args, permission, r.exitCode, exitDenied)
			}
			if !strings.Contains(r.stderr, "permission is not enough") || tokenPattern.MatchString(r.stdout) {
				t.Errorf("%v with %s permission printed %q and %q", args, permission, r.stdout, r.stderr)
			}
		}
	}
}

func TestAccessTokensAreListedWithoutTheTokensThemselves(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	admin.createToken("assistant", "read")
	admin.createToken("deploy-script", "operate")

	r := admin.nori("", "token", "list")
	want := "" +
		"NAME           USER   PERMISSION\n" +
		"assistant      admin  read\n" +
		"deploy-script  admin  operate\n" +
		"first          admin  admin\n"
	if r.exitCode != 0 || r.stdout != want {
		t.Errorf("token list exited with %d and printed:\n%s\nwant:\n%s%s", r.exitCode, r.stdout, want, r.stderr)
	}

	r = admin.nori("", "token", "list", "--json")
	var list struct {
		AccessTokens []map[string]string `json:"access_tokens"`
	}
	if err := json.Unmarshal([]byte(r.stdout), &list); err != nil || len(list.AccessTokens) != 3 {
		t.Errorf("token list --json printed %q: %v", r.stdout, err)
	}
	if tokenPattern.MatchString(r.stdout) {
		t.Errorf("token list --json shows an access token: %s", r.stdout)
	}
}

func TestRevokedAccessTokenStopsWorkingOnTheNextCommand(t *testing.T) {
	t.Parallel()
	s, admin := startServerAndSignIn(t)
	c := newComputer(t)
	c.signInWith(admin.createToken("laptop", "admin"), s)
	if r := c.nori("", "whoami"); r.exitCode != 0 {
		t.Fatalf("whoami exited with %d: %s", r.exitCode, r.stderr)
	}

	if r := admin.nori("", "token", "revoke", "laptop", "--json"); r.exitCode != 0 || parseJSON(t, r.stdout)["name"] != "laptop" {
		t.Fatalf("token revoke exited with %d and printed %q: %s", r.exitCode, r.stdout, r.stderr)
	}

	if r := c.nori("", "whoami"); r.exitCode != exitUnauthenticated {
		t.Errorf("whoami with a revoked token exited with %d, want %d: %s", r.exitCode, exitUnauthenticated, r.stderr)
	}
	if r := admin.nori("", "token", "list"); strings.Contains(r.stdout, "laptop") {
		t.Errorf("token list shows the revoked token:\n%s", r.stdout)
	}
}

func TestLastAdminAccessTokenCannotBeRevoked(t *testing.T) {
	t.Parallel()
	s, admin := startServerAndSignIn(t)
	admin.createToken("assistant", "read")

	r := admin.nori("", "token", "revoke", "first")
	if r.exitCode == 0 || !strings.Contains(r.stderr, "last access token with admin permission") {
		t.Errorf("revoking the last admin token exited with %d: %s", r.exitCode, r.stderr)
	}
	if r := admin.nori("", "whoami"); r.exitCode != 0 {
		t.Fatalf("whoami exited with %d: %s", r.exitCode, r.stderr)
	}

	other := newComputer(t)
	other.signInWith(admin.createToken("second", "admin"), s)
	if r := other.nori("", "token", "revoke", "first"); r.exitCode != 0 {
		t.Errorf("revoking an admin token that is not the last exited with %d: %s", r.exitCode, r.stderr)
	}
}

func TestAccessTokenIsRefusedAnUnclearName(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)

	for name, message := range map[string]string{
		"first":                 "already has this name",
		"two words":             "letters, digits",
		"-looks-like-an-option": "letters, digits",
		strings.Repeat("a", 65): "64",
	} {
		r := admin.nori("", "token", "create", "--permission", "read", "--", name)
		if r.exitCode != 1 || !strings.Contains(r.stderr, message) || tokenPattern.MatchString(r.stdout) {
			t.Errorf("creating %q exited with %d and printed %q, want it to mention %q", name, r.exitCode, r.stderr, message)
		}
	}
}

func TestNameOfARevokedAccessTokenCanBeReused(t *testing.T) {
	t.Parallel()
	s, admin := startServerAndSignIn(t)
	admin.createToken("laptop", "read")
	admin.nori("", "token", "revoke", "laptop")

	c := newComputer(t)
	c.signInWith(admin.createToken("laptop", "operate"), s)
	if got := parseJSON(t, c.nori("", "whoami", "--json").stdout); got["permission"] != "operate" {
		t.Errorf("the new laptop token belongs to %v", got)
	}
}

func TestUnknownCommandFails(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{{"tokn"}, {"token", "revok", "first"}} {
		r := newComputer(t).nori("", args...)
		if r.exitCode != 1 || !strings.Contains(r.stderr, "unknown command") {
			t.Errorf("%v exited with %d and printed %q", args, r.exitCode, r.stderr)
		}
	}
}

func TestRevokingSomethingThatCannotBeANameBlamesTheName(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)

	for _, name := range []string{".", "..", ""} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := admin.nori("", "token", "revoke", "--", name)
			if r.exitCode != 1 {
				t.Errorf("exited with %d, want 1", r.exitCode)
			}
			if !strings.Contains(r.stderr, "letters, digits") {
				t.Errorf("printed %q, want it to explain what a name is", r.stderr)
			}
		})
	}
}
