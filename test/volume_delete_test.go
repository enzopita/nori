package test

import (
	"context"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func (c *computer) deleteVolume(args ...string) result {
	c.t.Helper()
	return c.nori("", append([]string{"volume", "delete"}, args...)...)
}

func TestVolumeIsDeletedWithItsData(t *testing.T) {
	t.Parallel()
	_, admin, web, _ := startServerWithUnusedVolume(t)
	deleted, start := admin.volumeNamed("blog/data"), len(admin.auditLog())

	r := admin.deleteVolume("blog/data", "--yes")
	if r.exitCode != 0 {
		t.Fatalf("volume delete exited with %d: %s", r.exitCode, r.stderr)
	}
	if want := "Deleted the volume blog/data from web, with its data\n"; r.stdout != want {
		t.Errorf("volume delete printed %q, want %q", r.stdout, want)
	}
	if left := admin.volumeNamed("blog/data"); left.ID != "" {
		t.Errorf("the server still has the volume %+v", left)
	}
	kept := web.keptVolumes()
	if slices.Contains(kept, volumePrefix+deleted.ID) {
		t.Errorf("the machine has the volumes %q, want them not to have %q", kept, volumePrefix+deleted.ID)
	}
	if len(kept) != 1 {
		t.Errorf("the machine has the volumes %q, want one", kept)
	}
	entries := admin.auditLog()[start:]
	if len(entries) == 0 {
		t.Fatal("the audit log does not have it")
	}
	id := entries[0].Operation
	checkEntries(t, entries, []entry{
		{User: "admin", AccessTokenName: "first", Action: "delete-volume", Target: "blog/data", Operation: id, Result: "accepted"},
		{User: "admin", AccessTokenName: "first", Action: "delete-volume", Target: "blog/data", Operation: id, Result: "succeeded"},
	})
	checkLines(t, admin.nori("", "operation", "show", id).stdout,
		`^ID: +`+id+`$`, `^Action: +delete-volume$`, `^Volume: +blog/data$`, `^Machine: +web$`, `^Result: +succeeded$`, `^Reason: +-$`, `^Steps: +deleting$`, `^Began: `, `^Ended: `, `^Log: +-$`)
	o := admin.operation(id)
	if o.Action != "delete-volume" {
		t.Errorf("the action is %q, want delete-volume", o.Action)
	}
	if o.Project != "blog" {
		t.Errorf("the project is %q, want blog", o.Project)
	}
	if o.Volume != "data" {
		t.Errorf("the volume is %q, want data", o.Volume)
	}
	if o.VolumeID != deleted.ID {
		t.Errorf("the ID of the volume is %q, want %q", o.VolumeID, deleted.ID)
	}
	if o.Machine != "web" {
		t.Errorf("the machine is %q, want web", o.Machine)
	}
	if o.App != "" {
		t.Errorf("the app is %q, want none", o.App)
	}
	if o.AppID != "" {
		t.Errorf("the ID of the app is %s, want none", o.AppID)
	}
}

func TestVolumeThatAnAppUsesIsNotDeleted(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		create func(admin, web *computer)
		reason string
	}{
		"because an app has it": {
			func(admin, _ *computer) { admin.createdApp("blog/web", "--volume", "data:/data") },
			"the app web uses the volume, so it cannot be deleted",
		},
		"because two apps have it": {
			func(admin, _ *computer) {
				admin.createdApp("blog/web", "--volume", "data:/data")
				admin.createdApp("blog/worker", "--volume", "data:/data")
			},
			"the apps web and worker use the volume, so it cannot be deleted",
		},
		"because an app is being created with it": {
			func(admin, web *computer) {
				web.holdsDownloads()
				readJSON[appOperation](admin, "app", "create", "blog/web", "--image", "nginx", "--volume", "data:/data", "--no-wait")
			},
			"the app web uses the volume, so it cannot be deleted",
		},
		"because a change gives it to an app": {
			func(admin, web *computer) {
				admin.createdApp("blog/web")
				web.holdsDownloads()
				readJSON[appOperation](admin, "app", "change", "blog/web", "--volume", "data:/data", "--no-wait")
			},
			"the app web uses the volume, so it cannot be deleted",
		},
		"because a change that takes it from an app did not end": { // the app can go back to it
			func(admin, web *computer) {
				admin.createdApp("blog/web", "--volume", "data:/data")
				web.holdsDownloads()
				readJSON[appOperation](admin, "app", "change", "blog/web", "--remove-volume", "/data", "--no-wait")
			},
			"the app web uses the volume, so it cannot be deleted",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin, web := startServerWithMachine(t)
			test.create(admin.in(t), web.in(t))

			r := admin.deleteVolume("blog/data", "--yes", "--json")
			if r.exitCode != exitConflict {
				t.Errorf("volume delete exited with %d, want %d", r.exitCode, exitConflict)
			}
			refused := parseFailure(t, r.stderr)
			if want := "in-use"; refused.Code != want {
				t.Errorf("the code is %q, want %q", refused.Code, want)
			}
			if refused.Error != test.reason {
				t.Errorf("printed %q, want %q", refused.Error, test.reason)
			}
			if left := admin.volumeNamed("blog/data"); left.ID == "" {
				t.Error("the server does not have the volume anymore")
			}
		})
	}
}

