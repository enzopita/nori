package test

import (
	"encoding/json"
	"maps"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"
)

// revision is what nori says about one revision of an app.
type revision struct {
	Number          int       `json:"number"`
	User            string    `json:"user"`
	AccessTokenName string    `json:"access_token_name"`
	Action          string    `json:"action"`
	BackTo          int       `json:"back_to"`
	Image           string    `json:"image"`
	Tried           bool      `json:"tried"`
	Ready           bool      `json:"ready"`
	Operation       string    `json:"operation"`
	CreatedAt       time.Time `json:"created_at"`
	Document        *struct {
		Image     string            `json:"image"`
		Variables map[string]string `json:"variables"`
	} `json:"document"`
	Volumes []struct {
		placedVolume
		Deleted bool `json:"deleted"`
	} `json:"volumes"`
}

// revisions returns the ones of the app blog/web.
func (c *computer) revisions() []revision {
	c.t.Helper()
	return readJSON[struct {
		Revisions []revision `json:"revisions"`
	}](c, "app", "revision", "list", "blog/web").Revisions
}

const (
	createdImage = "docker.io/library/nginx@" + digestOfImage
	movedImage   = "docker.io/library/nginx@" + movedDigest
)

// createThreeRevisions gives the app blog/web a revision from each way to make one. The
// second one is of another person, and the third one was never tried.
func createThreeRevisions(t *testing.T) (admin *computer) {
	t.Helper()
	s, admin, web := startServerWithMachine(t)
	admin.createdApp("blog/web", "--variable", "A=1")
	web.downloadsVersion(movedDigest, runtime.GOARCH)
	client := signedInWith(t, admin.createProjectToken("client", "admin", "blog"), s)
	client.changed("change", "blog/web", "--image", "nginx:1.30", "--variable", "A=2", "--variable", "B= x")
	admin.changed("stop", "blog/web")
	admin.changed("go-back", "blog/web", "1")
	return admin
}

func TestRevisionsSayWhoMadeThemAndHow(t *testing.T) {
	t.Parallel()
	began := time.Now().Truncate(time.Second)
	admin := createThreeRevisions(t)
	got := admin.revisions()
	for i := range got {
		at := got[i].CreatedAt
		if at.Before(began) {
			t.Errorf("the revision %d is of %s, and the test began at %s", got[i].Number, at, began)
		}
		if at.After(time.Now()) {
			t.Errorf("the revision %d is of %s, which has not come yet", got[i].Number, at)
		}
		if made := admin.operation(got[i].Operation); made.Made != got[i].Number {
			t.Errorf("the revision %d is of the operation %+v, which made another one", got[i].Number, made)
		}
		if got[i].Document != nil {
			t.Errorf("the list has the document of the revision %d", got[i].Number)
		}
		got[i].CreatedAt, got[i].Operation = time.Time{}, ""
	}
	want := []revision{
		{Number: 1, User: "admin", AccessTokenName: "first", Action: "create", Image: createdImage, Tried: true, Ready: true},
		{Number: 2, User: "admin", AccessTokenName: "client", Action: "change", Image: movedImage, Tried: true, Ready: true},
		{Number: 3, User: "admin", AccessTokenName: "first", Action: "go-back", BackTo: 1, Image: createdImage},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the revisions are\n%+v\nwant\n%+v", got, want)
	}
}

func TestFirstRevisionOfAnImportedAppSaysWhoMadeIt(t *testing.T) {
	t.Parallel()
	_, admin, _ := startServerWithMachine(t)
	admin.importsBlog("services: {web: {image: 'nginx:1.29'}}")

	got := admin.revisions()
	if len(got) != 1 {
		t.Fatalf("the revisions are %+v, want one", got)
	}
	if made := admin.operation(got[0].Operation); made.Made != 1 {
		t.Errorf("the revision is of the operation %+v, which made another one", made)
	}
	got[0].CreatedAt, got[0].Operation = time.Time{}, ""
	if want := (revision{Number: 1, User: "admin", AccessTokenName: "first", Action: "create", Image: createdImage, Tried: true, Ready: true}); !reflect.DeepEqual(got[0], want) {
		t.Errorf("the revision is\n%+v\nwant\n%+v", got[0], want)
	}
}

