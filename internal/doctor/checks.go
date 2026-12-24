package doctor

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/enzopita/nori/internal/api"
	"github.com/enzopita/nori/internal/podman"
	"github.com/enzopita/nori/internal/systemd"
)

// The oldest Podman that Nori works with.
const (
	podmanMajor = 5
	podmanMinor = 4
)

// checkPodman looks at whether Podman works. noSession is whether another check found that the
// user has no session, or only while logged in. Without one, systemd removes the folder where
// Podman keeps what runs. That Podman then cannot list the containers, for a reason that Nori
// does not know, is a consequence, and what to do about it would lead the person the wrong way.
func (m machine) checkPodman(ctx context.Context, noSession bool) *api.Problem {
	problem := problemOf("podman")
	install := m.system.installPodman
	version, err := podman.Version(ctx)
	if errors.Is(err, exec.ErrNotFound) {
		return problem("Podman, which runs the containers, is not installed", install)
	}
	if failed, ok := errors.AsType[podman.VersionError](err); ok {
		if failed.Cause == podman.UnknownCause {
			return problem("Podman is installed, but podman --version fails", install)
		}
		return m.unlisted(failed.Cause) // installing it again does not change its files
	}
	if err != nil {
		return problem(err.Error(), install)
	}
	var major, minor int
	if _, err := fmt.Sscanf(version, "%d.%d", &major, &minor); err != nil {
		return problem(fmt.Sprintf("Podman says that its version is %q, which is not a version", version), install)
	}
	if major < podmanMajor || major == podmanMajor && minor < podmanMinor {
		return problem(fmt.Sprintf("Podman %s is too old: Nori needs %d.%d or later. "+
			"If updating it does not bring one, this system needs a newer release", version, podmanMajor, podmanMinor),
			cmp.Or(m.system.updatePodman, install))
	}
	for _, helper := range []string{"newuidmap", "newgidmap"} {
		if _, err := exec.LookPath(helper); err != nil {
			return problem(fmt.Sprintf("Podman cannot give containers IDs of their own without %s, which is not installed", helper), install)
		}
	}
	err = podman.CheckListing(ctx)
	if err == nil {
		return nil
	}
	cause := podman.UnknownCause
	if failed, ok := errors.AsType[podman.ListingError](err); ok {
		cause = failed.Cause
	}
	if noSession && cause == podman.UnknownCause {
		return nil
	}
	return m.unlisted(cause)
}

// unlisted describes why Podman cannot list the containers, without a word of Podman.
func (m machine) unlisted(cause podman.ListingCause) *api.Problem {
	problem := problemOf("podman")
	list := "Run podman ps --all --quiet as " + m.user.Username
	switch cause {
	case podman.Damaged:
		return problem("Podman reports that its database is damaged (database disk image is malformed).",
			"Do not move db.sql or recreate volumes. See “If Podman reports database damage” in the Nori guide before restarting apps.")
	case podman.Denied:
		return problem("Podman cannot access its files (permission denied).",
			list+" to find the denied path. Check its permissions before changing anything.")
	case podman.Misconfigured:
		return problem("Podman cannot read its configuration.",
			list+" and correct the configuration it names. Then run nori doctor again.")
	case podman.TimedOut:
		return problem("Podman did not list containers within 10 seconds.",
			"Check storage and system load on this machine. "+list+", then run nori doctor again.")
	default:
		return problem("Podman could not list containers.",
			list+" to see the error. Fix the reported problem, then run nori doctor again.")
	}
}

// oldestSystemd is the first one that waits longer each time that an app fails.
const oldestSystemd = 254

func (m machine) checkSystemd(ctx context.Context) *api.Problem {
	problem := problemOf("systemd")
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	version, err := systemd.Version(ctx)
	switch {
	case errors.Is(err, exec.ErrNotFound):
		return problem("systemd, which runs the apps, is not installed", m.system.updateSystemd)
	case err != nil:
		return problem(err.Error(), m.system.updateSystemd)
	case version < oldestSystemd:
		return problem(fmt.Sprintf("systemd %d is too old: Nori needs %d or later, to start an app that fails again less and less often. "+
			"If updating it does not bring one, this system needs a newer release", version, oldestSystemd), m.system.updateSystemd)
	default:
		return nil
	}
}

// The gateway needs the ports 80 and 443.
const neededPort = 80

