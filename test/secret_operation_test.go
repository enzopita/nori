package test

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// secretToken is the value of the secret that a health check and a command have in these
// tests.
const secretToken = "walrus-8-of-the-check"

// withSecrets are the options of an app that receives secrets in every way. The last ones
// are its command, so nothing goes after them.
var withSecrets = []string{
	"-e", "A=" + asSecret("PASSWORD"), "--secret-file", "PASSWORD:/run/a", "--health-cmd", "check " + asSecret("TOKEN"),
	"--", "run", asSecret("TOKEN"),
}

// createsSecrets stores the secrets of withSecrets.
func (c *computer) createsSecrets() {
	c.t.Helper()
	c.createSecret("blog/PASSWORD", secretValue)
	c.createSecret("blog/TOKEN", secretToken)
}

// checkSecretsAreFree deletes the secrets of withSecrets, which only works if nothing
// uses them.
func (c *computer) checkSecretsAreFree() {
	c.t.Helper()
	for _, name := range []string{"PASSWORD", "TOKEN"} {
		if r := c.nori("", "secret", "delete", "blog/"+name, "--yes"); r.exitCode != 0 {
			c.t.Errorf("secret delete exited with %d: %s", r.exitCode, r.stderr)
		}
	}
}

// checkReceivesSecrets checks that the app with an ID has the secrets of withSecrets.
func (c *computer) checkReceivesSecrets(appID string) {
	c.t.Helper()
	if got, want := c.variablesInSecrets(appID), map[string]string{"A": secretValue}; !maps.Equal(got, want) {
		c.t.Errorf("the app receives the variables %q, want %q", got, want)
	}
	if got, want := c.filesInSecrets(appID), map[string]string{"/run/a uid=0,gid=0,mode=0444": secretValue}; !maps.Equal(got, want) {
		c.t.Errorf("the app receives the files %q, want %q", got, want)
	}
	if unit := c.unitOfApp(appID); !strings.Contains(unit, `check `+secretToken+`\"]`) {
		c.t.Errorf("the health check does not have its secret:\n%s", unit)
	}
	checkUnitHas(c.t, c.unitOfApp(appID), `Exec="run" "`+secretToken+`"`)
}

func TestOperationThatIsCancelledLeavesNoSecret(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"create", "change"} {
		for name, test := range map[string]struct {
			holds func(web *computer)
			kept  int // secrets that Podman got by then
		}{
			"while it downloads": {func(web *computer) { web.holdsDownloads() }, 0},
			"while Podman keeps them": {func(web *computer) {
				web.keepsSecretsWith(`case "${10}" in *-file-1) while [ -e "$HOME/secret.sh" ]; do sleep 0.02; done; exit 1 ;; esac`)
			}, 1},
		} {
			t.Run(action+" "+name, func(t *testing.T) {
				t.Parallel()
				_, admin, web := startServerWithMachine(t)
				web.checksAppsWith("true")
				admin.createsSecrets()
				downloads, unit := 1, ""
				var before app
				if action == "change" {
					admin.createSecret("blog/OLD", "another-"+secretValue)
					before = admin.createdApp("blog/web", "-e", "A="+asSecret("OLD"), "--secret-file", "OLD:/run/a")
					downloads, unit = 2, web.unitOfApp(before.ID)
				}
				traces, had := web.traces(), len(web.secretsOfPodman())
				test.holds(web)
				args := append([]string{"app", action, "blog/web", "--image", "nginx:1.30", "--no-wait"}, withSecrets...)
				started := readJSON[appOperation](admin, args...)
				waitUntil(t, "the operation waits", func() bool {
					return web.downloads() == downloads && len(web.secretsOfPodman()) == had+test.kept
				})

				if r := admin.cancel(started.ID); r.exitCode != 0 {
					t.Errorf("operation cancel exited with %d: %s", r.exitCode, r.stderr)
				}
				if got := web.traces(); !slices.Equal(got, traces) {
					t.Errorf("the machine has %v, want %v", got, traces)
				}
				if action == "change" && web.unitOfApp(before.ID) != unit {
					t.Errorf("the machine has the unit\n%s\nwant\n%s", web.unitOfApp(before.ID), unit)
				}
				checkNoSecretIn(t, web.home)
				admin.checkSecretsAreFree()
			})
		}
	}
}

