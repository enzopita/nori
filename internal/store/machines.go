package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// Machine is what the store keeps of a machine.
type Machine struct {
	Name          string
	Architecture  string
	PodmanVersion string
	Fingerprint   []byte    // of its certificate
	LastSeen      time.Time // set by the store when the machine joins
}

// JoinToken is what the store keeps of a join token, besides its hash.
type JoinToken struct {
	User            string // name of the user who created it
	AccessTokenName string // name of the access token that created it
	Usable          bool   // whether a machine can still join with it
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
	err := s.db.QueryRowContext(ctx, `SELECT users.name, access_tokens.name, `+joinTokenUsable+`
		FROM join_tokens
			JOIN access_tokens ON access_tokens.id = join_tokens.access_token_id
			JOIN users ON users.id = access_tokens.user_id
		WHERE join_tokens.hash = ?`, hash).Scan(&token.User, &token.AccessTokenName, &token.Usable)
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
			ON CONFLICT (name) DO NOTHING`, machine.Name, machine.Architecture, machine.PodmanVersion, machine.Fingerprint)
		if err != nil {
			return err
		}
		if !added {
			return ErrNameTaken
		}
		return addAuditEntry(ctx, tx, entry)
	})
}

// HasMachine reports whether a machine has the certificate with a fingerprint.
func (s *Store) HasMachine(ctx context.Context, fingerprint []byte) (bool, error) {
	var has bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM machines WHERE fingerprint = ?)`, fingerprint).Scan(&has)
	if err != nil {
		return false, err
	}
	return has, nil
}

// UpdateMachine replaces what the store keeps of the machine whose certificate
// has a fingerprint, except its name and when it was last seen.
func (s *Store) UpdateMachine(ctx context.Context, fingerprint []byte, architecture, podmanVersion string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE machines SET architecture = ?, podman_version = ? WHERE fingerprint = ?`,
		architecture, podmanVersion, fingerprint)
	return err
}

// SawMachine keeps when the machine whose certificate has a fingerprint was seen,
// unless it was seen after that.
func (s *Store) SawMachine(ctx context.Context, fingerprint []byte, at time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE machines SET last_seen_at = max(last_seen_at, ?) WHERE fingerprint = ?`, at.Unix(), fingerprint)
	return err
}

// Machines returns every machine, by name.
func (s *Store) Machines(ctx context.Context) ([]Machine, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT name, architecture, podman_version, fingerprint, last_seen_at FROM machines ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var machines []Machine
	for rows.Next() {
		var machine Machine
		var lastSeen int64
		if err := rows.Scan(&machine.Name, &machine.Architecture, &machine.PodmanVersion, &machine.Fingerprint, &lastSeen); err != nil {
			return nil, err
		}
		machine.LastSeen = time.Unix(lastSeen, 0).UTC()
		machines = append(machines, machine)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return machines, nil
}
