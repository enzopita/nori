// Package agent runs the Nori process of a machine.
package agent

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"path/filepath"
	"sync/atomic"
	"time"

	"github.com/enzopita/nori/internal/api"
	"github.com/enzopita/nori/internal/app"
	"github.com/enzopita/nori/internal/background"
	"github.com/enzopita/nori/internal/client"
	"github.com/enzopita/nori/internal/link"
	"github.com/enzopita/nori/internal/memory"
	"github.com/enzopita/nori/internal/podman"
	"github.com/enzopita/nori/internal/private"
	"github.com/enzopita/nori/internal/trust"
)

// Config is what a person chooses when starting an agent.
type Config struct {
	Data string // directory of the agent's data
	Join *Join  // nil for a machine that joined before
}

// Join is what a machine needs to join a server.
type Join struct {
	Server string // address of the server, as host:port
	Token  string
	Name   string // name for the machine
}

// Machine is a machine that joined a server.
type Machine struct {
	Name    string
	Server  string   // address of the server
	Exposed []string // files with the data of the agent that other users can read
	Refused error    // why the server does not accept the agent for now, or nil
}

// Run joins the server if config says so, and stays connected to it until ctx
// is done: it connects again whenever the connection ends. It calls connected
// each time that the server accepts the agent, and gives up if connected fails.
// It opens no port.
func Run(ctx context.Context, config Config, connected func(Machine) error) error {
	memory.UseLittle()
	m, err := prepare(ctx, config)
	if err != nil {
		return err
	}
	// An operation goes on while the agent has no connection, and until it stops.
	work := background.NewGroup(ctx)
	defer work.Stop()
	apps, err := openOperations(config.Data, m.Unmanaged, work)
	if err != nil {
		return err
	}
	forget := func(ctx context.Context) {
		if err := podman.ForgetFailures(ctx); err != nil {
			slog.Error("the apps that fail keep their longest wait", "error", err)
		}
	}
	if err := work.Go(forget); err != nil {
		return err
	}
	refused := false
	return stayConnected(ctx, m.Server, func(accepted func()) error {
		err := m.connect(ctx, apps.Kept, apps, func(m Machine) error {
			accepted()
			return connected(m)
		})
		refused = refused || errors.Is(err, ErrNotAccepted)
		// The server says which operations still count. An agent that it refused can be a
		// copy, so it does nothing alone after that, not even once the server is away, or
		// once the agent starts again.
		if errors.Is(err, errAway) && !refused && !m.wasRefused() {
			apps.resume(ctx)
		}
		return err
	})
}

// CheckOrJoin finds out whether Run can work later: it joins the server if config
// says so, and otherwise asks the server whether it still accepts the machine. A
// server that cannot be reached is no reason to fail, because Run waits for it.
// Neither is one that refuses the agent for now, which the machine then says.
func CheckOrJoin(ctx context.Context, config Config) (Machine, error) {
	m, err := prepare(ctx, config)
	if err != nil {
		return Machine{}, err
	}
	checked := m.machine()
	if config.Join == nil {
		err := m.tryToConnect(ctx)
		if err != nil && !isTemporary(err) {
			return Machine{}, err
		}
		if errors.Is(err, ErrNotAccepted) {
			checked.Refused = err
		}
	}
	return checked, nil
}

// prepare returns the membership that Run needs: a new one if config says to
// join, and otherwise the one that the machine has.
func prepare(ctx context.Context, config Config) (membership, error) {
	path := config.membershipPath()
	joins := config.Join != nil
	m, err := loadMembership(path)
	if err != nil && (!joins || !errors.Is(err, ErrNotJoined)) {
		return membership{}, err
	}
	joined := err == nil
	// Connecting describes the machine again. Doing it here as well tells a person
	// at once that the machine has no Podman.
	description, err := podman.Describe(ctx)
	if err != nil {
		return membership{}, err
	}
	if joined && joins {
		if err := m.requireRemoved(ctx); err != nil {
			return membership{}, err
		}
	}
	if joins {
		if m, err = join(ctx, *config.Join, description, path); err != nil {
			return membership{}, err
		}
	}
	return m, nil
}