func TestRevisionsAreShownToAPerson(t *testing.T) {
	t.Parallel()
	admin := createThreeRevisions(t)
	r := admin.nori("", "app", "revision", "list", "blog/web")
	if r.exitCode != 0 {
		t.Fatalf("app revision list exited with %d: %s", r.exitCode, r.stderr)
	}
	got := regexp.MustCompile(` +`).ReplaceAllString(regexp.MustCompile(`\d{4}-\S+Z`).ReplaceAllString(r.stdout, "<time>"), " ")
	want := "REVISION MADE USER ACCESS TOKEN ACTION READY VERSION\n" +
		"1 <time> admin first create yes " + createdImage + "\n" +
		"2 <time> admin client change yes " + movedImage + "\n" +
		"3 <time> admin first go-back to 1 not tried " + createdImage + "\n"
	if got != want {
		t.Errorf("app revision list printed\n%s\nwant\n%s", got, want)
	}
}

func TestRevisionThatDidNotBecomeReadySaysSo(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	web.failsToRunAppsWith("nginx")
	if r := admin.createApp("blog/web", "--image", "nginx:1.29"); r.exitCode != exitNotDone {
		t.Fatalf("app create exited with %d, want %d: %s", r.exitCode, exitNotDone, r.stderr)
	}
	got := admin.revisions()
	if len(got) != 1 {
		t.Fatalf("the revisions are %+v, want one", got)
	}
	if !got[0].Tried {
		t.Error("nobody tried the revision")
	}
	if got[0].Ready {
		t.Error("the revision is ready")
	}
	if r := admin.nori("", "app", "revision", "list", "blog/web"); !strings.Contains(r.stdout, "create  no ") {
		t.Errorf("app revision list printed\n%s\nwant it to say that the revision is not ready", r.stdout)
	}
}

func TestRevisionIsShownWhole(t *testing.T) {
	t.Parallel()
	admin := createThreeRevisions(t)
	got := readJSON[revision](admin, "app", "revision", "show", "blog/web", "2")
	if want := admin.revisions()[1]; got.Operation != want.Operation {
		t.Errorf("the operation of the revision is %q, want %q", got.Operation, want.Operation)
	}
	if got.Image != movedImage {
		t.Errorf("the image of the revision is %s, want %s", got.Image, movedImage)
	}
	if got.AccessTokenName != "client" {
		t.Errorf("the access token name of the revision is %q, want client", got.AccessTokenName)
	}
	if !got.Ready {
		t.Error("the revision is not ready")
	}
	if got.Document == nil {
		t.Fatal("the revision has no document")
	}
	if got.Document.Image != "nginx:1.30" {
		t.Errorf("the document has the image %s, want nginx:1.30", got.Document.Image)
	}
	if want := map[string]string{"A": "2", "B": " x"}; !maps.Equal(got.Document.Variables, want) {
		t.Errorf("the document has the variables %v, want %v", got.Document.Variables, want)
	}
	r := admin.nori("", "app", "revision", "show", "blog/web", "3")
	for _, want := range []string{
		"Revision: 3\n", "Action:   go-back to 1\n", "User:     admin\n", "Token:    first\n", "Ready:    not tried\n",
		"Image:    nginx:1.29\n", "Version:  " + createdImage + "\n", "Variables:\n  A=1\n",
	} {
		if !strings.Contains(r.stdout, want) {
			t.Errorf("app revision show printed\n%s\nwant it to say %q", r.stdout, want)
		}
	}
}

// difference is one between two revisions. A side is nil if the revision does not have
// the field.
type difference struct {
	Field  string `json:"field"`
	Before any    `json:"before"`
	After  any    `json:"after"`
}

