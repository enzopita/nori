package test

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// system is what nori doctor sees of a machine, as the user nori, whose ID is
// the one of ordinaryUser. A test cannot change the machine it runs on, so it
// gives nori these files and programs instead of the ones of the machine.
type system struct {
	files     map[string]string // content by path
	firstPort string            // the first port that does not need root
	programs  map[string]string // what each one prints
	podman    map[string]string // what Podman does instead, by its arguments, as a script of sh
	inMemory  bool              // whether its journal is only in memory, where nori cannot read it
}

// listing is how nori doctor asks Podman whether it can list the containers.
const listing = "ps --all --quiet"

const controllers = "/sys/fs/cgroup/user.slice/user-" + ordinaryUser + ".slice/user@" + ordinaryUser + ".service/cgroup.controllers"

// readySystem is a machine that has everything Nori needs, and only just.
func readySystem() system {
	return system{
		files: map[string]string{
			"/etc/os-release":              "PRETTY_NAME=\"Debian GNU/Linux 13 (trixie)\"\nID=debian\n",
			"/etc/passwd":                  "root:x:0:0::/root:/bin/sh\nnori:x:4242:4242::/home/nori:/bin/sh\n",
			"/etc/subuid":                  "nori:100000:16777216\n",
			"/etc/subgid":                  "nori:100000:16777216\n",
			"/var/lib/systemd/linger/nori": "",
			"/run/user/4242/bus":           "",
			controllers:                    "cpu memory pids\n",
		},
		firstPort: "80",
		programs: map[string]string{
			"podman":      "podman version 5.4.0",
			"systemctl":   "systemd 254 (254.26-1)\n+PAM +AUDIT -SELINUX",
			"newuidmap":   "",
			"newgidmap":   "",
			"timedatectl": "CanNTP=yes\nNTP=yes\nNTPSynchronized=yes",
		},
		podman: map[string]string{listing: ""}, // it has no container
	}
}

// doctor runs nori doctor on a computer that looks like this system.
func (c *computer) doctor(s system, args ...string) result {
	c.t.Helper()
	return c.noriOn(s, append([]string{"doctor"}, args...)...)
}

// noriOn runs a command on a computer that looks like this system.
func (c *computer) noriOn(s system, args ...string) result {
	c.t.Helper()
	needNamespaces(c.t)
	root, bin := filepath.Join(c.home, "root"), filepath.Join(c.home, "bin")
	// Everything else that the machine has in these directories disappears.
	for _, dir := range []string{"/etc", "/run/user", "/var/lib/systemd", "/sys/fs/cgroup"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o700); err != nil {
			c.t.Fatal(err)
		}
	}
	for path, content := range s.files {
		c.write(filepath.Join(root, path), content, 0o600)
	}
	if err := os.MkdirAll(bin, 0o700); err != nil {
		c.t.Fatal(err)
	}
	for _, name := range []string{journalctlName, systemdCatName} {
		if err := os.Symlink(filepath.Join(standIns, name), filepath.Join(bin, name)); err != nil && !errors.Is(err, fs.ErrExist) {
			c.t.Fatal(err)
		}
	}
	if s.inMemory {
		c.write(c.systemd().journalLost(), "", 0o600)
	}
	for name, output := range s.programs {
		script := "#!/bin/sh\n"
		if name == "podman" {
			script += "printf '%s\\n' \"$*\" >>'" + filepath.Join(c.home, "asked-of-podman") + "'\n"
			for args, does := range s.podman {
				script += "if [ \"$*\" = '" + args + "' ]; then\n:\n" + does + "\nexit\nfi\n"
			}
		}
		c.write(filepath.Join(bin, name), script+"printf '%s\\n' '"+output+"'\n", 0o700)
	}

	ctx, cancel := context.WithTimeout(c.t.Context(), patience)
	defer cancel()
	nori := c.command(ctx, args...)
	cmd := exec.CommandContext(ctx, "unshare", slices.Concat([]string{
		"--map-root-user", "--net", "--mount", "sh", "-ec", `
root=$1 first_port=$2
shift 2
echo "$first_port" >/proc/sys/net/ipv4/ip_unprivileged_port_start
for dir in /etc /run/user /var/lib/systemd /sys/fs/cgroup; do mount --bind "$root$dir" "$dir"; done
exec "$@"`,
		"sh", root, s.firstPort,
	}, asOrdinaryUser(), []string{"env", "PATH=" + bin}, nori.Args)...)
	cmd.Env = nori.Env
	return runToEnd(ctx, c.t, cmd)
}

