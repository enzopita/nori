package podman

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"

	"github.com/enzopita/nori/internal/app"
	"github.com/enzopita/nori/internal/private"
	"github.com/enzopita/nori/internal/systemd"
)

// What Nori creates on a machine has the ID of its app or project in its name, so
// that nothing has it by accident, and what is left of the past never gets in the
// way of something new.
func containerName(appID string) string { return containerPrefix + appID }

func networkName(projectID string) string { return "nori-project-" + projectID }

const containerPrefix = "nori-app-"

// The labels of what Nori creates.
const (
	appLabel     = "nori.app"      // ID of the app
	projectLabel = "nori.project"  // ID of the project
	rangeLabel   = "nori.id-range" // number of the range of user IDs
)

// LastIDRange is the number of the last range of user IDs that a project can have
// (ADR 0013).
const LastIDRange = 255

// idsPerRange is how many user IDs a project has.
const idsPerRange = 65536

// firewallFile is the configuration of Podman that every app has, beside the folder of
// the units, and firewallSettings is what it says. Podman reads it last, so it counts
// more than what the machine says.
//
// Podman can also write the rules of the firewall with iptables, and then the end of any
// isolated network removes the rule that keeps the others apart (seen with netavark
// 1.16.1). With nftables, that rule stays.
const (
	firewallFile     = "nori.conf"
	firewallSettings = "# Written by nori, which replaces it.\n[network]\nfirewall_driver = \"nftables\"\n"
)

// unit is a file of Quadlet that is being written. Every value goes through set, so
// that none can add a line or an option.
type unit struct {
	text strings.Builder
	err  error // of the first value that a unit cannot have
}

func (u *unit) section(name string) { fmt.Fprintf(&u.text, "\n[%s]\n", name) }

// set gives an option a value, exactly as it is. An option that takes several
// values is set once for each.
func (u *unit) set(option, value string) {
	// Quadlet would cut a value at a space or a quote, systemd would replace what
	// follows a percent sign, and a backslash can join two lines.
	unsafe := strings.ContainsFunc(value, func(r rune) bool {
		return unicode.IsSpace(r) || !unicode.IsPrint(r) || strings.ContainsRune(`"'\%$`, r)
	})
	if u.err == nil && (value == "" || unsafe) {
		u.err = fmt.Errorf("a unit cannot have this value of %s", option)
	}
	fmt.Fprintf(&u.text, "%s=%s\n", option, value)
}

// content returns the file, unless a value cannot be in it.
func (u *unit) content() ([]byte, error) {
	if u.err != nil {
		return nil, u.err
	}
	return []byte(u.text.String()), nil
}

// appUnit returns the unit of an app that runs the exact version of an image, as an
// operation wants it. If it starts with the machine, systemd starts it without the
// help of Nori (ADR 0003).
func appUnit(of app.App, operation, image string, startsWithMachine bool) ([]byte, error) {
	name, ids := containerName(of.ID), strconv.Itoa(of.Project.IDRange)
	var u unit
	u.text.WriteString("# Written by nori, which replaces it.\n")
	u.section("Unit")
	fmt.Fprintf(&u.text, "Description=Nori app %s\n", of.FullName()) // the names were checked

	u.section("Container")
	u.set("ContainerName", name)
	u.set("Image", image)
	u.set("Label", appLabel+"="+of.ID)
	u.set("Label", projectLabel+"="+of.Project.ID)
	u.set("Label", rangeLabel+"="+ids)
	u.set("Network", networkName(of.Project.ID))
	u.set("NetworkAlias", of.Name) // the host name that the other apps of the project use
	// The IDs of the project count from the second one that the user has. The first
	// one is the user itself, which owns every app.
	mapping := fmt.Sprintf("0:%d:%d", 1+of.Project.IDRange*idsPerRange, idsPerRange)
	u.set("UIDMap", mapping)
	u.set("GIDMap", mapping)
	u.set("NoNewPrivileges", "true")
	// What the app writes goes to the journal of the machine, with the name of the
	// container and this mark in each line. Podman may have another default.
	u.set("LogDriver", "journald")
	u.set("LogOpt", "tag="+operation)

	u.section("Service")
	// %E is the folder of the configuration of the user.
	u.text.WriteString("Environment=CONTAINERS_CONF_OVERRIDE=%E/containers/" + firewallFile + "\n")
	// The first start copies the files of the image for the user IDs of the project,
	// which takes minutes for a large image on a slow disk.
	u.set("TimeoutStartSec", "900")
	if startsWithMachine {
		u.section("Install")
		u.set("WantedBy", "default.target")
	}
	return u.content()
}

// unitPath returns where Quadlet looks for the unit of an app.
func unitPath(appID string) (string, error) {
	directory, err := unitDirectory()
	if err != nil {
		return "", err
	}
	return filepath.Join(directory, containerName(appID)+".container"), nil
}

func unitDirectory() (string, error) {
	config, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(config, "containers", "systemd"), nil
}

// writeUnit replaces the unit of an app as a whole, with the settings that it needs, and
// makes systemd read it. A container that runs goes on as it is.
func writeUnit(ctx context.Context, appID string, content []byte) error {
	path, err := unitPath(appID)
	if err != nil {
		return err
	}
	settings := filepath.Join(filepath.Dir(filepath.Dir(path)), firewallFile)
	if err := replace(settings, []byte(firewallSettings)); err != nil {
		return err
	}
	if err := replace(path, content); err != nil {
		return err
	}
	_, err = systemd.Control(ctx, "daemon-reload")
	return err
}

// replace writes a file as a whole.
func replace(path string, content []byte) error {
	file, err := private.Create(path)
	if err != nil {
		return err
	}
	return file.Replace(content)
}

// removeUnit undoes writeUnit, whether it worked or not. The settings stay, because the
// other apps need them.
func removeUnit(ctx context.Context, appID string) error {
	path, err := unitPath(appID)
	if err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	_, err = systemd.Control(ctx, "daemon-reload")
	return err
}
