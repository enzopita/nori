package main

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// problems returns the problems that nori doctor finds, for a user.
func (m *machine) problems(t *testing.T, user string) []problem {
	t.Helper()
	r := m.run(t, "sudo -iu "+user+" nori doctor --json")
	var found struct {
		Problems []problem `json:"problems"`
	}
	if err := json.Unmarshal([]byte(r.stdout), &found); err != nil {
		t.Fatalf("nori doctor printed %q: %v\n%s", r.stdout, err, r.stderr)
	}
	return found.Problems
}

type problem struct {
	Check  string `json:"check"`
	Reason string `json:"reason"`
	Fix    string `json:"fix"`
}

func checks(problems []problem) []string {
	var names []string
	for _, p := range problems {
		names = append(names, p.Check)
	}
	return names
}

// This is the first test, because it needs machines that nobody prepared.
func TestAFreshMachineIsReadyAfterTheScript(t *testing.T) {
	// The first ones that no user of the system has.
	freeIDs := map[string]string{"debian": "165536-16942751", "fedora": "589824-17367039", "ubuntu": "165536-16942751"}
	onEach(t, func(t *testing.T, m *machine) {
		if m.system == "fedora" {
			m.must(t, removePodman[m.system]) // its image comes with Podman
			m.must(t, limitOnlyProcesses)     // as openSUSE does for a new user
		}
		m.run(t, "sudo -iu ubuntu true") // creates the files of a first login
		t.Run("nori doctor finds what is missing", func(t *testing.T) {
			found := checks(m.problems(t, "ubuntu"))
			for _, want := range []string{"podman", "user-ids", "first-port", "lingering"} {
				if !slices.Contains(found, want) {
					t.Errorf("found problems in %v, want %s as well", found, want)
				}
			}
		})
		t.Run("the script changes nothing on a system that it does not know", func(t *testing.T) {
			before := m.state(t)
			r := m.run(t, `printf 'PRETTY_NAME="NixOS 26.05"\nID=nixos\n' >/tmp/other && sudo unshare --mount sh -c `+
				`'mount --bind /tmp/other /etc/os-release && sh prepare-machine.sh --yes'`)
			if r.exitCode == 0 {
				t.Error("exited with 0")
			}
			if !strings.Contains(r.stderr, "NixOS 26.05") {
				t.Errorf("printed %q, want it to name the system", r.stderr)
			}
			m.wantSameState(t, before)
		})
		m.settle(t)
		t.Run("the script does not ask to change a system whose Podman is too old", func(t *testing.T) {
			before := m.state(t)
			// These answer what the ones of a system with Podman 4.9.3 do, in the
			// language of the person.
			m.must(t, `mkdir -p /tmp/old && cd /tmp/old && cat >apt-cache <<'EOF' && printf '#!/bin/sh\necho 4.9.3\n' >dnf && chmod +x apt-cache dnf
#!/bin/sh
case ${LC_ALL:-$LANG} in
C*) echo '  Candidate: 4.9.3+ds1-1ubuntu0.2' ;;
*) echo '  Candidato: 4.9.3+ds1-1ubuntu0.2' ;;
esac
EOF`)
			r := m.runWith(t, `sudo env PATH="/tmp/old:$PATH" LANG=pt_BR.UTF-8 sh prepare-machine.sh`, nil, strings.NewReader("n\n"))
			if r.exitCode == 0 {
				t.Error("exited with 0")
			}
			if !strings.Contains(r.stdout, "Nothing was changed: this system offers Podman 4.9.3") {
				t.Errorf("printed %q, want it to say why it stopped", r.stdout)
			}
			if strings.Contains(r.stdout, "Continue?") {
				t.Errorf("printed %q, want it to stop before it asks", r.stdout)
			}
			m.wantSameState(t, before)
		})
		t.Run("the script changes nothing before an answer", func(t *testing.T) {
			before := m.state(t)
			r := m.runWith(t, "sudo sh prepare-machine.sh", nil, strings.NewReader("n\n"))
			if r.exitCode == 0 {
				t.Error("exited with 0")
			}
			for _, change := range []string{"Install podman", "Create the user nori", "IDs " + freeIDs[m.system], "ports from 80", "nobody is logged in"} {
				if !strings.Contains(r.stdout, change) {
					t.Errorf("did not say %q:\n%s", change, r.stdout)
				}
			}
			m.wantSameState(t, before)
		})
		t.Run("nori doctor finds no problem after the script", func(t *testing.T) {
			if r := m.runWith(t, "sudo sh prepare-machine.sh", nil, strings.NewReader("y\n")); r.exitCode != 0 {
				t.Fatalf("the script exited with %d\n%s", r.exitCode, r.stdout)
			}
			if r := m.nori(t, "doctor"); r.exitCode != 0 {
				t.Errorf("exited with %d: %s%s", r.exitCode, r.stdout, r.stderr)
			}
		})
		t.Run("the script changes nothing the second time", func(t *testing.T) {
			before := m.state(t)
			if r := m.prepare(t); !strings.Contains(r.stdout, "Nothing was changed") {
				t.Errorf("printed %q, want it to say that nothing was changed", r.stdout)
			}
			m.wantSameState(t, before)
		})
		t.Run("nori doctor changes nothing", func(t *testing.T) {
			before := m.state(t)
			m.nori(t, "doctor")
			m.wantSameState(t, before)
		})
		t.Run("nori doctor finds no problem after the machine starts again", func(t *testing.T) {
			m.restart(t)
			waitUntil(t, "the machine is ready", func() bool { return m.nori(t, "doctor").exitCode == 0 })
		})
	})
}

