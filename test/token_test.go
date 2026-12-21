package test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptrace"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// createToken creates an access token as the person signed in on the computer,
// and returns it.
func (c *computer) createToken(name, permission string) string {
	c.t.Helper()
	r := c.nori("", "token", "create", name, "--permission", permission, "--json")
	if r.exitCode != 0 {
		c.t.Fatalf("token create exited with %d: %s", r.exitCode, r.stderr)
	}
	return parseJSON(c.t, r.stdout)["access_token"]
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
		t.Run(permission, func(t *testing.T) {
			t.Parallel()
			c := newComputer(t)
			c.signInWith(admin.in(t).createToken("my-"+permission, permission), s)
			identity := parseJSON(t, c.nori("", "whoami", "--json").stdout)
			if identity["permission"] != permission {
				t.Errorf("the access token has %s permission", identity["permission"])
			}
			if identity["user"] != "admin" {
				t.Errorf("the access token acts for %s, not for the user who created it", identity["user"])
			}
		})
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
			{"machine", "add"},
		} {
			t.Run(permission+" "+strings.Join(args, " "), func(t *testing.T) {
				t.Parallel()
				r := c.in(t).nori("", args...)
				if r.exitCode != exitDenied {
					t.Errorf("exited with %d, want %d", r.exitCode, exitDenied)
				}
				if !strings.Contains(r.stderr, "permission is not enough") {
					t.Errorf("printed %q, want it to say that the permission is not enough", r.stderr)
				}
				if tokenPattern.MatchString(r.stdout) {
					t.Errorf("printed an access token: %s", r.stdout)
				}
			})
		}
	}
}

func TestAccessTokensAreListedByName(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	admin.createToken("deploy-script", "operate")
	admin.createToken("assistant", "read")

	r := admin.nori("", "token", "list")
	want := "" +
		"NAME           USER   PERMISSION\n" +
		"assistant      admin  read\n" +
		"deploy-script  admin  operate\n" +
		"first          admin  admin\n"
	if r.stdout != want {
		t.Errorf("token list printed:\n%s\nwant:\n%s%s", r.stdout, want, r.stderr)
	}
}

func TestAccessTokensAreListedWithoutTheTokensThemselves(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	admin.createToken("assistant", "read")
	admin.createToken("deploy-script", "operate")

	r := admin.nori("", "token", "list", "--json")
	var list struct {
		AccessTokens []map[string]string `json:"access_tokens"`
	}
	if err := json.Unmarshal([]byte(r.stdout), &list); err != nil {
		t.Fatalf("token list --json printed %q: %v", r.stdout, err)
	}
	if len(list.AccessTokens) != 3 {
		t.Errorf("token list --json has %d access tokens, want 3: %s", len(list.AccessTokens), r.stdout)
	}
	if tokenPattern.MatchString(r.stdout) {
		t.Errorf("token list --json shows an access token: %s", r.stdout)
	}
}

func TestTokenCreateAnswersInJSON(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)

	created := parseJSON(t, admin.nori("", "token", "create", "laptop", "--permission", "operate", "--json").stdout)
	want := map[string]string{"name": "laptop", "user": "admin", "permission": "operate", "access_token": created["access_token"]}
	if !maps.Equal(created, want) {
		t.Errorf("token create answered %v, want %v", created, want)
	}
	if !tokenPattern.MatchString(created["access_token"]) {
		t.Errorf("token create answered %q as the access token", created["access_token"])
	}
}

func TestTokenRevokeAnswersInJSON(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	admin.createToken("laptop", "operate")

	revoked := parseJSON(t, admin.nori("", "token", "revoke", "laptop", "--json").stdout)
	if want := map[string]string{"name": "laptop"}; !maps.Equal(revoked, want) {
		t.Errorf("token revoke answered %v, want %v", revoked, want)
	}
}

