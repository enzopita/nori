package store

import (
	"context"
	"database/sql"
	"errors"
)

// CreateFirstUser creates a user with an access token, unless a user already
// exists. It reports whether it did. Nothing is created if beforeSaving fails.
func (s *Store) CreateFirstUser(ctx context.Context, name, permission string, tokenHash []byte, beforeSaving func() error) (created bool, err error) {
	err = s.inTransaction(ctx, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, `INSERT INTO users (name) SELECT ? WHERE NOT EXISTS (SELECT 1 FROM users)`, name)
		if err != nil {
			return err
		}
		if rows, err := result.RowsAffected(); err != nil || rows == 0 {
			return err
		}
		user, err := result.LastInsertId()
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO access_tokens (user_id, permission, hash) VALUES (?, ?, ?)`,
			user, permission, tokenHash); err != nil {
			return err
		}
		created = true
		return beforeSaving()
	})
	return created && err == nil, err
}

// FindAccessToken returns the user and the permission of an access token, or
// ErrNotFound.
func (s *Store) FindAccessToken(ctx context.Context, hash []byte) (user, permission string, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT users.name, access_tokens.permission
		FROM access_tokens JOIN users ON users.id = access_tokens.user_id
		WHERE access_tokens.hash = ?`, hash).Scan(&user, &permission)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrNotFound
	}
	return user, permission, err
}
