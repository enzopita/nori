package test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
)

func TestOperationGoesOnAfterItsAgentWasKilled(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		step      string
		hold      func(*computer) (release func())
		downloads int // in all
	}{
		"while it downloads":                    {"downloading", (*computer).holdsDownloads, 2},
		"while the container starts":            {"starting", (*computer).holdsStarts, 1},
		"while it waits until the app is ready": {"checking", (*computer).holdsChecks, 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin := startServerAndSignIn(t)
			web := newMachine(t, "5.4.2")
			agent := web.join(admin, "web")
			admin.createProject("blog")
			release := test.hold(web)
			started := admin.startsApp()
			admin.waitForStep(started.ID, test.step)

			kill(agent.cmd)
			<-agent.exited
			release()
			web.startAgent("agent")
			waitUntil(t, "the operation ends", func() bool { return admin.operation(started.ID).EndedAt != "" })
			if o := admin.operation(started.ID); o.Result != "succeeded" {
				t.Errorf("the operation has %s (%s), want succeeded", o.Result, o.Reason)
			}
			if state := readJSON[app](admin, "app", "show", "blog/web").State; state != "running" {
				t.Errorf("the app is %s, want running", state)
			}
			if downloads := web.downloads(); downloads != test.downloads {
				t.Errorf("the machine downloaded the image %d times, want %d", downloads, test.downloads)
			}
		})
	}
}

func TestAppIsNotStartedAgainAfterItsAgentWasKilled(t *testing.T) {
	t.Parallel()
	for moment, test := range map[string]struct {
		step       string
		meanwhile  func(web *computer, appID string) // until the agent is back
		result     string
		containers int // that the operation starts in all
	}{
		"while the container starts":            {"starting", func(*computer, string) {}, "succeeded", 1},
		"while it waits until the app is ready": {"checking", func(*computer, string) {}, "succeeded", 1},
		"before the app ended by itself":        {"checking", func(web *computer, id string) { web.endsApp(id, 1) }, "failed", 1},
		"before the machine started again":      {"checking", (*computer).losesApp, "succeeded", 2},
	} {
		for _, action := range []string{"create", "start", "restart", "change", "apply"} {
			t.Run(action+" "+moment, func(t *testing.T) {
				t.Parallel()
				i := startsInterruption(t)
				args, before := i.prepares(action)
				result, containers := test.result, test.containers
				if action == "change" && result == "failed" { // it goes back, with one more container
					result, containers = "undone", containers+1
				}
				starts := i.web.holdsStarts()
				started := readJSON[appOperation](i.admin, args...)
				// The operation is starting a little before it asks for the container.
				waitUntil(t, "nori asks systemd to start the container", func() bool { return i.web.systemd().makesWait("starts-held") })
				release := starts
				if test.step == "checking" {
					release = i.web.holdsChecks()
					starts()
					i.admin.waitForStep(started.ID, "checking")
				}

				kill(i.agent.cmd)
				<-i.agent.exited
				release()
				waitUntil(t, "systemd has the container", func() bool {
					return i.web.systemd().appState(appPrefix+started.AppID).Active == "active"
				})
				test.meanwhile(i.web, started.AppID)
				i.web.startAgent("agent")
				waitUntil(t, "the operation ends", func() bool { return i.admin.operation(started.ID).EndedAt != "" })
				if o := i.admin.operation(started.ID); o.Result != result {
					t.Errorf("the operation has %s (%s), want %s", o.Result, o.Reason, result)
				}
				if got := i.web.containersOf(started.AppID) - before; got != containers {
					t.Errorf("the operation started %d containers, want %d", got, containers)
				}
			})
		}
	}
}

// prepares returns the command that does an action to the app blog/web, which it creates
// before if the action needs it, and how many containers the app had until then.
func (i *interruption) prepares(action string) (args []string, containers int) {
	i.t.Helper()
	args = append([]string{"app", action, "blog/web", "--no-wait"}, argumentsOf[action]...)
	if action == "create" {
		return append(args, "--image", "nginx:1.29"), 0
	}
	containers = i.web.containersOf(i.admin.createdApp("blog/web").ID)
	if action == "start" {
		i.admin.changed("stop", "blog/web")
	}
	return args, containers
}

// systemd goes on with a start although who asked for it is gone.
func TestAppThatStillStartsWhenItsAgentIsBackStartsOnce(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"create", "start", "restart", "change", "apply"} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			i := startsInterruption(t)
			args, before := i.prepares(action)
			release := i.web.holdsStarts()
			started := readJSON[appOperation](i.admin, args...)
			asked := before + 1 // each container so far was asked for once
			i.web.waitForStarts(started.AppID, asked)

			kill(i.agent.cmd)
			<-i.agent.exited
			i.web.startAgent("agent")
			i.web.waitForStarts(started.AppID, asked+1)
			release()
			waitUntil(t, "the operation ends", func() bool { return i.admin.operation(started.ID).EndedAt != "" })
			if o := i.admin.operation(started.ID); o.Result != "succeeded" {
				t.Errorf("the operation has %s (%s), want succeeded", o.Result, o.Reason)
			}
			if got := i.web.containersOf(started.AppID) - before; got != 1 {
				t.Errorf("the operation started %d containers, want 1", got)
			}
		})
	}
}

