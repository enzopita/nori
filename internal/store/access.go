package store

import (
	"context"
	"database/sql"
)

// CreateFirstUser creates a user with an access token, unless a user already
// exists. It reports whether it did.
func (s *Store) CreateFirstUser(ctx context.Context, name, permission string, tokenHash []byte) (created bool, err error) {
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
		created = true
		_, err = tx.ExecContext(ctx, `INSERT INTO access_tokens (user_id, permission, hash) VALUES (?, ?, ?)`,
			user, permission, tokenHash)
		return err
	})
	return created && err == nil, err
}
