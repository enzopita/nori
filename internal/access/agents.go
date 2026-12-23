package access

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"math/big"

	"github.com/enzopita/nori/internal/store"
	"github.com/enzopita/nori/internal/trust"
)

// Why an agent of a machine that the server knows is refused.
const (
	reasonAnotherAgent = "another-agent"
	// ReasonOldNumber means that the agent does not have the number of the last
	// connection. An administrator can still accept it.
	ReasonOldNumber = "old-number"
)

var (
	// ErrOldNumber means that an agent does not show the number that the server
	// gave on the last connection of its machine.
	ErrOldNumber = errors.New("the agent does not have the number of the last connection of its machine")
	// ErrOtherRefusal means that there is no refused agent to accept, or that it is
	// not the one that was shown, or that the reason is another one.
	ErrOtherRefusal = errors.New("the server is not refusing this agent of the machine for this reason anymore, so nothing was accepted")
)

// NextNumber checks the number that the agent of a machine shows, and returns the
// one to give to it. The agent has everything of the last connection only if it
// shows the number of it. Otherwise it is a copy, or it was restored from one: the
// server keeps that as the refusal of the machine, records it in the audit log,
// and returns ErrOldNumber.
func (c *Control) NextNumber(ctx context.Context, fingerprint trust.Fingerprint, machine string, shown int64) (int64, error) {
	next, err := newNumber()
	if err != nil {
		return 0, err
	}
	offered, err := c.store.OfferNumber(ctx, fingerprint, shown, next)
	if err != nil {
		return 0, err
	}
	if offered {
		return next, nil
	}
	refused := store.Refusal{ID: refusalID(fingerprint, ReasonOldNumber, shown), Reason: ReasonOldNumber, Number: shown}
	if err := c.store.RefuseAgent(ctx, fingerprint, refused); err != nil {
		return 0, err
	}
	if err := c.recordRefusedAgent(ctx, fingerprint, machine, ReasonOldNumber); err != nil {
		return 0, err
	}
	return 0, ErrOldNumber
}

// newNumber returns a number that nobody can guess, and that is not 0. Whoever
// has an old copy of an agent could find out the next one if they were in order.
func newNumber() (int64, error) {
	number, err := rand.Int(rand.Reader, big.NewInt(math.MaxInt64))
	if err != nil {
		return 0, err
	}
	return number.Int64() + 1, nil
}

// refusalID identifies an agent and the reason to refuse it, without showing the
// number of the agent.
func refusalID(fingerprint trust.Fingerprint, reason string, number int64) string {
	sum := sha256.Sum256(fmt.Appendf(nil, "%s %s %d", fingerprint, reason, number))
	return hex.EncodeToString(sum[:16])
}

// KeptNumber records that the agent of a machine has the number that NextNumber
// returned. From then on, the one before is old.
func (c *Control) KeptNumber(ctx context.Context, fingerprint trust.Fingerprint, number int64) error {
	return c.store.KeptNumber(ctx, fingerprint, number)
}

// RefuseAnotherAgent records in the audit log that an agent was refused because
// another one of its machine is connected.
func (c *Control) RefuseAnotherAgent(ctx context.Context, fingerprint trust.Fingerprint, machine string) error {
	return c.recordRefusedAgent(ctx, fingerprint, machine, reasonAnotherAgent)
}

func (c *Control) recordRefusedAgent(ctx context.Context, fingerprint trust.Fingerprint, machine, reason string) error {
	return c.refusals.record(ctx, refusal{nobody.entry(actionConnectMachine, machine, resultDenied), fingerprint, reason})
}

// AcceptAgent lets in the agent of a machine that was refused, the next time that
// it connects. It needs admin permission over the whole installation. The refusal
// is the ID of the one that the caller saw: it returns ErrOtherRefusal if the agent
// or the reason is not the same anymore, and ErrUnauthenticated if the access token
// that asks has the permission, and was revoked since it was authenticated. It
// records both in the audit log.
func (c *Control) AcceptAgent(ctx context.Context, by Identity, name, refusal string) (AcceptedAgent, error) {
	return c.ChangeInstallation(ctx, by, actionAcceptMachine, name, func(change *store.InstallationChange) (AcceptedAgent, error) {
		reason, err := change.AcceptAgent(ctx, name, refusal)
		switch {
		case errors.Is(err, store.ErrNotFound):
			return AcceptedAgent{}, ErrMachineNotFound
		case errors.Is(err, store.ErrOtherRefusal):
			return AcceptedAgent{}, RefusedError{ErrOtherRefusal}
		case err != nil:
			return AcceptedAgent{}, err
		}
		return AcceptedAgent{Machine: name, Reason: reason}, nil
	})
}

// AcceptedAgent is an agent that the server refused, and that can connect now.
type AcceptedAgent struct {
	Machine string // name
	Reason  string // why it was refused
}
