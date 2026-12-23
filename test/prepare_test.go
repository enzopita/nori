package test

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// The script that prepares a machine cannot use the code of nori, so both say
// what a machine needs. These tests read the script, and never run it: it needs
// root, and changes the machine.

func readScript(t *testing.T) string {
	t.Helper()
	script, err := os.ReadFile("../scripts/prepare-machine.sh")
	if err != nil {
		t.Fatal(err)
	}
	return string(script)
}

// findInScript returns what the group of a pattern matches in the script.
func findInScript(t *testing.T, pattern string) string {
	t.Helper()
	found := regexp.MustCompile("(?m)" + pattern).FindStringSubmatch(readScript(t))
	if found == nil {
		t.Fatalf("the script has nothing like %s", pattern)
	}
	return found[1]
}

func TestTheScriptAndNoriDoctorNeedTheSame(t *testing.T) {
	t.Parallel()
	portSetting, delegateSetting := findInScript(t, `^port_setting=(\S+)`), findInScript(t, `^delegate_setting=(\S+)`)
	for name, test := range map[string]struct {
		change func(*system)
		want   string // in what nori doctor says
	}{
		"version of Podman": {
			func(s *system) { s.programs["podman"] = "podman version 1.0.0" },
			"Nori needs " + findInScript(t, `^needed_podman=(\S+)`) + " or later",
		},
		"version of systemd": {
			func(s *system) { s.programs["systemctl"] = "systemd 200 (200)" },
			"Nori needs " + findInScript(t, `^needed_systemd=(\S+)`) + " or later",
		},
		"number of IDs": {
			func(s *system) { s.files["/etc/subuid"], s.files["/etc/subgid"] = "", "" },
			"Nori needs " + findInScript(t, `^needed_ids=(\S+)`) + " of each",
		},
		"first port": {
			func(s *system) { s.firstPort = "1024" },
			"net.ipv4.ip_unprivileged_port_start=" + findInScript(t, `^first_port=(\S+)`) + " | sudo tee " + portSetting,
		},
		"limits": {
			func(s *system) { s.files[controllers] = "\n" },
			"printf " + findInScript(t, `^  printf ('.*') >"\$delegate_setting"$`) + " | sudo tee " + delegateSetting,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := readySystem()
			test.change(&s)
			if said := newComputer(t).doctor(s).stdout; !strings.Contains(said, test.want) {
				t.Errorf("the script needs %q, and nori doctor says:\n%s", test.want, said)
			}
		})
	}
}

func TestTheScriptAndNoriDoctorInstallTheSame(t *testing.T) {
	t.Parallel()
	for _, family := range []string{"debian", "fedora", "suse", "arch"} {
		t.Run(family, func(t *testing.T) {
			t.Parallel()
			s := readySystem()
			s.files["/etc/os-release"] = "ID=" + family + "\n"
			delete(s.programs, "podman")
			s.programs["timedatectl"] = "CanNTP=no\nNTP=no\nNTPSynchronized=no"
			fixes := map[string]string{}
			for _, p := range parseProblems(t, newComputer(t).doctor(s, "--json").stdout) {
				fixes[p.Check] = p.Fix
			}

			packages := findInScript(t, `^  `+family+`\) packages='([^']+)'`)
			if !strings.HasSuffix(fixes["podman"], " "+packages) {
				t.Errorf("the script installs %q, and nori doctor says: %s", packages, fixes["podman"])
			}
			clock := strings.Fields(fixes["clock"])
			service := findInScript(t, `^  `+family+`\) .* clock_service=(\S+)`)
			if !slices.Contains(clock, service) {
				t.Errorf("the script starts %s for the clock, and nori doctor says: %s", service, fixes["clock"])
			}
			// Arch Linux has the program already, so nori doctor only starts it.
			program := findInScript(t, `^  `+family+`\) .* clock_package=(\S+)`)
			if slices.Contains(clock, "install") && !slices.Contains(clock, program) {
				t.Errorf("the script installs %s for the clock, and nori doctor says: %s", program, fixes["clock"])
			}
		})
	}
}