// settle waits until the clock of a new machine is right, and until the jobs that
// the jump of the clock starts have ended. They change the machine: on Debian,
// the one of apt-listchanges removes its own timer.
func (m *machine) settle(t *testing.T) {
	t.Helper()
	waitUntil(t, "the clock is right", func() bool {
		return strings.Contains(m.must(t, "timedatectl show --property=NTPSynchronized"), "yes")
	})
	waitUntil(t, "no job runs", func() bool {
		return m.must(t, "systemctl list-units --type=service --state=activating --plain --no-legend") == ""
	})
}

// createImage makes a small image for the user nori, called probe, which can
// only run cat. It needs no registry.
func (m *machine) createImage(t *testing.T) {
	t.Helper()
	m.must(t, `tar --create --dereference --absolute-names /usr/bin/cat $(ldd /usr/bin/cat | grep -o '/[^ ]*') |
sudo -iu nori podman import --quiet - probe`)
}

func TestAPreparedMachineRunsWhatNoriNeeds(t *testing.T) {
	onEach(t, func(t *testing.T, m *machine) {
		m.prepare(t)
		m.createImage(t)
		// The last of the IDs that nori has, a port below 1024, and limits.
		got := m.must(t, "sudo -iu nori podman run --rm --user 16777216:16777216 --publish 80:80"+
			" --memory 64m --cpus 0.5 --pids-limit 20 probe"+
			" cat /sys/fs/cgroup/memory.max /sys/fs/cgroup/cpu.max /sys/fs/cgroup/pids.max")
		if want := "67108864\n50000 100000\n20\n"; got != want {
			t.Errorf("the limits of the container are %q, want %q", got, want)
		}
	})
}

// The sudo of AlmaLinux, and of the other systems of Red Hat, looks for programs
// only in these directories, and /usr/local/bin is not one of them.
const redHatPath = "/sbin:/bin:/usr/sbin:/usr/bin"

func TestNoriIsFoundWithTheSudoOfRedHat(t *testing.T) {
	onEach(t, func(t *testing.T, m *machine) {
		m.prepare(t)
		m.must(t, `echo 'Defaults secure_path="`+redHatPath+`"' | sudo tee /etc/sudoers.d/red-hat`)
		r := m.nori(t, "doctor") // as the script and the guide say
		m.must(t, "sudo rm /etc/sudoers.d/red-hat")
		if r.exitCode != 0 {
			t.Errorf("exited with %d: %s%s", r.exitCode, r.stdout, r.stderr)
		}
	})
}

