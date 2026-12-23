package project

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"slices"

	"github.com/enzopita/nori/internal/access"
	"github.com/enzopita/nori/internal/app"
	"github.com/enzopita/nori/internal/store"
)

// The ports that Nori chooses from. Linux gives the ones from 32768 on to outgoing
// connections, and one of them could have the port of an app while the app starts.
const (
	firstChosenPort = 20000
	lastChosenPort  = 29999
)

// sparePorts is how many ports Nori considers besides the ones that it needs, for
// when some of them are not free.
const sparePorts = 20

// ErrPortInUse means that an app cannot have a port of its machine, because
// something there has it. The error is a PortInUseError.
var ErrPortInUse = errors.New("a port that the app needs is not free")

// PortInUseError says which port of a document is not free, and what has it.
type PortInUseError struct {
	Option string // as the document names it
	Reason error
}

func (e PortInUseError) Error() string { return fmt.Sprintf("%s: %s", ErrPortInUse, e.Reason) }

// Is reports whether the error is ErrPortInUse.
func (PortInUseError) Is(target error) bool { return target == ErrPortInUse }

// machinePorts are what a machine says of the ports that a new app can have.
type machinePorts struct {
	inUse map[int]app.UsedPort // by the port
	free  []int                // ones that Nori can choose, in no order
}

// askForPorts asks a machine which of the ports that a document can have are free.
// The answer can be old when it arrives, so the machine looks again before it opens
// a port. It asks nothing if the document has no port, and returns ErrMachineOffline
// if the machine does not answer.
func (m *Manager) askForPorts(ctx context.Context, machine access.Machine, document app.Document) (machinePorts, error) {
	if len(document.Ports) == 0 {
		return machinePorts{}, nil
	}
	considered := portsToChooseFrom(document)
	asked := slices.Clone(considered)
	for _, port := range document.Ports {
		if port.Machine != 0 {
			asked = append(asked, port.Machine)
		}
	}
	agent, err := m.agents.Of(machine.Fingerprint)
	if err != nil {
		return machinePorts{}, err
	}
	used, err := agent.UsedPorts(ctx, asked)
	if err != nil {
		if ctx.Err() == nil { // otherwise, whoever asked hung up
			slog.Error("could not ask a machine which of its ports are free", "machine", machine.Name, "error", err)
		}
		return machinePorts{}, errPortsUnknown
	}
	found := machinePorts{inUse: make(map[int]app.UsedPort, len(used))}
	for _, port := range used {
		found.inUse[port.Port] = port
	}
	for _, port := range considered {
		if _, inUse := found.inUse[port]; !inUse {
			found.free = append(found.free, port)
		}
	}
	return found, nil
}

// portsToChooseFrom returns the ports that Nori considers for a document. They are in
// no order, so that an app rarely gets one that another app had, whose address
// someone may still use.
func portsToChooseFrom(document app.Document) []int {
	needed := 0
	for _, port := range document.Ports {
		if port.Machine == 0 {
			needed++
		}
	}
	if needed == 0 {
		return nil
	}
	ports := rand.Perm(lastChosenPort - firstChosenPort + 1)[:needed+sparePorts] //nolint:gosec // G404: a port is no secret
	for i := range ports {
		ports[i] += firstChosenPort
	}
	return ports
}

// check returns a PortInUseError if something of the machine that is not an app of
// Nori has a port that a person chose. It names only what whoever asks can see.
func (p machinePorts) check(by access.Identity, document app.Document) error {
	for i, port := range document.Ports {
		used, inUse := p.inUse[port.Machine]
		switch {
		case !inUse:
			continue
		case !by.Scope.Installation:
			return portInUse(i, errSomethingHasPort)
		case used.Container != "":
			return portInUse(i, fmt.Errorf("the container %s has it", used.Container))
		default:
			return portInUse(i, errProgramHasPort)
		}
	}
	return nil
}

var (
	errSomethingHasPort = errors.New("something else on the machine has it")
	errProgramHasPort   = errors.New("another program of the machine has it, and this says which one there: sudo ss -ltnp")
	errPortsUnknown     = fmt.Errorf("%w. It did not say which of its ports are free, and the log of the server says why", ErrMachineOffline)
	errNoFreePort       = fmt.Errorf("nothing that Nori tried from %d to %d is free, so choose one", firstChosenPort, lastChosenPort)
)

func portInUse(index int, reason error) error {
	return PortInUseError{Option: app.PortOption(index) + ".machine", Reason: reason}
}

// portRefusal returns a PortInUseError if an error of the store says that an app could
// not have its ports, and otherwise nothing.
func portRefusal(err error) error {
	if errors.Is(err, store.ErrNoFreePort) {
		return PortInUseError{Option: "ports", Reason: errNoFreePort}
	}
	taken, ok := errors.AsType[store.PortTakenError](err)
	switch {
	case !ok:
		return nil
	case taken.App == "":
		return portInUse(taken.Index, errSomethingHasPort)
	default:
		return portInUse(taken.Index, fmt.Errorf("the app %s has it", taken.App))
	}
}