func TestDeletingAVolumeAsksInATerminal(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		keys    string
		deletes bool
	}{
		"and takes yes":     {"yes\n", true},
		"and takes no":      {"no\n", false},
		"and takes nothing": {"\n", false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin, _, _ := startServerWithUnusedVolume(t)
			term := admin.openTerminal("volume", "delete", "blog/data")
			term.waitFor("[y/N] ")
			for _, want := range []string{"the volume blog/data from web", "all its data", "Last used by: db, until 2"} {
				if screen := term.screen.String(); !strings.Contains(screen, want) {
					t.Errorf("the terminal does not say %q:\n%s", want, screen)
				}
			}
			term.typeKeys(test.keys)
			if code := term.exitCode(); (code == 0) != test.deletes {
				t.Errorf("volume delete exited with %d:\n%s", code, term.screen.String())
			}
			if deleted := admin.volumeNamed("blog/data").ID == ""; deleted != test.deletes {
				t.Errorf("deleted the volume: %v, want %v", deleted, test.deletes)
			}
		})
	}
}

func TestDeletingAVolumeNeedsYesOutsideATerminal(t *testing.T) {
	t.Parallel()
	_, admin, _, _ := startServerWithUnusedVolume(t)
	r := admin.nori("yes\n", "volume", "delete", "blog/data", "--json")
	if r.exitCode != exitFailure {
		t.Errorf("volume delete exited with %d, want %d", r.exitCode, exitFailure)
	}
	if got, want := parseFailure(t, r.stderr).Code, "confirmation-needed"; got != want {
		t.Errorf("the code is %q, want %q", got, want)
	}
	if left := admin.volumeNamed("blog/data"); left.ID == "" {
		t.Error("the server does not have the volume anymore")
	}
}

func TestDeletingAVolumeNeedsAdminOverItsProject(t *testing.T) {
	t.Parallel()
	s, admin, _, _ := startServerWithUnusedVolume(t)
	admin.createProject("shop")
	id := admin.volumeNamed("blog/data").ID
	for name, test := range map[string]struct{ permission, project, code string }{
		"and not read":               {"read", "blog", "permission-denied"},
		"and not operate":            {"operate", "blog", "permission-denied"},
		"and not admin over another": {"admin", "shop", "project-not-found"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			token := admin.in(t).createProjectToken("client-"+test.permission+test.project, test.permission, test.project)
			response := newTool(t, s).send(http.MethodDelete, "/api/v1/projects/blog/volumes/data?id="+id, "Bearer "+token, http.NoBody)
			if got := parseFailure(t, readAll(t, response)).Code; got != test.code {
				t.Errorf("the code is %q, want %q", got, test.code)
			}
			last := admin.in(t).auditLog()
			denied := func(e entry) bool {
				return e.AccessTokenName == "client-"+test.permission+test.project && e.Action == "delete-volume" && e.Target == "blog/data" && e.Result == "denied"
			}
			if !slices.ContainsFunc(last, denied) {
				t.Errorf("the audit log does not say that it was denied:\n%+v", last)
			}
		})
	}
}

func TestVolumeThatTheMachineCannotDeleteStays(t *testing.T) {
	t.Parallel()
	_, admin, web, _ := startServerWithUnusedVolume(t)
	web.deletesVolumesWith("echo 'Error: volume is being used by the following container(s): 123' >&2; exit 2")

	r := admin.deleteVolume("blog/data", "--yes")
	if r.exitCode != exitNotDone {
		t.Errorf("volume delete exited with %d, want %d", r.exitCode, exitNotDone)
	}
	for _, want := range []string{"the volume blog/data was not deleted", "being used by the following container(s): 123"} {
		if !strings.Contains(r.stderr, want) {
			t.Errorf("printed %q, want it to say %q", r.stderr, want)
		}
	}
	if left := admin.volumeNamed("blog/data"); left.ID == "" {
		t.Error("the server does not have the volume anymore")
	}
	web.deletesVolumesWith("")
	if r := admin.deleteVolume("blog/data", "--yes"); r.exitCode != 0 {
		t.Errorf("the second time, volume delete exited with %d: %s", r.exitCode, r.stderr)
	}
}

