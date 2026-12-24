package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/enzopita/nori/internal/app"
)

// Machine is what the store keeps of a machine.
type Machine struct {
	Name          string
	Architecture  string
	PodmanVersion string
	Fingerprint   [sha256.Size]byte // of its certificate
	LastSeen      time.Time         // set by the store when the machine joins
	Removed       bool
	Refusal       *Refusal // of the agent that was refused last, or nil if one was accepted since
}

// Refusal says which agent of a machine was refused, and why.
type Refusal struct {
	ID     string // the same whenever the same agent is refused for the same reason
	Reason string
	Number int64 // that the agent showed
	// Without has the IDs of the operations that the server let the machine begin, and
	// for which this agent has no permission.
	Without []string
}

// JoinToken is what the store keeps of a join token, besides its hash.
type JoinToken struct {
	User            string // name of the user who created it
	AccessTokenName string // name of the access token that created it
	AccessTokenID   int64
	Usable          bool // whether a machine can still join with it
}

// joinTokenUsable is the condition for a machine to join with a join token. One
// made with an access token that was revoked is not usable, so that a leaked
// access token leaves no way in.
const joinTokenUsable = `join_tokens.used_at IS NULL AND join_tokens.expires_at > unixepoch() AND
	(SELECT revoked_at FROM access_tokens WHERE id = join_tokens.access_token_id) IS NULL`

// CreateJoinToken creates a join token on behalf of the access token that makes the
// change.
func (c *InstallationChange) CreateJoinToken(ctx context.Context, hash []byte, expiresAt time.Time) error {
	_, err := c.tx.ExecContext(ctx, `INSERT INTO join_tokens (access_token_id, hash, expires_at) VALUES (?, ?, ?)`,
		c.by, hash, expiresAt.Unix())
	return err
}

// FindJoinToken returns the join token with a hash, even if it is not usable
// anymore, or ErrNotFound.
func (s *Store) FindJoinToken(ctx context.Context, hash []byte) (JoinToken, error) {
	var token JoinToken
	err := s.db.QueryRowContext(ctx, `SELECT users.name, access_tokens.name, access_tokens.id, `+joinTokenUsable+`
		FROM join_tokens
			JOIN access_tokens ON access_tokens.id = join_tokens.access_token_id
			JOIN users ON users.id = access_tokens.user_id
		WHERE join_tokens.hash = ?`, hash).Scan(&token.User, &token.AccessTokenName, &token.AccessTokenID, &token.Usable)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return JoinToken{}, ErrNotFound
	case err != nil:
		return JoinToken{}, err
	}
	return token, nil
}

// ErrUnusable means that no machine can join with a join token.
var ErrUnusable = errors.New("join token not usable")

// AddMachine adds a machine that joins with the join token with a hash, which
// is then used up, and adds entry to the audit log. It returns ErrUnusable if the
// join token cannot be used, and ErrNameTaken if another machine has the same
// name, which leaves the join token as it was.
func (s *Store) AddMachine(ctx context.Context, joinToken []byte, machine Machine, entry AuditEntry) error {
	return s.inTransaction(ctx, func(tx *sql.Tx) error {
		used, err := changesRow(ctx, tx, `UPDATE join_tokens SET used_at = unixepoch() WHERE hash = ? AND `+joinTokenUsable, joinToken)
		if err != nil {
			return err
		}
		if !used {
			return ErrUnusable
		}
		added, err := changesRow(ctx, tx, `INSERT INTO machines (name, architecture, podman_version, fingerprint, last_seen_at)
			VALUES (?, ?, ?, ?, unixepoch())
			ON CONFLICT (name) WHERE removed_at IS NULL DO NOTHING`, machine.Name, machine.Architecture, machine.PodmanVersion, machine.Fingerprint[:])
		if err != nil {
			return err
		}
		if !added {
			return ErrNameTaken
		}
		return addAuditEntry(ctx, tx, entry)
	})
}

const machineColumns = `name, architecture, podman_version, fingerprint, last_seen_at, removed_at IS NOT NULL,
	refusal_id, refused_reason, refused_number, refused_without`

// scannedFingerprint reads a fingerprint from the database.
type scannedFingerprint [sha256.Size]byte