// write creates a file, and the directories that lead to it.
func (c *computer) write(path, content string, mode os.FileMode) {
	c.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		c.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		c.t.Fatal(err)
	}
}

func TestDoctorFindsNoProblemOnAMachineThatIsReady(t *testing.T) {
	t.Parallel()
	r := newComputer(t).doctor(readySystem())
	if r.exitCode != 0 {
		t.Errorf("exited with %d: %s%s", r.exitCode, r.stdout, r.stderr)
	}
	if want := "This machine is ready to run Nori as nori\n"; r.stdout != want {
		t.Errorf("printed %q, want %q", r.stdout, want)
	}
}

// problem is what nori doctor says about something that is missing.
type problem struct {
	Check  string `json:"check"`
	Reason string `json:"reason"`
	Fix    string `json:"fix"`
}

func parseProblems(t *testing.T, output string) []problem {
	t.Helper()
	var found struct {
		Problems []problem `json:"problems"`
	}
	if err := json.Unmarshal([]byte(output), &found); err != nil {
		t.Fatalf("nori doctor printed %q: %v", output, err)
	}
	return found.Problems
}

func TestDoctorAcceptsAClockThatTheMachineDoesNotSynchronizeItself(t *testing.T) {
	t.Parallel()
	s := readySystem()
	s.programs["timedatectl"] = "CanNTP=no\nNTP=no\nNTPSynchronized=yes" // the host of a container does it
	if r := newComputer(t).doctor(s); r.exitCode != 0 {
		t.Errorf("exited with %d: %s%s", r.exitCode, r.stdout, r.stderr)
	}
}

func TestDoctorListsProblemsInTheOrderToSolveThem(t *testing.T) {
	t.Parallel()
	s := readySystem()
	delete(s.programs, "podman")
	s.programs["timedatectl"] = "CanNTP=yes\nNTP=no\nNTPSynchronized=no" // installing Podman needs a clock that is right
	s.firstPort = "1024"
	s.inMemory = true
	r := newComputer(t).doctor(s)

	rest := r.stdout
	for _, fix := range []string{
		"sudo timedatectl set-ntp true\n", "sudo apt-get update && ", "sudo mkdir -p /etc/sysctl.d && ",
		"sudo mkdir -p /etc/systemd/journald.conf.d && ",
	} {
		_, after, found := strings.Cut(rest, "\n  "+fix)
		if !found {
			t.Fatalf("want %q after the problems to solve before it:\n%s", fix, r.stdout)
		}
		rest = after
	}
	if !strings.HasPrefix(r.stderr, "Error: ") {
		t.Errorf("printed %q, want an error", r.stderr)
	}
}

func TestDoctorRefusesToRunAsRoot(t *testing.T) {
	t.Parallel()
	needNamespaces(t)
	nori := newComputer(t).command(t.Context(), "doctor")
	cmd := exec.Command("unshare", append([]string{"--map-root-user"}, nori.Args...)...)
	cmd.Env = nori.Env
	output, err := cmd.CombinedOutput()
	if err == nil {
		t.Error("exited with 0")
	}
	if !strings.Contains(string(output), "sudo -iu nori nori doctor") {
		t.Errorf("printed %q, want the command that runs it as nori", output)
	}
}

