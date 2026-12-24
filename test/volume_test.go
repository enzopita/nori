package test

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// volume is what nori says about one volume.
type volume struct {
	ID      string   `json:"id"`
	Project string   `json:"project"`
	Name    string   `json:"name"`
	Machine string   `json:"machine"`
	Apps    []string `json:"apps"`
	// LastUse is nil while an app uses the volume.
	LastUse *volumeUse `json:"last_use"`
}

// volumeUse is what nori says about the last app that used a volume.
type volumeUse struct {
	App   string    `json:"app"`
	AppID string    `json:"app_id"`
	Until time.Time `json:"until"`
}

// placedVolume is what nori says about a volume in a folder of an app.
type placedVolume struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Folder    string `json:"folder"`
	FromImage bool   `json:"from_image"`
	Created   bool   `json:"created"` // only in an operation
}

func (c *computer) volumes() []volume {
	c.t.Helper()
	return readJSON[struct {
		Volumes []volume `json:"volumes"`
	}](c, "volume", "list").Volumes
}

// volumeNamed returns a volume, such as blog/data, as it is now, or nothing if there
// is none.
func (c *computer) volumeNamed(name string) volume {
	c.t.Helper()
	list := c.volumes()
	i := slices.IndexFunc(list, func(v volume) bool { return v.Project+"/"+v.Name == name })
	if i < 0 {
		return volume{}
	}
	return list[i]
}

// volumePrefix is how the name of a volume of Nori begins on a machine.
const volumePrefix = "nori-volume-"

// keptVolumes returns the names of the volumes of which the machine has something, whether
// the stand-in for Podman lists them or not.
func (c *computer) keptVolumes() []string {
	c.t.Helper()
	names := c.listedVolumes()
	folders, err := filepath.Glob(filepath.Join(c.home, "volumes", "*"))
	if err != nil {
		c.t.Fatal(err)
	}
	for _, folder := range folders {
		names = append(names, filepath.Base(folder))
	}
	slices.Sort(names)
	return slices.Compact(names)
}

// listedVolumes returns the names of the volumes that the stand-in for Podman lists.
func (c *computer) listedVolumes() []string {
	c.t.Helper()
	files, err := filepath.Glob(filepath.Join(c.home, "volume-*"))
	if err != nil {
		c.t.Fatal(err)
	}
	names := make([]string, 0, len(files))
	for _, file := range files {
		names = append(names, strings.TrimPrefix(filepath.Base(file), "volume-"))
	}
	return names
}

// startServerWithUnusedVolume starts a server with the machine web, whose volume
// blog/data has no app. The app db used it until it was removed. The app web is another
// one, with a volume of its own. More volumes without an app are written as for
// --volume.
func startServerWithUnusedVolume(t *testing.T, more ...string) (s *server, admin, web *computer, removed app) {
	t.Helper()
	s, admin, web = startServerWithMachine(t)
	admin.createdApp("blog/web", "--volume", "pages:/pages")
	args := []string{"--volume", "data:/data"}
	for _, volume := range more {
		args = append(args, "--volume", volume)
	}
	removed = admin.createdApp("blog/db", args...)
	admin.changed("remove", "blog/db")
	return s, admin, web, removed
}

// leavesVolume makes the volume blog/data, which no app uses, and returns its ID.
func (c *computer) leavesVolume() string {
	c.t.Helper()
	left := c.createdApp("blog/db", "--volume", "data:/data").Volumes[0].ID
	c.changed("remove", "blog/db")
	return left
}

func TestVolumeThatNoAppUsesShowsTheLastOne(t *testing.T) {
	t.Parallel()
	before := time.Now().Truncate(time.Second)
	_, admin, _, removed := startServerWithUnusedVolume(t)
	unused := admin.volumeNamed("blog/data")
	if len(unused.Apps) != 0 {
		t.Errorf("the apps %v use the volume, want none", unused.Apps)
	}
	switch last := unused.LastUse; {
	case last == nil:
		t.Error("the volume has no last use")
	case last.App != "db" || last.AppID != removed.ID:
		t.Errorf("the last use is of the app %s with the ID %s, want db and %s", last.App, last.AppID, removed.ID)
	case last.Until.Before(before) || last.Until.After(time.Now()):
		t.Errorf("the last use ended at %s, want when the app was removed", last.Until)
	}
	if used := admin.volumeNamed("blog/pages"); used.LastUse != nil {
		t.Errorf("a volume that an app uses has the last use %+v", used.LastUse)
	}
	checkLines(t, admin.nori("", "volume", "list").stdout,
		`^NAME +MACHINE +USED BY +LAST USED BY$`,
		`^blog/data +web +- +db, until \d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ$`,
		`^blog/pages +web +web +-$`,
	)
}