// shortenIDs leaves nori with as many IDs as systems give by default, as if
// someone had created it before the script.
const shortenIDs = `sudo sed -i -E 's/^(nori:[0-9]+):.*/\1:65536/' /etc/subuid /etc/subgid && sudo -iu nori podman system migrate`

// clockServices are what sets the clock of each system.
var clockServices = map[string]string{"debian": "systemd-timesyncd", "fedora": "chronyd", "ubuntu": "chrony"}

// The clock of a machine that has just started can be hours behind, and then the
// system takes its packages for not valid yet.
func TestTheScriptWaitsForTheClockBeforeItLooksForPodman(t *testing.T) {
	onEach(t, func(t *testing.T, m *machine) {
		m.prepare(t)
		service := clockServices[m.system]
		slow := "/run/systemd/system/" + service + ".service.d"
		m.must(t, "sudo mkdir -p "+slow+` && printf '[Service]\nExecStartPre=/bin/sleep 5\n' | sudo tee `+slow+`/slow.conf
sudo systemctl daemon-reload
mkdir -p /tmp/outdated && printf '#!/bin/sh\necho podman version 4.9.3\n' >/tmp/outdated/podman && chmod +x /tmp/outdated/podman
sudo systemctl stop `+service+` && sudo date --set '1 hour ago' && sudo systemctl --no-block start `+service)
		defer m.must(t, "sudo rm -r "+slow+" && sudo systemctl daemon-reload")

		said := m.runWith(t, `sudo env PATH="/tmp/outdated:$PATH" sh prepare-machine.sh`, nil, strings.NewReader("n\n")).stdout
		_, after, waited := strings.Cut(said, "Waiting for the clock")
		if !waited {
			t.Fatalf("did not wait for the clock:\n%s", said)
		}
		if !strings.Contains(after, "Asking this system") {
			t.Errorf("did not wait before it asked the system:\n%s", said)
		}
		if !strings.Contains(after, "Continue?") {
			t.Errorf("did not go on after it waited:\n%s", said)
		}
	})
}

// A network can block the servers that tell the time.
func TestTheScriptGivesUpOnlyOnceOnAClockThatNothingSets(t *testing.T) {
	onEach(t, func(t *testing.T, m *machine) {
		m.prepare(t)
		// With these, the clock is never synchronized, a second takes no time, and
		// there is something to do that needs a right clock.
		m.must(t, `mkdir -p /tmp/unset && cd /tmp/unset && cat >timedatectl <<'EOF' && cat >sleep <<'EOF' && printf '#!/bin/sh\necho podman version 4.9.3\n' >podman && chmod +x *
#!/bin/sh
case $* in *NTPSynchronized*) echo no ;; *) echo yes ;; esac
EOF
#!/bin/sh
[ "$1" = 1 ] || exec /usr/bin/sleep "$@"
EOF`)
		r := m.run(t, `sudo env PATH="/tmp/unset:$PATH" sh prepare-machine.sh --yes`)
		if r.exitCode != 0 {
			t.Errorf("exited with %d, want it to go on", r.exitCode)
		}
		if !strings.Contains(r.stdout, "This machine is prepared") {
			t.Errorf("printed %q, want it to prepare the machine", r.stdout)
		}
		if gaveUp := strings.Count(r.stderr, "still not synchronized"); gaveUp != 1 {
			t.Errorf("gave up %d times, want 1:\n%s", gaveUp, r.stderr)
		}
	})
}

