package access

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/enzopita/nori/internal/store"
	"github.com/enzopita/nori/internal/trust"
)

// ErrMachineRemoved means that a machine was removed while it was connected.
var ErrMachineRemoved = errors.New("the machine was removed")

// Connection is an agent that is connected to the server.
type Connection struct {
	control     *Control
	fingerprint trust.Fingerprint // of the certificate of its machine
	lastSeen    func() time.Time
	end         context.CancelCauseFunc
	online      bool // for connections to read and write
}

// Connect accepts an agent that is connected, whose machine has the certificate
// with this fingerprint. If no machine has it, or if that machine was removed, it
// records the attempt in the audit log and returns ErrUnauthenticated. The caller
// says when the agent was last seen, whenever it is asked, and calls Disconnect
// in the end.
//
// The connection may last as long as the context that this returns. It ends with
// ctx, or with ErrMachineRemoved as its cause.
func (c *Control) Connect(ctx context.Context, fingerprint trust.Fingerprint, lastSeen func() time.Time) (context.Context, *Connection, error) {
	connected, end := context.WithCancelCause(ctx)
	connection := &Connection{control: c, fingerprint: fingerprint, lastSeen: lastSeen, end: end}
	// The machine can be removed at any moment. Adding the connection before
	// asking for the machine leaves none in which the connection would stay.
	c.connections.add(connection)
	if err := c.authenticateMachine(ctx, fingerprint); err != nil {
		c.connections.remove(connection)
		return nil, nil, err
	}
	return connected, connection, nil
}

func (c *Control) authenticateMachine(ctx context.Context, fingerprint trust.Fingerprint) error {
	machine, err := c.store.FindMachine(ctx, fingerprint[:])
	switch {
	case errors.Is(err, store.ErrNotFound):
		return c.deny(ctx, nobody, actionAuthenticate, "", ErrUnauthenticated)
	case err != nil:
		return err
	case machine.Removed:
		return c.deny(ctx, nobody, actionAuthenticate, machine.Name, ErrUnauthenticated)
	}
	return nil
}

// Describe keeps what the machine says of itself, which can change whenever it
// connects. From then on, the machine is online.
func (c *Connection) Describe(ctx context.Context, architecture, podmanVersion string) error {
	if err := c.control.store.UpdateMachine(ctx, c.fingerprint[:], architecture, podmanVersion); err != nil {
		return err
	}
	c.control.connections.setOnline(c)
	return nil
}

// SaveLastSeen keeps when the machine was last seen.
func (c *Connection) SaveLastSeen(ctx context.Context) error {
	return c.control.store.SawMachine(ctx, c.fingerprint[:], c.lastSeen())
}

// Disconnect keeps when the machine was last seen. The machine is offline
// afterwards, unless it has another connection.
func (c *Connection) Disconnect(ctx context.Context) error {
	defer c.control.connections.remove(c)
	return c.SaveLastSeen(ctx)
}

// connections are the agents that are connected, by the fingerprint of their
// machine. A machine has two while the server has not noticed that the first one
// ended, or if someone copied its certificate.
type connections struct {
	mu   sync.Mutex
	open map[string]map[*Connection]bool
}

func (c *connections) add(connection *Connection) {
	c.mu.Lock()
	defer c.mu.Unlock()
	key := string(connection.fingerprint[:])
	if c.open[key] == nil {
		c.open[key] = map[*Connection]bool{}
	}
	c.open[key][connection] = true
}

func (c *connections) setOnline(connection *Connection) {
	c.mu.Lock()
	defer c.mu.Unlock()
	connection.online = true
}

// end ends every connection of the machine whose certificate has a fingerprint.
func (c *connections) end(fingerprint []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for connection := range c.open[string(fingerprint)] {
		connection.end(ErrMachineRemoved)
	}
}

func (c *connections) remove(connection *Connection) {
	connection.end(nil)
	c.mu.Lock()
	defer c.mu.Unlock()
	key := string(connection.fingerprint[:])
	delete(c.open[key], connection)
	if len(c.open[key]) == 0 {
		delete(c.open, key)
	}
}

// online returns when each machine that is online was last seen.
func (c *connections) online() map[string]time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	machines := map[string]time.Time{}
	for key, open := range c.open {
		for connection := range open {
			if at := connection.lastSeen(); connection.online && at.After(machines[key]) {
				machines[key] = at
			}
		}
	}
	return machines
}
