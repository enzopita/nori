package app_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/enzopita/nori/internal/app"
)

const (
	digest = "sha256:0000000000000000000000000000000000000000000000000000000000000001"
	image  = "docker.io/library/nginx@" + digest
)

func TestImageIsCompletedAsInDocker(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]string{
		"nginx":                         "docker.io/library/nginx:latest",
		"nginx:1.29":                    "docker.io/library/nginx:1.29",
		"grafana/grafana":               "docker.io/grafana/grafana:latest",
		"docker.io/nginx":               "docker.io/library/nginx:latest",
		"ghcr.io/owner/site:2":          "ghcr.io/owner/site:2",
		"localhost/site":                "localhost/site:latest",
		"registry.example.com:5000/a:b": "registry.example.com:5000/a:b",
		"nginx:1.29@" + digest:          "docker.io/library/nginx@" + digest,
		"GHCR.io/owner/site:Two":        "ghcr.io/owner/site:Two",
		"GHCR.io/owner/site@" + digest:  "ghcr.io/owner/site@" + digest,
		"Registry.Example.com:5000/a":   "registry.example.com:5000/a:latest",
		"Docker.io/nginx":               "docker.io/library/nginx:latest",
		"LOCALHOST/site":                "localhost/site:latest",
		"REGISTRY/site":                 "REGISTRY/site:latest", // in lowercase, it would be a user of docker.io
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := app.FullImage(name)
			if err != nil {
				t.Fatal(err)
			}
			if got != want {
				t.Errorf("got %s, want %s", got, want)
			}
		})
	}
}

func TestExactImageHasTheDigestInsteadOfTheTag(t *testing.T) {
	t.Parallel()
	got, err := app.ExactImage("registry.example.com:5000/site:2", digest)
	if err != nil {
		t.Fatal(err)
	}
	if want := "registry.example.com:5000/site@" + digest; got != want {
		t.Errorf("got %s, want %s", got, want)
	}
	mixed, err := app.ExactImage("GHCR.io/owner/site:Two", digest)
	if err != nil {
		t.Fatal(err)
	}
	if !app.IsExact(mixed) {
		t.Errorf("%s is not an exact image", mixed)
	}
	if want := "ghcr.io/owner/site@" + digest; mixed != want {
		t.Errorf("got %s, want %s", mixed, want)
	}
	for _, wrong := range []string{"", "sha256:1", "latest"} {
		if exact, err := app.ExactImage("nginx", wrong); err == nil {
			t.Errorf("the digest %q gives the image %s, want an error", wrong, exact)
		}
	}
}

func TestSameImageCanHaveTwoNames(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		a, b string
		same bool
	}{
		{"nginx", "docker.io/library/nginx:latest", true},
		{"nginx:1.29", "docker.io/nginx:1.29", true},
		{"nginx:1.29", "nginx:1.30", false},
		{"nginx:1.29", "ghcr.io/library/nginx:1.29", false},
		{"nginx:1.29@" + digest, "nginx@" + digest, true},
		{"nginx:1.29", "nginx@" + digest, false},
		{"GHCR.io/owner/site", "ghcr.io/owner/site", true},
		{"ghcr.io/owner/site:Two", "ghcr.io/owner/site:two", false},
	} {
		t.Run(test.a+" and "+test.b, func(t *testing.T) {
			t.Parallel()
			if got := app.IsSameImage(test.a, test.b); got != test.same {
				t.Errorf("that they are the same image is %t, want %t", got, test.same)
			}
		})
	}
}

func TestReasonIsOneShortLineThatATerminalCanShow(t *testing.T) {
	t.Parallel()
	for text, want := range map[string]string{
		"  it ended\nwith\t3\n":     "it ended with 3",
		"\x1b[31mred\x07":           "\ufffd[31mred\ufffd",
		"não há versão":             "não há versão",
		strings.Repeat("é", 1000):   strings.Repeat("é", 1000),
		strings.Repeat("é", 1001):   strings.Repeat("é", 999) + "…",
		"":                          "",
		"a\u202etxt.exe is\u2028it": "a\ufffdtxt.exe is it",
	} {
		t.Run(text, func(t *testing.T) {
			t.Parallel()
			if got := app.Printable(text); got != want {
				t.Errorf("it becomes %q, want %q", got, want)
			}
			if again := app.Printable(want); again != want {
				t.Errorf("%q changes again, to %q", want, again)
			}
		})
	}
}

