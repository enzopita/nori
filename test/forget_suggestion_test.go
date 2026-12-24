package test

import (
	"regexp"
	"strings"
	"testing"
)

// suggestion is a command of nori in a text for a person, as in: nori app show blog/web.
var suggestion = regexp.MustCompile(`nori (?:app|volume|project|secret) [a-z][a-z-]*(?: (?:blog|umami)(?:/[A-Za-z]+)?)?(?: --operation [a-z0-9]+)?`)

// saidOf returns what nori says to a person who looks at an operation, and to one who waited
// for it.
func (c *computer) saidOf(operation string) string {
	c.t.Helper()
	shown, watched := c.nori("", "operation", "show", operation), c.nori("", "operation", "watch", operation)
	if shown.exitCode != 0 {
		c.t.Fatalf("operation show exited with %d: %s", shown.exitCode, shown.stderr)
	}
	return shown.stdout + watched.stdout + watched.stderr
}

// checkSuggestions runs each command that nori suggests in what it says of an operation,
// which it returns.
func (c *computer) checkSuggestions(operation string) string {
	c.t.Helper()
	said := c.saidOf(operation)
	for _, command := range suggestion.FindAllString(said, -1) {
		r := c.nori("", append(strings.Fields(command)[1:], "--json")...)
		if r.exitCode != 0 && strings.HasSuffix(parseFailure(c.t, r.stderr).Code, "-not-found") {
			c.t.Errorf("nori suggests %q, which says %s", command, r.stderr)
		}
	}
	return said
}

// noWait starts an operation and returns its ID.
func (c *computer) noWait(args ...string) string {
	c.t.Helper()
	return readJSON[appOperation](c, append(args, "--no-wait")...).ID
}

func TestNothingIsSuggestedForWhatWasForgotten(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		// begins starts an operation on the machine web, and returns its ID.
		begins func(admin, web *computer) string
		want   string
		not    string // what is not true anymore
	}{
		"a change that did not end": {func(admin, web *computer) string {
			admin.createdApp("blog/web")
			admin.t.Cleanup(web.holdsDownloads())
			operation := admin.noWait("app", "change", "blog/web", "--image", "nginx:2")
			admin.waitForStep(operation, "downloading")
			return operation
		}, "the machine was forgotten before it said how the operation ended. The project does not have the app anymore\n", "nori app"},
		"a deletion of a volume that did not end": {func(admin, web *computer) string {
			admin.createdApp("blog/web", "--volume", "data:/data")
			admin.changed("remove", "blog/web", "--yes")
			web.deletesVolumesWith(waitsToGoOn)
			operation := admin.noWait("volume", "delete", "blog/data", "--yes")
			admin.waitForStep(operation, "deleting")
			return operation
		}, "The project does not have the volume anymore\n", "nori volume"},
		"a removal of a project that did not end": {func(admin, web *computer) string {
			admin.createdApp("blog/web", "--volume", "data:/data")
			web.deletesVolumesWith(waitsToGoOn)
			operation := admin.noWait("project", "remove", "blog", "--yes", "--delete-volumes")
			admin.waitForPart(operation, "web", "deleting")
			return operation
		}, "To go on with the rest: nori project remove blog\n", ""},
		"a replacement of a secret that did not end": {func(admin, web *computer) string {
			admin.createSecret("blog/PASSWORD", secretValue)
			admin.createdApp("blog/web", "-e", "A="+asSecret("PASSWORD"))
			web.holdsStarts()
			operation := admin.startsReplacement().ID
			admin.waitForPartOf(operation, "web", "starting")
			return operation
		}, "The project does not have the apps that may lack the new value anymore\n", "nori app"},
		"an app that was created": {func(admin, _ *computer) string {
			return admin.createdApp("blog/web", "--port", "80").Revision.Operation
		}, "Created the app blog/web on web, and it is running\n", "ssh "},
		"an app that did not become ready": {func(admin, web *computer) string {
			admin.createdApp("blog/web")
			web.failsToRunApps()
			return parseFailure(admin.t, admin.nori("", "app", "restart", "blog/web", "--json").stderr).Operation
		}, "the app blog/web did not become ready: ", "goes on starting it"},
		"an app that was not created because of another one": {func(admin, _ *computer) string {
			admin.createdApp("blog/db")
			admin.changed("stop", "blog/db")
			return parseFailure(admin.t, admin.nori("", "app", "create", "blog/web", "--image", "nginx", "--depends-on", "db", "--json").stderr).Operation
		}, "the app blog/web was not created: it depends on blog/db, which does not run, and nothing starts it\n", "To start it"},
		"an app whose creation left something because of another one": {func(admin, web *computer) string {
			admin.createdApp("blog/db")
			admin.changed("stop", "blog/db")
			web.breaksPodmanFor(`secret\ ls\ *|volume\ ls\ *`, failsWith(saysOther, 125))
			return parseFailure(admin.t, admin.nori("", "app", "create", "blog/web", "--image", "nginx", "--depends-on", "db", "--json").stderr).Operation
		}, "which does not run, and nothing starts it. exit status 125: " + saysOther + ". " + endsUnclean, "To start it"},
		"an app whose image was damaged": {func(admin, web *computer) string {
			admin.createdApp("blog/web")
			admin.changed("stop", "blog/web")
			web.damagesImage(version1, unreadable)
			return parseFailure(admin.t, admin.nori("", "app", "start", "blog/web", "--json").stderr).Operation
		}, ": Podman could not read the image of blog/web.\n", "This replaces"},
		"a job that was changed": {func(admin, _ *computer) string {
			admin.createdApp("blog/web", "--job")
			admin.changed("change", "blog/web", "-e", "A=1")
			return admin.appNow().Revision.Operation
		}, "Changed the job blog/web on web to the revision 2. It did not run with it\n", "To run it"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin, web := startServerWithMachine(t)
			operation := test.begins(admin, web)
			admin.forgetMachine()

			said := admin.checkSuggestions(operation)
			if !strings.Contains(said, test.want) {
				t.Errorf("printed\n%s\nwant it to have %q", said, test.want)
			}
			if test.not != "" && strings.Contains(said, test.not) {
				t.Errorf("printed\n%s\nwant it without %q", said, test.not)
			}
		})
	}
}

