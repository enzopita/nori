package compose_test

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/enzopita/nori/internal/compose"
)

// convertOn returns the plan of a Compose file for a machine with an architecture, where
// every port is free.
func convertOn(architecture string, source compose.Source, choices compose.Choices) compose.Plan {
	source.Folder = "blog"
	return compose.Convert(source, choices, compose.Machine{Architecture: architecture})
}

// withKey returns a Compose file whose only service also has another key.
func withKey(key string) string { return "services: {web: {image: nginx, " + key + "}}" }

const (
	downloads = "Nori downloads the image from the registry during import and keeps that version until you ask for another."
	noPull    = "This service forbids downloads. Nori needs an image it can download from a registry."
	needBuild = "This service requires a build. Publish the image, set the image name and remove pull_policy."
	notValid  = "it is not something that Compose accepts here"
)

// checkFindings compares all that a plan says of one kind about a key of the service web.
func checkFindings(t *testing.T, what string, findings []compose.Finding, key string, want ...string) {
	t.Helper()
	var got []string
	for _, found := range findings {
		if found.Service == "web" && found.Key == key {
			got = append(got, found.Text)
		}
	}
	if !slices.Equal(got, want) {
		t.Errorf("the %s about %s are %q, want %q", what, key, got, want)
	}
}

func TestPullPolicyThatDownloadsIsADifference(t *testing.T) {
	t.Parallel()
	for _, policy := range []string{
		"always", "missing", "if_not_present", "refresh", "daily", "weekly", "every_12h", "every_1w2d", "'${POLICY}'", "'${POLICY:-never}'", "'${NONE:-always}'",
	} {
		t.Run(policy, func(t *testing.T) {
			t.Parallel()
			plan := planOf(t, compose.Source{File: withKey("pull_policy: " + policy), Found: env("POLICY=always")}, compose.Choices{})
			checkFindings(t, "differences", plan.Differences, "pull_policy", downloads)
		})
	}
}

func TestPullPolicyThatNoriCannotFollowStopsTheImport(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct{ policy, env, want string }{
		"never":                           {policy: "never", want: noPull},
		"never, by default":               {policy: "'${POLICY:-never}'", want: noPull},
		"never, of the .env":              {policy: "'${POLICY}'", env: "POLICY=never", want: noPull},
		"build":                           {policy: "build", want: needBuild},
		"one that Compose does not have":  {policy: "sometimes", want: notValid},
		"in capital letters":              {policy: "Always", want: notValid},
		"a time that is not one":          {policy: "every_day", want: notValid},
		"a time that is too long":         {policy: "every_99999999999999999999w", want: notValid},
		"nothing":                         {policy: "''", want: notValid},
		"a list":                          {policy: "[always]", want: notValid},
		"a number":                        {policy: "1", want: notValid},
		"one of the .env that is not one": {policy: "'${POLICY}'", env: "POLICY=quiet-otter", want: notValid},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			plan := convert(t, compose.Source{File: withKey("pull_policy: " + test.policy), Found: env(test.env)}, compose.Choices{})
			checkFindings(t, "stops", plan.Stops, "pull_policy", test.want)
			checkFindings(t, "differences", plan.Differences, "pull_policy")
			if shown := fmt.Sprintf("%+v", plan); strings.Contains(shown, "quiet-otter") {
				t.Errorf("the plan shows the value: %s", shown)
			}
		})
	}
}

func TestPullPolicyWithoutAValueIsAskedFor(t *testing.T) {
	t.Parallel()
	plan := convert(t, source(withKey("pull_policy: '${POLICY}'"), nil), compose.Choices{})
	if len(plan.Missing) != 1 {
		t.Fatalf("the plan asks for %+v, want one value", plan.Missing)
	}
	if got, want := plan.Missing[0].Name, "POLICY"; got != want {
		t.Errorf("the plan asks for %s, want %s", got, want)
	}
	if len(plan.Stops) != 0 {
		t.Errorf("the import is stopped by %+v, want nothing before there is a value", plan.Stops)
	}
}

func TestBuildBesideAnImageIsADifferenceUnlessThePolicyNeedsIt(t *testing.T) {
	t.Parallel()
	const difference = "Nori builds nothing, and uses the image that the service names"
	for policy, want := range map[string][]string{"always": {difference}, "never": {difference}, "build": nil, "'${POLICY}'": nil} {
		t.Run(policy, func(t *testing.T) {
			t.Parallel()
			plan := convert(t, compose.Source{File: withKey("build: ., pull_policy: " + policy), Found: env("POLICY=build")}, compose.Choices{})
			checkFindings(t, "differences", plan.Differences, "build", want...)
			checkFindings(t, "stops", plan.Stops, "build")
		})
	}
}

// platformStops is why an import stops at a platform on a machine with an architecture.
func platformStops(architecture string) string {
	return "Nori can only run images for linux/" + architecture + " on this machine. Choose a matching machine or change platform."
}

func TestPlatformOfTheMachineIsADifference(t *testing.T) {
	t.Parallel()
	for architecture, platforms := range map[string][]string{
		"amd64": {"linux/amd64", "linux/x86_64", "Linux/AMD64", "'${PLATFORM:-linux/amd64}'"},
		"arm64": {"linux/arm64", "linux/aarch64", "linux/arm64/v8", "linux/aarch64/v8", "LINUX/ARM64/V8"},
	} {
		want := "Nori uses the machine's platform, linux/" + architecture + ". It does not save a platform override."
		for _, platform := range platforms {
			t.Run(architecture+" "+platform, func(t *testing.T) {
				t.Parallel()
				plan := convertOn(architecture, source(withKey("platform: "+platform), nil), compose.Choices{})
				checkFindings(t, "differences", plan.Differences, "platform", want)
				if len(plan.Stops) != 0 {
					t.Errorf("the import is stopped by %+v, want nothing", plan.Stops)
				}
			})
		}
	}
}