func TestOperationIsUnknownUntilItsMachineIsBack(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	web := newMachine(t, "5.4.2")
	agent := web.join(admin, "web")
	admin.createProject("blog")
	release := web.holdsDownloads()
	defer release()
	started := admin.startsApp()
	admin.waitForStep(started.ID, "downloading")
	kill(agent.cmd)
	admin.waitForMachine("web", false)

	o := admin.operation(started.ID)
	if o.Result != "unknown" {
		t.Errorf("while the machine is offline, the operation has %s (%s), want unknown", o.Result, o.Reason)
	}
	if o.EndedAt != "" {
		t.Errorf("while the machine is offline, the operation ended at %s, want it to go on", o.EndedAt)
	}
	if state := readJSON[app](admin, "app", "show", "blog/web").State; state != "unknown" {
		t.Errorf("while the machine is offline, the app is %s, want unknown", state)
	}
	watched := admin.nori("", "operation", "watch", started.ID)
	if watched.exitCode != exitNotKnown {
		t.Errorf("operation watch exited with %d, want %d", watched.exitCode, exitNotKnown)
	}
	if want := "nori operation watch " + started.ID; !strings.Contains(watched.stderr, want) {
		t.Errorf("operation watch printed %q, want it to say how to go back: %q", watched.stderr, want)
	}
	failure := parseFailure(t, admin.nori("", "operation", "watch", started.ID, "--json").stderr)
	if failure.Code != "unknown" {
		t.Errorf("in JSON, the error has the code %q, want unknown", failure.Code)
	}
	if failure.Operation != started.ID {
		t.Errorf("in JSON, the error has the operation %q, want %s", failure.Operation, started.ID)
	}

	release()
	web.startAgent("agent")
	if r := admin.nori("", "operation", "watch", started.ID); r.exitCode != 0 {
		t.Errorf("once the machine is back, operation watch exited with %d: %s", r.exitCode, r.stderr)
	}
}

func TestAppWhoseOperationIsUnknownAcceptsNoOther(t *testing.T) { //nolint:tparallel // as below
	t.Parallel()
	i := startsInterruption(t)
	i.admin.createdApp("blog/web")
	release := i.web.holdsDownloads()
	unknown := readJSON[appOperation](i.admin, "app", "change", "blog/web", "--image", "nginx:1.30", "--no-wait")
	i.admin.waitForStep(unknown.ID, "downloading")
	kill(i.agent.cmd)
	i.admin.waitForMachine("web", false)

	for name, arguments := range map[string][]string{ //nolint:paralleltest // the cases share a server
		"another change":                   {"change", "blog/web", "--variable", "A=1"},
		"the document that it has already": {"change", "blog/web"}, // which needs no machine
		"a start":                          {"start", "blog/web"},
		"a stop":                           {"stop", "blog/web"},
		"a removal":                        {"remove", "blog/web"},
	} {
		t.Run(name, func(t *testing.T) {
			r := i.admin.in(t).change(arguments[0], arguments[1], append(arguments[2:], "--json")...)
			if r.exitCode != exitConflict {
				t.Errorf("exited with %d, want %d", r.exitCode, exitConflict)
			}
			refused := parseFailure(t, r.stderr)
			if refused.Code != "operation-running" {
				t.Errorf("the code is %q, want operation-running", refused.Code)
			}
			if refused.Operation != unknown.ID {
				t.Errorf("the operation is %q, want %s", refused.Operation, unknown.ID)
			}
		})
	}

	release()
	i.web.startAgent("agent")
	if r := i.admin.nori("", "operation", "watch", unknown.ID); r.exitCode != 0 {
		t.Errorf("once the machine is back, operation watch exited with %d: %s", r.exitCode, r.stderr)
	}
	i.admin.changed("change", "blog/web", "--variable", "A=1")
}

func TestPrivateImageIsDownloadedAfterItsAgentWasKilled(t *testing.T) {
	t.Parallel()
	i := startsInterruption(t)
	i.admin.addRegistryCredential("blog", "registry.example.com", "octocat", registryPassword)
	i.startsPrivate("downloading", i.web.holdsDownloads(), "create", "blog/web", "--image", "registry.example.com/owner/site:2")
	i.web.hasPrivateImages("registry.example.com", "octocat", registryPassword)

	i.web.startAgent("agent")
	if r := i.admin.nori("", "operation", "watch", i.operation); r.exitCode != 0 {
		t.Errorf("operation watch exited with %d: %s", r.exitCode, r.stderr)
	}
	i.web.pullsWith("") // only the stand-in for the registry can have the password
	checkFilesHide(t, i.web.home, registryPassword)
}

// startsPrivate starts an operation, and kills the agent once it is in a step, where it
// waits for release.
func (i *interruption) startsPrivate(step string, release func(), args ...string) {
	i.t.Helper()
	defer release()
	before := i.web.downloads()
	i.operation = readJSON[appOperation](i.admin, append(append([]string{"app"}, args...), "--no-wait")...).ID
	i.admin.waitForStep(i.operation, step)
	if step == "downloading" { // which the agent writes down right before it asks Podman
		waitUntil(i.t, "Podman downloads the image", func() bool { return i.web.downloads() > before })
	}
	kill(i.agent.cmd)
	<-i.agent.exited
}

const (
	damagedCredentials = `UPDATE registry_credentials SET sealed_password = x'00'`
	damagedSecrets     = `UPDATE secrets SET sealed_value = x'00'`
)

// damages makes the server start again with something that it cannot read.
func (i *interruption) damages(damaged string) {
	i.t.Helper()
	i.server.stop()
	changeData(i.t, i.data, damaged)
	i.server = i.admin.startServer("--data", i.data, "--listen", i.server.address)
}