func TestNothingIsSuggestedForAnOutdatedAppThatWasForgotten(t *testing.T) {
	t.Parallel()
	_, admin, _ := startServerWithMachine(t)
	db := newMachine(t, "5.4.2")
	agent := db.join(admin, "db")
	admin.createSecret("blog/PASSWORD", secretValue)
	admin.createdApp("blog/api", "--machine", "db", "-e", "A="+asSecret("PASSWORD"))
	admin.createdApp("blog/web", "--machine", "web", "-e", "A="+asSecret("PASSWORD"))
	agent.stop()
	admin.waitForMachine("db", false)
	if r := admin.replaceSecret("PASSWORD", newSecretValue, "--skip-offline"); r.exitCode != 0 {
		t.Fatalf("secret replace exited with %d: %s", r.exitCode, r.stderr)
	}
	replacement := admin.lastReplacement()
	if said, want := admin.checkSuggestions(replacement), "To give it that, apply it again: nori app apply blog/api\n"; !strings.Contains(said, want) {
		t.Errorf("printed\n%s\nwant it to have %q", said, want)
	}
	if r := admin.nori("", "machine", "forget", "db", "--yes"); r.exitCode != 0 {
		t.Fatalf("machine forget exited with %d: %s", r.exitCode, r.stderr)
	}

	said := admin.checkSuggestions(replacement)
	if want := "  api on db: outdated, and the project does not have it anymore\n"; !strings.Contains(said, want) {
		t.Errorf("printed\n%s\nwant it to have %q", said, want)
	}
}

func TestNothingIsSuggestedForAnImportThatWasForgotten(t *testing.T) {
	t.Parallel()
	s := preparesSite(t)
	s.starts()
	s.waitForStep("migrate", "running")
	s.web.endsJob(s.app("migrate").ID, 3)
	s.checkResults(s.admin.endedImport(s.id), "failed", nil)
	if said, want := s.admin.saidOf(s.id), "To see what migrate wrote: nori app logs umami/migrate"; !strings.Contains(said, want) {
		t.Errorf("printed\n%s\nwant it to have %q", said, want)
	}
	s.admin.forgetMachine()

	said := s.admin.checkSuggestions(s.id)
	if want := "To remove what was created: nori project remove umami\n"; !strings.Contains(said, want) {
		t.Errorf("printed\n%s\nwant it to have %q", said, want)
	}
	if not := "nori app"; strings.Contains(said, not) {
		t.Errorf("printed\n%s\nwant it without %q", said, not)
	}
	if r := s.admin.removeProject("umami", "--yes", "--delete-volumes"); r.exitCode != 0 {
		t.Fatalf("project remove exited with %d: %s", r.exitCode, r.stderr)
	}
	if not := "nori project"; strings.Contains(s.admin.checkSuggestions(s.id), not) {
		t.Errorf("once the project is gone too, nori suggests %q", not)
	}
}

func TestNothingIsSuggestedForAnImportThatDidNotEndBeforeItWasForgotten(t *testing.T) {
	t.Parallel()
	s := preparesSite(t)
	s.starts()
	s.waitForStep("migrate", "running")
	s.admin.forgetMachine()

	said := s.admin.checkSuggestions(s.id)
	if want := "The project does not have its apps anymore. To remove it: nori project remove umami\n"; !strings.Contains(said, want) {
		t.Errorf("printed\n%s\nwant it to have %q", said, want)
	}
	if not := "nori app"; strings.Contains(said, not) {
		t.Errorf("printed\n%s\nwant it without %q", said, not)
	}
}