func TestPlatformThatNoriCannotMatchStopsTheImport(t *testing.T) {
	t.Parallel()
	for architecture, platforms := range map[string][]string{
		"amd64": {
			"linux/arm64", "linux/aarch64", "linux/arm64/v8", "linux/386", "linux/amd64/v2", "linux/x86_64/v3", "amd64", "x86_64", "linux",
			"windows/amd64", "darwin/amd64", "linux/amd64/", "'linux/amd64 '", "' '", "'${PLATFORM}'",
		},
		"arm64": {"linux/amd64", "linux/x86_64", "linux/arm64/v7", "linux/arm64/v9", "linux/arm/v7", "linux/arm", "arm64", "aarch64", "windows/arm64", "'${PLATFORM}'"},
	} {
		for _, platform := range platforms {
			t.Run(architecture+" "+platform, func(t *testing.T) {
				t.Parallel()
				plan := convertOn(architecture, compose.Source{File: withKey("platform: " + platform), Found: env("PLATFORM=quiet-otter")}, compose.Choices{})
				checkFindings(t, "stops", plan.Stops, "platform", platformStops(architecture))
				checkFindings(t, "differences", plan.Differences, "platform")
				if shown := fmt.Sprintf("%+v", plan); strings.Contains(shown, "quiet-otter") {
					t.Errorf("the plan shows the value: %s", shown)
				}
			})
		}
	}
}

func TestEmptyPlatformIsAsNone(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct{ platform, env string }{
		"in the file":               {platform: "''"},
		"by default":                {platform: "'${PLATFORM:-}'"},
		"because of the .env":       {platform: "'${PLATFORM}'", env: "PLATFORM="},
		"by default, with the .env": {platform: "'${PLATFORM:-}'", env: "PLATFORM="},
	} {
		for _, architecture := range []string{"amd64", "arm64"} {
			t.Run(architecture+" "+name, func(t *testing.T) {
				t.Parallel()
				got := convertOn(architecture, compose.Source{File: withKey("platform: " + test.platform), Found: env(test.env)}, compose.Choices{})
				want := convertOn(architecture, compose.Source{File: "services: {web: {image: nginx}}", Found: env(test.env)}, compose.Choices{})
				if !reflect.DeepEqual(got, want) {
					t.Errorf("the plan is\n%+v\nand without the key, it is\n%+v", got, want)
				}
			})
		}
	}
}

func TestPlatformThatIsNotTextStopsTheImport(t *testing.T) {
	t.Parallel()
	plan := convertOn("amd64", source(withKey("platform: [linux/amd64]"), nil), compose.Choices{})
	checkFindings(t, "stops", plan.Stops, "platform", notValid)
}

func TestPlatformWithoutAValueIsAskedFor(t *testing.T) {
	t.Parallel()
	plan := convertOn("amd64", source(withKey("platform: '${PLATFORM}'"), nil), compose.Choices{})
	if len(plan.Missing) != 1 {
		t.Fatalf("the plan asks for %+v, want one value", plan.Missing)
	}
	if got, want := plan.Missing[0].Name, "PLATFORM"; got != want {
		t.Errorf("the plan asks for %s, want %s", got, want)
	}
	if len(plan.Stops) != 0 {
		t.Errorf("the import is stopped by %+v, want nothing before there is a value", plan.Stops)
	}
}

func TestHostNameStopsTheImport(t *testing.T) {
	t.Parallel()
	const want = "Nori cannot set the host name inside the container. Remove hostname if the app works without it."
	for name, hostname := range map[string]string{
		"another one": "quiet-otter", "the one of the service": "web", "of the .env": "'${HOST}'", "that has no value": "'${NONE}'", "that is empty": "''",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			plan := convert(t, compose.Source{File: withKey("hostname: " + hostname), Found: env("HOST=quiet-otter")}, compose.Choices{})
			checkFindings(t, "stops", plan.Stops, "hostname", want)
			if len(plan.Missing) != 0 {
				t.Errorf("the plan asks for %+v, which nothing would use", plan.Missing)
			}
			if shown := fmt.Sprintf("%+v", plan); strings.Contains(shown, "quiet-otter") {
				t.Errorf("the plan shows the value: %s", shown)
			}
		})
	}
}

func TestStopsOfAnImageAreListedTogetherAndLeftOutTogether(t *testing.T) {
	t.Parallel()
	const file = `
services:
  web: {image: nod, pull_policy: never, platform: linux/arm64, hostname: nod}
  db: {image: postgres, pull_policy: always, platform: linux/amd64}
`
	plan := convertOn("amd64", source(file, nil), compose.Choices{})
	checkFindings(t, "stops", plan.Stops, "pull_policy", noPull)
	checkFindings(t, "stops", plan.Stops, "platform", platformStops("amd64"))
	if len(plan.Stops) != 3 {
		t.Errorf("the import is stopped by %+v, want three things", plan.Stops)
	}
	if without := convertOn("amd64", source(file, nil), compose.Choices{Without: []string{"web"}}); len(without.Stops) != 0 {
		t.Errorf("without the service, the import is stopped by %+v, want nothing", without.Stops)
	}
}
