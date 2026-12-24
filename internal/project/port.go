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
	Port   int    // the one that a person chose, or 0 if they left that to Nori
	Reason error
}

func (e PortInUseError) Error() string { return fmt.Sprintf("%s: %s", ErrPortInUse, e.Reason) }

// Is reports whether the error is ErrPortInUse.
func (PortInUseError) Is(target error) bool { return target == ErrPortInUse }

// machinePorts are what a machine says of the ports that a document adds to an app.
type machinePorts struct {
	inUse map[int]app.UsedPort // by the port
	free  []int                // ones that Nori can choose, in no order
}

// askForPorts asks a machine which of the ports that a document can add to an app are
// free. The app is empty if it does not exist yet. The answer can be old when it
// arrives, so the machine looks again before it opens a port. It asks nothing if the
// document adds no port, and returns ErrMachineOffline if the machine does not answer.
func (m *Manager) askForPorts(ctx context.Context, machine store.Machine, of store.App, document app.Document) (machinePorts, error) {
	has := map[int]bool{}
	for _, port := range of.Document.WithPorts(of.ChosenPorts).Ports {
		has[port.Machine] = true
	}
	var asked []int
	toChoose := 0
	for _, port := range document.WithPorts(of.ChosenPorts).Ports {
		switch {
		case port.Machine == 0:
			toChoose++
		case !has[port.Machine]:
			asked = append(asked, port.Machine)
		}
	}
	considered := portsToChooseFrom(toChoose)
	if asked = append(asked, considered...); len(asked) == 0 {
		return machinePorts{}, nil
	}
	used, err := m.usedPorts(ctx, machine, asked)
	if err != nil {
		return machinePorts{}, err
	}
	found := machinePorts{inUse: make(map[int]app.UsedPort, len(used))}
	for _, port := range used {
		// The machine can have the app as an operation that was abandoned left it.
		if port.App == "" || port.App != of.ID {
			found.inUse[port.Port] = port
		}
	}
	for _, port := range considered {
		if _, inUse := found.inUse[port]; !inUse {
			found.free = append(found.free, port)
		}
	}
	return found, nil
}

// usedPorts asks a machine which of these ports something there has. It returns
// ErrMachineOffline if the machine does not answer.
func (m *Manager) usedPorts(ctx context.Context, machine store.Machine, ports []int) ([]app.UsedPort, error) {
	agent, err := m.agents.Of(machine.Fingerprint)
	if err != nil {
		return nil, err
	}
	used, err := agent.UsedPorts(ctx, ports)
	if err != nil {
		if ctx.Err() == nil { // otherwise, whoever asked hung up
			slog.Error("could not ask a machine which of its ports are free", "machine", machine.Name, "error", err)
		}
		return nil, errPortsUnknown
	}
	return used, nil
}

// portsAtOnce is how many ports a plan asks a machine about at once. It tries them in
// order until one is free, so one answer is mostly enough.
const portsAtOnce = 50

// portSearch finds the ports of a machine that no program and no app there has.
type portSearch struct {
	ask    func(ports []int) ([]app.UsedPort, error)
	isFree map[int]bool // the ones that the machine was asked about
	ofApps []int        // which also has the ones of the apps that do not run
	failed error        // why the machine did not say it
}

// has reports whether a port is free. Once the machine did not answer, every one is, so
// that the search ends.
func (s *portSearch) has(port int) bool {
	if _, isKnown := s.isFree[port]; !isKnown && s.failed == nil {
		var asked []int
		for next := port; next < port+portsAtOnce && next <= app.LastPort; next++ {
			asked = append(asked, next)
			s.isFree[next] = !slices.Contains(s.ofApps, next)
		}
		var used []app.UsedPort
		used, s.failed = s.ask(asked)
		for _, found := range used {
			s.isFree[found.Port] = false
		}
	}
	return s.failed != nil || s.isFree[port]
}

// portsToChooseFrom returns the ports that Nori considers when it needs some. They are
// in no order, so that an app rarely gets one that another app had, whose address
// someone may still use.
func portsToChooseFrom(needed int) []int {
	if needed == 0 {
		return nil
	}
	ports := rand.Perm(lastChosenPort - firstChosenPort + 1)[:needed+sparePorts] //nolint:gosec // G404: a port is no secret
	for i := range ports {
		ports[i] += firstChosenPort
	}
	return ports
}

// reserve gives the app of an operation that this change started the ports of its new
// document. The refusal is a PortInUseError if it cannot have one of them.
func (p machinePorts) reserve(ctx context.Context, change *store.ProjectChange, by access.Identity, started Operation) (reserved Operation, refusal, err error) {
	reserved, err = change.ReservePorts(ctx, started, p.free)
	if refusal := portRefusal(err); refusal != nil {
		return Operation{}, refusal, nil
	}
	if err != nil {
		return Operation{}, nil, err
	}
	if refusal := p.check(by, *reserved.Document, reserved.App.ChosenPorts); refusal != nil {
		return Operation{}, refusal, nil
	}
	return reserved, nil, nil
}

// check returns a PortInUseError if something of the machine that is not an app of
// Nori has a port of a document. The ones that Nori chose are in chosen, some of them
// since before. It names only what whoever asks can see.
func (p machinePorts) check(by access.Identity, document app.Document, chosen map[int]int) error {
	for i, port := range document.WithPorts(chosen).Ports {
		used, inUse := p.inUse[port.Machine]
		if !inUse {
			continue
		}
		reason := errProgramHasPort
		switch {
		case !by.Scope.Installation:
			reason = errSomethingHasPort
		case used.Container != "":
			reason = fmt.Errorf("the container %s has it", used.Container)
		}
		chosen := document.Ports[i].Machine
		if chosen == 0 { // so the person does not know which one it is
			reason = fmt.Errorf("the app had %d before, and %w", port.Machine, reason)
		}
		return portInUse(i, chosen, reason)
	}
	return nil
}

var (
	errSomethingHasPort = errors.New("something else on the machine has it")
	errProgramHasPort   = errors.New("another program of the machine has it, and this says which one there: sudo ss -ltnp")
	errPortsUnknown     = fmt.Errorf("%w. It did not say which of its ports are free, and the log of the server says why", ErrMachineOffline)
	errNoFreePort       = fmt.Errorf("nothing that Nori tried from %d to %d is free, so choose one", firstChosenPort, lastChosenPort)
)

func portInUse(index, port int, reason error) error {
	return PortInUseError{Option: app.PortOption(index) + ".machine", Port: port, Reason: reason}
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
	case taken.ChosenFor != 0:
		return portInUse(taken.Index, taken.Port, fmt.Errorf("the app has it already, for its port %d", taken.ChosenFor))
	case taken.App == "":
		return portInUse(taken.Index, taken.Port, errSomethingHasPort)
	default:
		return portInUse(taken.Index, taken.Port, fmt.Errorf("the app %s has it", taken.App))
	}
}