func TestAccessTokenThatCannotBeShownDoesNotStay(t *testing.T) {
	t.Parallel()
	for name, open := range map[string]func(*testing.T) *os.File{
		"the disk is full": func(t *testing.T) *os.File {
			t.Helper()
			full, err := os.OpenFile("/dev/full", os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			return full
		},
		"nobody reads the pipe": func(t *testing.T) *os.File {
			t.Helper()
			read, write, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			read.Close()
			return write
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin := startServerAndSignIn(t)
			output := open(t)
			defer output.Close()

			ctx, cancel := context.WithTimeout(t.Context(), patience)
			defer cancel()
			var stderr bytes.Buffer
			create := admin.command(ctx, "token", "create", "unseen", "--permission", "admin")
			create.Stdout, create.Stderr = output, &stderr
			err := create.Run()
			if exit := new(exec.ExitError); !errors.As(err, &exit) {
				t.Fatalf("token create did not run until it failed: %v", err)
			}
			if code := create.ProcessState.ExitCode(); code != exitFailure {
				t.Errorf("token create exited with %d, want %d: %s", code, exitFailure, stderr.String())
			}
			if !strings.Contains(stderr.String(), "so it was revoked") {
				t.Errorf("token create does not say that it revoked the access token: %s", stderr.String())
			}

			list := admin.nori("", "token", "list")
			if list.exitCode != 0 {
				t.Fatalf("token list exited with %d: %s", list.exitCode, list.stderr)
			}
			if strings.Contains(list.stdout, "unseen") {
				t.Errorf("an access token that nobody has seen stays valid:\n%s", list.stdout)
			}
		})
	}
}

func TestRevokedAccessTokenStopsWorkingOnTheNextCommand(t *testing.T) {
	t.Parallel()
	s, admin := startServerAndSignIn(t)
	c := newComputer(t)
	c.signInWith(admin.createToken("laptop", "admin"), s)

	if r := admin.nori("", "token", "revoke", "laptop"); r.exitCode != 0 {
		t.Fatalf("token revoke exited with %d: %s", r.exitCode, r.stderr)
	}

	if r := c.nori("", "whoami"); r.exitCode != exitUnauthenticated {
		t.Errorf("whoami with a revoked token exited with %d, want %d: %s", r.exitCode, exitUnauthenticated, r.stderr)
	}
	if r := admin.nori("", "token", "list"); strings.Contains(r.stdout, "laptop") {
		t.Errorf("token list shows the revoked token:\n%s", r.stdout)
	}
}

func TestRequestThatWaitsWhileItsAccessTokenIsRevokedIsRefused(t *testing.T) {
	t.Parallel()
	s, admin := startServerAndSignIn(t)
	leaked := admin.createToken("leaked", "admin")
	start := len(admin.auditLog())

	// A tool that asks before it sends learns that the server has authenticated
	// the request and waits for the rest of it.
	content, rest := io.Pipe()
	waiting := make(chan struct{})
	ctx := httptrace.WithClientTrace(t.Context(), &httptrace.ClientTrace{Got100Continue: func() { close(waiting) }})
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://"+s.address+"/api/v1/access-tokens", content)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+leaked)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Expect", "100-continue")
	tool := newTool(t, s)
	type answer struct{ status, challenge string }
	answered := make(chan answer, 1)
	go func() {
		response, err := tool.http.Do(request)
		if err != nil {
			answered <- answer{status: err.Error()}
			return
		}
		defer response.Body.Close()
		answered <- answer{response.Status, response.Header.Get("WWW-Authenticate")}
	}()
	select {
	case <-waiting:
	case <-time.After(patience):
		t.Fatal("the server never waited for the rest of the request")
	}

	if r := admin.nori("", "token", "revoke", "leaked"); r.exitCode != 0 {
		t.Fatalf("token revoke exited with %d: %s", r.exitCode, r.stderr)
	}
	if _, err := io.WriteString(rest, `{"name":"another","permission":"admin"}`); err != nil {
		t.Fatal(err)
	}
	if err := rest.Close(); err != nil {
		t.Fatal(err)
	}

	got := <-answered
	if want := "401 Unauthorized"; got.status != want {
		t.Errorf("the server answered %s, want %s", got.status, want)
	}
	if !strings.HasPrefix(got.challenge, "Bearer") {
		t.Errorf("the server asked for %q, want it to ask for an access token as it does of anyone unknown", got.challenge)
	}
	if list := admin.nori("", "token", "list").stdout; strings.Contains(list, "another") {
		t.Errorf("the revoked access token created another:\n%s", list)
	}
	checkEntries(t, admin.auditLog()[start:], []entry{
		{User: "admin", AccessTokenName: "first", Action: "revoke-access-token", Target: "leaked", Result: "success"},
		{User: "admin", AccessTokenName: "leaked", Action: "create-access-token", Target: "another", Result: "denied"},
	})
}

