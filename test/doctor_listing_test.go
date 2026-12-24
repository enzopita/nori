package test

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// What Podman says when it cannot list the containers, as Podman 5.4, 5.7 and 6.2 did.
const (
	saysDamaged      = "Error: database disk image is malformed"
	saysDamagedLater = "Error: retrieving all containers from state: database disk image is malformed" // once the machine started again
	saysDenied       = "Error: beginning transaction: unable to open database file: permission denied"
	saysNoFolder     = `Error: creating runtime static files directory "/srv/private/libpod": mkdir /srv/private: permission denied`
	saysBadStorage   = `Failed to obtain podman configuration: decode configuration "/home/nori/.config/containers/storage.conf": toml: line 1: expected '.' or '=', but got 'i' instead`
	saysBadContainer = `Failed to obtain podman configuration: parsing containers.conf: decode configuration "/home/nori/private.conf": toml: line 1: expected '.' or '=', but got 'i' instead`
	saysOther        = `Error: invalid internal status, try resetting the pause process with "podman system migrate"`
)

// saysNoSession is what Podman 5.4 and 5.7 say once /run/user has no folder of the user, by their code.
const saysNoSession = `Error: default OCI runtime "crun" not found: invalid argument`

// failsWith is a script of sh that fails as Podman does, with a line of error.
func failsWith(said string, exitCode int) string {
	return fmt.Sprintf("/bin/cat >&2 <<'END'\n%s\nEND\nexit %d", said, exitCode)
}

// hangs is a script of sh that never ends by itself.
const hangs = "exec /bin/sleep 600"

// What nori doctor says of each reason why Podman cannot list the containers.
var (
	damagedStore = problem{
		"podman", "Podman reports that its database is damaged (database disk image is malformed).",
		"Do not move db.sql or recreate volumes. See “If Podman reports database damage” in the Nori guide before restarting apps.",
	}
	deniedStore = problem{
		"podman", "Podman cannot access its files (permission denied).",
		"Run podman ps --all --quiet as nori to find the denied path. Check its permissions before changing anything.",
	}
	badConfiguration = problem{
		"podman", "Podman cannot read its configuration.",
		"Run podman ps --all --quiet as nori and correct the configuration it names. Then run nori doctor again.",
	}
	slowListing = problem{
		"podman", "Podman did not list containers within 10 seconds.",
		"Check storage and system load on this machine. Run podman ps --all --quiet as nori, then run nori doctor again.",
	}
	failedListing = problem{
		"podman", "Podman could not list containers.",
		"Run podman ps --all --quiet as nori to see the error. Fix the reported problem, then run nori doctor again.",
	}
)

func TestDoctorSaysWhyPodmanCannotListContainers(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		podman map[string]string
		want   problem
	}{
		"its database is damaged, and apps still run":          {map[string]string{listing: failsWith(saysDamaged, 125)}, damagedStore},
		"its database is damaged, and the machine started now": {map[string]string{listing: failsWith(saysDamagedLater, 125)}, damagedStore},
		"the user cannot read its database":                    {map[string]string{listing: failsWith(saysDenied, 125)}, deniedStore},
		"the user cannot open its folder":                      {map[string]string{listing: failsWith(saysNoFolder, 125)}, deniedStore},
		"it takes too long":                                    {map[string]string{listing: hangs}, slowListing},
		"it took too long and spoke of damage":                 {map[string]string{listing: "echo '" + saysDamaged + "' >&2\n" + hangs}, slowListing},
		"it fails in another way":                              {map[string]string{listing: failsWith(saysOther, 125)}, failedListing},
		"it fails without a word":                              {map[string]string{listing: "exit 125"}, failedListing},
		"it fails, and only its log speaks of something known": {
			map[string]string{listing: failsWith(`time="2026-12-23T14:20:35-03:00" level=warning msg="lstat /srv/private: permission denied"`+"\n"+saysOther, 125)}, failedListing,
		},
		"its configuration is not valid": {
			map[string]string{listing: failsWith(saysBadStorage, 1), "--version": failsWith(saysBadStorage, 1)}, badConfiguration,
		},
		"another file of its configuration is not valid": {
			map[string]string{listing: failsWith(saysBadContainer, 1)}, badConfiguration,
		},
		"the user cannot read its configuration": {
			map[string]string{"--version": failsWith("Failed to obtain podman configuration: open /etc/containers/storage.conf: permission denied", 1)}, deniedStore,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := readySystem()
			s.podman = test.podman
			r := newComputer(t).doctor(s, "--json")
			if r.exitCode != 6 {
				t.Errorf("exited with %d, want 6: %s", r.exitCode, r.stderr)
			}
			if found := parseProblems(t, r.stdout); !slices.Equal(found, []problem{test.want}) {
				t.Errorf("found %+v, want only %+v", found, test.want)
			}
			if want := `"code":"machine-not-ready"`; !strings.Contains(r.stderr, want) {
				t.Errorf("the error is %q, want it to have %s", r.stderr, want)
			}
		})
	}
}