func TestRevisionsAreCompared(t *testing.T) {
	t.Parallel()
	admin := createThreeRevisions(t)
	for name, test := range map[string]struct {
		args []string
		want []difference
		says string
	}{
		"with a newer one": {
			[]string{"1", "2"},
			[]difference{
				{"document.image", "nginx:1.29", "nginx:1.30"},
				{"document.variables.A", "1", "2"},
				{"document.variables.B", nil, " x"},
				{"image", createdImage, movedImage},
			},
			"- image: nginx:1.29\n+ image: nginx:1.30\n- variables.A: 1\n+ variables.A: 2\n+ variables.B: \" x\"\n" +
				"- version: " + createdImage + "\n+ version: " + movedImage + "\n",
		},
		"with the current one": {
			[]string{"2"},
			[]difference{
				{"document.image", "nginx:1.30", "nginx:1.29"},
				{"document.variables.A", "2", "1"},
				{"document.variables.B", " x", nil},
				{"image", movedImage, createdImage},
			},
			"- image: nginx:1.30\n+ image: nginx:1.29\n- variables.A: 2\n+ variables.A: 1\n- variables.B: \" x\"\n" +
				"- version: " + movedImage + "\n+ version: " + createdImage + "\n",
		},
		"with one that is the same": {
			[]string{"1", "3"},
			[]difference{},
			"The revisions 1 and 3 of the app blog/web have the same options, volumes and version of the image\n",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			args := append([]string{"app", "revision", "compare", "blog/web"}, test.args...)
			got := readJSON[struct {
				Differences []difference `json:"differences"`
			}](admin.in(t), args...).Differences
			if !reflect.DeepEqual(got, test.want) {
				t.Errorf("the differences are\n%v\nwant\n%v", got, test.want)
			}
			if r := admin.in(t).nori("", args...); r.stdout != test.says {
				t.Errorf("app revision compare printed\n%s\nwant\n%s", r.stdout, test.says)
			}
		})
	}
}

func TestReaderOfAProjectSeesItsRevisions(t *testing.T) {
	t.Parallel()
	s, admin, _ := startServerWithMachine(t)
	admin.createdApp("blog/web")
	admin.changed("change", "blog/web", "--variable", "A=1")
	reader := signedInWith(t, admin.createProjectToken("reader", "read", "blog"), s)
	for _, args := range [][]string{{"list", "blog/web"}, {"show", "blog/web", "1"}, {"compare", "blog/web", "1", "2"}} {
		t.Run(args[0], func(t *testing.T) {
			t.Parallel()
			if r := reader.in(t).nori("", append([]string{"app", "revision"}, args...)...); r.exitCode != 0 {
				t.Errorf("app revision %s exited with %d: %s", args[0], r.exitCode, r.stderr)
			}
		})
	}
}

func TestRevisionThatIsNotThere(t *testing.T) {
	t.Parallel()
	_, admin, _ := startServerWithMachine(t)
	admin.createdApp("blog/web")
	for name, test := range map[string]struct {
		args []string
		code string
	}{
		"list of another app":    {[]string{"list", "blog/other"}, "app-not-found"},
		"show of another app":    {[]string{"show", "blog/other", "1"}, "app-not-found"},
		"show":                   {[]string{"show", "blog/web", "2"}, "revision-not-found"},
		"show without a number":  {[]string{"show", "blog/web", "last"}, "invalid-command"},
		"compare from":           {[]string{"compare", "blog/web", "2", "1"}, "revision-not-found"},
		"compare with":           {[]string{"compare", "blog/web", "1", "2"}, "revision-not-found"},
		"compare without number": {[]string{"compare", "blog/web", "1", "last"}, "invalid-command"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := admin.in(t).nori("", append(append([]string{"app", "revision"}, test.args...), "--json")...)
			if got := parseFailure(t, r.stderr).Code; got != test.code {
				t.Errorf("the code is %q, want %q", got, test.code)
			}
		})
	}
}