func TestOperationSaysThatTheServerCannotReadItsCredential(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		repair string // what a person does to the credential
		images func(web *computer)
	}{
		"until someone replaces it": {"replace", func(web *computer) { web.hasPrivateImages("ghcr.io", "octocat", registryPassword) }},
		"until someone removes it":  {"remove", func(web *computer) { web.pullsWith("") }}, // they are public
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			i := startsInterruption(t)
			i.admin.addRegistryCredential("blog", "ghcr.io", "octocat", registryPassword)
			i.startsPrivate("downloading", i.web.holdsDownloads(), "create", "blog/web", "--image", "ghcr.io/owner/site:2")
			i.damages(damagedCredentials)
			test.images(i.web)

			i.web.startAgent("agent")
			waitUntil(t, "the operation has a reason", func() bool { return i.admin.operation(i.operation).Reason != "" })
			waits := i.admin.operation(i.operation)
			if waits.Result != "running" {
				t.Errorf("the operation has %s (%s), want running", waits.Result, waits.Reason)
			}
			if waits.EndedAt != "" {
				t.Errorf("the operation ended at %s, want it to go on", waits.EndedAt)
			}
			for _, want := range []string{
				"the server cannot read the credential of the project blog for ghcr.io",
				"nori registry replace blog ghcr.io", "nori registry remove blog ghcr.io",
			} {
				if !strings.Contains(waits.Reason, want) {
					t.Errorf("the reason is %q, want it to say %q", waits.Reason, want)
				}
			}
			if strings.Contains(waits.Reason, "octocat") {
				t.Errorf("the reason is %q, which has the user of the credential", waits.Reason)
			}
			if got := i.web.downloads(); got != 1 {
				t.Errorf("without the credential, the machine downloaded the image %d times, want only the first one", got)
			}
			watching := start(t, i.admin.command(t.Context(), "operation", "watch", i.operation))
			watching.waitForMessage(waits.Reason)

			i.admin.changeCredential(test.repair, "blog", "ghcr.io", registryPassword)
			if code := watching.exitCode(); code != 0 {
				t.Errorf("operation watch exited with %d: %s", code, watching.stderr.String())
			}
			o := i.admin.operation(i.operation)
			if o.Result != "succeeded" {
				t.Errorf("the operation has %s (%s), want succeeded", o.Result, o.Reason)
			}
			if o.Reason != "" {
				t.Errorf("the reason is %q, want none", o.Reason)
			}
		})
	}
}

func TestOperationThatDownloadsNothingNeedsNoCredential(t *testing.T) {
	t.Parallel()
	i := startsInterruption(t)
	i.createsPrivateApp()
	i.damages(damagedCredentials)
	i.admin.waitForMachine("web", true)

	if r := i.admin.change("apply", "blog/web"); r.exitCode != 0 {
		t.Errorf("app apply exited with %d: %s", r.exitCode, r.stderr)
	}
	if got := i.web.downloads(); got != 1 {
		t.Errorf("the machine downloaded the image %d times, want only the one from before", got)
	}
}

// createsPrivateApp creates the app blog/web from a private image, with the credential of
// its registry.
func (i *interruption) createsPrivateApp() app {
	i.t.Helper()
	i.admin.addRegistryCredential("blog", "ghcr.io", "octocat", registryPassword)
	i.web.hasPrivateImages("ghcr.io", "octocat", registryPassword)
	return i.admin.createdApp("blog/web", "--image", "ghcr.io/owner/site:2")
}

func TestAppWhoseImageIsGoneWaitsForItsCredential(t *testing.T) {
	t.Parallel()
	replaces := func(i *interruption) { i.admin.changeCredential("replace", "blog", "ghcr.io", registryPassword) }
	for name, test := range map[string]struct {
		meanwhile func(*interruption)
		result    string
		downloads int // in all
	}{
		"until someone replaces it": {replaces, "succeeded", 2},
		"until someone removes it, and the image is public": {func(i *interruption) {
			i.web.pullsWith("")
			i.admin.changeCredential("remove", "blog", "ghcr.io", "")
		}, "succeeded", 2},
		"until someone cancels the operation": {func(i *interruption) {
			if r := i.admin.cancel(i.operation); r.exitCode != 0 {
				i.t.Errorf("operation cancel exited with %d: %s", r.exitCode, r.stderr)
			}
		}, "cancelled", 1},
		"also after its agent was killed": {func(i *interruption) {
			kill(i.agent.cmd)
			<-i.agent.exited
			i.admin.waitForMachine("web", false)
			i.web.startAgent("agent")
			i.admin.waitForMachine("web", true)
			replaces(i)
		}, "succeeded", 2},
		"also after the server was killed": {func(i *interruption) {
			kill(i.server.cmd)
			<-i.server.exited
			i.server = i.admin.startServer("--data", i.data, "--listen", i.server.address)
			i.admin.waitForMachine("web", true)
			replaces(i)
		}, "succeeded", 2},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			i := startsInterruption(t)
			created := i.createsPrivateApp()
			i.web.losesImages()
			i.damages(damagedCredentials)
			i.admin.waitForMachine("web", true)

			i.operation = readJSON[appOperation](i.admin, "app", "apply", "blog/web", "--no-wait").ID
			waitUntil(t, "the operation has a reason", func() bool { return i.admin.operation(i.operation).Reason != "" })
			waits := i.admin.operation(i.operation)
			if want := "the server cannot read the credential of the project blog for ghcr.io, so the machine waits"; !strings.Contains(waits.Reason, want) {
				t.Errorf("the reason is %q, want it to say %q", waits.Reason, want)
			}
			if waits.Result != "running" {
				t.Errorf("the operation has %s, want running", waits.Result)
			}
			if want := []string{"downloading"}; !slices.Equal(waits.steps(), want) {
				t.Errorf("the steps are %q, want %q", waits.steps(), want)
			}
			if got := i.web.downloads(); got != 1 {
				t.Errorf("without the credential, the machine downloaded the image %d times, want only the one from before", got)
			}

			test.meanwhile(i)
			if o := i.admin.ended(i.operation); o.Result != test.result {
				t.Errorf("the operation has %s (%s), want %s", o.Result, o.Reason, test.result)
			}
			if got := i.web.downloads(); got != test.downloads {
				t.Errorf("the machine downloaded the image %d times, want %d", got, test.downloads)
			}
			now := i.admin.appNow()
			if now.State != "running" {
				t.Errorf("the app is %s, want running", now.State)
			}
			if now.Image != created.Image {
				t.Errorf("the app has the image %s, want %s", now.Image, created.Image)
			}
		})
	}
}