func TestLastAdminAccessTokenCannotBeRevoked(t *testing.T) {
	t.Parallel()
	s, admin := startServerAndSignIn(t)
	admin.createToken("assistant", "read")

	r := admin.nori("", "token", "revoke", "first")
	if r.exitCode != 1 {
		t.Errorf("revoking the last admin token exited with %d, want 1", r.exitCode)
	}
	if !strings.Contains(r.stderr, "last access token with admin permission") {
		t.Errorf("revoking the last admin token printed %q", r.stderr)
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
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := admin.in(t).nori("", "token", "create", "--permission", "read", "--", name)
			if r.exitCode != 1 {
				t.Errorf("exited with %d, want 1", r.exitCode)
			}
			if !strings.Contains(r.stderr, message) {
				t.Errorf("printed %q, want it to mention %q", r.stderr, message)
			}
			if tokenPattern.MatchString(r.stdout) {
				t.Errorf("printed an access token: %s", r.stdout)
			}
		})
	}
}

func TestRefusedNameCannotTakeControlOfTheTerminal(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)

	const clearScreen = "\x1b[2J"
	for _, command := range []string{"create", "revoke"} {
		t.Run(command, func(t *testing.T) {
			t.Parallel()
			r := admin.in(t).nori("", "token", command, "x"+clearScreen)
			if r.exitCode != 1 {
				t.Errorf("exited with %d, want 1", r.exitCode)
			}
			if strings.Contains(r.stderr, "\x1b") {
				t.Errorf("printed a control character: %q", r.stderr)
			}
		})
	}
}

func TestRevokingSomethingThatCannotBeANameBlamesTheName(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)

	for _, name := range []string{".", "..", ""} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := admin.in(t).nori("", "token", "revoke", "--", name)
			if r.exitCode != 1 {
				t.Errorf("exited with %d, want 1", r.exitCode)
			}
			if !strings.Contains(r.stderr, "letters, digits") {
				t.Errorf("printed %q, want it to explain what a name is", r.stderr)
			}
		})
	}
}

func TestRevokingAnAccessTokenThatDoesNotExistSaysSo(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)

	r := admin.nori("", "token", "revoke", "nothing")
	if r.exitCode != 1 {
		t.Errorf("exited with %d, want 1", r.exitCode)
	}
	if !strings.Contains(r.stderr, "no access token has this name") {
		t.Errorf("printed %q, want it to say that no access token has this name", r.stderr)
	}
}

func TestAccessTokenIsRefusedAPermissionThatDoesNotExist(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)

	r := admin.nori("", "token", "create", "laptop", "--permission", "root")
	if r.exitCode != 1 {
		t.Errorf("exited with %d, want 1", r.exitCode)
	}
	if !strings.Contains(r.stderr, "read, operate, admin") {
		t.Errorf("printed %q, want it to list the permissions", r.stderr)
	}
	if list := admin.nori("", "token", "list").stdout; strings.Contains(list, "laptop") {
		t.Errorf("the access token was created:\n%s", list)
	}
}

func TestNameOfARevokedAccessTokenCanBeReused(t *testing.T) {
	t.Parallel()
	s, admin := startServerAndSignIn(t)
	admin.createToken("laptop", "read")
	admin.nori("", "token", "revoke", "laptop")

	c := newComputer(t)
	c.signInWith(admin.createToken("laptop", "operate"), s)
	if got := parseJSON(t, c.nori("", "whoami", "--json").stdout)["permission"]; got != "operate" {
		t.Errorf("the new laptop token has %s permission, want operate", got)
	}
}

func TestCommandThatOnlyGroupsOthersListsThem(t *testing.T) {
	t.Parallel()
	for group, commands := range map[string][]string{
		"token":   {"create", "list", "revoke"},
		"audit":   {"list"},
		"machine": {"add", "list"},
	} {
		t.Run(group, func(t *testing.T) {
			t.Parallel()
			r := newComputer(t).nori("", group)
			if r.exitCode != 0 {
				t.Errorf("exited with %d: %s", r.exitCode, r.stderr)
			}
			for _, command := range commands {
				if !strings.Contains(r.stdout, "\n  "+command+" ") {
					t.Errorf("printed no line about %s:\n%s", command, r.stdout)
				}
			}
		})
	}
}

func TestUnknownCommandFails(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{{"tokn"}, {"token", "revok", "first"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			t.Parallel()
			r := newComputer(t).nori("", args...)
			if r.exitCode != 1 {
				t.Errorf("exited with %d, want 1", r.exitCode)
			}
			if !strings.Contains(r.stderr, "unknown command") {
				t.Errorf("printed %q", r.stderr)
			}
		})
	}
}