func TestTheScriptStopsWhenNewIDsCouldBreakWhatNoriHas(t *testing.T) {
	onEach(t, func(t *testing.T, m *machine) {
		m.prepare(t)
		m.must(t, "sudo -iu nori podman rmi --all --force")
		m.must(t, shortenIDs)
		for has, create := range map[string]string{
			"volume":    "sudo -iu nori podman volume create kept",
			"container": "sudo -iu nori mkdir -p files && sudo -iu nori podman create --name kept --rootfs files cat", // without an image
			"image":     "tar --create --files-from /dev/null | sudo -iu nori podman import --quiet - kept",
		} {
			t.Run("nori has only one "+has, func(t *testing.T) {
				m.must(t, create)
				before := m.state(t)
				r := m.run(t, "sudo sh prepare-machine.sh --yes")
				if r.exitCode == 0 {
					t.Error("exited with 0")
				}
				if !strings.Contains(r.stderr, "Nothing was changed: nori has containers, volumes or images") {
					t.Errorf("printed %q, want it to say why it stopped", r.stderr)
				}
				m.wantSameState(t, before)
				m.must(t, "sudo -iu nori podman "+has+" rm kept")
			})
		}
	})
}

func TestTheScriptStopsWhenPodmanCannotTellWhatNoriHas(t *testing.T) {
	onEach(t, func(t *testing.T, m *machine) {
		m.prepare(t)
		m.must(t, "sudo -iu nori podman rmi --all --force")
		m.must(t, shortenIDs)
		m.must(t, "echo invalid | sudo -iu nori sh -c 'mkdir -p .config/containers && cat >.config/containers/storage.conf'")
		before := m.state(t)
		r := m.run(t, "sudo sh prepare-machine.sh --yes")
		if r.exitCode == 0 {
			t.Error("exited with 0")
		}
		if !strings.Contains(r.stderr, "or Podman cannot tell") {
			t.Errorf("printed %q, want it to say why it stopped", r.stderr)
		}
		m.wantSameState(t, before)
		m.must(t, "sudo -iu nori rm .config/containers/storage.conf")
	})
}

// removePodman are the commands that remove Podman from each system.
var removePodman = map[string]string{
	"debian": "sudo apt-get remove --yes podman",
	"fedora": "sudo dnf remove --assumeyes podman",
	"ubuntu": "sudo apt-get remove --yes podman",
}

// asNori starts a command that talks to the systemd of the user nori.
const asNori = "sudo -u nori XDG_RUNTIME_DIR=/run/user/$(id -u nori) "

// delegateSettings has what systemd lets the users of the system limit.
const delegateSettings = "/etc/systemd/system/user@.service.d"

// limitOnlyProcesses keeps every user from limiting the CPU and the memory.
const limitOnlyProcesses = "sudo mkdir -p " + delegateSettings + " && sudo rm -f " + delegateSettings + "/* && " +
	`printf '[Service]\nDelegate=\nDelegate=pids\n' | sudo tee ` + delegateSettings + "/00-less.conf && sudo systemctl daemon-reload"

// journalSettings says what the system does with its journal.
const journalSettings = "/etc/systemd/journald.conf.d"

// keepJournalInMemory leaves the journal where only administrators can read it.
const keepJournalInMemory = "sudo mkdir -p " + journalSettings + " && sudo rm -f " + journalSettings + "/90-nori.conf && " +
	`printf '[Journal]\nStorage=volatile\n' | sudo tee ` + journalSettings + "/00-memory.conf && sudo systemctl restart systemd-journald"