// The next connection begins as if nothing was downloaded yet, and the agent, which did not
// stop, already waits for the credential.
func TestCredentialComesAfterTheServerFailedBeforeItHeardOfTheDownload(t *testing.T) {
	t.Parallel()
	i := startsInterruption(t)
	i.createsPrivateApp()
	i.web.losesImages()
	i.web.breaksPodmanFor(`image\ inspect\ *`, waitsToGoOn)
	i.operation = readJSON[appOperation](i.admin, "app", "apply", "blog/web", "--no-wait").ID
	i.web.waitForRecord(i.operation, `"allowed":true`)
	i.releaseData = holdsData(t, i.data)
	i.web.goesOn()
	i.web.waitForRecord(i.operation, `"steps":["downloading"]`)

	i.killServer()
	if o := i.admin.ended(i.operation); o.Result != "succeeded" {
		t.Errorf("the operation has %s (%s), want succeeded", o.Result, o.Reason)
	}
	if got := i.web.downloads(); got != 2 {
		t.Errorf("the machine downloaded the image %d times, want 2", got)
	}
}

func TestOperationNeedsNothingOnceItReplacesTheContainer(t *testing.T) {
	t.Parallel()
	for name, args := range map[string][]string{
		"to create": {"create", "blog/web", "--image", "ghcr.io/owner/site:2", "-e", "A=" + asSecret("PASSWORD")},
		"to change": {"change", "blog/web", "-e", "A=" + asSecret("PASSWORD")},
		"to apply":  {"apply", "blog/web"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			i := startsInterruption(t)
			i.admin.addRegistryCredential("blog", "ghcr.io", "octocat", registryPassword)
			i.admin.createSecret("blog/PASSWORD", secretValue)
			i.web.hasPrivateImages("ghcr.io", "octocat", registryPassword)
			switch args[0] {
			case "change":
				i.admin.createdApp("blog/web", "--image", "ghcr.io/owner/site:2")
			case "apply":
				i.admin.createdApp("blog/web", "--image", "ghcr.io/owner/site:2", "-e", "A="+asSecret("PASSWORD"))
			}
			i.startsPrivate("starting", i.web.holdsStarts(), args...)
			i.damages(damagedCredentials + "; " + damagedSecrets)
			downloads := i.web.downloads()

			i.web.startAgent("agent")
			waitUntil(t, "the operation ends", func() bool { return i.admin.operation(i.operation).EndedAt != "" })
			if o := i.admin.operation(i.operation); o.Result != "succeeded" {
				t.Errorf("the operation has %s (%s), want succeeded", o.Result, o.Reason)
			}
			if got := i.web.downloads(); got != downloads {
				t.Errorf("the machine downloaded the image %d times, want %d", got, downloads)
			}
			if got := i.web.variablesInSecrets(i.admin.operation(i.operation).AppID)["A"]; got != secretValue {
				t.Errorf("the app receives %q, want %q", got, secretValue)
			}
		})
	}
}

func TestOperationSaysThatTheServerCannotReadItsSecret(t *testing.T) {
	t.Parallel()
	i := startsInterruption(t)
	i.admin.createSecret("blog/PASSWORD", secretValue)
	create := []string{"create", "blog/web", "--image", "nginx:1.29", "-e", "A=" + asSecret("PASSWORD")}
	i.startsPrivate("downloading", i.web.holdsDownloads(), create...)
	i.damages(damagedSecrets)

	i.web.startAgent("agent")
	waitUntil(t, "the operation has a reason", func() bool { return i.admin.operation(i.operation).Reason != "" })
	want := "the server cannot read the secret PASSWORD of the project blog, so the machine waits, and cannot go on. " +
		"Cancel the operation: nori operation cancel " + i.operation +
		". Then replace the secret: nori secret replace blog/PASSWORD"
	o := i.admin.operation(i.operation)
	if o.Result != "running" {
		t.Errorf("the operation has %s (%s), want running", o.Result, o.Reason)
	}
	if o.Reason != want {
		t.Errorf("the reason is %q, want %q", o.Reason, want)
	}

	if r := i.admin.cancel(i.operation); r.exitCode != 0 {
		t.Fatalf("operation cancel exited with %d: %s", r.exitCode, r.stderr)
	}
	if r := i.admin.replaceSecret("PASSWORD", secretValue); r.exitCode != 0 {
		t.Fatalf("secret replace exited with %d: %s", r.exitCode, r.stderr)
	}
	if r := i.admin.operate(append([]string{"app"}, create...)...); r.exitCode != 0 {
		t.Errorf("app create exited with %d: %s", r.exitCode, r.stderr)
	}
}

// The machine needs nothing to undo what it did.
func TestOperationThatCannotGoOnIsCancelled(t *testing.T) {
	t.Parallel()
	for name, damaged := range map[string]string{"without its credential": damagedCredentials, "without its secret": damagedSecrets} {
		for moment, isAway := range map[string]bool{"while it waits": false, "while its machine is away": true} {
			for _, action := range []string{"create", "change"} {
				t.Run(action+" "+name+" "+moment, func(t *testing.T) {
					t.Parallel()
					i := startsInterruption(t)
					i.admin.addRegistryCredential("blog", "ghcr.io", "octocat", registryPassword)
					i.admin.createSecret("blog/PASSWORD", secretValue)
					if action == "change" {
						i.admin.createdApp("blog/web")
					}
					traces := i.web.traces()
					i.startsPrivate("downloading", i.web.holdsDownloads(), action, "blog/web", "--image", "ghcr.io/owner/site:2", "-e", "A="+asSecret("PASSWORD"))
					i.damages(damaged)
					if isAway {
						i.admin.waitForMachine("web", false)
					} else {
						i.web.startAgent("agent")
						waitUntil(t, "the operation has a reason", func() bool { return i.admin.operation(i.operation).Reason != "" })
					}

					if r := i.admin.cancel(i.operation, "--no-wait"); r.exitCode != 0 {
						t.Errorf("operation cancel exited with %d: %s", r.exitCode, r.stderr)
					}
					if isAway {
						i.web.startAgent("agent")
					}
					waitUntil(t, "the operation ends", func() bool { return i.admin.operation(i.operation).EndedAt != "" })
					o := i.admin.operation(i.operation)
					if o.Result != "cancelled" {
						t.Errorf("the operation has %s (%s), want cancelled", o.Result, o.Reason)
					}
					if o.Reason != "" {
						t.Errorf("the reason is %q, want none", o.Reason)
					}
					if got := i.web.traces(); !slices.Equal(got, traces) {
						t.Errorf("the machine has %v, want %v", got, traces)
					}
				})
			}
		}
	}
}

