package access

import (
	"context"
	"errors"
	"time"

	"github.com/enzopita/nori/internal/store"
	"github.com/enzopita/nori/internal/trust"
)

// joinTokenLifetime is how long a machine has to join, once it was added.
const joinTokenLifetime = time.Hour

// Machine is what the server knows of a machine.
type Machine struct {
	store.Machine
	Online bool // whether its agent is connected
}

var (
	// ErrMachineNotFound means that no machine has the name that was given.
	ErrMachineNotFound = errors.New("no machine has this name")
	// ErrMachineNameTaken means that another machine has the same name.
	ErrMachineNameTaken = errors.New("another machine already has this name")
	// ErrNotCertificateRequest means that a machine did not ask for its
	// certificate as it should.
	ErrNotCertificateRequest = trust.ErrNotCertificateRequest
)

// Agents are the agents that are connected to the server.
type Agents interface {
	// LastSeen returns when each machine that is connected was last seen.
	LastSeen() map[trust.Fingerprint]time.Time
	// Disconnect ends every connection of a machine that was removed.
	Disconnect(machine trust.Fingerprint)
}

// Machines describes every machine, for anyone with an access token. A machine
// belongs to no project, so an access token for some projects sees all of them.
func (c *Control) Machines(ctx context.Context) ([]Machine, error) {
	// The store has when a machine was last seen before its agent leaves the
	// connected ones. Asking the store last never shows an older time for a machine
	// that went offline in between.
	online := c.agents.LastSeen()
	stored, err := c.store.Machines(ctx)
	if err != nil {
		return nil, err
	}
	machines := make([]Machine, 0, len(stored))
	for _, m := range stored {
		machine := Machine{Machine: m}
		if lastSeen, found := online[m.Fingerprint]; found {
			machine.Online = true
			machine.LastSeen = lastSeen.UTC().Truncate(time.Second)
		}
		machines = append(machines, machine)
	}
	return machines, nil
}

// RemoveMachine removes a machine, which loses its access at once: every agent
// with its certificate is disconnected, and cannot connect again. In the same change,
// it calls leave with each operation of the machine that did not end. It returns
// ErrUnauthenticated, and records the attempt in the audit log, if the access
// token that asks has the permission, and was revoked since it was
// authenticated.
func (c *Control) RemoveMachine(ctx context.Context, by Identity, name string, leave func(*store.OperationChange) error) error {
	var fingerprint trust.Fingerprint
	_, err := c.ChangeInstallation(ctx, by, actionRemoveMachine, name, func(change *store.InstallationChange) (_ Nothing, err error) {
		fingerprint, err = change.RemoveMachine(ctx, name, leave)
		if errors.Is(err, store.ErrNotFound) {
			return Nothing{}, ErrMachineNotFound
		}
		return Nothing{}, err
	})
	if err != nil {
		return err
	}
	c.agents.Disconnect(fingerprint)
	return nil
}

// NewJoinToken is a new join token, with its only copy.
type NewJoinToken struct {
	Secret    string // the join token itself
	ExpiresAt time.Time
}

// CreateJoinToken creates a join token, with which one machine can join until it
// expires. The join token is not kept anywhere, so the caller receives the only
// copy. It returns ErrUnauthenticated, and records the attempt in the audit
// log, if the access token that asks has the permission, and was revoked since
// it was authenticated.
func (c *Control) CreateJoinToken(ctx context.Context, by Identity) (NewJoinToken, error) {
	joinToken := trust.NewCredential(c.authority.Fingerprint())
	created, err := c.ChangeInstallation(ctx, by, actionAddMachine, "", func(change *store.InstallationChange) (NewJoinToken, error) {
		expiresAt := time.Now().Add(joinTokenLifetime).UTC().Truncate(time.Second)
		return NewJoinToken{ExpiresAt: expiresAt}, change.CreateJoinToken(ctx, hash(joinToken), expiresAt)
	})
	if err != nil {
		return NewJoinToken{}, err
	}
	created.Secret = joinToken
	return created, nil
}

// Joining is a machine that has shown a join token that it can use.
type Joining struct {
	joinToken []byte   // hash
	by        Identity // who created the join token, on whose behalf the machine joins
}

