package podman

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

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

// unit is a file of Quadlet that is being written. Every value goes through set or
// setText, so that none can add a line or an option.
type unit struct {
	text strings.Builder
	err  error // of the first value that a unit cannot have
}

func (u *unit) section(name string) { fmt.Fprintf(&u.text, "\n[%s]\n", name) }

// set gives an option a value that Nori chose or that has a strict format, exactly as
// it is. An option that takes several values is set once for each.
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

// setText gives an option a text that can have anything, exactly as it is, if holds
// says that a unit can have it.
func (u *unit) setText(option, text string) {
	if u.err == nil && !holds(text) {
		u.err = fmt.Errorf("a unit cannot have this text of %s", option)
	}
	fmt.Fprintf(&u.text, "%s=%s\n", option, quote(text))
}

// unwritable gives systemd the two arguments that Quadlet or systemd lose when a command
// has them as they are. The app does not receive these variables.
const unwritable = "Environment=NORI_EMPTY= NORI_SEMICOLON=;\n"

// setArguments makes the container run a program with arguments, instead of what its
// image says, unless there is none.
func (u *unit) setArguments(arguments []string) error {
	if len(arguments) == 0 {
		return nil
	}
	// Podman reads the entrypoint as JSON, and puts the command after it.
	program, err := json.Marshal(arguments[:1])
	if err != nil {
		return err
	}
	u.setText("PodmanArgs", "--entrypoint="+string(program))
	if len(arguments) == 1 {
		return nil
	}
	words := make([]string, 0, len(arguments)-1)
	for _, argument := range arguments[1:] {
		switch {
		case argument == "": // Quadlet would lose it, with all the ones after it
			words = append(words, `"${NORI_EMPTY}"`)
		case argument == ";": // it would end the command
			words = append(words, `"${NORI_SEMICOLON}"`)
		case holds(argument):
			words = append(words, quote(argument))
		default:
			return errors.New("a unit cannot have one of the arguments of the app")
		}
	}
	fmt.Fprintf(&u.text, "Exec=%s\n", strings.Join(words, " "))
	return nil
}

// holds reports whether a unit can have a text exactly. It cannot have NUL, which
// ends a text for Linux. Quadlet writes U+0080 as a byte that is not UTF-8, and
// systemd ignores a line that has one, or that has a noncharacter of Unicode.
func holds(text string) bool {
	return utf8.ValidString(text) && !strings.ContainsFunc(text, func(r rune) bool {
		return r == 0 || r == 0x80 || unicode.Is(unicode.Noncharacter_Code_Point, r)
	})
}

// quote writes a text as one word of a unit. Quadlet reads the word and writes it
// again for systemd, which then replaces what follows a percent or a dollar sign,
// unless there are two of them.
func quote(text string) string {
	var quoted strings.Builder
	quoted.WriteByte('"')
	for _, r := range text {
		switch {
		case r == '"' || r == '\\':
			quoted.WriteRune('\\')
			quoted.WriteRune(r)
		case r == '%' || r == '$':
			quoted.WriteRune(r)
			quoted.WriteRune(r)
		case unicode.IsPrint(r):
			quoted.WriteRune(r)
		case r < 0x80:
			fmt.Fprintf(&quoted, `\x%02x`, r)
		default:
			fmt.Fprintf(&quoted, `\U%08x`, r)
		}
	}
	quoted.WriteByte('"')
	return quoted.String()
}

// content returns the file, unless a value cannot be in it.
func (u *unit) content() ([]byte, error) {
	if u.err != nil {
		return nil, u.err
	}
	return []byte(u.text.String()), nil
}

// configuration is all that the unit of an app says: what the document asks for, once
// the machine has it.
type configuration struct {
	app       app.App
	image     string   // exact version
	arguments []string // of the container, with its program first, or none for the ones of the image
	variables []variable
}

// unit returns the unit of the app. If the app starts with the machine, systemd starts
// it without the help of Nori (ADR 0003).
func (c configuration) unit(startsWithMachine bool) ([]byte, error) {
	of := c.app
	name, ids := containerName(of.ID), strconv.Itoa(of.Project.IDRange)
	var u unit
	u.text.WriteString("# Written by nori, which replaces it.\n")
	u.section("Unit")
	fmt.Fprintf(&u.text, "Description=Nori app %s\n", of.FullName()) // the names were checked

	u.section("Container")
	u.set("ContainerName", name)
	u.set("Image", c.image)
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
	for _, v := range c.variables {
		if v.secret != "" {
			u.set("Secret", v.secret+",type=env,target="+v.name)
			continue
		}
		u.setText("Environment", v.name+"="+v.value)
	}
	if err := u.setArguments(c.arguments); err != nil {
		return nil, err
	}

	u.section("Service")
	if len(c.arguments) > 0 {
		u.text.WriteString(unwritable)
	}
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

// writeUnit replaces the unit of an app as a whole, and makes systemd read it. A
// container that runs goes on as it is.
func writeUnit(ctx context.Context, appID string, content []byte) error {
	path, err := unitPath(appID)
	if err != nil {
		return err
	}
	file, err := private.Create(path)
	if err != nil {
		return err
	}
	if err := file.Replace(content); err != nil {
		return err
	}
	_, err = systemd.Control(ctx, "daemon-reload")
	return err
}

// removeUnit undoes writeUnit, whether it worked or not.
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