// saysMissingOperation is what the agent writes when the server refuses it because it
// has no permission for an operation that the server let it begin, or a record that is too
// old.
const saysMissingOperation = "no record, or an old one, of an operation that the server let it begin"

func TestOperationThatARestoredAgentDoesNotKnowIsAbandoned(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	web := newMachine(t, "5.4.2")
	agent := web.join(admin, "web")
	admin.createProject("blog")
	backup := web.backUpAgent()
	release := web.holdsDownloads()
	defer release()
	started := admin.startsApp()
	admin.waitForStep(started.ID, "downloading")
	kill(agent.cmd)
	<-agent.exited
	web.restoreAgent(backup)
	web.startAgentOffline().waitForMessage(saysMissingOperation)

	refused := admin.machines()[0]
	if refused.Online {
		t.Error("the machine is online, want its agent to be refused")
	}
	if refused.Refusal == nil {
		t.Fatal("the machine has no refusal")
	}
	if refused.Refusal.Reason != "missing-operation" {
		t.Errorf("the agent was refused because of %s, want missing-operation", refused.Refusal.Reason)
	}
	if got, want := refused.Refusal.Operations, []string{started.ID}; !slices.Equal(got, want) {
		t.Errorf("the refusal is about the operations %v, want %v", got, want)
	}
	if warning := admin.nori("", "machine", "list").stderr; !strings.Contains(warning, started.ID) {
		t.Errorf("machine list warned %q, want it to name the operation %s", warning, started.ID)
	}
	if o := admin.operation(started.ID); o.Result != "unknown" {
		t.Errorf("before anyone accepts the agent, the operation is %s, want unknown", o.Result)
	}

	start := len(admin.auditLog())
	accepted := admin.nori("", "machine", "accept", "web", "--yes")
	if accepted.exitCode != 0 {
		t.Fatalf("machine accept exited with %d: %s", accepted.exitCode, accepted.stderr)
	}
	if !strings.Contains(accepted.stderr, started.ID) {
		t.Errorf("machine accept warned %q, want it to name the operation %s", accepted.stderr, started.ID)
	}
	o := admin.operation(started.ID)
	if o.Result != "abandoned" {
		t.Errorf("the operation has %s (%s), want abandoned", o.Result, o.Reason)
	}
	if o.EndedAt == "" {
		t.Error("the operation did not end")
	}
	watched := admin.nori("", "operation", "watch", started.ID)
	if watched.exitCode != exitNotDone {
		t.Errorf("operation watch exited with %d, want %d", watched.exitCode, exitNotDone)
	}
	if want := "nori app show blog/web"; !strings.Contains(watched.stderr, want) {
		t.Errorf("operation watch printed %q, want it to say how to look at the app: %q", watched.stderr, want)
	}
	checkEntries(t, admin.auditLog()[start:], []entry{
		{User: "admin", AccessTokenName: "first", Action: "create-app", Target: "blog/web", Operation: started.ID, Result: "abandoned"},
		{User: "admin", AccessTokenName: "first", Action: "accept-machine", Target: "web", Result: "success"},
	})
	admin.waitLongerForMachine(lettingIn, "web", true)
	now := admin.appNow()
	if now.State != "stopped" {
		t.Errorf("the app is %s, want stopped, because the machine never had it", now.State)
	}
	if got, want := kindsOf(now.Drift), []string{"unit-missing", "stopped"}; !slices.Equal(got, want) {
		t.Errorf("the drift is %v, want %v", got, want)
	}
}

// holdsData keeps a server from recording anything until the test calls release. It
// can still read what it has.
func holdsData(t *testing.T, dir string) (release func()) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(dir, "nori.db")+"?_txlock=immediate&_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	held, err := db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	return sync.OnceFunc(func() {
		if err := errors.Join(held.Rollback(), db.Close()); err != nil {
			t.Error(err)
		}
	})
}

// waitForRecord waits until the agent of a machine wrote something down about an
// operation.
func (c *computer) waitForRecord(id, what string) {
	c.t.Helper()
	waitUntil(c.t, "the agent writes "+what, func() bool { return strings.Contains(c.record(id), what) })
}

// record returns what the agent of a machine wrote down about an operation, or nothing
// if it does not know the operation yet.
func (c *computer) record(id string) string {
	c.t.Helper()
	content, err := os.ReadFile(c.recordFile(id))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		c.t.Fatal(err)
	}
	return string(content)
}

// recordFile is where the agent of a machine keeps the record of an operation.
func (c *computer) recordFile(id string) string {
	return filepath.Join(filepath.Dir(c.agentFile()), "operations", id, "record.json")
}

// changesMade changes what the record of an operation says that it made, while its agent
// does not run.
func (c *computer) changesMade(id, name, value string) {
	c.t.Helper()
	decoder := json.NewDecoder(strings.NewReader(c.record(id)))
	decoder.UseNumber()
	var record map[string]any
	if err := decoder.Decode(&record); err != nil {
		c.t.Fatal(err)
	}
	made, ok := record["made"].(map[string]any)
	if !ok {
		c.t.Fatalf("the operation made %v, want the parts that it keeps", record["made"])
	}
	if made[name] == nil {
		c.t.Fatalf("the operation did not make %s: %v", name, made)
	}
	made[name] = value
	changed, err := json.Marshal(record)
	if err != nil {
		c.t.Fatal(err)
	}
	if err := os.WriteFile(c.recordFile(id), changed, 0o600); err != nil {
		c.t.Fatal(err)
	}
}