func TestTheFixesAndTheScriptRepairAMachine(t *testing.T) {
	onEach(t, func(t *testing.T, m *machine) {
		m.prepare(t)
		m.must(t, "sudo -iu nori podman rmi --all --force") // the script gives no new IDs to who has images
		for _, test := range []struct{ name, spoil, check string }{
			{"the clock is wrong", "sudo timedatectl set-ntp false && sudo date --set '1 hour ago'", "clock"},
			{"Podman is not installed", removePodman[m.system], "podman"},
			{"nori has too few IDs", shortenIDs, "user-ids"},
			{"ports below 1024 need root", "sudo rm -rf /etc/sysctl.d && sudo sysctl -w net.ipv4.ip_unprivileged_port_start=1024", "first-port"},
			{"services need a login", "sudo loginctl disable-linger nori", "lingering"},
			{"systemd does not run for nori", "sudo systemctl stop user@$(id -u nori)", "resource-limits"},
			{
				"nori can only limit processes", limitOnlyProcesses + " && sudo systemctl restart user@$(id -u nori)", "resource-limits",
			},
			{
				"Podman cannot ask for limits", asNori + "systemctl --user stop dbus.socket" +
					" && sudo rm -f /run/user/$(id -u nori)/bus", "resource-limits",
			},
			{"the journal is only in memory", keepJournalInMemory, "journal"},
		} {
			for by, repair := range map[string]func(*testing.T, []problem){
				"the fixes of nori doctor": func(t *testing.T, problems []problem) {
					t.Helper()
					for _, p := range problems {
						m.must(t, p.Fix)
					}
				},
				"the script": func(t *testing.T, _ []problem) {
					t.Helper()
					m.prepare(t)
				},
			} {
				t.Run(test.name+", solved by "+by, func(t *testing.T) {
					// systemd refuses to start a service so many times in a row.
					m.must(t, "sudo systemctl reset-failed user@$(id -u nori)")
					m.must(t, test.spoil)
					problems := m.problems(t, "nori")
					if found := checks(problems); !slices.Contains(found, test.check) {
						t.Fatalf("nori doctor found problems in %v, want %s", found, test.check)
					}
					repair(t, problems)
					waitUntil(t, "nori doctor finds no problem", func() bool { return m.nori(t, "doctor").exitCode == 0 })
				})
			}
		}
		m.must(t, "sudo rm -r "+delegateSettings+" && sudo systemctl daemon-reload")
		m.must(t, "sudo rm -r "+journalSettings+" && sudo systemctl restart systemd-journald")
	})
}

func TestTheFixForTheIDsKeepsContainers(t *testing.T) {
	onEach(t, func(t *testing.T, m *machine) {
		m.prepare(t)
		m.must(t, shortenIDs)
		m.createImage(t)
		// The files of the volume belong to one of the IDs that nori has.
		m.must(t, "sudo -iu nori podman volume create kept")
		m.must(t, "sudo -iu nori podman unshare sh -c 'cd ~/.local/share/containers/storage/volumes/kept/_data && echo hello >file && chown 65536:65536 file && chmod 600 file'")
		m.must(t, "sudo -iu nori podman create --name kept --user 65536:65536 --volume kept:/kept probe cat /kept/file")

		for _, p := range m.problems(t, "nori") {
			m.must(t, p.Fix)
		}
		if got := m.must(t, "sudo -iu nori podman start --attach kept"); got != "hello\n" {
			t.Errorf("the container printed %q, want what it had in its volume", got)
		}
		m.must(t, "sudo -iu nori podman rm kept && sudo -iu nori podman volume rm kept")
	})
}

var (
	givenByTheScript = regexp.MustCompile(`Give nori the (user|group|user and group) IDs (\d+-\d+)`)
	givenByTheDoctor = regexp.MustCompile(`--add-sub([ug])ids (\d+-\d+)`)
)

