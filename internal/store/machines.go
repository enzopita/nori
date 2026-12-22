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

const machineColumns = `name, architecture, podman_version, fingerprint, last_seen_at, removed_at IS NOT NULL`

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
	if err := scan(&machine.Name, &machine.Architecture, &machine.PodmanVersion,
		(*scannedFingerprint)(&machine.Fingerprint), &lastSeen, &machine.Removed); err != nil {
		return Machine{}, err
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