// interruption is an operation that stopped between two moments that the server and
// the agent record.
type interruption struct {
	t           *testing.T
	admin, web  *computer
	server      *server
	data        string // of the server
	agent       *process
	releaseData func()
	operation   string
}

// startsInterruption starts a server with the machine web, which stays connected.
func startsInterruption(t *testing.T) *interruption {
	t.Helper()
	i := &interruption{t: t, admin: newComputer(t), web: newMachine(t, "5.4.2"), data: t.TempDir()}
	i.server = i.admin.startServer("--data", i.data, "--listen", ownAddress())
	i.admin.signIn(i.server)
	i.agent = i.web.join(i.admin, "web")
	i.admin.createProject("blog")
	return i
}

// accepted stops once the agent wrote the order down, and before the server records
// that it can begin.
func (i *interruption) accepted() {
	i.t.Helper()
	i.agent.signal(syscall.SIGSTOP)
	i.operation = i.admin.startsApp().ID
	i.releaseData = holdsData(i.t, i.data)
	i.agent.signal(syscall.SIGCONT)
	i.web.waitForRecord(i.operation, `"allowed":false`)
}

// ended stops once the agent has the result, and before the server records it.
func (i *interruption) ended() {
	i.t.Helper()
	release := i.web.holdsChecks()
	i.operation = i.admin.startsApp().ID
	i.admin.waitForStep(i.operation, "checking")
	i.releaseData = holdsData(i.t, i.data)
	release()
	i.web.waitForRecord(i.operation, `"outcome"`)
}

// recorded stops once the server recorded the result, and before the agent hears it.
func (i *interruption) recorded() {
	i.t.Helper()
	i.ended()
	i.server.waitForMessage("could not record how an operation goes") // so it has the result
	i.agent.signal(syscall.SIGSTOP)
	i.releaseData()
	waitUntil(i.t, "the server records the result", func() bool { return i.admin.operation(i.operation).EndedAt != "" })
}

func (i *interruption) killAgent() {
	i.t.Helper()
	kill(i.agent.cmd)
	<-i.agent.exited
	waitUntil(i.t, "the server notices", func() bool {
		return !slices.ContainsFunc(i.admin.apps(), func(a app) bool { return a.State != "unknown" })
	})
	i.releaseData()
	i.agent = i.web.startAgent("agent")
}

func (i *interruption) killServer() {
	i.t.Helper()
	kill(i.server.cmd)
	<-i.server.exited
	i.releaseData()
	i.agent.signal(syscall.SIGCONT)
	i.server = i.admin.startServer("--data", i.data, "--listen", i.server.address)
	i.admin.waitForMachine("web", true)
}

func TestOperationEndsAsItWasAfterAFailureAtAnyMoment(t *testing.T) {
	t.Parallel()
	for moment, test := range map[string]struct {
		stop   func(*interruption)
		result string
		apps   int
	}{
		"before it can begin":                  {(*interruption).accepted, "failed", 0},
		"before the server records the result": {(*interruption).ended, "succeeded", 1},
		"before the agent hears that it ended": {(*interruption).recorded, "succeeded", 1},
	} {
		for failure, fail := range map[string]func(*interruption){
			"the agent fails":  (*interruption).killAgent,
			"the server fails": (*interruption).killServer,
		} {
			t.Run(failure+" "+moment, func(t *testing.T) {
				t.Parallel()
				i := startsInterruption(t)
				test.stop(i)
				fail(i)
				waitUntil(t, "the operation ends", func() bool { return i.admin.operation(i.operation).EndedAt != "" })
				// Whatever the server or the agent would still do about it, they do after this.
				i.admin.waitForMachine("web", true)
				if o := i.admin.operation(i.operation); o.Result != test.result {
					t.Errorf("the operation has %s (%s), want %s", o.Result, o.Reason, test.result)
				}
				if apps := i.admin.apps(); len(apps) != test.apps {
					t.Errorf("the server has the apps %+v, want %d", apps, test.apps)
				}
				i.web.waitForRecord(i.operation, `"closed":true`)
				if downloads := i.web.downloads(); downloads != test.apps {
					t.Errorf("the machine downloaded the image %d times, want %d", downloads, test.apps)
				}
				if traces := i.web.traces(); (len(traces) > 0) != (test.apps > 0) {
					t.Errorf("the machine has %v", traces)
				}
			})
		}
	}
}

func TestAgentRestoredFromBeforeItsPermissionIsRefused(t *testing.T) {
	t.Parallel()
	i := startsInterruption(t)
	release := i.web.holdsDownloads()
	i.accepted()
	backup := i.web.backUpAgent() // has the order, and not that it can begin
	i.releaseData()
	i.admin.waitForStep(i.operation, "downloading")
	original := i.web.backUpAgent()
	kill(i.agent.cmd)
	<-i.agent.exited

	restored := newCopy(t, backup)
	agent := restored.startAgentOffline()
	agent.waitForMessage(saysMissingOperation)
	if o := i.admin.operation(i.operation); o.Result != "unknown" {
		t.Errorf("the operation is %s, want unknown", o.Result)
	}
	if r := i.admin.nori("", "machine", "accept", "web", "--yes"); r.exitCode != 0 {
		t.Fatalf("machine accept exited with %d: %s", r.exitCode, r.stderr)
	}
	i.admin.waitLongerForMachine(lettingIn, "web", true)
	if o := i.admin.operation(i.operation); o.Result != "abandoned" {
		t.Errorf("once the agent is accepted, the operation is %s, want abandoned", o.Result)
	}
	restored.waitForRecord(i.operation, `"closed":true`)
	if traces := restored.traces(); len(traces) > 0 {
		t.Errorf("the restored agent did the operation, which left %v", traces)
	}

	// The agent that could begin comes back, and the server lets it in.
	agent.stop()
	i.web.restoreAgent(original)
	release()
	i.web.startAgentOffline().waitForMessage(saysOldNumber)
	if r := i.admin.nori("", "machine", "accept", "web", "--yes"); r.exitCode != 0 {
		t.Fatalf("machine accept exited with %d: %s", r.exitCode, r.stderr)
	}
	i.admin.waitLongerForMachine(lettingIn, "web", true)
	i.web.waitForRecord(i.operation, `"closed":true`)
	if downloads := i.web.downloads(); downloads != 1 {
		t.Errorf("the machine downloaded the image %d times, want only the one from before the operation was abandoned", downloads)
	}
	if o := i.admin.operation(i.operation); o.Result != "abandoned" {
		t.Errorf("once the first agent is back, the operation is %s, want abandoned", o.Result)
	}
}