func TestDoctorCountsEveryRangeOfTheUser(t *testing.T) {
	t.Parallel()
	for name, ranges := range map[string]string{
		"with a range added to the default one": "nori:100000:65536\nnori:200000:16711680\n",
		"with the ID of the user as the name":   "4242:100000:16777216\n",
		"with comments and empty lines":         "# ranges\n\nnori:100000:16777216\n",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := readySystem()
			s.files["/etc/subuid"], s.files["/etc/subgid"] = ranges, ranges
			if r := newComputer(t).doctor(s); r.exitCode != 0 {
				t.Errorf("exited with %d: %s%s", r.exitCode, r.stdout, r.stderr)
			}
		})
	}
}

func TestDoctorGivesTheCommandsOfTheSystem(t *testing.T) {
	t.Parallel()
	const (
		debianPodman = "sudo apt-get update && sudo apt-get --option DPkg::Lock::Timeout=300 install --yes podman uidmap passt dbus-user-session"
		debianClock  = "sudo apt-get update && sudo apt-get --option DPkg::Lock::Timeout=300 install --yes systemd-timesyncd"
		fedoraPodman = "sudo dnf install --assumeyes podman shadow-utils passt"
		fedoraClock  = "sudo dnf install --assumeyes chrony && sudo systemctl enable --now chronyd"
		susePodman   = "sudo ZYPP_LOCK_TIMEOUT=300 zypper --non-interactive install podman shadow passt"
		suseClock    = "sudo ZYPP_LOCK_TIMEOUT=300 zypper --non-interactive install chrony && sudo systemctl enable --now chronyd"
		archPodman   = "sudo pacman -Syu --needed podman shadow passt"
		archClock    = "sudo systemctl enable --now systemd-timesyncd"
		otherPodman  = "Install Podman 5.4 or later, newuidmap, newgidmap and passt with the package manager of this system"
		otherClock   = "Install chrony, or another program that synchronizes the clock, with the package manager of this system"
	)
	for name, test := range map[string]struct{ release, podman, clock string }{
		"Ubuntu":                      {"ID=ubuntu\nID_LIKE=debian\n", debianPodman, debianClock},
		"Linux Mint":                  {"ID=linuxmint\nID_LIKE=\"ubuntu debian\"\n", debianPodman, debianClock},
		"Fedora":                      {"NAME=\"Fedora Linux\"\nID=fedora\n", fedoraPodman, fedoraClock},
		"AlmaLinux":                   {"ID=\"almalinux\"\nID_LIKE=\"rhel centos fedora\"\n", fedoraPodman, fedoraClock},
		"openSUSE Leap":               {"ID=\"opensuse-leap\"\nID_LIKE=\"suse opensuse\"\n", susePodman, suseClock},
		"Arch Linux":                  {"ID=arch\n", archPodman, archClock},
		"Manjaro":                     {"ID=manjaro\nID_LIKE='arch'\n", archPodman, archClock},
		"one without a name":          {"", otherPodman, otherClock},
		"one that Nori does not know": {"ID=nixos\nID_LIKE=\"\"\n", otherPodman, otherClock},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := readySystem()
			s.files["/etc/os-release"] = test.release
			s.programs["timedatectl"] = "CanNTP=no\nNTP=no\nNTPSynchronized=no"
			delete(s.programs, "podman")
			fixes := map[string]string{}
			for _, p := range parseProblems(t, newComputer(t).doctor(s, "--json").stdout) {
				fixes[p.Check] = p.Fix
			}
			if fixes["podman"] != test.podman {
				t.Errorf("the fix for Podman is\n%s\nwant\n%s", fixes["podman"], test.podman)
			}
			if fixes["clock"] != test.clock {
				t.Errorf("the fix for the clock is\n%s\nwant\n%s", fixes["clock"], test.clock)
			}
		})
	}
}

