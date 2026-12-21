package store

import (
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
		rows, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if rows == 0 {
			return nil // a user already exists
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

// ErrRevoked means that the access token that asks was revoked.
var ErrRevoked = errors.New("access token revoked")

// requireActive returns ErrRevoked if the access token with an id was revoked.
// A request can wait, already authenticated, while its access token is revoked.
// Checking in the transaction that changes the data leaves no moment in between.
func requireActive(ctx context.Context, tx *sql.Tx, id int64) error {
	var revoked bool
	if err := tx.QueryRowContext(ctx, `SELECT revoked_at IS NOT NULL FROM access_tokens WHERE id = ?`, id).Scan(&revoked); err != nil {
		return err
	}
	if revoked {
		return ErrRevoked
	}
	return nil
}

// CreateAccessToken creates an access token for a user, on behalf of the access
// token with the id by, and adds entry to the audit log. It returns ErrRevoked
// if by was revoked, ErrNotFound if there is no such user, and ErrNameTaken if
// another access token has the same name.
func (s *Store) CreateAccessToken(ctx context.Context, by int64, token AccessToken, hash []byte, entry AuditEntry) error {
	return s.inTransaction(ctx, func(tx *sql.Tx) error {
		if err := requireActive(ctx, tx, by); err != nil {
			return err
		}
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
	rows, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if rows == 0 {
		return ErrNameTaken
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

// RevokeAccessToken revokes the access token with a name, on behalf of the
// access token with the id by, and adds entry to the audit log. It returns
// ErrRevoked if by was revoked, ErrNotFound if no access token has the name,
// and ErrLastAdmin instead of revoking the last access token with admin
// permission.
func (s *Store) RevokeAccessToken(ctx context.Context, by int64, name string, entry AuditEntry) error {
	return s.inTransaction(ctx, func(tx *sql.Tx) error {
		if err := requireActive(ctx, tx, by); err != nil {
			return err
		}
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
// or ErrNotFound. The id tells the access token apart for as long as the data
// exists, while its name can go to another once it is revoked.
func (s *Store) FindAccessToken(ctx context.Context, hash []byte) (id int64, token AccessToken, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT access_tokens.id, access_tokens.name, users.name, access_tokens.permission,
			access_tokens.revoked_at IS NOT NULL
		FROM access_tokens JOIN users ON users.id = access_tokens.user_id
		WHERE access_tokens.hash = ?`, hash).Scan(&id, &token.Name, &token.User, &token.Permission, &token.Revoked)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return 0, AccessToken{}, ErrNotFound
	case err != nil:
		return 0, AccessToken{}, err
	}
	return id, token, nil
}