func TestTheScriptAndNoriDoctorGiveTheSameIDs(t *testing.T) {
	onEach(t, func(t *testing.T, m *machine) {
		m.prepare(t)
		m.must(t, "sudo -iu nori podman rmi --all --force")
		m.must(t, "sudo cp /etc/subuid /etc/subgid /root")
		for name, test := range map[string]struct{ spoil, short string }{
			"when both ranges are short":        {shortenIDs, "user and group"},
			"when only the user IDs are short":  {"sudo sed -i -E 's/^(nori:[0-9]+):.*/\\1:65536/' /etc/subuid", "user"},
			"when only the group IDs are short": {"sudo sed -i -E 's/^(nori:[0-9]+):.*/\\1:65536/' /etc/subgid", "group"},
			"when nori has none":                {"sudo sed -i /^nori/d /etc/subuid /etc/subgid", "user and group"},
			"when others have some after a gap": {"sudo sed -i /^nori/d /etc/subuid /etc/subgid && echo other:20000000:65536 | sudo tee -a /etc/subuid", "user and group"},
			"when others have some in a gap":    {"sudo sed -i /^nori/d /etc/subuid /etc/subgid && echo other:5000000:65536 | sudo tee -a /etc/subgid", "user and group"},
			"when others have some in no order": {"sudo sed -i /^nori/d /etc/subuid /etc/subgid && printf 'b:9000000:65536\\na:700000:65536\\n' | sudo tee -a /etc/subuid", "user and group"},
		} {
			t.Run(name, func(t *testing.T) {
				m.must(t, test.spoil)
				var fix string
				for _, p := range m.problems(t, "nori") {
					if p.Check == "user-ids" {
						fix = p.Fix
					}
				}
				plan := m.runWith(t, "sudo sh prepare-machine.sh", nil, strings.NewReader("n\n")).stdout
				m.must(t, "sudo cp /root/subuid /root/subgid /etc")

				script := givenByTheScript.FindStringSubmatch(plan)
				if script == nil {
					t.Fatalf("the script gives no IDs:\n%s", plan)
				}
				if script[1] != test.short {
					t.Errorf("the script gives %s IDs, want %s", script[1], test.short)
				}
				doctor := givenByTheDoctor.FindAllStringSubmatch(fix, -1)
				if want := strings.Count(test.short, " and ") + 1; len(doctor) != want {
					t.Fatalf("nori doctor gives %d ranges, want %d: %s", len(doctor), want, fix)
				}
				for _, given := range doctor {
					if given[2] != script[2] {
						t.Errorf("nori doctor gives the IDs %s, and the script %s", given[2], script[2])
					}
				}
			})
		}
	})
}

func TestLettingNoriLimitAppsStopsItsContainers(t *testing.T) {
	onEach(t, func(t *testing.T, m *machine) {
		m.prepare(t)
		m.createImage(t)
		// This fails if Podman does not work, as when the services of its user
		// restarted under its containers.
		isRunning := func(t *testing.T) bool {
			t.Helper()
			return m.must(t, "sudo -iu nori podman inspect --format '{{.State.Status}}' web") == "running\n"
		}
		for by, repair := range map[string]func(*testing.T) string{
			"the fix of nori doctor": func(t *testing.T) string {
				t.Helper()
				problems := m.problems(t, "nori")
				if len(problems) != 1 {
					t.Fatalf("nori doctor found %d problems, want 1: %+v", len(problems), problems)
				}
				m.must(t, problems[0].Fix)
				return problems[0].Reason
			},
			"the script": func(t *testing.T) string {
				t.Helper()
				plan := m.runWith(t, "sudo sh prepare-machine.sh", nil, strings.NewReader("n\n")).stdout
				if !isRunning(t) {
					t.Error("the container stopped before an answer")
				}
				m.prepare(t)
				return plan
			},
		} {
			t.Run("with "+by, func(t *testing.T) {
				m.must(t, "sudo systemctl reset-failed user@$(id -u nori)")
				m.must(t, limitOnlyProcesses+" && sudo systemctl restart user@$(id -u nori)")
				m.startContainer(t, "web")
				said := repair(t)
				for _, effect := range []string{"every user", "stops its containers"} {
					if !strings.Contains(said, effect) {
						t.Errorf("did not say %q:\n%s", effect, said)
					}
				}
				if isRunning(t) {
					t.Error("the container did not stop")
				}
				m.must(t, "sudo -iu nori podman rm web")
			})
		}
		m.must(t, "sudo rm -r "+delegateSettings+" && sudo systemctl daemon-reload")
	})
}