func TestRemovingAnAppKeepsItsVolumes(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	web.keepsDataIn("/data")
	removed := admin.createdApp("blog/db", "--volume", "files:/files")
	kept := web.keptVolumes()

	admin.changed("remove", "blog/db")
	got := web.keptVolumes()
	if len(got) != 2 {
		t.Errorf("the machine has the volumes %q, want two", got)
	}
	if !slices.Equal(got, kept) {
		t.Errorf("the machine has the volumes %q, want %q", got, kept)
	}
	for _, v := range removed.Volumes {
		if left := admin.volumeNamed("blog/" + v.Name); left.ID != v.ID {
			t.Errorf("the volume %s has the ID %q, want %s", v.Name, left.ID, v.ID)
		}
	}
	// Another app goes on with the data.
	if got := admin.createdApp("blog/other", "--volume", "db-data:/data").Volumes; len(got) != 1 {
		t.Fatalf("the other app has the volumes %+v, want one", got)
	} else if !slices.Contains(kept, volumePrefix+got[0].ID) {
		t.Errorf("the other app has the volume %+v, want the one that the first app had in /data", got[0])
	}
}

func TestVolumeIsCreatedWhenAnAppFirstNamesIt(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)

	r := admin.createApp("blog/db", "--image", "nginx:1.29", "--volume", "data:/var/lib/data")
	if r.exitCode != 0 {
		t.Fatalf("app create exited with %d: %s", r.exitCode, r.stderr)
	}
	if want := "Created the app blog/db on web, and it is running\nCreated the volume data for /var/lib/data\n"; r.stdout != want {
		t.Errorf("app create printed %q, want %q", r.stdout, want)
	}
	created := admin.volumeNamed("blog/data")
	if created.Machine != "web" {
		t.Errorf("the volume is on %q, want web", created.Machine)
	}
	if want := []string{"db"}; !slices.Equal(created.Apps, want) {
		t.Errorf("the apps %v use the volume, want %v", created.Apps, want)
	}
	if got, want := web.keptVolumes(), []string{volumePrefix + created.ID}; !slices.Equal(got, want) {
		t.Errorf("the machine has the volumes %v, want %v", got, want)
	}
	shown := readJSON[app](admin, "app", "show", "blog/db")
	if want := []placedVolume{{ID: created.ID, Name: "data", Folder: "/var/lib/data"}}; !slices.Equal(shown.Volumes, want) {
		t.Errorf("the app has the volumes %+v, want %+v", shown.Volumes, want)
	}
}

func TestAppsOfAProjectShareAVolume(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	admin.createdApp("blog/web", "--volume", "data:/data")
	before := admin.volumeNamed("blog/data")

	r := admin.createApp("blog/worker", "--image", "nginx:1.29", "--volume", "data:/other/folder")
	if r.exitCode != 0 {
		t.Fatalf("app create exited with %d: %s", r.exitCode, r.stderr)
	}
	if strings.Contains(r.stdout, "Created the volume") {
		t.Errorf("app create printed %q, although the volume existed", r.stdout)
	}
	after := admin.volumeNamed("blog/data")
	if after.ID != before.ID {
		t.Errorf("the volume was %s, and is %s", before.ID, after.ID)
	}
	if want := []string{"web", "worker"}; !slices.Equal(after.Apps, want) {
		t.Errorf("the apps %v use the volume, want %v", after.Apps, want)
	}
	if kept := web.keptVolumes(); len(kept) != 1 {
		t.Errorf("the machine has the volumes %v, want only one", kept)
	}
	checkLines(t, admin.nori("", "volume", "list").stdout,
		`^NAME +MACHINE +USED BY +LAST USED BY$`,
		`^blog/data +web +web, worker +-$`,
	)
}

func TestAppHasTheSameVolumeInTwoFolders(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	created := admin.createdApp("blog/web", "--volume", "data:/a", "--volume", "data:/b")
	if len(created.Volumes) != 2 {
		t.Fatalf("the app has the volumes %+v, want one for each folder", created.Volumes)
	}
	if one, other := created.Volumes[0].ID, created.Volumes[1].ID; one != other {
		t.Errorf("the app has the volumes %s and %s, want the same one twice", one, other)
	}
	if kept := web.keptVolumes(); len(kept) != 1 {
		t.Errorf("the machine has the volumes %v, want only one", kept)
	}
}