func TestVolumeThatTheMachineDoesNotHaveIsDeleted(t *testing.T) {
	t.Parallel()
	_, admin, web, _ := startServerWithUnusedVolume(t)
	web.losesVolume(admin.volumeNamed("blog/data").ID)
	if r := admin.deleteVolume("blog/data", "--yes"); r.exitCode != 0 {
		t.Errorf("volume delete exited with %d: %s", r.exitCode, r.stderr)
	}
}

func TestVolumeOfSomeoneElseIsNotDeleted(t *testing.T) {
	t.Parallel()
	_, admin, web, _ := startServerWithUnusedVolume(t)
	name := volumePrefix + admin.volumeNamed("blog/data").ID
	web.hasVolumeOfAnother(name)
	r := admin.deleteVolume("blog/data", "--yes")
	if r.exitCode != exitNotDone {
		t.Errorf("volume delete exited with %d, want %d: %s", r.exitCode, exitNotDone, r.stderr)
	}
	if want := name + ", which Nori did not create"; !strings.Contains(r.stderr, want) {
		t.Errorf("volume delete printed %q, want it to say %q", r.stderr, want)
	}
	if kept := web.keptVolumes(); !slices.Contains(kept, name) {
		t.Errorf("the machine has the volumes %v, which do not have %s anymore", kept, name)
	}
}

func TestVolumeThatIsBeingDeletedIsRefused(t *testing.T) { //nolint:tparallel // as below
	t.Parallel()
	_, admin, web, _ := startServerWithUnusedVolume(t)
	web.deletesVolumesWith(waitsToGoOn)
	deleting := readJSON[appOperation](admin, "volume", "delete", "blog/data", "--yes", "--no-wait")
	for name, args := range map[string][]string{ //nolint:paralleltest // the cases share a server
		"to an app":         {"app", "create", "blog/other", "--image", "nginx", "--volume", "data:/data", "--json"},
		"to a change":       {"app", "change", "blog/web", "--volume", "data:/data", "--json"},
		"to another delete": {"volume", "delete", "blog/data", "--yes", "--json"},
	} {
		t.Run(name, func(t *testing.T) {
			admin := admin.in(t)
			r := admin.nori("", args...)
			if r.exitCode != exitConflict {
				t.Errorf("exited with %d, want %d", r.exitCode, exitConflict)
			}
			refused := parseFailure(t, r.stderr)
			if refused.Code != "operation-running" {
				t.Errorf("the code is %q, want operation-running", refused.Code)
			}
			if refused.Operation != deleting.ID {
				t.Errorf("the operation is %q, want %s", refused.Operation, deleting.ID)
			}
		})
	}
	web.goesOn()
	if r := admin.nori("", "operation", "watch", deleting.ID); r.exitCode != 0 {
		t.Errorf("operation watch exited with %d: %s", r.exitCode, r.stderr)
	}
}

func TestNewVolumeWithTheNameOfADeletedOneIsAnotherOne(t *testing.T) {
	t.Parallel()
	_, admin, web, _ := startServerWithUnusedVolume(t)
	deleted := admin.volumeNamed("blog/data")
	if r := admin.deleteVolume("blog/data", "--yes"); r.exitCode != 0 {
		t.Fatalf("volume delete exited with %d: %s", r.exitCode, r.stderr)
	}
	created := admin.createdApp("blog/other", "--volume", "data:/data").Volumes[0]
	if created.ID == deleted.ID {
		t.Errorf("the new volume has the ID %s of the one that was deleted", created.ID)
	}
	if kept := web.keptVolumes(); !slices.Contains(kept, volumePrefix+created.ID) {
		t.Errorf("the machine has the volumes %v, want one of them to be the new one", kept)
	}
	now := admin.volumeNamed("blog/data")
	if now.LastUse != nil {
		t.Errorf("the volume has the last use %+v, want none", now.LastUse)
	}
	if want := []string{"other"}; !slices.Equal(now.Apps, want) {
		t.Errorf("the volume has the apps %q, want %q", now.Apps, want)
	}
}

func TestVolumeIsDeletedOnlyIfItIsTheOneThatWasConfirmed(t *testing.T) {
	t.Parallel()
	s, admin, _, _ := startServerWithUnusedVolume(t)
	response := newTool(t, s).send(http.MethodDelete, "/api/v1/projects/blog/volumes/data?id=aaaaaaaaaaaa", "Bearer "+admin.createToken("tool", "admin"), http.NoBody)
	if want := http.StatusConflict; response.StatusCode != want {
		t.Errorf("the server answered %s, want %d", response.Status, want)
	}
	if got, want := parseFailure(t, readAll(t, response)).Code, "revision-changed"; got != want {
		t.Errorf("the code is %q, want %q", got, want)
	}
	if left := admin.volumeNamed("blog/data"); left.ID == "" {
		t.Error("the server does not have the volume anymore")
	}
}

