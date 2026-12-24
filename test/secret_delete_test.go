package test

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
)

func TestSecretIsDeleted(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	admin.createProject("blog")
	admin.createSecret("blog/PASSWORD", secretValue)
	admin.createSecret("blog/OTHER", secretValue)

	r := admin.nori("", "secret", "delete", "blog/PASSWORD", "--yes")
	if r.exitCode != 0 {
		t.Fatalf("secret delete exited with %d: %s", r.exitCode, r.stderr)
	}
	if want := "Deleted the secret PASSWORD of the project blog.\n"; r.stdout != want {
		t.Errorf("secret delete printed %q, want %q", r.stdout, want)
	}
	if got, want := admin.secretNames("blog"), []string{"OTHER"}; !slices.Equal(got, want) {
		t.Errorf("the project has the secrets %q, want %q", got, want)
	}
	again := admin.nori("", "secret", "delete", "blog/PASSWORD", "--yes", "--json")
	if got, want := parseFailure(t, again.stderr).Code, "secret-not-found"; got != want {
		t.Errorf("deleting it again has the code %q, want %q", got, want)
	}
}

func TestDeletingASecretAsksInATerminal(t *testing.T) { //nolint:tparallel // as below
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	admin.createProject("blog")
	admin.createSecret("blog/PASSWORD", secretValue)

	for _, answer := range []struct { //nolint:paralleltest // each step begins where the one before ended
		typed string
		code  int
		left  []string
	}{
		{"\r", 1, []string{"PASSWORD"}},
		{"n\r", 1, []string{"PASSWORD"}},
		{"y\r", 0, nil},
	} {
		t.Run(fmt.Sprintf("the answer %q", answer.typed), func(t *testing.T) {
			admin := admin.in(t)
			term := admin.openTerminal("secret", "delete", "blog/PASSWORD")
			term.waitFor("This deletes the secret PASSWORD of the project blog, which no app uses. Nori cannot give its value back.")
			term.waitFor("Delete it? [y/N] ")
			term.typeKeys(answer.typed)
			if code := term.exitCode(); code != answer.code {
				t.Errorf("secret delete exited with %d, want %d:\n%s", code, answer.code, term.screen.String())
			}
			if got := admin.secretNames("blog"); !slices.Equal(got, answer.left) {
				t.Errorf("the project has the secrets %q, want %q", got, answer.left)
			}
		})
	}
}

func TestDeletingASecretNeedsYesOutsideATerminal(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	admin.createProject("blog")
	admin.createSecret("blog/PASSWORD", secretValue)

	r := admin.nori("y\n", "secret", "delete", "blog/PASSWORD", "--json")
	if got, want := parseFailure(t, r.stderr).Code, "confirmation-needed"; got != want {
		t.Errorf("the code is %q, want %q", got, want)
	}
	if got, want := admin.secretNames("blog"), []string{"PASSWORD"}; !slices.Equal(got, want) {
		t.Errorf("the project has the secrets %q, want %q", got, want)
	}
}

func TestSecretInUseIsNotDeleted(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	admin.createSecret("blog/PASSWORD", secretValue)
	checkRefused := func(when string, apps ...string) {
		t.Helper()
		for _, args := range [][]string{{}, {"--yes"}} { // it does not ask first what it would refuse
			r := admin.nori("", append([]string{"secret", "delete", "blog/PASSWORD", "--json"}, args...)...)
			refused := parseFailure(t, r.stderr)
			if want := "in-use"; refused.Code != want {
				t.Errorf("%s, the code is %q, want %q", when, refused.Code, want)
			}
			if r.exitCode != exitConflict {
				t.Errorf("%s, secret delete exited with %d, want %d", when, r.exitCode, exitConflict)
			}
			if want := strings.Join(apps, ", "); !strings.Contains(refused.Error, want) {
				t.Errorf("%s, printed %q, want it to name %s", when, refused.Error, want)
			}
		}
		if got, want := admin.secretNames("blog"), []string{"PASSWORD"}; !slices.Equal(got, want) {
			t.Errorf("%s, the project has the secrets %q, want %q", when, got, want)
		}
	}

	release := web.holdsDownloads()
	t.Cleanup(release)
	started := readJSON[appOperation](admin, "app", "create", "blog/web", "--image", "nginx:1.29", "--no-wait", "-e", "A="+asSecret("PASSWORD"))
	checkRefused("while an operation uses it", "web")
	release()
	waitUntil(t, "the operation ends", func() bool { return admin.operation(started.ID).Result != "running" })
	admin.createdApp("blog/admin", "-e", "A="+asSecret("PASSWORD"))
	checkRefused("while two apps use it", "admin", "web")
	admin.changed("stop", "blog/web")
	admin.changed("remove", "blog/admin")
	checkRefused("while an app that is stopped uses it", "web")

	admin.changed("remove", "blog/web")
	if r := admin.nori("", "secret", "delete", "blog/PASSWORD", "--yes"); r.exitCode != 0 {
		t.Errorf("once nobody uses it, secret delete exited with %d: %s", r.exitCode, r.stderr)
	}
}