func TestAcceptingAnAgentWithAnOldNumberAbandonsWhatItDoesNotKnow(t *testing.T) {
	t.Parallel()
	i := startsInterruption(t)
	backup := i.web.backUpAgent()
	i.agent.stop()
	i.agent = i.web.startAgent("agent") // which gets a new number
	defer i.web.holdsDownloads()()
	started := i.admin.startsApp()
	i.admin.waitForStep(started.ID, "downloading")
	kill(i.agent.cmd)
	<-i.agent.exited
	i.web.restoreAgent(backup)
	i.web.startAgentOffline().waitForMessage(saysOldNumber)

	r := i.admin.nori("", "machine", "accept", "web", "--yes")
	if r.exitCode != 0 {
		t.Fatalf("machine accept exited with %d: %s", r.exitCode, r.stderr)
	}
	if !strings.Contains(r.stderr, started.ID) {
		t.Fatalf("machine accept printed %q, want it to say %q", r.stderr, started.ID)
	}
	if o := i.admin.operation(started.ID); o.Result != "abandoned" {
		t.Errorf("the operation is %s, want abandoned", o.Result)
	}
	i.admin.waitLongerForMachine(lettingIn, "web", true) // accepting it once is enough
}

func TestAgentWaitsForTheServerBeforeItGoesOn(t *testing.T) {
	t.Parallel()
	i := startsInterruption(t)
	release := i.web.holdsDownloads()
	started := i.admin.startsApp()
	i.admin.waitForStep(started.ID, "downloading")
	kill(i.agent.cmd)
	<-i.agent.exited
	i.server.stop()
	release()
	i.checkWaitsForServer(i.web.startAgentOffline(), started.ID)
	if downloads := i.web.downloads(); downloads != 1 {
		t.Errorf("without the server, the machine downloaded the image %d times, want only the one from before", downloads)
	}

	i.admin.startServer("--data", i.data, "--listen", i.server.address)
	waitUntil(t, "the operation ends", func() bool { return i.admin.operation(started.ID).Result == "succeeded" })
}

func TestMachineThatStopsInterruptsAnOperation(t *testing.T) {
	t.Parallel()
	i := startsInterruption(t)
	// systemd stops the commands of a machine that stops, and nori does not know yet.
	starts := i.web.makesSystemd("stopping")
	i.web.pullsWith("echo 'Error: interrupted' >&2; exit 125")
	started := i.admin.startsApp()
	i.agent.waitForMessage("an operation was interrupted")
	if o := i.admin.operation(started.ID); o.Result != "running" {
		t.Errorf("while the machine stops, the operation is %s (%s), want running", o.Result, o.Reason)
	}
	i.agent.stop()
	starts()
	i.web.pullsWith("")
	i.web.startAgent("agent")
	waitUntil(t, "the operation ends", func() bool { return i.admin.operation(started.ID).EndedAt != "" })
	if o := i.admin.operation(started.ID); o.Result != "succeeded" {
		t.Errorf("the operation has %s (%s), want succeeded", o.Result, o.Reason)
	}
}

func TestOperationThatFailsAfterAnInterruptionLeavesNothing(t *testing.T) {
	t.Parallel()
	i := startsInterruption(t)
	// The agent stops after it wrote the unit, and before it knows that the app exists.
	release := i.web.makesSystemd("reloads-held")
	started := i.admin.startsApp()
	waitUntil(t, "the machine has the app", func() bool { return len(i.web.traces()) == 3 }) // its network, its unit and what Nori keeps of it
	kill(i.agent.cmd)
	<-i.agent.exited
	release()
	i.web.leavesUnitUnfinished(started.AppID)
	i.web.pullsWith("echo 'Error: manifest unknown: the registry is gone' >&2; exit 125")
	i.web.startAgent("agent")

	waitUntil(t, "the operation ends", func() bool { return i.admin.operation(started.ID).EndedAt != "" })
	o := i.admin.operation(started.ID)
	if o.Result != "failed" {
		t.Errorf("the operation has %s (%s), want failed", o.Result, o.Reason)
	}
	if want := "does not exist"; !strings.Contains(o.Reason, want) {
		t.Errorf("the reason is %q, want it to say %q", o.Reason, want)
	}
	if written := "the registry is gone"; strings.Contains(o.Reason, written) {
		t.Errorf("the reason is %q, which has %q, as the registry wrote it", o.Reason, written)
	}
	if traces := i.web.traces(); len(traces) > 0 {
		t.Errorf("the machine still has %v", traces)
	}
	i.web.pullsWith("")
	i.admin.createdApp("blog/web") // the name is free
}

func TestForgettingAMachineEndsItsOperation(t *testing.T) {
	t.Parallel()
	i := startsInterruption(t)
	defer i.web.holdsDownloads()()
	started := i.admin.startsApp()
	i.admin.waitForStep(started.ID, "downloading")

	i.admin.forgetMachine()
	checkRefusedMachine(t, i.agent.exitCode(), i.agent.stderr.String())
	o := i.admin.operation(started.ID)
	if o.Result != "abandoned" {
		t.Errorf("the operation has %s (%s), want abandoned", o.Result, o.Reason)
	}
	if o.EndedAt == "" {
		t.Error("the operation did not end")
	}
}