func (f *scannedFingerprint) Scan(value any) error {
	content, isBlob := value.([]byte)
	if !isBlob {
		return fmt.Errorf("a fingerprint is of the type %T", value)
	}
	if len(content) != len(f) {
		return fmt.Errorf("the size of a fingerprint is %d instead of %d bytes", len(content), len(f))
	}
	copy(f[:], content)
	return nil
}

func scanMachine(scan func(...any) error) (Machine, error) {
	var machine Machine
	var lastSeen int64
	var refusalID, refusedReason, refusedWithout sql.NullString
	var refusedNumber sql.NullInt64
	if err := scan(&machine.Name, &machine.Architecture, &machine.PodmanVersion,
		(*scannedFingerprint)(&machine.Fingerprint), &lastSeen, &machine.Removed,
		&refusalID, &refusedReason, &refusedNumber, &refusedWithout); err != nil {
		return Machine{}, err
	}
	if refusalID.Valid {
		machine.Refusal = &Refusal{ID: refusalID.String, Reason: refusedReason.String, Number: refusedNumber.Int64}
		if err := json.Unmarshal([]byte(refusedWithout.String), &machine.Refusal.Without); err != nil {
			return Machine{}, fmt.Errorf("the refusal of the machine %s is damaged: %w", machine.Name, err)
		}
	}
	machine.LastSeen = time.Unix(lastSeen, 0).UTC()
	return machine, nil
}

// FindMachine returns the machine whose certificate has a fingerprint, even if
// it was removed, or ErrNotFound.
func (s *Store) FindMachine(ctx context.Context, fingerprint [sha256.Size]byte) (Machine, error) {
	machine, err := scanMachine(s.db.QueryRowContext(ctx, `SELECT `+machineColumns+` FROM machines WHERE fingerprint = ?`, fingerprint[:]).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return Machine{}, ErrNotFound
	}
	return machine, err
}

// findMachine returns the machine with a name, or ErrNotFound.
func findMachine(ctx context.Context, db querier, name string) (Machine, error) {
	machine, err := scanMachine(db.QueryRowContext(ctx, `SELECT `+machineColumns+` FROM machines WHERE name = ? AND removed_at IS NULL`, name).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return Machine{}, ErrNotFound
	}
	return machine, err
}

// RemoveMachine removes the machine whose certificate has a fingerprint. Another one can
// then have its name.
func (c *InstallationChange) RemoveMachine(ctx context.Context, fingerprint [sha256.Size]byte) error {
	_, err := c.tx.ExecContext(ctx, `UPDATE machines SET removed_at = unixepoch() WHERE fingerprint = ?`, fingerprint[:])
	return err
}

// UpdateMachine replaces what the store keeps of the machine whose certificate
// has a fingerprint, except its name and when it was last seen.
func (s *Store) UpdateMachine(ctx context.Context, fingerprint [sha256.Size]byte, architecture, podmanVersion string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE machines SET architecture = ?, podman_version = ? WHERE fingerprint = ?`,
		architecture, podmanVersion, fingerprint[:])
	return err
}

// SawMachine keeps when the machine whose certificate has a fingerprint was seen,
// unless it was seen after that.
func (s *Store) SawMachine(ctx context.Context, fingerprint [sha256.Size]byte, at time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE machines SET last_seen_at = max(last_seen_at, ?) WHERE fingerprint = ?`, at.Unix(), fingerprint[:])
	return err
}

// An agent is refused if it does not have all that its machine had.
var (
	// ErrOldNumber means that an agent shows a number that is not the right one.
	ErrOldNumber = errors.New("not the number of the last connection")
	// ErrMissingPermission means that an agent does not have the permission for an
	// operation that the machine was allowed to begin, or does not know what the operation
	// did to the app since.
	ErrMissingPermission = errors.New("an operation without its permission, or without all its steps")
)

// RefusedAgentError means that an agent does not have all that its machine had.
type RefusedAgentError struct {
	Reason  error    // ErrOldNumber or ErrMissingPermission
	Without []string // IDs of the operations of which it has no record, or an old one, which can also be so for an old number
}

func (e RefusedAgentError) Error() string { return e.Reason.Error() }

func (e RefusedAgentError) Unwrap() error { return e.Reason }

