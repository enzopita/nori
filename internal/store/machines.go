package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"time"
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

// CreateJoinToken creates a join token on behalf of the access token with the
// id by, and adds entry to the audit log. It returns ErrRevoked if by was
// revoked.
func (s *Store) CreateJoinToken(ctx context.Context, by int64, hash []byte, expiresAt time.Time, entry AuditEntry) error {
	return s.inTransaction(ctx, func(tx *sql.Tx) error {
		if err := requireActive(ctx, tx, by); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO join_tokens (access_token_id, hash, expires_at) VALUES (?, ?, ?)`,
			by, hash, expiresAt.Unix()); err != nil {
			return err
		}
		return addAuditEntry(ctx, tx, entry)
	})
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
	refusal_id, refused_reason, refused_number`

// scannedFingerprint reads a fingerprint from the database.
type scannedFingerprint [sha256.Size]byte

func (f *scannedFingerprint) Scan(value any) error {
	content, isBlob := value.([]byte)
	if !isBlob {
		return fmt.Errorf("a fingerprint is of the type %T", value)
	}
	if len(content) != len(f) {
		return fmt.Errorf("a fingerprint has %d bytes", len(content))
	}
	copy(f[:], content)
	return nil
}

func scanMachine(scan func(...any) error) (Machine, error) {
	var machine Machine
	var lastSeen int64
	var refusalID, refusedReason sql.NullString
	var refusedNumber sql.NullInt64
	if err := scan(&machine.Name, &machine.Architecture, &machine.PodmanVersion,
		(*scannedFingerprint)(&machine.Fingerprint), &lastSeen, &machine.Removed,
		&refusalID, &refusedReason, &refusedNumber); err != nil {
		return Machine{}, err
	}
	if refusalID.Valid {
		machine.Refusal = &Refusal{ID: refusalID.String, Reason: refusedReason.String, Number: refusedNumber.Int64}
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

// RemoveMachine removes the machine with a name, on behalf of the access token
// with the id by, and adds entry to the audit log. It returns the fingerprint of
// the certificate of the machine. It returns ErrRevoked if by was revoked, and
// ErrNotFound if no machine has the name.
func (s *Store) RemoveMachine(ctx context.Context, by int64, name string, entry AuditEntry) (fingerprint [sha256.Size]byte, err error) {
	err = s.inTransaction(ctx, func(tx *sql.Tx) error {
		if err := requireActive(ctx, tx, by); err != nil {
			return err
		}
		err := tx.QueryRowContext(ctx, `UPDATE machines SET removed_at = unixepoch() WHERE name = ? AND removed_at IS NULL
			RETURNING fingerprint`, name).Scan((*scannedFingerprint)(&fingerprint))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		return addAuditEntry(ctx, tx, entry)
	})
	if err != nil {
		return [sha256.Size]byte{}, err
	}
	return fingerprint, nil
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

// OfferNumber gives the next number to the agent of the machine whose certificate
// has a fingerprint, if the one that the agent shows is right: the one of the last
// connection, or the last one that was offered, because the connection can break
// after the agent kept it and before it said so. It reports whether it did. An
// agent that never got a number shows 0.
func (s *Store) OfferNumber(ctx context.Context, fingerprint [sha256.Size]byte, shown, next int64) (offered bool, err error) {
	err = s.inTransaction(ctx, func(tx *sql.Tx) error {
		// What the agent shows is what it has, so the other one is old from now on.
		offered, err = changesRow(ctx, tx, `UPDATE machines
			SET number = ?1, offered_number = ?2, refusal_id = NULL, refused_reason = NULL, refused_number = NULL
			WHERE fingerprint = ?3 AND (coalesce(number, 0) = ?1 OR offered_number = ?1)`, shown, next, fingerprint[:])
		return err
	})
	if err != nil {
		return false, err
	}
	return offered, nil
}

// KeptNumber records that the agent of a machine has the number that it was
// offered. The one before is old from now on.
func (s *Store) KeptNumber(ctx context.Context, fingerprint [sha256.Size]byte, number int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE machines SET number = offered_number, offered_number = NULL
		WHERE fingerprint = ? AND offered_number = ?`, fingerprint[:], number)
	return err
}

// RefuseAgent keeps which agent of a machine was refused, and why.
func (s *Store) RefuseAgent(ctx context.Context, fingerprint [sha256.Size]byte, refusal Refusal) error {
	_, err := s.db.ExecContext(ctx, `UPDATE machines SET refusal_id = ?, refused_reason = ?, refused_number = ? WHERE fingerprint = ?`,
		refusal.ID, refusal.Reason, refusal.Number, fingerprint[:])
	return err
}

// ErrOtherRefusal means that the agent of a machine was not refused, or that
// another one was since, or for another reason.
var ErrOtherRefusal = errors.New("not the last refusal of the machine")

// AcceptAgent makes the number of the agent that was refused the right one for
// the machine with a name, on behalf of the access token with the id by, and adds
// entry to the audit log. It returns ErrRevoked if by was revoked, ErrNotFound if
// no machine has the name, and ErrOtherRefusal if the last refusal is not the one
// with this ID.
func (s *Store) AcceptAgent(ctx context.Context, by int64, name, refusalID string, entry AuditEntry) error {
	return s.inTransaction(ctx, func(tx *sql.Tx) error {
		if err := requireActive(ctx, tx, by); err != nil {
			return err
		}
		var last sql.NullString
		err := tx.QueryRowContext(ctx, `SELECT refusal_id FROM machines WHERE name = ? AND removed_at IS NULL`, name).Scan(&last)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if !last.Valid || last.String != refusalID {
			return ErrOtherRefusal
		}
		if _, err := tx.ExecContext(ctx, `UPDATE machines
			SET number = refused_number, offered_number = NULL, refusal_id = NULL, refused_reason = NULL, refused_number = NULL
			WHERE name = ? AND removed_at IS NULL`, name); err != nil {
			return err
		}
		return addAuditEntry(ctx, tx, entry)
	})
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