// A job has no time limit, so nothing else would end the operation that runs it.
func TestForgettingAMachineEndsItsJob(t *testing.T) {
	t.Parallel()
	i := startsInterruption(t)
	job := i.admin.createdApp("blog/migrate", "--job")
	i.web.holdsJobs()
	running := readJSON[appOperation](i.admin, "app", "run", "blog/migrate", "--no-wait")
	i.admin.waitForStep(running.ID, "running")

	i.admin.forgetMachine()
	o := i.admin.operation(running.ID)
	if o.Result != "abandoned" {
		t.Errorf("the operation has %s (%s), want abandoned", o.Result, o.Reason)
	}
	if o.EndedAt == "" {
		t.Error("the operation did not end")
	}
	if state := i.web.systemd().appState(appPrefix + job.ID).Active; state != "activating" && state != "active" {
		t.Errorf("the job is %s on the machine, want it to go on", state)
	}
	if r := i.admin.removeProject("blog", "--yes"); r.exitCode != 0 {
		t.Errorf("project remove exited with %d: %s", r.exitCode, r.stderr)
	}
}

func TestListShowsTheAppsOfAMachineThatDoesNotAnswerAsUnknown(t *testing.T) {
	t.Parallel()
	i := startsInterruption(t)
	newMachine(t, "5.4.2").join(i.admin, "other")
	i.admin.createdApp("blog/web", "--machine", "web")
	i.admin.createdApp("blog/api", "--machine", "other")

	i.agent.signal(syscall.SIGSTOP)
	defer i.agent.signal(syscall.SIGCONT)
	for _, a := range i.admin.apps() {
		if want := map[string]string{"web": "unknown", "api": "running"}[a.Name]; a.State != want {
			t.Errorf("the app %s is %s, want %s", a.Name, a.State, want)
		}
	}
}

func TestSecondAgentInTheSameFolderDoesNotRepeatAnOperation(t *testing.T) {
	t.Parallel()
	i := startsInterruption(t)
	release := i.web.holdsDownloads()
	started := i.admin.startsApp()
	i.admin.waitForStep(started.ID, "downloading")

	i.agent.signal(syscall.SIGSTOP) // the server uses the second one, because this one does not answer
	i.web.startAgent("agent")
	i.server.waitForMessage("does not say how an operation goes")
	i.agent.signal(syscall.SIGCONT)
	release()
	waitUntil(t, "the operation ends", func() bool { return i.admin.operation(started.ID).EndedAt != "" })
	if o := i.admin.operation(started.ID); o.Result != "succeeded" {
		t.Errorf("the operation has %s (%s), want succeeded", o.Result, o.Reason)
	}
	if downloads := i.web.downloads(); downloads != 1 {
		t.Errorf("the machine downloaded the image %d times, want 1", downloads)
	}
}

func TestAgentFinishesTheReplacementOfAContainerWithoutTheServer(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		arguments []string
		result    string
		has       string // what the unit has in the end
	}{
		"when the new revision works":         {[]string{"change", "blog/web", "--variable", "A=2"}, "succeeded", `Environment="A=2"`},
		"when the new revision does not work": {[]string{"change", "blog/web", "--variable", "BROKEN=1"}, "undone", `Environment="A=1"`},
		"when the app was only restarting":    {[]string{"restart", "blog/web"}, "succeeded", `Environment="A=1"`},
		"when the app was applied again":      {[]string{"apply", "blog/web"}, "succeeded", `Environment="A=1"`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			i := startsInterruption(t)
			created := i.admin.createdApp("blog/web", "--variable", "A=1")
			i.web.failsToRunAppsWith("BROKEN=1")
			release := i.web.holdsStarts()
			started := readJSON[appOperation](i.admin, append(append([]string{"app"}, test.arguments...), "--no-wait")...)
			i.admin.waitForStep(started.ID, "starting")
			kill(i.agent.cmd)
			<-i.agent.exited
			i.server.stop()
			release()

			i.web.startAgentOffline()
			i.web.waitForRecord(started.ID, `"outcome"`)
			checkUnitHas(t, i.web.unitOfApp(created.ID), test.has)
			if state := i.web.systemd().appState(appPrefix + created.ID); state.Active != "active" {
				t.Errorf("without the server, the app is %+v, want it to run", state)
			}

			i.admin.startServer("--data", i.data, "--listen", i.server.address)
			waitUntil(t, "the operation ends", func() bool { return i.admin.operation(started.ID).EndedAt != "" })
			if o := i.admin.operation(started.ID); o.Result != test.result {
				t.Errorf("the operation has %s (%s), want %s", o.Result, o.Reason, test.result)
			}
			if got := i.admin.appNow().State; got != "running" {
				t.Errorf("the app is %s, want running", got)
			}
		})
	}
}

func TestAgentWaitsForTheServerBeforeItReplacesAContainer(t *testing.T) {
	t.Parallel()
	i := startsInterruption(t)
	created := i.admin.createdApp("blog/web")
	release := i.web.holdsDownloads()
	started := readJSON[appOperation](i.admin, "app", "change", "blog/web", "--image", "nginx:1.30", "--no-wait")
	i.admin.waitForStep(started.ID, "downloading")
	kill(i.agent.cmd)
	<-i.agent.exited
	i.server.stop()
	release()
	i.checkWaitsForServer(i.web.startAgentOffline(), started.ID)
	if got := i.web.containersOf(created.ID); got != 1 {
		t.Errorf("without the server, the app had %d containers, want only the one from before", got)
	}

	i.admin.startServer("--data", i.data, "--listen", i.server.address)
	waitUntil(t, "the operation ends", func() bool { return i.admin.operation(started.ID).Result == "succeeded" })
}