func TestProgressThatNoAgentSendsIsRefused(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		progress app.Progress
		valid    bool
	}{
		"that just began":                                                {app.Progress{}, true},
		"that goes on":                                                   {app.Progress{Steps: []app.Step{app.Downloading, app.Starting}}, true},
		"that succeeded":                                                 {app.Progress{Outcome: &app.Outcome{Result: app.Succeeded, Applied: true, Image: image}}, true},
		"that failed before the app":                                     {app.Progress{Outcome: &app.Outcome{Result: app.Failed, Reason: "no"}}, true},
		"that failed with the app":                                       {app.Progress{Outcome: &app.Outcome{Result: app.Failed, Reason: "no", Applied: true, Image: image}}, true},
		"with an unknown step":                                           {app.Progress{Steps: []app.Step{"\x1b[2J"}}, false},
		"with too many steps":                                            {app.Progress{Steps: make([]app.Step, 1001)}, false},
		"with an unknown result":                                         {app.Progress{Outcome: &app.Outcome{Result: "great"}}, false},
		"that ended and still runs":                                      {app.Progress{Outcome: &app.Outcome{Result: app.Running}}, false},
		"that succeeded without the app":                                 {app.Progress{Outcome: &app.Outcome{Result: app.Succeeded}}, false},
		"with a reason in several lines":                                 {app.Progress{Outcome: &app.Outcome{Result: app.Failed, Reason: "a\nb"}}, false},
		"with an image that is no name":                                  {app.Progress{Outcome: &app.Outcome{Result: app.Succeeded, Applied: true, Image: "\x1b"}}, false},
		"with an image that is not full":                                 {app.Progress{Outcome: &app.Outcome{Result: app.Succeeded, Applied: true, Image: "nginx"}}, false},
		"with volumes for the image":                                     {app.Progress{Outcome: createdFor("/data", "/var/lib/data")}, true},
		"with two volumes in a folder":                                   {app.Progress{Outcome: createdFor("/data", "/data")}, false},
		"with a volume in no folder":                                     {app.Progress{Outcome: createdFor("data")}, false},
		"with a volume in all of the app":                                {app.Progress{Outcome: createdFor("/")}, false},
		"with a folder that is not safe":                                 {app.Progress{Outcome: createdFor("/\x1b[2J")}, false},
		"with too many volumes":                                          {app.Progress{Outcome: createdFor(numberedFolders(101)...)}, false},
		"that was undone and left volumes":                               {app.Progress{Outcome: undoneWith("/data")}, true},
		"that was undone and left a volume in a folder that is not safe": {app.Progress{Outcome: undoneWith("/\x1b[2J")}, false},
		"that was undone and left two volumes in a folder":               {app.Progress{Outcome: undoneWith("/data", "/data")}, false},
		"with an image that can move": {app.Progress{Outcome: &app.Outcome{
			Result: app.Succeeded, Applied: true, Image: "docker.io/library/nginx:latest",
		}}, false},
		"that was undone":                {app.Progress{Outcome: &app.Outcome{Result: app.Undone, Reason: "no"}}, true},
		"that was undone and is applied": {app.Progress{Outcome: &app.Outcome{Result: app.Undone, Applied: true, Image: image}}, false},
		"that could not be undone":       {app.Progress{Outcome: &app.Outcome{Result: app.Failed, Reason: "no", Unrestored: true}}, true},
		"that was undone and was not":    {app.Progress{Outcome: &app.Outcome{Result: app.Undone, Reason: "no", Unrestored: true}}, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			err := test.progress.Check()
			if test.valid && err != nil {
				t.Errorf("it is refused: %v", err)
			}
			if !test.valid && err == nil {
				t.Error("it is accepted")
			}
		})
	}
}

// createdFor is the outcome of an operation whose image keeps data in these folders.
func createdFor(folders ...string) *app.Outcome {
	return &app.Outcome{Result: app.Succeeded, Applied: true, Image: image, DataFolders: folders}
}

// undoneWith is the outcome of a change that went back after the app had volumes in these
// folders, where its image keeps data.
func undoneWith(folders ...string) *app.Outcome {
	return &app.Outcome{Result: app.Undone, Reason: "no", KeepsVolumes: true, DataFolders: folders}
}

func numberedFolders(amount int) []string {
	folders := make([]string, 0, amount)
	for number := range amount {
		folders = append(folders, fmt.Sprintf("/data-%d", number))
	}
	return folders
}

func TestVolumeForAFolderOfTheImageIsAlwaysTheSame(t *testing.T) {
	t.Parallel()
	const operation, folder = "abcdefghijkl", "/data"
	made := app.DataVolume(operation, folder)
	if !app.IsID(made) {
		t.Errorf("made %q, which is not an ID", made)
	}
	if again := app.DataVolume(operation, folder); again != made {
		t.Errorf("made %s, and then %s", made, again)
	}
	for _, other := range []string{app.DataVolume(operation, "/other"), app.DataVolume("mnopqrstuvwx", folder)} {
		if other == made {
			t.Errorf("made %s twice, for different volumes", made)
		}
	}
}