// AuthenticateJoinToken returns the machine that joins with a join token. If the
// join token is missing, unknown, used or expired, or if the access token that
// created it was revoked, it records the attempt in the audit log and returns
// ErrUnauthenticated.
func (c *Control) AuthenticateJoinToken(ctx context.Context, joinToken string) (Joining, error) {
	joining := Joining{joinToken: hash(joinToken)}
	found, err := c.store.FindJoinToken(ctx, joining.joinToken)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return Joining{}, c.refuse(ctx, nobody, actionJoinMachine)
	case err != nil:
		return Joining{}, err
	}
	joining.by = Identity{
		User:            found.User,
		Scope:           Scope{Installation: true}, // creating a join token needs it
		AccessTokenName: found.AccessTokenName,
		accessTokenID:   found.AccessTokenID,
	}
	if !found.Usable {
		return Joining{}, c.refuse(ctx, joining.by, actionJoinMachine)
	}
	return joining, nil
}

// Join adds the machine that is joining, and returns the certificate that it
// requested. The join token cannot be used again, unless this fails. It returns
// ErrMachineNameTaken if another machine has the name, and ErrUnauthenticated if
// the join token stopped being usable since it was authenticated, and records
// both in the audit log. It returns ErrNotCertificateRequest if the request is
// not valid, which is for RefuseJoin to record.
func (c *Control) Join(ctx context.Context, joining Joining, machine Machine, certificateRequest []byte) (certificate []byte, err error) {
	certificate, fingerprint, err := c.authority.AgentCertificate(certificateRequest)
	if err != nil {
		return nil, err
	}
	machine.Fingerprint = fingerprint
	switch err := c.store.AddMachine(ctx, joining.joinToken, machine.Machine, joining.by.entry(actionJoinMachine, machine.Name, resultSuccess)); {
	case errors.Is(err, store.ErrUnusable):
		return nil, c.deny(ctx, joining.by, actionJoinMachine, machine.Name, ErrUnauthenticated)
	case errors.Is(err, store.ErrNameTaken):
		return nil, c.deny(ctx, joining.by, actionJoinMachine, machine.Name, ErrMachineNameTaken)
	case err != nil:
		return nil, err
	}
	return certificate, nil
}

// RefuseJoin records in the audit log that a machine was refused because it did
// not say clearly what it is. What it said is not safe to record.
func (c *Control) RefuseJoin(ctx context.Context, joining Joining) error {
	return c.store.AddAuditEntry(context.WithoutCancel(ctx), joining.by.entry(actionJoinMachine, "", resultDenied))
}

// AuthenticateMachine returns the name of the machine that has the certificate
// with this fingerprint. If none has it, or if that machine was removed, it
// records the attempt in the audit log and returns ErrUnauthenticated.
func (c *Control) AuthenticateMachine(ctx context.Context, fingerprint trust.Fingerprint) (name string, err error) {
	machine, err := c.store.FindMachine(ctx, fingerprint)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return "", c.refuse(ctx, nobody, actionConnectMachine)
	case err != nil:
		return "", err
	case machine.Removed:
		refused := refusal{entry: nobody.entry(actionConnectMachine, machine.Name, resultDenied), machine: fingerprint}
		if err := c.refusals.record(ctx, refused); err != nil {
			return "", err
		}
		return "", ErrUnauthenticated
	}
	return machine.Name, nil
}

// RefuseMachine records in the audit log that an agent was refused because it did
// not prove which machine it is on.
func (c *Control) RefuseMachine(ctx context.Context) error {
	return c.refusals.record(ctx, refusal{entry: nobody.entry(actionConnectMachine, "", resultDenied)})
}

// UpdateMachine keeps what a machine says of itself, which can change at any
// moment.
func (c *Control) UpdateMachine(ctx context.Context, fingerprint trust.Fingerprint, architecture, podmanVersion string) error {
	return c.store.UpdateMachine(ctx, fingerprint, architecture, podmanVersion)
}

// SawMachine keeps when a machine that is connected was last seen.
func (c *Control) SawMachine(ctx context.Context, fingerprint trust.Fingerprint, at time.Time) error {
	return c.store.SawMachine(ctx, fingerprint, at)
}