func TestDoctorSaysOnlyWhyPodmanHasNoSession(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		missing []string // the files that the machine does not have
		want    problem
	}{
		"the user has one only while logged in": {
			[]string{"/var/lib/systemd/linger/nori"},
			problem{"lingering", "the services of nori only run while someone is logged in as nori", "sudo loginctl enable-linger nori"},
		},
		"the systemd of the user was stopped": {
			[]string{"/run/user/4242/bus", controllers},
			problem{"resource-limits", "systemd is not running for nori, so nothing can limit what an app uses", "sudo systemctl start user@4242.service"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := readySystem()
			s.podman[listing] = failsWith(saysNoSession, 125)
			for _, path := range test.missing {
				delete(s.files, path)
			}
			r := newComputer(t).doctor(s, "--json")
			if r.exitCode != 6 {
				t.Errorf("exited with %d, want 6: %s", r.exitCode, r.stderr)
			}
			if found := parseProblems(t, r.stdout); !slices.Equal(found, []problem{test.want}) {
				t.Errorf("found %+v, want only %+v", found, test.want)
			}
		})
	}
}

func TestDoctorReportsPodmanBesideOtherProblems(t *testing.T) {
	t.Parallel()
	const installPodman = "sudo apt-get update && sudo apt-get --option DPkg::Lock::Timeout=300 install --yes podman uidmap passt dbus-user-session"
	withoutSession := func(podman string) func(*system) {
		return func(s *system) {
			s.podman[listing] = podman
			for _, path := range []string{"/var/lib/systemd/linger/nori", "/run/user/4242/bus", controllers} {
				delete(s.files, path)
			}
		}
	}
	for name, test := range map[string]struct {
		change func(*system)
		want   problem
	}{
		"it is not installed, and there is no session": {
			func(s *system) {
				withoutSession("")(s)
				delete(s.programs, "podman")
			}, problem{"podman", "Podman, which runs the containers, is not installed", installPodman},
		},
		"it is too old, and there is no session": {
			func(s *system) {
				withoutSession(failsWith(saysNoSession, 125))(s)
				s.programs["podman"] = "podman version 4.9.4"
			}, problem{
				"podman", "Podman 4.9.4 is too old: Nori needs 5.4 or later. If updating it does not bring one, this system needs a newer release", installPodman,
			},
		},
		"its database is damaged, and there is no session":        {withoutSession(failsWith(saysDamaged, 125)), damagedStore},
		"the user cannot read its database, and has no session":   {withoutSession(failsWith(saysDenied, 125)), deniedStore},
		"its configuration is not valid, and there is no session": {withoutSession(failsWith(saysBadContainer, 1)), badConfiguration},
		"it takes too long, and there is no session":              {withoutSession(hangs), slowListing},
		"it fails in another way, and the user cannot limit memory": {
			func(s *system) { s.podman[listing], s.files[controllers] = failsWith(saysOther, 125), "cpu pids\n" }, failedListing,
		},
		"it fails in another way, and cannot ask for limits": {
			func(s *system) {
				s.podman[listing] = failsWith(saysOther, 125)
				delete(s.files, "/run/user/4242/bus")
			}, failedListing,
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
			if found := parseProblems(t, r.stdout); !slices.Contains(found, test.want) {
				t.Errorf("found %+v, want also %+v", found, test.want)
			}
		})
	}
}

func TestDoctorGoesOnAfterPodmanCannotListContainers(t *testing.T) {
	t.Parallel()
	s := readySystem()
	s.podman[listing] = failsWith(saysDamaged, 125)
	s.firstPort = "1024"
	r := newComputer(t).doctor(s)
	if r.exitCode != 6 {
		t.Errorf("exited with %d, want 6: %s", r.exitCode, r.stderr)
	}
	first := "podman: " + damagedStore.Reason + "\n\n  " + damagedStore.Fix + "\n\nfirst-port: "
	if !strings.HasPrefix(r.stdout, first) {
		t.Errorf("printed\n%s\nwant it to start with\n%s", r.stdout, first)
	}
	if last := "\nSolve them in this order, as a user who can use sudo. Then run nori doctor again.\n"; !strings.HasSuffix(r.stdout, last) {
		t.Errorf("printed\n%s\nwant it to end with\n%s", r.stdout, last)
	}
	if strings.Contains(r.stdout, "is ready") {
		t.Errorf("says that the machine is ready:\n%s", r.stdout)
	}
}

func TestDoctorShowsNothingOfWhatPodmanSays(t *testing.T) {
	t.Parallel()
	const hostile = "\x1b[2J" + `Error: the container secret-of-another-project has PASSWORD=hunter2`
	for name, podman := range map[string]map[string]string{
		"when it lists the containers": {listing: failsWith(hostile, 125)},
		"when it says its version":     {"--version": failsWith(hostile, 125)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := readySystem()
			s.podman = podman
			for _, args := range [][]string{nil, {"--json"}} {
				t.Run("nori doctor "+strings.Join(args, ""), func(t *testing.T) {
					t.Parallel()
					r := newComputer(t).doctor(s, args...)
					if r.exitCode != 6 {
						t.Errorf("exited with %d, want 6: %s", r.exitCode, r.stderr)
					}
					for _, raw := range []string{"\x1b", "u001b", "secret-of-another-project", "hunter2"} {
						if strings.Contains(r.stdout+r.stderr, raw) {
							t.Errorf("printed %q, which Podman said:\n%s%s", raw, r.stdout, r.stderr)
						}
					}
				})
			}
		})
	}
}

func TestDoctorAsksPodmanOnceForItsContainers(t *testing.T) {
	t.Parallel()
	c := newComputer(t)
	if r := c.doctor(readySystem()); r.exitCode != 0 {
		t.Errorf("exited with %d: %s%s", r.exitCode, r.stdout, r.stderr)
	}
	if asked, want := c.askedOfPodman(), []string{"--version", listing}; !slices.Equal(asked, want) {
		t.Errorf("asked Podman for %q, want %q", asked, want)
	}
}