// OfferNumber gives the next number to the agent of the machine whose certificate
// has a fingerprint, if it has all that the machine had: the right number, and what the
// server knows of each operation that was allowed and did not end. The right number
// is the one of the last connection, or the last one that was offered, because the
// connection can break after the agent kept it and before it said so. An agent that
// never got a number shows 0.
//
// It returns a RefusedAgentError if the agent does not have all.
func (s *Store) OfferNumber(ctx context.Context, fingerprint [sha256.Size]byte, shown, next int64, kept app.Kept) error {
	return s.inTransaction(ctx, func(tx *sql.Tx) error {
		unfinished, err := operationsInOutline(ctx, tx, unfinishedOfMachine, fingerprint[:])
		if err != nil {
			return err
		}
		without := []string{}
		for i := range unfinished {
			o := &unfinished[i]
			steps := make([]app.Step, 0, len(o.Steps))
			for _, s := range o.Steps {
				steps = append(steps, s.Step)
			}
			if o.Allowed && !kept[o.ID].Knows(steps) {
				without = append(without, o.ID)
			}
		}
		// What the agent shows is what it has, so the other one is old from now on.
		offered, err := changesRow(ctx, tx, `UPDATE machines SET number = ?1, offered_number = ?2, `+withoutRefusal+`
			WHERE fingerprint = ?3 AND (coalesce(number, 0) = ?1 OR offered_number = ?1)`, shown, next, fingerprint[:])
		switch {
		case err != nil:
			return err
		case !offered:
			return RefusedAgentError{ErrOldNumber, without}
		case len(without) > 0:
			return RefusedAgentError{ErrMissingPermission, without} // which undoes the offer
		default:
			return nil
		}
	})
}

// withoutRefusal says that no agent of a machine is refused.
const withoutRefusal = `refusal_id = NULL, refused_reason = NULL, refused_number = NULL, refused_without = NULL`

// KeptNumber records that the agent of a machine has the number that it was
// offered. The one before is old from now on.
func (s *Store) KeptNumber(ctx context.Context, fingerprint [sha256.Size]byte, number int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE machines SET number = offered_number, offered_number = NULL
		WHERE fingerprint = ? AND offered_number = ?`, fingerprint[:], number)
	return err
}

// RefuseAgent keeps which agent of a machine was refused, and why.
func (s *Store) RefuseAgent(ctx context.Context, fingerprint [sha256.Size]byte, refusal Refusal) error {
	without, err := json.Marshal(refusal.Without)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `UPDATE machines SET refusal_id = ?, refused_reason = ?, refused_number = ?, refused_without = ? WHERE fingerprint = ?`,
		refusal.ID, refusal.Reason, refusal.Number, string(without), fingerprint[:])
	return err
}

// ErrOtherRefusal means that the agent of a machine was not refused, or that
// another one was since, or for another reason.
var ErrOtherRefusal = errors.New("not the last refusal of the machine")

// AcceptAgent makes the number of the agent that was refused the right one for
// the machine with a name, and returns why it was refused. It calls abandon with each
// operation that the agent has no permission for. It returns ErrNotFound if no machine
// has the name, and ErrOtherRefusal if the last refusal is not the one with this ID.
func (c *InstallationChange) AcceptAgent(ctx context.Context, name, refusalID string, abandon func(*OperationChange) error) (reason string, err error) {
	machine, err := findMachine(ctx, c.tx, name)
	if err != nil {
		return "", err
	}
	if machine.Refusal == nil || machine.Refusal.ID != refusalID {
		return "", ErrOtherRefusal
	}
	for _, id := range machine.Refusal.Without {
		if err := changeOperation(ctx, c.tx, c.sealer, id, abandon); err != nil && !errors.Is(err, ErrNotFound) { // it ended
			return "", err
		}
	}
	if _, err := c.tx.ExecContext(ctx, `UPDATE machines SET number = refused_number, offered_number = NULL, `+withoutRefusal+`
		WHERE fingerprint = ?`, machine.Fingerprint[:]); err != nil {
		return "", err
	}
	return machine.Refusal.Reason, nil
}

// Machines returns every machine that was not removed, by name.
func (s *Store) Machines(ctx context.Context) ([]Machine, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+machineColumns+` FROM machines WHERE removed_at IS NULL ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var machines []Machine
	for rows.Next() {
		machine, err := scanMachine(rows.Scan)
		if err != nil {
			return nil, err
		}
		machines = append(machines, machine)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return machines, nil
}