// connect connects to the server until ctx is done, the connection ends or
// connected fails. A machine whose Podman does not work does not connect. What it
// kept and its apps are the ones of link.Machine.
func (m membership) connect(ctx context.Context, kept func() (app.Kept, error), apps link.Apps, connected func(Machine) error) error {
	certificate, err := trust.AgentKey{Private: m.Key, Certificate: m.Certificate}.TLS()
	if err != nil {
		return fmt.Errorf("the key of this machine is damaged, or an older version of Nori made it. "+
			"Delete %s and join the machine again with the command that nori machine add prints", m.path)
	}
	if _, err := podman.Describe(ctx); err != nil {
		return fmt.Errorf("%w: %w", errNotConnected, err)
	}
	conn, err := m.dial(ctx, certificate)
	if err != nil {
		return fmt.Errorf("%w: %w", errAway, err)
	}
	machine := link.Machine{
		Describe: podman.Describe, Containers: podman.Containers, Number: m.number, KeepNumber: m.keepNumber, Kept: kept, Apps: apps,
	}
	err = link.Serve(ctx, conn, machine, func() error { return connected(m.machine()) })
	if errors.Is(err, ErrRefused) || errors.Is(err, ErrNotAccepted) {
		if errKeep := m.keepRefusal(); errKeep != nil {
			slog.Error("could not write down that the server refused this agent, so it does not know that once it starts again", "error", errKeep)
		}
	}
	switch {
	case errors.Is(err, link.ErrUndecided):
		return fmt.Errorf("%w: %w", errAway, err)
	case errors.Is(err, ErrRefused):
		return fmt.Errorf("%w: it was removed, or %s does not know it. "+
			"Join it again with the command that nori machine add prints", err, m.Server)
	case errors.Is(err, link.ErrAnotherAgent):
		return fmt.Errorf("%w. If nobody started a second one here, someone has a copy of %s", err, filepath.Dir(m.path))
	case errors.Is(err, link.ErrOldNumber), errors.Is(err, link.ErrMissingOperation):
		return fmt.Errorf("%w. This agent is a copy, or this machine or the server was restored from a backup. "+
			"An administrator who knows that it is the right one can let it in: nori machine accept %s", err, m.Name)
	default:
		return err
	}
}

// tryToConnect returns why the server does not accept the machine, or nothing if
// it does.
func (m membership) tryToConnect(ctx context.Context) error {
	o, err := openOperations(filepath.Dir(m.path), m.Unmanaged, nil)
	if err != nil {
		return err
	}
	errAccepted := errors.New("accepted") // ends the connection
	err = m.connect(ctx, o.Kept, nil, func(Machine) error { return errAccepted })
	if errors.Is(err, errAccepted) {
		return nil
	}
	return err
}

// requireRemoved returns why a machine cannot join again, unless the server that
// it joined refuses it. Only that server knows whether it was removed.
func (m membership) requireRemoved(ctx context.Context) error {
	err := m.tryToConnect(ctx)
	switch {
	case err == nil:
		return fmt.Errorf("this machine already joined the server at %s, as %s, so it needs no --server and no --join-token", m.Server, m.Name)
	case errors.Is(err, ErrRefused):
		return nil
	case errors.Is(err, ErrNotAccepted):
		return fmt.Errorf("this machine already joined the server at %s, as %s, and was not removed: %w", m.Server, m.Name, err)
	case isTemporary(err):
		return fmt.Errorf("this machine joined the server at %s, which cannot say whether it was removed: %w. "+
			"If you do not use that server anymore, delete %s", m.Server, err, m.path)
	default:
		return err
	}
}

