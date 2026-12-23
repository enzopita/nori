package cli

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/enzopita/nori/internal/api"
	"github.com/enzopita/nori/internal/app"
)

var errPort = usageError{errors.New("a port is written as 80, and then Nori chooses the one of the machine, or as 8080:80, with the one of the machine first. " +
	"It is always over TCP, and open only on 127.0.0.1")}

// readPorts reads the ports of a command, each one written as for Docker, but
// without an address.
func readPorts(texts []string) ([]app.Port, error) {
	ports := make([]app.Port, 0, len(texts))
	for _, text := range texts {
		ofMachine, ofContainer, chosen := strings.Cut(text, ":")
		if !chosen {
			ofMachine, ofContainer = "", text
		}
		var port app.Port
		var err error
		if port.Container, err = strconv.Atoi(ofContainer); err != nil {
			return nil, errPort
		}
		if chosen {
			if port.Machine, err = strconv.Atoi(ofMachine); err != nil || port.Machine == 0 {
				return nil, errPort // in a document, 0 leaves the choice to Nori
			}
		}
		ports = append(ports, port)
	}
	return ports, nil
}

// withPorts returns the ports of an app with others. One of the container that the app
// opens already stays where it was, with the new port of the machine.
func withPorts(ports, others []app.Port) []app.Port {
	changed, replaced := slices.Clone(ports), map[int]bool{}
	for _, other := range others {
		i := slices.IndexFunc(ports, func(p app.Port) bool { return p.Container == other.Container })
		if i >= 0 && !replaced[other.Container] {
			changed[i], replaced[other.Container] = other, true
		} else {
			changed = append(changed, other) // the server refuses the same one twice
		}
	}
	return changed
}

// withoutPorts returns the ports of an app without some, which a command names by the
// port of the container.
func withoutPorts(ports []app.Port, texts []string) ([]app.Port, error) {
	left := slices.Clone(ports)
	for _, text := range texts {
		number, err := strconv.Atoi(text)
		if err != nil {
			return nil, usageError{errors.New("a port to remove is written as the app has it, such as 80")}
		}
		i := slices.IndexFunc(left, func(p app.Port) bool { return p.Container == number })
		if i < 0 {
			return nil, usageError{fmt.Errorf("the app does not open its port %d", number)}
		}
		left = slices.Delete(left, i, i+1)
	}
	return left, nil
}

// shownPorts is how a list shows the ports of an app.
func shownPorts(ports []api.OpenPort) string {
	if len(ports) == 0 {
		return "-"
	}
	shown := make([]string, 0, len(ports))
	for _, port := range ports {
		shown = append(shown, fmt.Sprintf("%s->%d", port.Address, port.Container))
	}
	return strings.Join(shown, ", ")
}

// firstLocalPort is the first port that every system lets anyone open.
const firstLocalPort = 1024

// tunnel returns the command that makes ports of an app answer on the computer that
// runs it, and the address of each one there. They are the ones of the machine,
// except for a port that the computer could keep for root: 80 becomes 8080.
//
// Nori does not know how a person signs in to a machine, so the command has the name
// of the machine, which often works: it is the host name unless someone chose another.
func tunnel(machine api.MachineName, ports []api.OpenPort) (command string, addresses []string) {
	taken := map[int]bool{}
	for _, port := range ports {
		taken[port.Machine] = true
	}
	var text strings.Builder
	text.WriteString("ssh -N")
	for _, port := range ports {
		local := port.Machine
		if local < firstLocalPort {
			for local += 8000; taken[local]; local++ { //nolint:revive // it looks for the next one that is free
			}
			taken[local] = true
		}
		fmt.Fprintf(&text, " -L %d:%s", local, port.Address)
		addresses = append(addresses, app.Port{Machine: local}.Address())
	}
	return fmt.Sprintf("%s %s", text.String(), machine), addresses
}

// howToOpen says how to reach the ports of an app, for whoever just created or changed it.
func howToOpen(machine api.MachineName, ports []api.OpenPort) string {
	if len(ports) == 0 {
		return ""
	}
	var text strings.Builder
	for _, port := range ports {
		fmt.Fprintf(&text, "Port %d of the app answers at %s, only on %s itself\n", port.Container, port.Address, machine)
	}
	command, addresses := tunnel(machine, ports)
	fmt.Fprintf(&text, "To open it on another computer, keep this running there, and use %s:\n  %s\n", strings.Join(addresses, " and "), command)
	fmt.Fprintf(&text, "Instead of %s, ssh can need your user and the address of that machine, such as you@192.0.2.10\n", machine)
	return text.String()
}

// portLines are the ones of nori app show about the ports of an app.
func portLines(a api.App) string {
	if len(a.Ports) == 0 {
		return ""
	}
	command, _ := tunnel(a.Machine, a.Ports)
	return fmt.Sprintf("Ports:    %s\nTunnel:   %s\n", shownPorts(a.Ports), command)
}