func TestVolumeOfAnotherMachineIsRefused(t *testing.T) { //nolint:tparallel // as below
	t.Parallel()
	_, admin, _ := startServerWithMachine(t)
	newMachine(t, "5.4.2").join(admin, "db")
	admin.createdApp("blog/web", "--machine", "web", "--volume", "data:/data")

	admin.createdApp("blog/other", "--machine", "db")
	for _, args := range [][]string{ //nolint:paralleltest // the cases share a server
		{"create", "blog/db", "--machine", "db", "--image", "nginx", "--volume", "data:/data", "--json"},
		{"change", "blog/other", "--volume", "data:/data", "--json"},
	} {
		t.Run("app "+args[0], func(t *testing.T) {
			admin := admin.in(t)
			refused := parseFailure(t, admin.nori("", append([]string{"app"}, args...)...).stderr)
			if want := "volume-on-another-machine"; refused.Code != want {
				t.Errorf("the code is %q, want %q", refused.Code, want)
			}
			if want := "the volume data is on the machine web"; !strings.Contains(refused.Error, want) {
				t.Errorf("printed %q, want it to say %q", refused.Error, want)
			}
		})
	}
	if apps := admin.apps(); len(apps) != 2 {
		t.Errorf("the server has the apps %+v, want only blog/web and blog/other", apps)
	}
	other := readJSON[app](admin, "app", "show", "blog/other")
	if other.Revision.Number != 1 {
		t.Errorf("the app that was not changed has the revision %d, want 1", other.Revision.Number)
	}
	if len(other.Volumes) != 0 {
		t.Errorf("the app that was not changed has the volumes %+v, want none", other.Volumes)
	}
}

func TestVolumesOfTwoProjectsCanHaveTheSameName(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	admin.createProject("shop")
	blog := admin.createdApp("blog/web", "--volume", "data:/data")
	shop := admin.createdApp("shop/web", "--volume", "data:/data")
	if len(blog.Volumes) != 1 {
		t.Fatalf("the app of blog has the volumes %+v, want one", blog.Volumes)
	}
	if len(shop.Volumes) != 1 {
		t.Fatalf("the app of shop has the volumes %+v, want one", shop.Volumes)
	}
	if blog.Volumes[0].ID == shop.Volumes[0].ID {
		t.Errorf("both apps have the volume %s, want one for each", blog.Volumes[0].ID)
	}
	if kept := web.keptVolumes(); len(kept) != 2 {
		t.Errorf("the machine has the volumes %v, want two", kept)
	}
}

func TestVolumesOfOtherProjectsAreNotSeen(t *testing.T) {
	t.Parallel()
	s, admin, _ := startServerWithMachine(t)
	admin.createProject("shop")
	admin.createdApp("blog/web", "--volume", "hidden:/data")
	admin.createdApp("shop/web", "--volume", "seen:/data")
	client := signedInWith(t, admin.createProjectToken("client", "read", "shop"), s)
	if list := client.volumes(); len(list) != 1 {
		t.Fatalf("the access token sees the volumes %+v, want one", list)
	} else if want := "seen"; list[0].Name != want {
		t.Errorf("the access token sees the volume %s, want %s", list[0].Name, want)
	}
}

