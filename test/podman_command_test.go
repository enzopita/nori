package test

import (
	"maps"
	"slices"
	"strings"
	"testing"
)

// checkArguments checks what the first program of the container of an app received,
// with the program itself.
func (m *podmanMachine) checkArguments(of app, want []string) {
	m.t.Helper()
	got := strings.Split(strings.TrimSuffix(m.read(of, "/proc/1/cmdline"), "\x00"), "\x00")
	if len(got) != len(want) {
		m.t.Errorf("the app received %d arguments, want %d", len(got), len(want))
	}
	for i := range min(len(got), len(want)) {
		if got[i] != want[i] {
			m.t.Errorf("the argument %d has %d bytes, want %d. It begins with %.200q, want %.200q", i, len(got[i]), len(want[i]), got[i], want[i])
		}
	}
}

func TestPodmanAppReceivesItsCommandExactly(t *testing.T) {
	t.Parallel()
	m := newPodmanMachine(t)
	_, admin, _ := m.joinWithProjects("blog")
	image := m.startRegistry().push("1", appImage{command: []string{"end", "3", "0s"}})
	command := []string{"serve", "hello", "", ";", "", "a;b", "--name=x", "$${NAME} $NAME $$", "$"}
	for _, name := range slices.Sorted(maps.Keys(hostileValues)) {
		if name != "NOT_CHARACTERS" { // no unit can have these
			command = append(command, hostileValues[name])
		}
	}
	created := admin.createdApp("blog/web", slices.Concat([]string{"--image", image, "--"}, command)...)

	want := slices.Concat([]string{"/" + appProgram}, command)
	want[slices.Index(want, "$${NAME} $NAME $$")] = "${NAME} $NAME $$"
	m.checkArguments(created, want)
	unit := m.unitOf(created.ID)
	for option, times := range map[string]int{"Network=": 1, "ExecStartPre=": 0, "[Service]": 1} {
		if got := strings.Count(unit, "\n"+option); got != times {
			t.Errorf("the unit has %d lines that start with %s, want %d:\n%s", got, option, times, unit)
		}
	}
	m.run("systemctl", "--user", "restart", appPrefix+created.ID)
	m.checkArguments(created, want)
	for name := range m.environment(created) {
		if strings.HasPrefix(name, "NORI") {
			t.Errorf("the app received the variable %s, which it did not ask for", name)
		}
	}
}

// As in Docker, the command of the image goes only with the entrypoint of the image.
func TestPodmanEntrypointAndCommandTakeThePlaceOfTheOnesOfTheImage(t *testing.T) {
	t.Parallel()
	const program = "/" + appProgram
	for name, test := range map[string]struct {
		image appImage
		args  []string
		want  []string
	}{
		"an entrypoint": {
			appImage{command: []string{"end", "3", "0s"}},
			[]string{"--entrypoint", program, "--entrypoint", "serve", "--entrypoint", "a b"},
			[]string{program, "serve", "a b"},
		},
		"an entrypoint and a command": {
			appImage{command: []string{"end", "3", "0s"}},
			[]string{"--entrypoint", program, "--", "serve", "x"},
			[]string{program, "serve", "x"},
		},
		"an empty entrypoint": {
			appImage{entrypoint: "missing", command: []string{program, "serve", "x"}}, []string{"--entrypoint", ""}, []string{program, "serve", "x"},
		},
		"an empty command": {
			appImage{command: []string{"end", "3", "0s"}, arguments: []string{"serve", "y"}}, []string{"--"}, []string{program, "serve", "y"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := newPodmanMachine(t)
			_, admin, _ := m.joinWithProjects("blog")
			image := m.startRegistry().push("1", test.image)
			created := admin.createdApp("blog/web", append([]string{"--image", image}, test.args...)...)
			m.checkArguments(created, test.want)
		})
	}
}

func TestPodmanAppReceivesTheLargestCommandWithTheLargestVariables(t *testing.T) {
	t.Parallel()
	m := newPodmanMachine(t)
	_, admin, _ := m.joinWithProjects("blog")
	image := m.startRegistry().push("1", appImage{})
	// The control character takes the most in a unit.
	command := []string{"serve", "x", argumentOf(growsInJSON, largestCommand-len("serve-x-"))}
	variables := largeVariables(growsInJSON, largestVariables-largestCommand-len(command)*pointerSize)
	args := slices.Concat([]string{"--image", image}, variableArguments(variables), []string{"--"}, command)

	created := admin.createdApp("blog/web", args...)
	m.checkArguments(created, append([]string{"/" + appProgram}, command...))
	m.checkEnvironment(created, variables)
}
