package store

import (
	"context"
	"database/sql"
	"slices"
	"time"
)

// AuditEntry is one entry of the audit log. Entries are only ever added.
type AuditEntry struct {
	Time            time.Time // set by the store
	User            string    // empty if nobody could be identified
	AccessTokenName string
	Action          string
	Target          string
	Result          string
}

// AddAuditEntry adds an entry to the audit log.
func (s *Store) AddAuditEntry(ctx context.Context, entry AuditEntry) error {
	return s.inTransaction(ctx, func(tx *sql.Tx) error { return addAuditEntry(ctx, tx, entry) })
}

func addAuditEntry(ctx context.Context, tx *sql.Tx, entry AuditEntry) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO audit_log (user_name, access_token_name, action, target, result)
		VALUES (?, ?, ?, ?, ?)`, entry.User, entry.AccessTokenName, entry.Action, entry.Target, entry.Result)
	return err
}

// AuditLog returns the newest entries of the audit log, oldest first.
func (s *Store) AuditLog(ctx context.Context, limit int) ([]AuditEntry, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT time, user_name, access_token_name, action, target, result
		FROM audit_log ORDER BY id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var entries []AuditEntry
	for rows.Next() {
		var e AuditEntry
		var unix int64
		if err := rows.Scan(&unix, &e.User, &e.AccessTokenName, &e.Action, &e.Target, &e.Result); err != nil {
			return nil, err
		}
		e.Time = time.Unix(unix, 0).UTC()
		entries = append(entries, e)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	slices.Reverse(entries) // the newest came first
	return entries, nil
}
