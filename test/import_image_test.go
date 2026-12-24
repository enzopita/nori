package test

import (
	"slices"
	"strings"
	"testing"

	"github.com/enzopita/nori/test/hostile"
)

// platforms is a Compose file with what the plan compares with the machine and with how
// Nori downloads images, and what no app has.
const platforms = `
services:
  intel: {image: nginx, platform: linux/x86_64, pull_policy: always}
  arm: {image: nginx, platform: "${PLATFORM}"}
  local: {image: "nod:local", pull_policy: never, hostname: nod}
  source: {image: site, build: ., pull_policy: build}
`

func TestPlanComparesPlatformsWithTheMachine(t *testing.T) {
	t.Parallel()
	const (
		stops    = "Nori can only run images for linux/%s on this machine. Choose a matching machine or change platform."
		differs  = "Nori uses the machine's platform, linux/%s. It does not save a platform override."
		noPull   = "This service forbids downloads. Nori needs an image it can download from a registry."
		builds   = "This service requires a build. Publish the image, set the image name and remove pull_policy."
		hostname = "Nori cannot set the host name inside the container. Remove hostname if the app works without it."
	)
	for architecture, names := range map[string]struct{ matching, other string }{
		"amd64": {"intel", "arm"},
		"arm64": {"arm", "intel"},
	} {
		t.Run(architecture, func(t *testing.T) {
			t.Parallel()
			admin := hostileMachine(t, "", map[string]string{hostile.Description: strings.Replace(hostile.HonestMachine, "amd64", architecture, 1)})
			path := admin.writeCompose(platforms, map[string]string{".env": "PLATFORM=linux/arm64/v8\n"})
			stop, difference := strings.Replace(stops, "%s", architecture, 1), strings.Replace(differs, "%s", architecture, 1)

			plan := admin.planOf(path)
			if got := textAbout(plan.Stops, names.other, "platform"); got != stop {
				t.Errorf("the platform of %s is stopped by %q, want %q", names.other, got, stop)
			}
			if got := textAbout(plan.Differences, names.matching, "platform"); got != difference {
				t.Errorf("the difference of %s is %q, want %q", names.matching, got, difference)
			}
			if got, want := len(plan.Stops), 4; got != want {
				t.Errorf("%d things stop the import, want %d: %+v", got, want, plan.Stops)
			}

			shown := admin.nori("", "import", path).stdout
			for _, want := range []string{
				"  " + names.other + " platform: " + stop + "\n", "  " + names.matching + " platform: " + difference + "\n",
				"  local pull_policy: " + noPull + "\n", "  local hostname: " + hostname + "\n", "  source pull_policy: " + builds + "\n",
			} {
				if !strings.Contains(shown, want) {
					t.Errorf("import printed:\n%s\nwant it to have %q", shown, want)
				}
			}

			without := admin.planOf(path, "--without", names.other, "--without", "local", "--without", "source")
			if !without.Importable {
				t.Errorf("without those services, the stops are %+v, want none", without.Stops)
			}
			if got, want := without.appNames(), []string{names.matching}; !slices.Equal(got, want) {
				t.Errorf("the apps are %q, want %q", got, want)
			}
		})
	}
}
