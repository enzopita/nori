package test

import (
	"errors"
	"maps"
	"os"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"testing"
	"unicode"
)

// read returns what a file has inside the container of an app.
func (m *podmanMachine) read(of app, path string) string {
	m.t.Helper()
	return m.run("podman", "exec", appPrefix+of.ID, "/"+appProgram, "read", path)
}

// environment returns the variables that the program of an app received when it
// started, exactly as Linux keeps them.
func (m *podmanMachine) environment(of app) map[string]string {
	m.t.Helper()
	variables := map[string]string{}
	for text := range strings.SplitSeq(m.read(of, "/proc/1/environ"), "\x00") {
		if name, value, found := strings.Cut(text, "="); found {
			variables[name] = value
		}
	}
	return variables
}

// checkEnvironment checks that an app received some variables, among the others.
func (m *podmanMachine) checkEnvironment(of app, want map[string]string) {
	m.t.Helper()
	received := m.environment(of)
	for _, name := range slices.Sorted(maps.Keys(want)) {
		got, found := received[name]
		if !found {
			m.t.Errorf("the app did not receive %s", name)
			continue
		}
		if got != want[name] {
			m.t.Errorf("the app received %d bytes in %s, want %d. They begin with %.200q, want %.200q", len(got), name, len(want[name]), got, want[name])
		}
	}
}

func TestPodmanAppReceivesItsVariablesExactly(t *testing.T) {
	t.Parallel()
	m := newPodmanMachine(t)
	_, admin, _ := m.joinWithProjects("blog")
	image := m.startRegistry().push("1", appImage{command: []string{"serve", "hello"}, variables: []string{"FROM_IMAGE=kept", "REPLACED=by the image"}})
	written := maps.Clone(hostileValues)
	maps.Copy(written, map[string]string{
		"REPLACED": "by the person", "xpack.security.enabled": "false", "with-hyphen": "x", "ESCAPED": "$${NAME} $$${NAME} $NAME",
	})
	created := admin.createdApp("blog/web", append([]string{"--image", image}, variableArguments(written)...)...)

	want := maps.Clone(written)
	want["ESCAPED"], want["FROM_IMAGE"] = "${NAME} $${NAME} $NAME", "kept"
	m.checkEnvironment(created, want)
	unit := m.unitOf(created.ID)
	if i := strings.IndexFunc(unit, func(r rune) bool { return r != '\n' && !unicode.IsPrint(r) }); i >= 0 {
		t.Errorf("the unit has the character %q", unit[i:min(len(unit), i+4)])
	}
	for option, times := range map[string]int{"Network=": 1, "ExecStartPre=": 0, "[Service]": 1} {
		if got := strings.Count(unit, "\n"+option); got != times {
			t.Errorf("the unit has %d lines that start with %s, want %d:\n%s", got, option, times, unit)
		}
	}
	m.run("systemctl", "--user", "restart", appPrefix+created.ID)
	m.checkEnvironment(created, want)
}

func TestPodmanAppReceivesTheLargestVariables(t *testing.T) {
	t.Parallel()
	m := newPodmanMachine(t)
	_, admin, _ := m.joinWithProjects("blog")
	image := m.startRegistry().push("1", appImage{command: []string{"serve", "hello"}})
	want := largeVariables(growsInJSON, largestVariables)

	created := admin.createdApp("blog/web", append([]string{"--image", image}, variableArguments(want)...)...)
	m.checkEnvironment(created, want)
}

// Another limit would let an app through that Linux does not start.
func TestPodmanLimitOfAVariableIsTheOneOfLinux(t *testing.T) {
	t.Parallel()
	m := newPodmanMachine(t)
	if os.Getpagesize() != 4096 {
		t.Skip("Linux takes larger variables here, and Nori has the same limit on every machine")
	}
	for size, want := range map[int]error{largestVariable: nil, largestVariable + 1: syscall.E2BIG} {
		program := exec.CommandContext(m.t.Context(), "true")
		program.Env = []string{"LARGE=" + variableOf("LARGE", "x", size)}
		if err := program.Run(); !errors.Is(err, want) {
			t.Errorf("starting a program with a variable of %d bytes gives %v, want %v", size, err, want)
		}
	}
}
