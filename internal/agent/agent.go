// Package agent runs the Nori process of a machine.
package agent

import (
	"context"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"time"

	"github.com/enzopita/nori/internal/api"
	"github.com/enzopita/nori/internal/client"
	"github.com/enzopita/nori/internal/link"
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

// Connected describes an agent that is connected to its server.
type Connected struct {
	Name   string // name of the machine
	Server string // address of the server
}

// errNotJoined means that the machine has no server yet.
var errNotJoined = errors.New("this machine has not joined a server: use the command that nori machine add prints")

// Run joins the server if config says so, and stays connected to it until ctx
// is done. It calls connected once, when the server accepts the agent, and gives
// up if connected fails. It opens no port.
func Run(ctx context.Context, config Config, connected func(Connected) error) error {
	path := filepath.Join(config.Data, membershipName)
	m, err := loadMembership(path)
	if err != nil {
		return err
	}
	switch {
	case config.Join == nil && !m.joined():
		return errNotJoined
	case config.Join != nil && m.joined():
		return fmt.Errorf("this machine already joined the server at %s, as %s: run nori agent, without a join token", m.Server, m.Name)
	}
	description, err := describe(ctx)
	if err != nil {
		return err
	}
	if config.Join != nil {
		if m, err = join(ctx, *config.Join, description, path); err != nil {
			return err
		}
	}

	conn, err := dial(ctx, m)
	if err != nil {
		return fmt.Errorf("cannot connect to the server at %s: %w", m.Server, err)
	}
	err = link.Serve(ctx, conn, description, func() error {
		return connected(Connected{Name: m.Name, Server: m.Server})
	})
	if err != nil {
		return fmt.Errorf("disconnected from the server at %s: %w", m.Server, err)
	}
	return nil
}

func dial(ctx context.Context, m membership) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return trust.DialAsAgent(ctx, m.Server, m.Fingerprint, m.key())
}

// join joins a server, and keeps the membership in a file. The private key goes
// there first: a machine that could not keep it would use up the join token
// for nothing.
func join(ctx context.Context, j Join, description api.MachineDescription, path string) (membership, error) {
	name := api.MachineName(j.Name)
	if err := name.Check(); err != nil {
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
	key, request, err := trust.NewAgentKey()
	if err != nil {
		return membership{}, err
	}
	m := membership{Server: j.Server, Fingerprint: fingerprint, Name: j.Name, Key: key.Private}
	if err := m.save(path); err != nil {
		return membership{}, err
	}
	joined, err := c.Join(ctx, api.JoiningMachine{
		Name:               name,
		MachineDescription: description,
		CertificateRequest: request,
	})
	if err != nil {
		return membership{}, err
	}
	m.Certificate = joined.Certificate
	if err := m.save(path); err != nil {
		return membership{}, fmt.Errorf("the machine joined, but its certificate could not be kept: %w", err)
	}
	return m, nil
}
