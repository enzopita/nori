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
type Machine = store.Machine

var (
	// ErrMachineNotFound means that no machine has the name that was given.
	ErrMachineNotFound = errors.New("no machine has this name")
	// ErrMachineNameTaken means that another machine has the same name.
	ErrMachineNameTaken = errors.New("another machine already has this name")
	// ErrNotCertificateRequest means that a machine did not ask for its
	// certificate as it should.
	ErrNotCertificateRequest = trust.ErrNotCertificateRequest
)

// Machines describes every machine, for anyone with an access token.
func (c *Control) Machines(ctx context.Context) ([]Machine, error) {
	return c.store.Machines(ctx)
}

// CreateJoinToken creates a join token, with which one machine can join until it
// expires. The join token is not kept anywhere, so the caller receives the only
// copy. It returns ErrUnauthenticated, and records the attempt in the audit
// log, if the access token that asks has the permission, and was revoked since
// it was authenticated.
func (c *Control) CreateJoinToken(ctx context.Context, by Identity) (joinToken string, expiresAt time.Time, err error) {
	if err := c.requireAdmin(ctx, by, actionAddMachine, ""); err != nil {
		return "", time.Time{}, err
	}
	joinToken = trust.NewCredential(c.authority.Fingerprint())
	expiresAt = time.Now().Add(joinTokenLifetime).UTC().Truncate(time.Second)
	switch err := c.store.CreateJoinToken(ctx, by.accessToken, hash(joinToken), expiresAt, by.entry(actionAddMachine, "", resultSuccess)); {
	case errors.Is(err, store.ErrRevoked):
		return "", time.Time{}, c.deny(ctx, by, actionAddMachine, "", ErrUnauthenticated)
	case err != nil:
		return "", time.Time{}, err
	}
	return joinToken, expiresAt, nil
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
		return Joining{}, c.deny(ctx, nobody, actionJoinMachine, "", ErrUnauthenticated)
	case err != nil:
		return Joining{}, err
	}
	joining.by = Identity{User: found.User, AccessTokenName: found.AccessTokenName}
	if !found.Usable {
		return Joining{}, c.deny(ctx, joining.by, actionJoinMachine, "", ErrUnauthenticated)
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
	machine.Fingerprint = fingerprint[:]
	switch err := c.store.AddMachine(ctx, joining.joinToken, machine, joining.by.entry(actionJoinMachine, machine.Name, resultSuccess)); {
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
	return c.recordDenied(ctx, joining.by, actionJoinMachine, "")
}

// AuthenticateMachine checks that a machine has the certificate with this
// fingerprint. If none has it, it records the attempt in the audit log and
// returns ErrUnauthenticated.
func (c *Control) AuthenticateMachine(ctx context.Context, fingerprint trust.Fingerprint) error {
	known, err := c.store.HasMachine(ctx, fingerprint[:])
	if err != nil {
		return err
	}
	if !known {
		return c.deny(ctx, nobody, actionAuthenticate, "", ErrUnauthenticated)
	}
	return nil
}

// UpdateMachine keeps what a machine says of itself, which can change whenever
// it connects.
func (c *Control) UpdateMachine(ctx context.Context, fingerprint trust.Fingerprint, architecture, podmanVersion string) error {
	return c.store.UpdateMachine(ctx, fingerprint[:], architecture, podmanVersion)
}
