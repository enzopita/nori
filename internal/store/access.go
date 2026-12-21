package store

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
)

// AccessToken is what the store keeps of an access token, besides its hash.
type AccessToken struct {
	Name       string
	User       string // name of the user it acts for
	Permission string
	Revoked    bool
}

// CreateFirstUser creates the user of an access token, and the token, unless a
// user already exists. It reports whether it did, and adds entry to the audit
// log if it did. Nothing is created if beforeSaving fails.
func (s *Store) CreateFirstUser(ctx context.Context, token AccessToken, hash []byte, entry AuditEntry, beforeSaving func() error) (created bool, err error) {
	err = s.inTransaction(ctx, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, `INSERT INTO users (name) SELECT ? WHERE NOT EXISTS (SELECT 1 FROM users)`, token.User)
		if err != nil {
			return err
		}
		if rows, err := result.RowsAffected(); err != nil || rows == 0 {
			return err
		}
		if err := createAccessToken(ctx, tx, token, hash); err != nil {
			return err
		}
		if err := addAuditEntry(ctx, tx, entry); err != nil {
			return err
		}
		created = true
		return beforeSaving()
	})
	return created && err == nil, err
}

// ErrNameTaken means that another access token has the same name.
var ErrNameTaken = errors.New("name taken")

// CreateAccessToken creates an access token for a user, and adds entry to the
// audit log. It returns ErrNotFound if there is no such user, and ErrNameTaken
// if another access token has the same name.
func (s *Store) CreateAccessToken(ctx context.Context, token AccessToken, hash []byte, entry AuditEntry) error {
	return s.inTransaction(ctx, func(tx *sql.Tx) error {
		if err := createAccessToken(ctx, tx, token, hash); err != nil {
			return err
		}
		return addAuditEntry(ctx, tx, entry)
	})
}

func createAccessToken(ctx context.Context, tx *sql.Tx, token AccessToken, hash []byte) error {
	var user int64
	err := tx.QueryRowContext(ctx, `SELECT id FROM users WHERE name = ?`, token.User).Scan(&user)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO access_tokens (user_id, name, permission, hash) VALUES (?, ?, ?, ?)
		ON CONFLICT (name) WHERE revoked_at IS NULL DO NOTHING`, user, token.Name, token.Permission, hash)
	if err != nil {
		return err
	}
	if rows, err := result.RowsAffected(); err != nil || rows == 0 {
		return cmp.Or(err, ErrNameTaken)
	}
	return nil
}

// AccessTokens returns every access token that is not revoked, by name.
func (s *Store) AccessTokens(ctx context.Context) ([]AccessToken, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT access_tokens.name, users.name, access_tokens.permission
		FROM access_tokens JOIN users ON users.id = access_tokens.user_id
		WHERE access_tokens.revoked_at IS NULL
		ORDER BY access_tokens.name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var tokens []AccessToken
	for rows.Next() {
		var token AccessToken
		if err := rows.Scan(&token.Name, &token.User, &token.Permission); err != nil {
			return nil, err
		}
		tokens = append(tokens, token)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return tokens, nil
}

// ErrLastAdmin means that an access token is the last one with admin
// permission. Without it, nobody could manage access anymore.
var ErrLastAdmin = errors.New("last access token with admin permission")

// RevokeAccessToken revokes the access token with a name, and adds entry to the
// audit log. It returns ErrNotFound if there is none, and ErrLastAdmin instead
// of revoking the last access token with admin permission.
func (s *Store) RevokeAccessToken(ctx context.Context, name string, entry AuditEntry) error {
	return s.inTransaction(ctx, func(tx *sql.Tx) error {
		var admins int
		var permission string
		err := tx.QueryRowContext(ctx, `SELECT permission,
				(SELECT count(*) FROM access_tokens WHERE permission = 'admin' AND revoked_at IS NULL)
			FROM access_tokens WHERE name = ? AND revoked_at IS NULL`, name).Scan(&permission, &admins)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			return ErrNotFound
		case err != nil:
			return err
		case permission == "admin" && admins == 1:
			return ErrLastAdmin
		}
		if _, err := tx.ExecContext(ctx, `UPDATE access_tokens SET revoked_at = unixepoch()
			WHERE name = ? AND revoked_at IS NULL`, name); err != nil {
			return err
		}
		return addAuditEntry(ctx, tx, entry)
	})
}

// FindAccessToken returns the access token with a hash, even if it is revoked,
// or ErrNotFound.
func (s *Store) FindAccessToken(ctx context.Context, hash []byte) (AccessToken, error) {
	var token AccessToken
	err := s.db.QueryRowContext(ctx, `SELECT access_tokens.name, users.name, access_tokens.permission,
			access_tokens.revoked_at IS NOT NULL
		FROM access_tokens JOIN users ON users.id = access_tokens.user_id
		WHERE access_tokens.hash = ?`, hash).Scan(&token.Name, &token.User, &token.Permission, &token.Revoked)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return AccessToken{}, ErrNotFound
	case err != nil:
		return AccessToken{}, err
	}
	return token, nil
}
