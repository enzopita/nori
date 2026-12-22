package doctor

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/enzopita/nori/internal/agent"
)

// The oldest Podman that Nori works with.
const (
	podmanMajor = 5
	podmanMinor = 4
)

func checkPodman(ctx context.Context, _ *user.User) (reason, fix string) {
	system := systemCommands()
	install := system.installPodman
	version, err := agent.PodmanVersion(ctx)
	if errors.Is(err, exec.ErrNotFound) {
		return "Podman, which runs the containers, is not installed", install
	}
	if err != nil {
		return err.Error(), install
	}
	var major, minor int
	if _, err := fmt.Sscanf(version, "%d.%d", &major, &minor); err != nil {
		return fmt.Sprintf("Podman says that its version is %q, which is not a version", version), install
	}
	if major < podmanMajor || major == podmanMajor && minor < podmanMinor {
		return fmt.Sprintf("Podman %s is too old: Nori needs %d.%d or later", version, podmanMajor, podmanMinor),
			cmp.Or(system.updatePodman, system.installPodman)
	}
	for _, helper := range []string{"newuidmap", "newgidmap"} {
		if _, err := exec.LookPath(helper); err != nil {
			return fmt.Sprintf("Podman cannot give containers IDs of their own without %s, which is not installed", helper), install
		}
	}
	return "", ""
}

// The gateway needs the ports 80 and 443.
const neededPort = 80

func checkFirstPort(context.Context, *user.User) (reason, fix string) {
	const settings = "/etc/sysctl.d" // which small systems do not have
	fix = fmt.Sprintf("sudo mkdir -p %s && echo net.ipv4.ip_unprivileged_port_start=%d | sudo tee %[1]s/90-nori.conf"+
		" && sudo sysctl --load %[1]s/90-nori.conf", settings, neededPort)
	content, err := os.ReadFile("/proc/sys/net/ipv4/ip_unprivileged_port_start")
	if err != nil {
		return err.Error(), fix
	}
	first, err := strconv.Atoi(strings.TrimSpace(string(content)))
	if err != nil {
		return "the kernel does not say which is the first port that does not need root: " + err.Error(), fix
	}
	if first > neededPort {
		return fmt.Sprintf("the ports below %d need root, and apps receive visitors on 80 and 443", first), fix
	}
	return "", ""
}

// Lingering returns why the services of the current user do not run all the
// time, and the command that solves it. Both are empty if they do.
func Lingering() (reason, fix string, err error) {
	current, err := user.Current()
	if err != nil {
		return "", "", fmt.Errorf("cannot tell who the current user is: %w", err)
	}
	reason, fix = checkLingering(context.Background(), current)
	return reason, fix, nil
}

func checkLingering(_ context.Context, current *user.User) (reason, fix string) {
	if _, err := os.Stat("/var/lib/systemd/linger/" + current.Username); err != nil {
		return fmt.Sprintf("the services of %s only run while someone is logged in as %[1]s", current.Username),
			"sudo loginctl enable-linger " + current.Username
	}
	return "", ""
}

// checkResourceLimits looks at what the systemd of the user received from the
// one of the machine, and at how Podman asks it for limits.
func checkResourceLimits(_ context.Context, current *user.User) (reason, fix string) {
	service := fmt.Sprintf("user@%s.service", current.Uid)
	content, err := os.ReadFile(fmt.Sprintf("/sys/fs/cgroup/user.slice/user-%s.slice/%s/cgroup.controllers", current.Uid, service))
	if err != nil {
		return fmt.Sprintf("systemd is not running for %s, so nothing can limit what an app uses", current.Username),
			"sudo systemctl start " + service
	}
	available := strings.Fields(string(content))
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
		return fmt.Sprintf("%s cannot limit what an app uses of: %s. The command lets every user of the machine do it, "+
				"and restarts the services of %[1]s, which stops its containers", current.Username, strings.Join(missing, ", ")),
			fmt.Sprintf(`sudo mkdir -p %s && printf '[Service]\nDelegate=cpu memory pids\n' | sudo tee %[1]s/90-nori.conf`+
				" && sudo systemctl daemon-reload && sudo -iu %s podman system migrate && sudo systemctl restart %s",
				settings, current.Username, service)
	}
	runtime := "/run/user/" + current.Uid
	if _, err := os.Stat(runtime + "/bus"); err != nil {
		systemctl := fmt.Sprintf("sudo -u %s XDG_RUNTIME_DIR=%s systemctl --user ", current.Username, runtime)
		fix = systemctl + "daemon-reload && " + systemctl + "start dbus.socket"
		if install := systemCommands().installBus; install != "" {
			fix = install + " && " + fix
		}
		return fmt.Sprintf("Podman ignores the limits of an app, because the message bus of %s is not running", current.Username), fix
	}
	return "", ""
}

// checkClock looks at whether something keeps the clock right. With a wrong
// one, the machine refuses the certificates of others, and they refuse its own.
func checkClock(ctx context.Context, _ *user.User) (reason, fix string) {
	install := systemCommands().installClock
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	output, err := exec.CommandContext(ctx, "timedatectl", "show").Output()
	if err != nil {
		return fmt.Sprintf("cannot tell whether the clock is right: timedatectl: %v", err), install
	}
	switch says := strings.Fields(string(output)); {
	case slices.Contains(says, "NTPSynchronized=yes"):
		return "", ""
	case slices.Contains(says, "NTP=yes"):
		return "the clock is not synchronized yet. That takes about a minute after the machine starts, " +
				"and never happens if the network blocks UDP port 123",
			"sudo timedatectl set-ntp false && sudo timedatectl set-ntp true"
	case slices.Contains(says, "CanNTP=yes"):
		return "the clock may be wrong, because its synchronization is turned off", "sudo timedatectl set-ntp true"
	default:
		return "the clock may be wrong, because no program synchronizes it", install
	}
}
