package app_test

import (
	"strings"
	"testing"

	"github.com/enzopita/nori/internal/app"
)

const digest = "sha256:0000000000000000000000000000000000000000000000000000000000000001"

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
	for _, wrong := range []string{"", "sha256:1", "latest"} {
		if exact, err := app.ExactImage("nginx", wrong); err == nil {
			t.Errorf("the digest %q gives the image %s, want an error", wrong, exact)
		}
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
		if got := app.Printable(text); got != want {
			t.Errorf("%q becomes %q, want %q", text, got, want)
		}
		if again := app.Printable(want); again != want {
			t.Errorf("%q changes again, to %q", want, again)
		}
	}
}

func TestProgressThatNoAgentSendsIsRefused(t *testing.T) {
	t.Parallel()
	const image = "docker.io/library/nginx@" + digest
	for name, test := range map[string]struct {
		progress app.Progress
		valid    bool
	}{
		"that just began":                {app.Progress{}, true},
		"that goes on":                   {app.Progress{Steps: []app.Step{app.Downloading, app.Starting}}, true},
		"that succeeded":                 {app.Progress{Outcome: &app.Outcome{Result: app.Succeeded, Applied: true, Image: image}}, true},
		"that failed before the app":     {app.Progress{Outcome: &app.Outcome{Result: app.Failed, Reason: "no"}}, true},
		"that failed with the app":       {app.Progress{Outcome: &app.Outcome{Result: app.Failed, Reason: "no", Applied: true, Image: image}}, true},
		"with an unknown step":           {app.Progress{Steps: []app.Step{"\x1b[2J"}}, false},
		"with too many steps":            {app.Progress{Steps: make([]app.Step, 1001)}, false},
		"with an unknown result":         {app.Progress{Outcome: &app.Outcome{Result: "great"}}, false},
		"that ended and still runs":      {app.Progress{Outcome: &app.Outcome{Result: app.Running}}, false},
		"that succeeded without the app": {app.Progress{Outcome: &app.Outcome{Result: app.Succeeded}}, false},
		"with a reason in several lines": {app.Progress{Outcome: &app.Outcome{Result: app.Failed, Reason: "a\nb"}}, false},
		"with an image that is no name":  {app.Progress{Outcome: &app.Outcome{Result: app.Succeeded, Applied: true, Image: "\x1b"}}, false},
		"with an image that is not full": {app.Progress{Outcome: &app.Outcome{Result: app.Succeeded, Applied: true, Image: "nginx"}}, false},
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
