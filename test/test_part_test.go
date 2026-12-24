package test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// These tests run the script that chooses the tests of each job of CI, and not nori.

// goWithTests is a stand-in for the command go, in a module whose packages have some
// tests.
type goWithTests struct {
	t   *testing.T
	dir string
	env []string // what the script gets besides the environment of the test
}

// newGoWithTests creates a stand-in whose module has these tests. Two packages have
// the first one.
func newGoWithTests(t *testing.T, names ...string) *goWithTests {
	t.Helper()
	g := &goWithTests{t: t, dir: t.TempDir()}
	const script = `#!/bin/sh
cd "$(dirname "$0")" || exit
case "$*" in
"test -list "*" ./...") cat listed; exit "$(cat code)" ;;
"test -list ^TestPodman ./test") grep '^TestPodman' listed; exit "$(cat code)" ;;
"test -list "*" ./test") cat listed; exit "$(cat code)" ;;
"list ./...") printf 'nori/%s\n' cmd/nori internal/app test test/machines/addresses ;;
"test -race "*) echo "$*" >>others ;;
"test -count=1 -timeout 20m -run "*" -parallel 8 ./...") echo "$6" >ran ;;
"test -count=1 -timeout 20m -run "*" -skip TestAlone ./test") echo "$6" >ran ;;
"test -count=1 -timeout 20m -run "*" -v -parallel 8 -skip TestPodmanAlone ./test") echo "$6" >ran ;;
*) echo "the stand-in for go does not know: $*" >&2; exit 64 ;;
esac
`
	if err := os.WriteFile(filepath.Join(g.dir, "go"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	g.lists(0, append([]string{names[0], "ok  \tgithub.com/enzopita/nori/internal/app\t0.011s", "?   \tgithub.com/enzopita/nori/cmd/nori\t[no test files]"}, names...)...)
	return g
}

// lists chooses the lines that go prints when it lists the tests, and its exit code.
func (g *goWithTests) lists(exitCode int, lines ...string) {
	g.t.Helper()
	for name, content := range map[string]string{"listed": strings.Join(lines, "\n") + "\n", "code": strconv.Itoa(exitCode)} {
		if err := os.WriteFile(filepath.Join(g.dir, name), []byte(content), 0o600); err != nil {
			g.t.Fatal(err)
		}
	}
}

// runPart runs a part of the tests, and returns the pattern of the ones that go ran,
// which is nil if it ran none.
func (g *goWithTests) runPart(args ...string) (result, *regexp.Regexp) {
	g.t.Helper()
	ctx, cancel := context.WithTimeout(g.t.Context(), patience)
	defer cancel()
	command := exec.CommandContext(ctx, "../scripts/test-part.sh", args...)
	command.Env = append(os.Environ(), "PATH="+g.dir+":"+os.Getenv("PATH"), "NORI_TEST_PODMAN=", "NORI_TEST_RACE=")
	command.Env = append(command.Env, g.env...)
	ran := filepath.Join(g.dir, "ran")
	r := runToEnd(ctx, g.t, command)
	pattern, err := os.ReadFile(ran)
	if os.IsNotExist(err) {
		return r, nil
	}
	if err != nil {
		g.t.Fatal(err)
	}
	if err := os.Remove(ran); err != nil {
		g.t.Fatal(err)
	}
	return r, regexp.MustCompile(strings.TrimSpace(string(pattern)))
}

// partsWith runs each part of three, and returns in how many of them each test ran.
func (g *goWithTests) partsWith(names []string, args ...string) map[string]int {
	g.t.Helper()
	parts := map[string]int{}
	for _, part := range []string{"1", "2", "3"} {
		r, ran := g.runPart(append([]string{part, "3"}, args...)...)
		if r.exitCode != 0 {
			g.t.Fatalf("part %s exited with %d: %s", part, r.exitCode, r.stderr)
		}
		for _, name := range names {
			if ran.MatchString(name) {
				parts[name]++
			}
		}
	}
	return parts
}

func TestEachTestIsInOnePart(t *testing.T) {
	t.Parallel()
	names := []string{"TestApp", "TestAppStops", "TestAppStopsTwice", "TestStops", "ExampleApp", "FuzzApp", "TestZone"}
	for name, names := range map[string][]string{"today": names, "with a new one": append(slices.Clone(names), "TestAppIsNew")} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			parts := newGoWithTests(t, names...).partsWith(names)
			for _, name := range names {
				if parts[name] != 1 {
					t.Errorf("%s is in %d parts, want 1", name, parts[name])
				}
			}
		})
	}
}

func TestEachPodmanTestIsInOnePart(t *testing.T) {
	t.Parallel()
	names := []string{"TestPodmanApp", "TestPodmanAppStops", "TestPodmanJob", "TestPodmanLogs"}
	g := newGoWithTests(t, append([]string{"TestApp", "TestStops"}, names...)...)
	g.env = []string{"NORI_TEST_PODMAN=1"}
	parts := g.partsWith(append([]string{"TestApp", "TestStops"}, names...), "-skip", "TestPodmanAlone")
	for _, name := range names {
		if parts[name] != 1 {
			t.Errorf("%s is in %d parts, want 1", name, parts[name])
		}
	}
	for _, name := range []string{"TestApp", "TestStops"} {
		if parts[name] != 0 {
			t.Errorf("%s, which does not use the real Podman, is in %d parts, want none", name, parts[name])
		}
	}
}

func TestPartsLookForDataRacesInEveryPackage(t *testing.T) {
	t.Parallel()
	names := []string{"TestApp", "TestAppStops", "TestStops"}
	g := newGoWithTests(t, names...)
	g.env = []string{"NORI_TEST_RACE=1"}
	parts := g.partsWith(names, "-skip", "TestAlone")
	for _, name := range names {
		if parts[name] != 1 {
			t.Errorf("%s is in %d parts, want 1", name, parts[name])
		}
	}
	others, err := os.ReadFile(filepath.Join(g.dir, "others"))
	if err != nil {
		t.Fatalf("no part has the other packages: %v", err)
	}
	if want := "test -race -count=1 -skip TestAlone nori/cmd/nori nori/internal/app nori/test/machines/addresses\n"; string(others) != want {
		t.Errorf("for the other packages, the parts ran go with\n%swant\n%s", others, want)
	}
}

func TestPartWithoutTestsFails(t *testing.T) {
	t.Parallel()
	for name, args := range map[string][]string{
		"because it is after the last one": {"4", "3"},
		"because it is before the first":   {"0", "3"},
		"because it is no number":          {"race", "3"},
		"because nobody chose how many":    {"1"},
		"because there are too few tests":  {"3", "3"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, ran := newGoWithTests(t, "TestApp", "TestZone").runPart(args...)
			if r.exitCode == 0 {
				t.Error("the part passed")
			}
			if ran != nil {
				t.Errorf("go ran the tests %s, want none", ran)
			}
		})
	}
}

func TestPartFailsWhenGoCannotListTheTests(t *testing.T) {
	t.Parallel()
	g := newGoWithTests(t, "TestApp")
	g.lists(1, "TestApp", "FAIL\tgithub.com/enzopita/nori/test [build failed]")
	r, ran := g.runPart("1", "1")
	if r.exitCode == 0 {
		t.Error("the part passed")
	}
	if ran != nil {
		t.Errorf("go ran the tests %s, want none", ran)
	}
}