func TestVolumeFollowsTheRules(t *testing.T) {
	t.Parallel()
	_, admin, _ := startServerWithMachine(t)
	const name, folder = "body.document.volumes[0].name", "body.document.volumes[0].folder"
	number := 0
	for text, blamed := range map[string]string{
		"data:/data":                         "",
		"Data_2.old-1:/var/lib/data":         "",
		strings.Repeat("a", 64) + ":/data":   "",
		"comma:/with,comma":                  "",
		"trailing:/trailing/":                "", // as Docker takes it
		strings.Repeat("a", 65) + ":/data":   name,
		"/srv/data:/data":                    name,
		"./data:/data":                       name,
		"my data:/data":                      name,
		":/data":                             name,
		"data:data":                          folder,
		"data:":                              folder,
		"data:/":                             folder,
		"data:/data:ro":                      folder,
		"data:/my data":                      folder,
		"data:/data\nImage=other":            folder,
		"data:/%h":                           folder,
		"data:/proc/data":                    folder,
		"data:/dev":                          folder,
		"data:/" + strings.Repeat("a", 1024): folder,
	} {
		number++
		app := fmt.Sprintf("blog/app-%d", number)
		t.Run(text, func(t *testing.T) {
			t.Parallel()
			// Whether the server accepts it is enough.
			r := admin.in(t).createApp(app, "--image", "nginx", "--volume", text, "--json", "--no-wait")
			if blamed == "" {
				if r.exitCode != 0 {
					t.Errorf("exited with %d: %s", r.exitCode, r.stderr)
				}
				admin.in(t).waitForEndOf(r.stdout)
				return
			}
			refused := parseFailure(t, r.stderr)
			if want := "invalid-request"; refused.Code != want {
				t.Errorf("the code is %q, want %q", refused.Code, want)
			}
			if got, want := locationsOf(refused), []string{blamed}; !slices.Equal(got, want) {
				t.Errorf("blames %q, want %q", got, want)
			}
		})
	}
}

func TestTwoVolumesInTheSameFolderAreRefused(t *testing.T) {
	t.Parallel()
	_, admin, _ := startServerWithMachine(t)
	refused := parseFailure(t, admin.createApp("blog/web", "--image", "nginx", "--volume", "a:/data", "--volume", "b:/data/", "--json").stderr)
	if got, want := locationsOf(refused), []string{"body.document.volumes[1].folder"}; !slices.Equal(got, want) {
		t.Errorf("blames %q, want %q", got, want)
	}
}

func TestVolumeNeedsAFolder(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	r := admin.createApp("blog/web", "--image", "nginx", "--volume", "a-secret", "--json")
	if got, want := parseFailure(t, r.stderr).Code, "invalid-command"; got != want {
		t.Errorf("the code is %q, want %q", got, want)
	}
	if strings.Contains(r.stderr, "a-secret") {
		t.Errorf("repeats what was written: %s", r.stderr)
	}
}

func TestVolumeOfAnAppThatWasNotCreatedIsNotKept(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	shared := admin.createdApp("blog/web", "--volume", "shared:/data").Volumes[0]
	web.pullsWith("echo 'Error: manifest unknown' >&2; exit 125")

	r := admin.createApp("blog/db", "--image", "nginx", "--volume", "shared:/shared", "--volume", "data:/data")
	if r.exitCode != exitNotDone {
		t.Errorf("app create exited with %d, want %d: %s", r.exitCode, exitNotDone, r.stderr)
	}
	list := admin.volumes()
	if len(list) != 1 {
		t.Fatalf("the server has the volumes %+v, want one", list)
	}
	if list[0].ID != shared.ID {
		t.Errorf("the volume has the ID %s, want %s", list[0].ID, shared.ID)
	}
	if want := []string{"web"}; !slices.Equal(list[0].Apps, want) {
		t.Errorf("the volume has the apps %q, want %q", list[0].Apps, want)
	}
	if got, want := web.keptVolumes(), []string{volumePrefix + shared.ID}; !slices.Equal(got, want) {
		t.Errorf("the machine has the volumes %v, want %v", got, want)
	}
}

func TestVolumeThatAnOperationIsCreatingIsRefused(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	release := web.holdsDownloads()
	creating := readJSON[appOperation](admin, "app", "create", "blog/web", "--image", "nginx", "--volume", "data:/data", "--no-wait")
	if len(creating.Volumes) != 1 {
		t.Fatalf("the operation has the volumes %+v, want one", creating.Volumes)
	}
	if !creating.Volumes[0].Created {
		t.Errorf("the operation has the volume %+v, want it to be the one that it creates", creating.Volumes[0])
	}

	r := admin.createApp("blog/db", "--image", "nginx", "--volume", "data:/data", "--json")
	if r.exitCode != exitConflict {
		t.Errorf("app create exited with %d, want %d", r.exitCode, exitConflict)
	}
	refused := parseFailure(t, r.stderr)
	if want := "operation-running"; refused.Code != want {
		t.Errorf("the code is %q, want %q", refused.Code, want)
	}
	if refused.Operation != creating.ID {
		t.Errorf("the operation is %q, want %q", refused.Operation, creating.ID)
	}
	release()
	if r := admin.nori("", "operation", "watch", creating.ID); r.exitCode != 0 {
		t.Fatalf("operation watch exited with %d: %s", r.exitCode, r.stderr)
	}
	admin.createdApp("blog/db", "--volume", "data:/data")
}