// isTemporary reports whether connecting again later can work. An agent that is
// not accepted goes on trying, because the other one can leave, and an
// administrator can let it in.
func isTemporary(err error) bool {
	return errors.Is(err, errNotConnected) || errors.Is(err, link.ErrDisconnected) || errors.Is(err, ErrNotAccepted)
}

var (
	// ErrRefused means that the server does not know this machine anymore.
	ErrRefused = link.ErrRefused
	// ErrNotAccepted means that the server knows this machine, and refused its
	// agent.
	ErrNotAccepted = link.ErrNotAccepted
)

// errNotConnected means that the agent could not connect to its server.
var errNotConnected = errors.New("cannot connect")

// errAway is errNotConnected because the server did not answer at its address, or did not
// say there whether it accepts the agent.
var errAway = fmt.Errorf("%w", errNotConnected)

// How long the agent waits before it tries to connect again. The wait doubles
// with every attempt, up to the longest one.
const (
	shortestWait = 500 * time.Millisecond
	longestWait  = 30 * time.Second
)

// stayConnected calls connect, which returns when the connection ends, until ctx
// is done or connect fails for a reason that another attempt does not change. For
// connect to call accepted means that the server accepted the agent.
//
// Another server at the address is not such a reason. The agent sends nothing to
// it, and whoever controls the network for a moment could otherwise keep the
// machine offline until someone starts the agent again.
func stayConnected(ctx context.Context, server string, connect func(accepted func()) error) error {
	wait := shortestWait
	for {
		var since atomic.Pointer[time.Time] // when the server accepted the agent
		err := connect(func() { since.Store(new(time.Now())) })
		if ctx.Err() != nil {
			return nil //nolint:nilerr // the agent was asked to stop, which ends the connection
		}
		if !isTemporary(err) {
			return err
		}
		// A server that accepts the agent and then fails, again and again, does
		// not start the waits over. Neither does one that never decides, however
		// long the agent waits for it.
		if accepted := since.Load(); accepted != nil && time.Since(*accepted) > longestWait {
			wait = shortestWait
		}
		slog.Warn("not connected to the server", "server", server, "error", err, "next_attempt_in", wait)
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(wait):
		}
		wait = min(2*wait, longestWait)
	}
}

func (m membership) dial(ctx context.Context, certificate tls.Certificate) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return trust.DialAsAgent(ctx, m.Server, m.Fingerprint, certificate)
}

// join joins a server, and keeps the membership in a file. It creates the file
// first: a machine that could not keep its membership would use up the join
// token for nothing. The file takes its place only once the machine joined, so
// that a second agent that is refused does not undo what the first one did.
func join(ctx context.Context, j Join, description api.MachineDescription, path string) (membership, error) {
	name := api.MachineName(j.Name)
	if err := api.InvalidField("body.name", name.Check()); err != nil {
		return membership{}, err
	}
	fingerprint, err := trust.ParseCredential(j.Token)
	if err != nil {
		return membership{}, err
	}
	c, err := client.New(j.Server, j.Token)
	if err != nil {
		return membership{}, err
	}
	unmanaged, err := podman.Existing(ctx)
	if err != nil {
		return membership{}, fmt.Errorf("the machine did not join, because Nori has to know what the machine already has, so that it never removes that: %w", err)
	}
	key, request, err := trust.NewAgentKey()
	if err != nil {
		return membership{}, err
	}
	file, err := private.Create(path)
	if err != nil {
		return membership{}, err
	}
	joined, err := c.Join(ctx, api.JoiningMachine{
		Name:               name,
		MachineDescription: description,
		CertificateRequest: request,
	})
	if err != nil {
		return membership{}, errors.Join(err, file.Discard())
	}
	m := membership{
		path:        path,
		Server:      j.Server,
		Fingerprint: fingerprint,
		Name:        j.Name,
		Key:         key.Private,
		Certificate: joined.Certificate,
		Unmanaged:   unmanaged,
	}
	if err := m.save(file); err != nil {
		return membership{}, fmt.Errorf("the machine joined, but its certificate could not be kept: %w", err)
	}
	return m, nil
}