func TestDoctorSaysHowToGetANewerPodman(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct{ release, fix string }{
		// Installing it again does not update it there.
		"on Fedora": {"ID=fedora\n", "sudo dnf upgrade --assumeyes podman"},
		"on a system that Nori does not know": {
			"ID=nixos\n", "Install Podman 5.4 or later, newuidmap, newgidmap and passt with the package manager of this system",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := readySystem()
			s.files["/etc/os-release"] = test.release
			s.programs["podman"] = "podman version 4.9.4"
			problems := parseProblems(t, newComputer(t).doctor(s, "--json").stdout)
			if len(problems) != 1 {
				t.Fatalf("found %d problems, want 1: %+v", len(problems), problems)
			}
			if problems[0].Fix != test.fix {
				t.Errorf("the fix is %q, want %q", problems[0].Fix, test.fix)
			}
		})
	}
}

func TestDoctorSaysHowToGetANewerSystemd(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct{ release, fix string }{
		"on Fedora":     {"ID=fedora\n", "sudo dnf upgrade --assumeyes systemd"},
		"on openSUSE":   {"ID=opensuse-leap\nID_LIKE=suse\n", "sudo ZYPP_LOCK_TIMEOUT=300 zypper --non-interactive install systemd"},
		"on Arch Linux": {"ID=arch\n", "sudo pacman -Syu --needed systemd"},
		"on a system that Nori does not know": {
			"ID=nixos\n", "Update systemd to 254 or later with the package manager of this system",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := readySystem()
			s.files["/etc/os-release"] = test.release
			s.programs["systemctl"] = "systemd 253 (253.17)"
			problems := parseProblems(t, newComputer(t).doctor(s, "--json").stdout)
			if len(problems) != 1 {
				t.Fatalf("found %d problems, want 1: %+v", len(problems), problems)
			}
			if problems[0].Fix != test.fix {
				t.Errorf("the fix is %q, want %q", problems[0].Fix, test.fix)
			}
		})
	}
}

func TestDoctorStartsTheMessageBusThatOtherSystemsAlreadyHave(t *testing.T) {
	t.Parallel()
	s := readySystem()
	s.files["/etc/os-release"] = "ID=fedora\n"
	delete(s.files, "/run/user/4242/bus")
	problems := parseProblems(t, newComputer(t).doctor(s, "--json").stdout)
	if len(problems) != 1 {
		t.Fatalf("found %d problems, want 1: %+v", len(problems), problems)
	}
	want := "sudo -u nori XDG_RUNTIME_DIR=/run/user/4242 systemctl --user daemon-reload" +
		" && sudo -u nori XDG_RUNTIME_DIR=/run/user/4242 systemctl --user start dbus.socket"
	if problems[0].Fix != want {
		t.Errorf("the fix is\n%s\nwant\n%s", problems[0].Fix, want)
	}
}