func TestAppThatIsBeingCreatedHasNoRevision(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	release := web.holdsDownloads()
	defer release()
	admin.startsApp()
	if r := admin.nori("", "app", "revision", "list", "blog/web", "--json"); strings.Join(strings.Fields(r.stdout), "") != `{"revisions":[]}` {
		t.Errorf("app revision list printed %q, want an empty list", r.stdout)
	}
	if got := parseFailure(t, admin.nori("", "app", "revision", "compare", "blog/web", "1", "--json").stderr).Code; got != "revision-not-found" {
		t.Errorf("the code of a comparison is %q, want revision-not-found", got)
	}
}

func TestRevisionsStayUntilTheAppIsRemoved(t *testing.T) {
	t.Parallel()
	_, admin, _ := startServerWithMachine(t)
	first := admin.createdApp("blog/web")
	admin.changed("change", "blog/web", "--variable", "A=1")
	admin.changed("remove", "blog/web")
	if got := parseFailure(t, admin.nori("", "app", "revision", "list", "blog/web", "--json").stderr).Code; got != "app-not-found" {
		t.Errorf("the code is %q, want app-not-found", got)
	}
	second := admin.createdApp("blog/web")
	got := admin.revisions()
	if len(got) != 1 {
		t.Fatalf("the new app has the revisions %+v, want one of its own", got)
	}
	if got[0].Number != 1 {
		t.Errorf("the revision is %d, want 1", got[0].Number)
	}
	if got[0].Operation == first.Revision.Operation {
		t.Errorf("the operation of the revision is %q, want another one than %q", got[0].Operation, first.Revision.Operation)
	}
	if got[0].Operation != second.Revision.Operation {
		t.Errorf("the operation of the revision is %q, want %q", got[0].Operation, second.Revision.Operation)
	}
}

func TestDamagedRevisionIsAnError(t *testing.T) {
	t.Parallel()
	_, admin, _ := startServerWithMachine(t)
	admin.createdApp("blog/web")
	admin.changed("change", "blog/web", "--variable", "A=1")
	changeData(t, filepath.Join(admin.home, ".local", "share", "nori"), `UPDATE documents SET content = '{' WHERE id = (SELECT document_id FROM revisions WHERE number = 1)`)
	if got := parseFailure(t, admin.nori("", "app", "revision", "show", "blog/web", "1", "--json").stderr).Code; got != "internal-error" {
		t.Errorf("the code is %q, want internal-error", got)
	}
	if got := admin.revisions(); len(got) != 2 {
		t.Errorf("the revisions are %+v, want both", got)
	}
}

// decodeAny reads JSON in which a test does not know the types.
func decodeAny(t *testing.T, text string) any {
	t.Helper()
	var value any
	if err := json.Unmarshal([]byte(text), &value); err != nil {
		t.Fatalf("%q is not JSON: %v", text, err)
	}
	return value
}

func TestEveryKindOfOptionIsCompared(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	web.checksAppsWith("")
	admin.createdApp("blog/web", "--health-cmd", "check a", "--health-retries", "2")
	admin.changed("change", "blog/web", "--health-cmd", "check b", "--health-retries", "5", "--stay-after-failure")
	r := admin.nori("", "app", "revision", "compare", "blog/web", "1", "2", "--json")
	want := decodeAny(t, `{"from":1,"to":2,"differences":[
		{"field":"document.health_check.retries","before":2,"after":5},
		{"field":"document.health_check.test","before":["CMD-SHELL","check a"],"after":["CMD-SHELL","check b"]},
		{"field":"document.stay_after_failure","after":true}]}`)
	if got := decodeAny(t, r.stdout); !reflect.DeepEqual(got, want) {
		t.Errorf("app revision compare printed\n%s\nwant\n%v", r.stdout, want)
	}
	r = admin.nori("", "app", "revision", "compare", "blog/web", "1", "2")
	if want := "- health_check.retries: 2\n+ health_check.retries: 5\n- health_check.test: [\"CMD-SHELL\",\"check a\"]\n" +
		"+ health_check.test: [\"CMD-SHELL\",\"check b\"]\n+ stay_after_failure: true\n"; r.stdout != want {
		t.Errorf("app revision compare printed\n%s\nwant\n%s", r.stdout, want)
	}
}
