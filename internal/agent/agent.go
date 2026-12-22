// Package agent runs the Nori process of a machine.
package agent

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"time"

	"github.com/enzopita/nori/internal/api"
	"github.com/enzopita/nori/internal/client"
	"github.com/enzopita/nori/internal/link"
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

// Connected describes an agent that is connected to its server.
type Connected struct {
	Name   string // name of the machine
	Server string // address of the server
}

// Run joins the server if config says so, and stays connected to it until ctx
// is done. It calls connected once, when the server accepts the agent, and gives
// up if connected fails. It opens no port.
func Run(ctx context.Context, config Config, connected func(Connected) error) error {
	path := filepath.Join(config.Data, membershipName)
	m, err := loadMembership(path)
	joins := config.Join != nil
	switch {
	case joins && err == nil:
		return fmt.Errorf("this machine already joined the server at %s, as %s: run nori agent, without a join token", m.Server, m.Name)
	case err != nil && (!joins || !errors.Is(err, ErrNotJoined)):
		return err
	}
	description, err := describe(ctx)
	if err != nil {
		return err
	}
	if joins {
		if m, err = join(ctx, *config.Join, description, path); err != nil {
			return err
		}
	}
	certificate, err := trust.AgentKey{Private: m.Key, Certificate: m.Certificate}.TLS()
	if err != nil {
		return fmt.Errorf("%s is damaged: %w", path, err)
	}

	conn, err := dial(ctx, m, certificate)
	if err != nil {
		return fmt.Errorf("cannot connect to the server at %s: %w", m.Server, err)
	}
	err = link.Serve(ctx, conn, link.Machine{Description: description, Containers: containers}, func() error {
		return connected(Connected{Name: m.Name, Server: m.Server})
	})
	if errors.Is(err, link.ErrDisconnected) {
		return fmt.Errorf("the server at %s: %w", m.Server, err)
	}
	return err
}

func dial(ctx context.Context, m membership, certificate tls.Certificate) (net.Conn, error) {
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
	m := membership{Server: j.Server, Fingerprint: fingerprint, Name: j.Name, Key: key.Private, Certificate: joined.Certificate}
	if err := m.save(file); err != nil {
		return membership{}, fmt.Errorf("the machine joined, but its certificate could not be kept: %w", err)
	}
	return m, nil
}