func TestDoctorExplainsWhatIsMissingAndHowToFixIt(t *testing.T) {
	t.Parallel()
	const (
		installPodman = "sudo apt-get update && sudo apt-get --option DPkg::Lock::Timeout=300 install --yes podman uidmap passt dbus-user-session"
		migrate       = " && sudo -iu nori podman system migrate"
	)
	for name, test := range map[string]struct {
		change      func(*system)
		check       string
		reason, fix string // reason is only a part of it
	}{
		"Podman is not installed": {
			change: func(s *system) { delete(s.programs, "podman") },
			check:  "podman", reason: "not installed", fix: installPodman,
		},
		"Podman is too old": {
			change: func(s *system) { s.programs["podman"] = "podman version 4.9.3" },
			check:  "podman",
			reason: "Podman 4.9.3 is too old: Nori needs 5.4 or later. If updating it does not bring one, this system needs a newer release",
			fix:    installPodman,
		},
		"Podman cannot use the user IDs": {
			change: func(s *system) { delete(s.programs, "newuidmap") },
			check:  "podman", reason: "newuidmap", fix: installPodman,
		},
		"systemd is too old": { // with a Podman that Nori works with, as in AlmaLinux 9
			change: func(s *system) { s.programs["systemctl"] = "systemd 252 (252-55.el9)\n+PAM +AUDIT +SELINUX" },
			check:  "systemd",
			reason: "systemd 252 is too old: Nori needs 254 or later, to start an app that fails again less and less often. " +
				"If updating it does not bring one, this system needs a newer release",
			fix: "sudo apt-get update && sudo apt-get --option DPkg::Lock::Timeout=300 install --yes systemd",
		},
		"systemd is not installed": {
			change: func(s *system) { delete(s.programs, "systemctl") },
			check:  "systemd", reason: "systemd, which runs the apps, is not installed",
			fix: "sudo apt-get update && sudo apt-get --option DPkg::Lock::Timeout=300 install --yes systemd",
		},
		"systemd does not say its version": {
			change: func(s *system) { s.programs["systemctl"] = "something else" },
			check:  "systemd", reason: "is not a version", fix: "sudo apt-get update && sudo apt-get --option DPkg::Lock::Timeout=300 install --yes systemd",
		},
		"the user has the range of IDs that systems give by default": {
			change: func(s *system) {
				s.files["/etc/subuid"] = "ubuntu:100000:65536\nnori:165536:65536\n"
				s.files["/etc/subgid"] = "ubuntu:100000:65536\nnori:165536:65536\n"
			},
			check: "user-ids", reason: "nori has 65536 user IDs and 65536 group IDs, and Nori needs 16777216 of each",
			fix: "sudo usermod --add-subuids 231072-17008287 --add-subgids 231072-17008287 nori" + migrate,
		},
		"the user has a range of only one ID": {
			change: func(s *system) { s.files["/etc/subuid"], s.files["/etc/subgid"] = "nori:100000:1\n", "nori:100000:1\n" },
			check:  "user-ids", reason: "nori has 1 user ID and 1 group ID, and Nori needs",
			fix: "sudo usermod --add-subuids 100001-16877216 --add-subgids 100001-16877216 nori" + migrate,
		},
		"the user has no range of IDs": {
			change: func(s *system) { s.files["/etc/subuid"], s.files["/etc/subgid"] = "", "" },
			check:  "user-ids", reason: "nori has 0 user IDs",
			fix: "sudo usermod --add-subuids 100000-16877215 --add-subgids 100000-16877215 nori" + migrate,
		},
		"a file of ranges does not exist": { // usermod would refuse to create it
			change: func(s *system) { delete(s.files, "/etc/subgid") },
			check:  "user-ids", reason: "/etc/subgid",
			fix: "sudo touch /etc/subuid /etc/subgid && sudo chmod a+r /etc/subuid /etc/subgid",
		},
		"only the range of group IDs is short": {
			change: func(s *system) { s.files["/etc/subgid"] = "nori:100000:16777215\n" },
			check:  "user-ids", reason: "16777215 group IDs",
			fix: "sudo usermod --add-subgids 16877216-33654431 nori" + migrate,
		},
		"the first range of IDs that is free is between two others": {
			change: func(s *system) {
				s.files["/etc/subuid"] = "lxd:4000000000:200000000\nother:100000:1\n"
				s.files["/etc/subgid"] = "lxd:4000000000:200000000\nother:150000:65536\n"
			},
			check: "user-ids", reason: "nori has 0 user IDs",
			fix: "sudo usermod --add-subuids 215536-16992751 --add-subgids 215536-16992751 nori" + migrate,
		},
		"ports below 1024 need root": {
			change: func(s *system) { s.firstPort = "1024" },
			check:  "first-port", reason: "1024",
			fix: "sudo mkdir -p /etc/sysctl.d && echo net.ipv4.ip_unprivileged_port_start=80 | sudo tee /etc/sysctl.d/90-nori.conf && sudo sysctl --load /etc/sysctl.d/90-nori.conf",
		},
		"services need a login": {
			change: func(s *system) { delete(s.files, "/var/lib/systemd/linger/nori") },
			check:  "lingering", reason: "log", fix: "sudo loginctl enable-linger nori",
		},
		"systemd does not run for the user": {
			change: func(s *system) { delete(s.files, controllers) },
			check:  "resource-limits", reason: "systemd is not running for nori", fix: "sudo systemctl start user@4242.service",
		},
		"the user cannot limit memory": {
			change: func(s *system) { s.files[controllers] = "cpu pids\n" },
			check:  "resource-limits",
			reason: "nori cannot limit what an app uses of: memory. The command lets every user of the machine do it, " +
				"and restarts the services of nori, which stops its containers",
			fix: "sudo mkdir -p /etc/systemd/system/user@.service.d" +
				` && printf '[Service]\nDelegate=cpu memory pids\n' | sudo tee /etc/systemd/system/user@.service.d/90-nori.conf` +
				" && sudo systemctl daemon-reload && sudo -iu nori podman system migrate && sudo systemctl restart user@4242.service",
		},
		"Podman cannot ask systemd for limits": {
			change: func(s *system) { delete(s.files, "/run/user/4242/bus") },
			check:  "resource-limits", reason: "ignores",
			fix: "sudo apt-get --option DPkg::Lock::Timeout=300 install --yes dbus-user-session" +
				" && sudo -u nori XDG_RUNTIME_DIR=/run/user/4242 systemctl --user daemon-reload" +
				" && sudo -u nori XDG_RUNTIME_DIR=/run/user/4242 systemctl --user start dbus.socket",
		},
		"no program keeps the clock right": {
			change: func(s *system) { s.programs["timedatectl"] = "CanNTP=no\nNTP=no\nNTPSynchronized=no" },
			check:  "clock", reason: "no program", fix: "sudo apt-get update && sudo apt-get --option DPkg::Lock::Timeout=300 install --yes systemd-timesyncd",
		},
		"nothing sets the clock": {
			change: func(s *system) { s.programs["timedatectl"] = "CanNTP=yes\nNTP=no\nNTPSynchronized=no" },
			check:  "clock", reason: "turned off", fix: "sudo timedatectl set-ntp true",
		},
		"the clock is not right yet": {
			change: func(s *system) { s.programs["timedatectl"] = "CanNTP=yes\nNTP=yes\nNTPSynchronized=no" },
			check:  "clock", reason: "UDP port 123", fix: "sudo timedatectl set-ntp false && sudo timedatectl set-ntp true",
		},
		"the journal is only in memory": {
			change: func(s *system) { s.inMemory = true },
			check:  "journal", reason: "nori cannot read what it writes in the journal, so nobody could read the logs of the apps",
			fix: "sudo mkdir -p /etc/systemd/journald.conf.d" +
				` && printf '[Journal]\nStorage=persistent\nSplitMode=uid\n' | sudo tee /etc/systemd/journald.conf.d/90-nori.conf` +
				" && sudo systemctl restart systemd-journald && sudo journalctl --flush",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := readySystem()
			test.change(&s)
			r := newComputer(t).doctor(s, "--json")
			if r.exitCode != 6 {
				t.Errorf("exited with %d, want 6: %s", r.exitCode, r.stderr)
			}
			problems := parseProblems(t, r.stdout)
			if len(problems) != 1 {
				t.Fatalf("found %d problems, want 1: %+v", len(problems), problems)
			}
			if problems[0].Check != test.check {
				t.Errorf("the problem is in %s, want %s", problems[0].Check, test.check)
			}
			if !strings.Contains(problems[0].Reason, test.reason) {
				t.Errorf("the reason is %q, want it to mention %q", problems[0].Reason, test.reason)
			}
			if problems[0].Fix != test.fix {
				t.Errorf("the fix is\n%s\nwant\n%s", problems[0].Fix, test.fix)
			}
		})
	}
}