func TestMissingVolumeIsNotFound(t *testing.T) {
	t.Parallel()
	_, admin, _ := startServerWithMachine(t)
	if got, want := parseFailure(t, admin.deleteVolume("blog/nothing", "--yes", "--json").stderr).Code, "volume-not-found"; got != want {
		t.Errorf("the code is %q, want %q", got, want)
	}
}

func TestVolumeOfAnOfflineMachineIsNotDeleted(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	agent := newMachine(t, "5.4.2").join(admin, "web")
	admin.createProject("blog")
	admin.createdApp("blog/db", "--volume", "data:/data")
	admin.changed("remove", "blog/db")
	agent.stop()
	admin.waitForMachine("web", false)

	r := admin.deleteVolume("blog/data", "--yes", "--json")
	if r.exitCode != exitOffline {
		t.Errorf("volume delete exited with %d, want %d", r.exitCode, exitOffline)
	}
	if got, want := parseFailure(t, r.stderr).Code, "machine-offline"; got != want {
		t.Errorf("the code is %q, want %q", got, want)
	}
	if left := admin.volumeNamed("blog/data"); left.ID == "" {
		t.Error("the server does not have the volume anymore")
	}
}

// Whoever loses the race is refused, or gets a new volume. The app never has a volume
// that is gone.
func TestVolumeIsEitherDeletedOrUsed(t *testing.T) {
	t.Parallel()
	for name, use := range map[string]func(volume string) []string{
		"by a new app": func(volume string) []string {
			return []string{"app", "create", "blog/with-" + volume, "--image", "nginx", "--volume", volume + ":/data", "--json"}
		},
		"by a change": func(volume string) []string {
			return []string{"app", "change", "blog/web", "--volume", volume + ":/" + volume, "--json"}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin, web, _ := startServerWithUnusedVolume(t, "one:/one", "two:/two", "three:/three", "four:/four")
			for _, name := range []string{"data", "one", "two", "three", "four"} {
				admin.in(t).deletesAndUses(web.in(t), name, use(name))
			}
		})
	}
}

// deletesAndUses deletes a volume of the project blog that no app uses, and at the same
// time runs a command that gives it to one.
func (c *computer) deletesAndUses(web *computer, name string, use []string) {
	c.t.Helper()
	refusals := regexp.MustCompile(`"code":"(in-use|operation-running)"`)
	old := c.volumeNamed("blog/" + name)
	deleting := start(c.t, c.command(context.Background(), "volume", "delete", "blog/"+name, "--yes", "--json"))
	using := start(c.t, c.command(context.Background(), use...))
	deleted, used := deleting.exitCode() == 0, using.exitCode() == 0

	now, kept := c.volumeNamed("blog/"+name), web.keptVolumes()
	if !used && !deleted {
		c.t.Errorf("both were refused:\n%s\n%s", deleting.stderr.String(), using.stderr.String())
	}
	if deleted && slices.Contains(kept, volumePrefix+old.ID) {
		c.t.Errorf("the machine still has the volume that was deleted: %v", kept)
	}
	if used && !slices.Contains(kept, volumePrefix+now.ID) {
		c.t.Errorf("the app has the volume %s, and the machine only has %v", now.ID, kept)
	}
	if used && deleted == (now.ID == old.ID) {
		c.t.Errorf("deleted: %v, and the app has the volume %s, which was %s", deleted, now.ID, old.ID)
	}
	if !deleted && !refusals.MatchString(deleting.stderr.String()) {
		c.t.Errorf("deleting was refused with %s", deleting.stderr.String())
	}
	if !used && !refusals.MatchString(using.stderr.String()) {
		c.t.Errorf("using it was refused with %s", using.stderr.String())
	}
}

// Nori works on several apps at once, so a unit can go between the moment in which another
// operation lists it and the one in which it reads it. A link to nothing always does that.
func TestUnitThatGoesMeanwhileKeepsNothingFromEnding(t *testing.T) {
	t.Parallel()
	for name, args := range map[string][]string{
		"to delete a volume":  {"volume", "delete", "blog/data", "--yes"},
		"to remove a project": {"project", "remove", "blog", "--yes", "--delete-volumes"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin, web, _ := startServerWithUnusedVolume(t)
			if err := os.Symlink("nothing", web.unitPath("gone")); err != nil {
				t.Fatal(err)
			}

			if r := admin.operate(args...); r.exitCode != 0 {
				t.Errorf("nori %v exited with %d, want 0: %s", args, r.exitCode, r.stderr)
			}
		})
	}
}
