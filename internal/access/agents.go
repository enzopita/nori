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

	"github.com/enzopita/nori/internal/app"
	"github.com/enzopita/nori/internal/store"
	"github.com/enzopita/nori/internal/trust"
)

// Why an agent of a machine that the server knows is refused.
const (
	reasonAnotherAgent = "another-agent"
	// ReasonOldNumber means that the agent does not have the number of the last
	// connection. An administrator can still accept it.
	ReasonOldNumber = "old-number"
	// ReasonMissingOperation means that the agent has no permission for an operation
	// that the server let its machine begin, or a record of it that is too old. An
	// administrator can still accept it.
	ReasonMissingOperation = "missing-operation"
)

var (
	// ErrOldNumber means that an agent does not show the number that the server
	// gave on the last connection of its machine.
	ErrOldNumber = errors.New("the agent does not have the number of the last connection of its machine")
	// ErrMissingOperation means that an agent has no permission for an operation that
	// the server let its machine begin, or a record of it that is too old.
	ErrMissingOperation = errors.New("the agent has no record, or an old one, of an operation that the server let its machine begin")
	// ErrOtherRefusal means that there is no refused agent to accept, or that it is
	// not the one that was shown, or that the reason is another one.
	ErrOtherRefusal = errors.New("the server is not refusing this agent of the machine for this reason anymore, so nothing was accepted")
)

// NextNumber checks what the agent of a machine shows, and returns the number to give
// to it. The agent has everything of the last connection only if it shows the number
// of it, and for each operation that the server let the machine begin the permission and
// the steps that the server knows. Otherwise it is a copy, it was restored from one, or the
// permission never arrived.
// The server cannot tell which, so it keeps that as the refusal of the machine,
// records it in the audit log, and returns ErrOldNumber or ErrMissingOperation.
func (c *Control) NextNumber(ctx context.Context, fingerprint trust.Fingerprint, machine string, shown int64, kept app.Kept) (int64, error) {
	next, err := newNumber()
	if err != nil {
		return 0, err
	}
	err = c.store.OfferNumber(ctx, fingerprint, shown, next, kept)
	refused, isRefused := errors.AsType[store.RefusedAgentError](err)
	switch {
	case err == nil:
		return next, nil
	case !isRefused:
		return 0, err
	}
	reason, why := ReasonOldNumber, ErrOldNumber
	if errors.Is(refused, store.ErrMissingPermission) {
		reason, why = ReasonMissingOperation, ErrMissingOperation
	}
	refusal := store.Refusal{
		ID: refusalID(fingerprint, reason, shown, refused.Without), Reason: reason, Number: shown, Without: refused.Without,
	}
	if err := c.store.RefuseAgent(ctx, fingerprint, refusal); err != nil {
		return 0, err
	}
	if err := c.recordRefusedAgent(ctx, fingerprint, machine, reason); err != nil {
		return 0, err
	}
	return 0, why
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

// refusalID identifies an agent, the reason to refuse it and the operations that it
// has no permission for, without showing the number of the agent.
func refusalID(fingerprint trust.Fingerprint, reason string, number int64, without []string) string {
	sum := sha256.Sum256(fmt.Appendf(nil, "%s %s %d %s", fingerprint, reason, number, without))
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
// it connects. In the same change, it calls abandon with each operation that the agent
// has no permission for. It needs admin permission over the whole installation. The refusal
// is the ID of the one that the caller saw: it returns ErrOtherRefusal if the agent
// or the reason is not the same anymore, and ErrUnauthenticated if the access token
// that asks has the permission, and was revoked since it was authenticated. It
// records both in the audit log.
func (c *Control) AcceptAgent(ctx context.Context, by Identity, name, refusal string, abandon func(*store.OperationChange) error) (AcceptedAgent, error) {
	return c.ChangeInstallation(ctx, by, actionAcceptMachine, name, func(change *store.InstallationChange) (AcceptedAgent, error) {
		reason, err := change.AcceptAgent(ctx, name, refusal, abandon)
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