// Podman writes the secrets of every app of the machine over the old ones. Stopping it
// meanwhile leaves half of the file, and no app can have a secret anymore.
func TestPodmanEndsWhatItWritesOfSecrets(t *testing.T) {
	t.Parallel()
	const writing = `touch "$HOME/writes-secrets"; sleep 1; rm "$HOME/writes-secrets"`
	for name, test := range map[string]struct {
		slow       string // what of the stand-in takes a second
		begins     []string
		interrupts func(i *interruption)
	}{
		"while it creates them and someone cancels the operation": {
			"secret.sh",
			[]string{"change", "blog/web", "-e", "A=" + asSecret("TOKEN"), "--no-wait"},
			func(i *interruption) { i.admin.cancel(i.operation) },
		},
		"while it creates them and the agent stops": {
			"secret.sh",
			[]string{"change", "blog/web", "-e", "A=" + asSecret("TOKEN"), "--no-wait"},
			func(i *interruption) { i.agent.stop() },
		},
		"while it deletes them and the agent stops": {
			"rm-secret.sh",
			[]string{"remove", "blog/web", "--yes", "--no-wait"},
			func(i *interruption) { i.agent.stop() },
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			i := startsInterruption(t)
			i.admin.createsSecrets()
			i.admin.createdApp("blog/web", "-e", "A="+asSecret("PASSWORD"))
			i.web.keepsFile(test.slow, writing)
			i.operation = readJSON[appOperation](i.admin, append([]string{"app"}, test.begins...)...).ID
			isWriting := func() bool {
				_, err := os.Stat(filepath.Join(i.web.home, "writes-secrets"))
				return err == nil
			}
			waitUntil(t, "Podman writes the secrets", isWriting)

			test.interrupts(i)
			if isWriting() {
				t.Error("Nori stopped Podman while it wrote the secrets")
			}
		})
	}
}

// While an app waits for another, a machine that has its secrets already would have them
// for nothing if the other never gets there.
func TestAppReceivesItsSecretsOnlyWhenItStarts(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"create", "change"} {
		for name, test := range map[string]struct {
			meanwhile func(w *waiting, operation string)
			result    string
		}{
			"when the other is ready": {func(w *waiting, _ string) { w.machine().checksAppsWith("true") }, "succeeded"},
			"after its agent was killed": {func(w *waiting, _ string) {
				kill(w.agent.cmd)
				<-w.agent.exited
				w.machine().checksAppsWith("true")
				w.machine().startAgent("agent")
			}, "succeeded"},
			"unless it is cancelled": {func(w *waiting, operation string) {
				if r := w.admin.cancel(operation, "--no-wait"); r.exitCode != 0 {
					w.t.Errorf("operation cancel exited with %d: %s", r.exitCode, r.stderr)
				}
			}, "cancelled"},
			"unless the other stops": {func(w *waiting, _ string) { w.admin.changed("stop", "blog/db") }, "failed"},
		} {
			t.Run(action+" "+name, func(t *testing.T) {
				t.Parallel()
				w := startsWaiting(t, action, "healthy", "--ready-timeout", "1m") // the commands of the test take a while
				w.admin.createsSecrets()
				w.machine().passesChecksOfOthers(w.db.ID)
				// An agent that was killed while it waits downloads the image again.
				w.admin.addRegistryCredential("blog", "ghcr.io", "octocat", registryPassword)
				w.machine().hasPrivateImages("ghcr.io", "octocat", registryPassword)
				before := w.machine().secretsOfPodman()
				args := []string{"app", action, "blog/web", "--image", "ghcr.io/owner/site:2", "--no-wait"}
				if action == "create" {
					args = append(args, "--depends-on", "db=healthy")
				}
				started := readJSON[appOperation](w.admin, append(args, withSecrets...)...)
				w.admin.waitForStep(started.ID, "waiting")

				if got := w.machine().secretsOfPodman(); !slices.Equal(got, before) {
					t.Errorf("while the app waits, Podman has the secrets %q, want %q", got, before)
				}
				checkNoSecretIn(t, w.machine().home)
				if r := w.admin.nori("", "secret", "delete", "blog/PASSWORD", "--yes", "--json"); parseFailure(t, r.stderr).Code != "in-use" {
					t.Errorf("while the app waits, secret delete printed %q, want the secret to be in use", r.stderr)
				}
				if test.result == "succeeded" {
					exposesSecrets(t, started.AppID)
				}
				test.meanwhile(w, started.ID)

				if o := w.ends(started.ID); o.Result != test.result {
					t.Errorf("the operation has %s (%s), want %s", o.Result, o.Reason, test.result)
				}
				if test.result == "succeeded" {
					w.machine().checkReceivesSecrets(started.AppID)
					waitUntilForgotten(t, filepath.Dir(w.machine().agentFile()))
					return
				}
				if got := w.machine().secretsOfPodman(); !slices.Equal(got, before) {
					t.Errorf("Podman has the secrets %q, want %q", got, before)
				}
				w.checkUntouched(action)
				w.admin.checkSecretsAreFree()
			})
		}
	}
}
