package doctor

import (
	"fmt"
	"os"
	"strings"
)

// commands are how a family of systems gets what Nori needs.
type commands struct {
	installPodman string // with what it needs to run without root
	updatePodman  string // empty if installing it again does it
	updateSystemd string
	installBus    string // the message bus of a user, empty if systemd brings it
	installClock  string // a program that synchronizes the clock
}

// These wait up to 5 minutes while something else installs packages, such as the daily
// updates of the system. Both programs would give up at once, and dnf waits by itself.
const (
	installWithAPT    = "sudo apt-get --option DPkg::Lock::Timeout=300 install --yes "
	installWithZypper = "sudo ZYPP_LOCK_TIMEOUT=300 zypper --non-interactive install "
)

// families are the systems that Nori knows, by their ID in /etc/os-release.
var families = map[string]commands{
	"debian": {
		installPodman: "sudo apt-get update && " + installWithAPT + "podman uidmap passt dbus-user-session",
		updateSystemd: "sudo apt-get update && " + installWithAPT + "systemd",
		installBus:    installWithAPT + "dbus-user-session",
		installClock:  "sudo apt-get update && " + installWithAPT + "systemd-timesyncd",
	},
	"fedora": {
		installPodman: "sudo dnf install --assumeyes podman shadow-utils passt",
		updatePodman:  "sudo dnf upgrade --assumeyes podman",
		updateSystemd: "sudo dnf upgrade --assumeyes systemd",
		installClock:  "sudo dnf install --assumeyes chrony && sudo systemctl enable --now chronyd",
	},
	"suse": {
		installPodman: installWithZypper + "podman shadow passt",
		updateSystemd: installWithZypper + "systemd",
		installClock:  installWithZypper + "chrony && sudo systemctl enable --now chronyd",
	},
	"arch": {
		// Arch supports no other way than to update the whole system, so this one
		// asks before it does.
		installPodman: "sudo pacman -Syu --needed podman shadow passt",
		updateSystemd: "sudo pacman -Syu --needed systemd",
		installClock:  "sudo systemctl enable --now systemd-timesyncd",
	},
}

// unknown is for the other systems. It has words, because Nori does not know
// the commands.
var unknown = commands{
	installPodman: fmt.Sprintf("Install Podman %d.%d or later, newuidmap, newgidmap and passt with the package manager of this system",
		podmanMajor, podmanMinor),
	updateSystemd: fmt.Sprintf("Update systemd to %d or later with the package manager of this system", oldestSystemd),
	installClock:  "Install chrony, or another program that synchronizes the clock, with the package manager of this system",
}

// systemCommands returns the commands of the system that this machine has. A
// system that derives from another one, such as Linux Mint, names it in ID_LIKE.
func systemCommands() commands {
	content, err := os.ReadFile("/etc/os-release")
	if err != nil {
		return unknown
	}
	var id, like string
	for line := range strings.Lines(string(content)) {
		name, value, _ := strings.Cut(strings.TrimSpace(line), "=")
		switch value = strings.Trim(value, `"'`); name {
		case "ID":
			id = value
		case "ID_LIKE":
			like = value
		}
	}
	for name := range strings.FieldsSeq(id + " " + like) {
		if family, found := families[name]; found {
			return family
		}
	}
	return unknown
}