func TestAppThatIsNotCreatedDoesNotUseASecret(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	admin.createSecret("blog/PASSWORD", secretValue)
	web.pullsWith("echo 'Error: no such image' >&2; exit 125")
	if r := admin.createApp("blog/web", "--image", "nginx:1.29", "-e", "A="+asSecret("PASSWORD")); r.exitCode != exitNotDone {
		t.Fatalf("app create exited with %d, want %d: %s", r.exitCode, exitNotDone, r.stderr)
	}
	if r := admin.nori("", "secret", "delete", "blog/PASSWORD", "--yes"); r.exitCode != 0 {
		t.Errorf("secret delete exited with %d: %s", r.exitCode, r.stderr)
	}
}

func TestNewSecretWithTheNameOfADeletedOneIsAnother(t *testing.T) {
	t.Parallel()
	s, admin, web := startServerWithMachine(t)
	admin.createSecret("blog/PASSWORD", secretValue)
	first := admin.secrets("blog")[0]
	admin.createdApp("blog/web", "-e", "A="+asSecret("PASSWORD"))
	admin.changed("remove", "blog/web")
	if r := admin.nori("", "secret", "delete", "blog/PASSWORD", "--yes"); r.exitCode != 0 {
		t.Fatalf("secret delete exited with %d: %s", r.exitCode, r.stderr)
	}
	admin.createSecret("blog/PASSWORD", "another "+secretValue)

	second := admin.secrets("blog")[0]
	if second.ID == first.ID {
		t.Error("the new secret has the ID of the one that was deleted")
	}
	// Whoever confirmed the deletion saw the first one.
	response := newTool(t, s).call(http.MethodDelete, "/api/v1/projects/blog/secrets/PASSWORD?id="+first.ID, "Bearer "+s.token())
	if got, want := parseFailure(t, readAll(t, response)).Code, "revision-changed"; got != want {
		t.Errorf("deleting the first one has the code %q, want %q", got, want)
	}
	if got := admin.secrets("blog"); len(got) != 1 {
		t.Fatalf("the project has the secrets %+v, want one", got)
	} else if got[0].ID != second.ID {
		t.Errorf("the project has the secret %+v, want %+v", got[0], second)
	}
	created := admin.createdApp("blog/web", "-e", "A="+asSecret("PASSWORD"))
	if got, want := web.variablesInSecrets(created.ID)["A"], "another "+secretValue; got != want {
		t.Errorf("a new app receives %q, want %q", got, want)
	}
}

func TestDeletingAsksAgainWhenTheNameIsOfAnotherSecret(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	admin.createProject("blog")
	admin.createSecret("blog/PASSWORD", secretValue)
	term := admin.openTerminal("secret", "delete", "blog/PASSWORD")
	term.waitFor("Delete it? [y/N] ")
	if r := admin.nori("", "secret", "delete", "blog/PASSWORD", "--yes"); r.exitCode != 0 {
		t.Fatalf("secret delete exited with %d: %s", r.exitCode, r.stderr)
	}
	admin.createSecret("blog/PASSWORD", secretValue)

	term.typeKeys("y\r")
	term.waitFor("Nothing was deleted: meanwhile, another secret got the name.")
	term.waitFor("Delete it? [y/N] ")
	term.typeKeys("n\r")
	if code := term.exitCode(); code != 1 {
		t.Errorf("secret delete exited with %d, want 1:\n%s", code, term.screen.String())
	}
	if got, want := admin.secretNames("blog"), []string{"PASSWORD"}; !slices.Equal(got, want) {
		t.Errorf("the project has the secrets %q, want %q", got, want)
	}
}

// Nobody would know the value, and the name would be taken.
func TestSecretThatCannotBeShownIsNotKept(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	admin.createProject("blog")
	full, err := os.OpenFile("/dev/full", os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer full.Close()
	ctx, cancel := context.WithTimeout(t.Context(), patience)
	defer cancel()
	var stderr bytes.Buffer
	create := admin.command(ctx, "secret", "create", "blog/PASSWORD", "--generate", "--show")
	create.Stdout, create.Stderr = full, &stderr
	if err := create.Run(); err == nil {
		t.Error("secret create did not fail")
	}
	if want := "could not be shown, so it was deleted"; !strings.Contains(stderr.String(), want) {
		t.Errorf("printed %q, want it to say %q", stderr.String(), want)
	}
	if got := admin.secrets("blog"); len(got) != 0 {
		t.Errorf("the project has %+v, want none", got)
	}
}