func TestFolderWhereTheImageKeepsDataGetsAVolume(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	web.keepsDataIn("/data", "/etc/db/")

	r := admin.createApp("blog/db", "--image", "redis:8", "--volume", "settings:/etc/db", "--volume", "more:/more")
	if r.exitCode != 0 {
		t.Fatalf("app create exited with %d: %s", r.exitCode, r.stderr)
	}
	checkLines(t, r.stdout,
		`^Created the app blog/db on web, and it is running$`,
		`^Created the volume db-data for /data, where the image keeps data$`,
		`^Created the volume settings for /etc/db$`,
		`^Created the volume more for /more$`,
	)
	created := admin.volumeNamed("blog/db-data")
	if created.Machine != "web" {
		t.Errorf("the volume has the machine %q, want web", created.Machine)
	}
	if want := []string{"db"}; !slices.Equal(created.Apps, want) {
		t.Errorf("the volume has the apps %q, want %q", created.Apps, want)
	}
	shown := readJSON[app](admin, "app", "show", "blog/db")
	want := []placedVolume{
		{ID: created.ID, Name: "db-data", Folder: "/data", FromImage: true},
		{ID: admin.volumeNamed("blog/settings").ID, Name: "settings", Folder: "/etc/db"},
		{ID: admin.volumeNamed("blog/more").ID, Name: "more", Folder: "/more"},
	}
	if !slices.Equal(shown.Volumes, want) {
		t.Errorf("the app has the volumes %+v, want %+v", shown.Volumes, want)
	}
	kept := web.keptVolumes()
	for _, volume := range want {
		if !slices.Contains(kept, volumePrefix+volume.ID) {
			t.Errorf("the machine has the volumes %v, which do not have %s", kept, volume.Name)
		}
	}
	if len(kept) != len(want) {
		t.Errorf("the machine has the volumes %v, want %d", kept, len(want))
	}
}

func TestWhatAPersonPutsWhereTheImageKeepsDataTakesThePlaceOfItsVolume(t *testing.T) {
	t.Parallel()
	for name, args := range map[string]func(admin *computer) []string{
		"a folder in memory": func(*computer) []string { return []string{"--tmpfs", "/data"} },
		"a config file": func(admin *computer) []string {
			return []string{"--file", admin.personFile("x.conf", "x", 0o600) + ":/data"}
		},
		"a file with a secret": func(admin *computer) []string {
			admin.createSecret("blog/PASSWORD", secretValue)
			return []string{"--secret-file", "PASSWORD:/data"}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin, web := startServerWithMachine(t)
			web.keepsDataIn("/data")
			if created := admin.createdApp("blog/web", args(admin)...); len(created.Volumes) != 0 {
				t.Errorf("the app has the volumes %+v, want none", created.Volumes)
			}
			if kept := web.keptVolumes(); len(kept) != 0 {
				t.Errorf("the machine has the volumes %v, want none", kept)
			}
		})
	}
}

func TestWhatIsInsideAFolderOfTheImageLeavesItsVolume(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	web.keepsDataIn("/data")
	created := admin.createdApp("blog/inside", "--file", admin.personFile("b.conf", "b", 0o600)+":/data/b.conf", "--tmpfs", "/data/cache")
	if got, want := placed(created.Volumes), []string{"/data inside-data"}; !slices.Equal(got, want) {
		t.Errorf("the app inside has the volumes %q, want %q", got, want)
	}
}

func TestVolumeForTheImageGetsANameThatIsFree(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	admin.createdApp("blog/first", "--volume", "db-data:/data")
	long := strings.Repeat("a", 70)
	web.keepsDataIn("/data", "/var/lib/data", "/a+b", "/"+long)
	var names []string
	for _, volume := range admin.createdApp("blog/db").Volumes {
		names = append(names, volume.Folder+" "+volume.Name)
	}
	want := []string{"/a+b db-a-b", "/" + long + " db-" + long[:61], "/data db-data-2", "/var/lib/data db-data-3"}
	if !slices.Equal(names, want) {
		t.Errorf("the app has the volumes %q, want %q", names, want)
	}
}