func (m machine) checkFirstPort() *api.Problem {
	problem := problemOf("first-port")
	const settings = "/etc/sysctl.d" // which small systems do not have
	fix := fmt.Sprintf("sudo mkdir -p %s && echo net.ipv4.ip_unprivileged_port_start=%d | sudo tee %[1]s/90-nori.conf"+
		" && sudo sysctl --load %[1]s/90-nori.conf", settings, neededPort)
	content, err := os.ReadFile("/proc/sys/net/ipv4/ip_unprivileged_port_start")
	if err != nil {
		return problem(err.Error(), fix)
	}
	first, err := strconv.Atoi(strings.TrimSpace(string(content)))
	if err != nil {
		return problem("the kernel does not say which is the first port that does not need root: "+err.Error(), fix)
	}
	if first > neededPort {
		return problem(fmt.Sprintf("the ports below %d need root, and apps receive visitors on 80 and 443", first), fix)
	}
	return nil
}

func (m machine) checkLingering() *api.Problem {
	if _, err := os.Stat("/var/lib/systemd/linger/" + m.user.Username); err != nil {
		return problemOf("lingering")(
			fmt.Sprintf("the services of %s only run while someone is logged in as %[1]s", m.user.Username),
			"sudo loginctl enable-linger "+m.user.Username)
	}
	return nil
}

// controllers returns what the systemd of the user received from the one of the machine to
// limit apps with, or the problem that it does not run.
func (m machine) controllers() ([]string, *api.Problem) {
	content, err := os.ReadFile(fmt.Sprintf("/sys/fs/cgroup/user.slice/user-%s.slice/%s/cgroup.controllers", m.user.Uid, m.userService()))
	if err != nil {
		return nil, problemOf("resource-limits")(
			fmt.Sprintf("systemd is not running for %s, so nothing can limit what an app uses", m.user.Username),
			"sudo systemctl start "+m.userService())
	}
	return strings.Fields(string(content)), nil
}

// userService is the service of the machine that runs the systemd of the user.
func (m machine) userService() string { return fmt.Sprintf("user@%s.service", m.user.Uid) }

// checkResourceLimits looks at whether the systemd of the user has the controllers that
// apps need, and at how Podman asks it for limits.
func (m machine) checkResourceLimits(available []string) *api.Problem {
	problem := problemOf("resource-limits")
	var missing []string
	for _, controller := range []string{"cpu", "memory", "pids"} {
		if !slices.Contains(available, controller) {
			missing = append(missing, controller)
		}
	}
	if len(missing) > 0 {
		const settings = "/etc/systemd/system/user@.service.d"
		// Podman 5.7 stops working if its containers end with the services, so it
		// stops them itself first.
		return problem(fmt.Sprintf("%s cannot limit what an app uses of: %s. The command lets every user of the machine do it, "+
			"and restarts the services of %[1]s, which stops its containers", m.user.Username, strings.Join(missing, ", ")),
			fmt.Sprintf(`sudo mkdir -p %s && printf '[Service]\nDelegate=cpu memory pids\n' | sudo tee %[1]s/90-nori.conf`+
				" && sudo systemctl daemon-reload && sudo -iu %s podman system migrate && sudo systemctl restart %s",
				settings, m.user.Username, m.userService()))
	}
	runtime := "/run/user/" + m.user.Uid
	if _, err := os.Stat(runtime + "/bus"); err != nil {
		systemctl := fmt.Sprintf("sudo -u %s XDG_RUNTIME_DIR=%s systemctl --user ", m.user.Username, runtime)
		fix := systemctl + "daemon-reload && " + systemctl + "start dbus.socket"
		if m.system.installBus != "" {
			fix = m.system.installBus + " && " + fix
		}
		return problem(fmt.Sprintf("Podman ignores the limits of an app, because the message bus of %s is not running", m.user.Username), fix)
	}
	return nil
}

// checkClock looks at whether something keeps the clock right. With a wrong
// one, the machine refuses the certificates of others, and they refuse its own.
func (m machine) checkClock(ctx context.Context) *api.Problem {
	problem := problemOf("clock")
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	output, err := exec.CommandContext(ctx, "timedatectl", "show").Output()
	if err != nil {
		return problem(fmt.Sprintf("cannot tell whether the clock is right: timedatectl: %v", err), m.system.installClock)
	}
	switch says := strings.Fields(string(output)); {
	case slices.Contains(says, "NTPSynchronized=yes"):
		return nil
	case slices.Contains(says, "NTP=yes"):
		return problem("the clock is not synchronized yet. That takes about a minute after the machine starts, "+
			"and never happens if the network blocks UDP port 123",
			"sudo timedatectl set-ntp false && sudo timedatectl set-ntp true")
	case slices.Contains(says, "CanNTP=yes"):
		return problem("the clock may be wrong, because its synchronization is turned off", "sudo timedatectl set-ntp true")
	default:
		return problem("the clock may be wrong, because no program synchronizes it", m.system.installClock)
	}
}
