package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// remote is where the files are on the machine. The tests find nori from their
// own directory, as they do in the repository.
const remote = "/srv/nori"

// shortNoriFile is a nori that forgets the failures of an app after 20 seconds.
const shortNoriFile = "nori-short"

// testPodman runs the tests that use the real Podman and systemd on a new
// machine, as the user nori, and deletes the machine. A system before the flags
// chooses another one than Ubuntu.
func testPodman(ctx context.Context, testFlags []string) (err error) {
	files, err := os.MkdirTemp("", "nori-machines-")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(files)) }()
	publicKey, err := prepareFiles(ctx, files)
	if err != nil {
		return err
	}

	system := "ubuntu" // the one of CI
	if len(testFlags) > 0 && images[testFlags[0]] != "" {
		system, testFlags = testFlags[0], testFlags[1:]
	}
	run, err := beginRun(ctx, 1)
	if err != nil {
		return err
	}
	defer run.End()
	m := &machine{system: system, name: machineName(newRun(), system), files: files}
	built := make(chan error, 1)
	go func() {
		built <- errors.Join(
			buildNori(ctx, filepath.Join(files, noriFile)),
			// The task test:podman of mise.toml says why, and builds the same.
			build(ctx, "linux", "build", "-ldflags", "-X github.com/enzopita/nori/internal/podman.stableTime=20s",
				"-o", filepath.Join(files, shortNoriFile), "github.com/enzopita/nori/cmd/nori"),
			build(ctx, "linux", "test", "-c", "-o", filepath.Join(files, "tests"), "github.com/enzopita/nori/test"),
		)
	}()
	created, err := createMachine(ctx, run, blueprint{m.name, images[system], run.Zone(), publicKey, 2})
	if created != nil {
		defer func() { err = errors.Join(err, deleteMachine(ctx, m.name)) }()
	}
	if err == nil {
		err = errors.Join(run.Use(ctx), created.wait())
	}
	if err := errors.Join(err, <-built); err != nil {
		return err
	}
	if err := m.prepareForPodman(ctx); err != nil {
		return err
	}

	command := []string{
		"sudo -iu nori env --chdir=" + remote + "/test NORI_TEST_PODMAN=1 NORI_TEST_RELEASE=1",
		"./tests -test.v -test.parallel 8 -test.run '^TestPodman'", // they mostly wait
	}
	for _, flag := range testFlags {
		command = append(command, quote(testBinaryFlag(flag)))
	}
	exitCode, err := m.executeTo(ctx, strings.Join(command, " "), nil, nil, os.Stdout, os.Stderr)
	if err != nil {
		return err
	}
	if exitCode != 0 {
		return fmt.Errorf("the tests failed with exit code %d", exitCode)
	}
	return nil
}

// prepareForPodman makes the machine ready for Nori, and copies the tests there.
func (m *machine) prepareForPodman(ctx context.Context) error {
	starting, cancel := context.WithTimeout(ctx, patience)
	defer cancel()
	if err := m.connect(starting); err != nil {
		return err
	}
	for _, file := range []struct{ source, command string }{
		{filepath.Join(m.files, noriFile), "sudo install -D /dev/stdin " + remote + "/dist/nori-linux-" + runtime.GOARCH},
		{filepath.Join(m.files, shortNoriFile), "sudo install -D /dev/stdin " + remote + "/dist/nori-short-linux-" + runtime.GOARCH},
		{filepath.Join(m.files, "tests"), "sudo install -D /dev/stdin " + remote + "/test/tests"},
		{"scripts/prepare-machine.sh", "cat >prepare-machine.sh && sudo sh prepare-machine.sh --yes"},
	} {
		if err := m.copyFile(starting, file.source, file.command); err != nil {
			return err
		}
	}
	return nil
}

// testBinaryFlag returns what the program that go test builds calls a flag of
// go test.
func testBinaryFlag(argument string) string {
	if flag, found := strings.CutPrefix(argument, "-"); found && !strings.HasPrefix(flag, "test.") {
		return "-test." + strings.TrimPrefix(flag, "-")
	}
	return argument
}

// quote writes an argument so that a shell reads it back as it is.
func quote(argument string) string {
	return "'" + strings.ReplaceAll(argument, "'", `'\''`) + "'"
}