// The registry wrote the name of the folder, so it can have the credential in it.
func TestImageWithAFolderThatNoVolumeCanHaveIsRefusedWithoutItsName(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	web.keepsDataIn("/data", "/wal rus")
	r := admin.createApp("blog/db", "--image", "redis:8")
	if r.exitCode != exitNotDone {
		t.Errorf("app create exited with %d, want %d: %s", r.exitCode, exitNotDone, r.stderr)
	}
	if want := "the image docker.io/library/redis:8 keeps data in a folder where Nori cannot put a volume"; !strings.Contains(r.stderr, want) {
		t.Errorf("printed %q, want it to say %q", r.stderr, want)
	}
	if strings.Contains(r.stderr, "rus") {
		t.Errorf("printed %q, which has the name that the image gives to the folder", r.stderr)
	}
	if kept := web.keptVolumes(); len(kept) != 0 {
		t.Errorf("the machine has the volumes %v, want none", kept)
	}
}

// The server accepts no result with more volumes than that, so the machine must not create
// them.
func TestImageWithMoreFoldersThanAnAppCanHaveVolumesIsRefused(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	folders := make([]string, 0, 101)
	for number := range cap(folders) {
		folders = append(folders, fmt.Sprintf("/data-%d", number))
	}
	web.keepsDataIn(folders...)

	started := admin.startsApp()
	waitUntil(t, "the operation ends", func() bool { return admin.operation(started.ID).EndedAt != "" })
	o := admin.operation(started.ID)
	if o.Result != "failed" {
		t.Errorf("the operation has %s, want failed", o.Result)
	}
	if want := "the image nginx:1.29 keeps data in 101 folders where the app has nothing, and Nori creates volumes for at most 100 of them"; !strings.Contains(o.Reason, want) {
		t.Errorf("the operation failed because %q, want it to say %q", o.Reason, want)
	}
	if kept := web.keptVolumes(); len(kept) != 0 {
		t.Errorf("the machine has %d volumes, want none", len(kept))
	}
}

func TestVolumesOfAnAppThatDidNotBecomeReadyAreKept(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	web.failsToRunApps()
	web.keepsDataIn("/data")
	r := admin.createApp("blog/db", "--image", "redis:8")
	if r.exitCode != exitNotDone {
		t.Errorf("app create exited with %d, want %d: %s", r.exitCode, exitNotDone, r.stderr)
	}
	if want := "Created the volume db-data for /data, where the image keeps data\n"; !strings.Contains(r.stderr, want) {
		t.Errorf("printed %q, want it to say %q", r.stderr, want)
	}
	created := admin.volumeNamed("blog/db-data")
	if want := []string{"db"}; !slices.Equal(created.Apps, want) {
		t.Errorf("the apps %v use the volume, want %v", created.Apps, want)
	}
	if got, want := web.keptVolumes(), []string{volumePrefix + created.ID}; !slices.Equal(got, want) {
		t.Errorf("the machine has the volumes %v, want %v", got, want)
	}
}

// Someone else can control the machine, which then says that it created volumes where
// the app has one already, or where none can be.
func TestVolumesThatAMachineCannotHaveCreatedAreNotKept(t *testing.T) {
	t.Parallel()
	const created = `{"steps":["downloading"],"outcome":{"result":"succeeded","applied":true,"image":"docker.io/library/nginx@` + digestOfImage + `","unit":{"digest":"` + digestOfUnit + `","starts":true},"data_folders":`
	t.Run("where the document has one", func(t *testing.T) {
		t.Parallel()
		admin := hostileMachine(t, created+`["/data","/more"]}}`, nil)
		var names []string
		for _, volume := range admin.createdApp("blog/web", "--volume", "data:/data").Volumes {
			names = append(names, volume.Folder+" "+volume.Name)
		}
		if want := []string{"/data data", "/more web-more"}; !slices.Equal(names, want) {
			t.Errorf("the app has the volumes %q, want %q", names, want)
		}
	})
	t.Run("where none can be", func(t *testing.T) {
		t.Parallel()
		admin := hostileMachine(t, created+`["/\u001b[2J"]}}`, nil)
		started := admin.startsApp()
		waitUntil(t, "the operation ends", func() bool { return admin.operation(started.ID).EndedAt != "" })
		o := admin.operation(started.ID)
		if o.Result != "abandoned" {
			t.Errorf("the operation has %s (%s), want abandoned", o.Result, o.Reason)
		}
		if len(o.Volumes) != 0 {
			t.Errorf("the volumes are %+v, want none", o.Volumes)
		}
	})
}
