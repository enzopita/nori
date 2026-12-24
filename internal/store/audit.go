package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"time"

	"github.com/enzopita/nori/internal/app"
)

// Written is something in JSON as an entry of the audit log keeps it, which is as it
// was at that moment. It is empty if the entry has none.
type Written[T any] string

// write writes something that has only numbers, texts and booleans, which cannot fail.
func write[T any](value T) Written[T] {
	text, _ := json.Marshal(value) //nolint:errcheck // see above
	return Written[T](text)
}

// Read returns what was written, or nil if there is nothing.
func (w Written[T]) Read() (*T, error) {
	if w == "" {
		return nil, nil //nolint:nilnil // most entries of the audit log have none
	}
	value := new(T)
	if err := json.Unmarshal([]byte(w), value); err != nil {
		return nil, fmt.Errorf("an entry of the audit log is damaged: %w", err)
	}
	return value, nil
}

// WrittenRelaxed returns what an action relaxes as an entry of the audit log keeps it,
// which is nothing if it relaxes nothing.
func WrittenRelaxed(relaxed app.RelaxedByAction) Written[app.RelaxedByAction] {
	if !relaxed.Any() {
		return ""
	}
	return write(relaxed)
}

// AuditEntry is one entry of the audit log. Entries are only ever added.
type AuditEntry struct {
	Time            time.Time // set by the store
	User            string    // empty if nobody could be identified
	AccessTokenName string
	AccessTokenID   int64 // 0 without an access token
	// AccessTokenScope is what that access token covered at that moment.
	AccessTokenScope Written[Scope]
	Action           string
	Target           string
	// GrantedScope is what a new access token covers. Only an entry that created one
	// has it.
	GrantedScope Written[Scope]
	// Operation is the ID of the operation that the action started, or empty if it
	// started none. The entry with the result of the operation has the same one.
	Operation string
	// Relaxed is which protections the action relaxed in an app, or in the ones of an
	// import, or would have if it was not denied.
	Relaxed Written[app.RelaxedByAction]
	Result  string
	// Repeats is how many times the same happened again since the entry before
	// that says it, or 0 if this entry is about a single time.
	Repeats int64
}

// AddAuditEntry adds an entry to the audit log.
func (s *Store) AddAuditEntry(ctx context.Context, entry AuditEntry) error {
	return s.inTransaction(ctx, func(tx *sql.Tx) error { return addAuditEntry(ctx, tx, entry) })
}

func addAuditEntry(ctx context.Context, tx *sql.Tx, entry AuditEntry) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO audit_log
			(time, user_name, access_token_name, access_token_id, access_token_scope, action, target, granted_scope,
			operation_id, relaxed, result, repeats)
		VALUES (unixepoch(), ?, ?, ?, ?, ?, ?, ?, ?, nullif(?, ''), ?, ?)`,
		entry.User, entry.AccessTokenName, entry.AccessTokenID, entry.AccessTokenScope, entry.Action, entry.Target, entry.GrantedScope,
		entry.Operation, entry.Relaxed, entry.Result, entry.Repeats)
	return err
}

// AuditPage is a part of the audit log.
type AuditPage struct {
	Entries []AuditEntry // oldest first
	Older   int64        // what gives the page before this one, or 0 if this one has the first entry
}

// AuditLog returns the newest entries of the audit log, or the ones right before
// a page if older is what it has in Older.
func (s *Store) AuditLog(ctx context.Context, older int64, limit int) (AuditPage, error) {
	if older == 0 {
		older = math.MaxInt64
	}
	// One entry more than the limit tells whether there are older ones.
	rows, err := s.db.QueryContext(ctx, `SELECT id, time, user_name, access_token_name, access_token_id, access_token_scope, action, target, granted_scope,
			operation_id, coalesce(relaxed, ''), result, repeats
		FROM audit_log WHERE id < ? ORDER BY id DESC LIMIT ?`, older, limit+1)
	if err != nil {
		return AuditPage{}, err
	}
	defer rows.Close()
	var page AuditPage
	var oldest int64
	for rows.Next() {
		if len(page.Entries) == limit {
			page.Older = oldest
			break
		}
		var e AuditEntry
		var unix int64
		if err := rows.Scan(&oldest, &unix, &e.User, &e.AccessTokenName, &e.AccessTokenID, &e.AccessTokenScope,
			&e.Action, &e.Target, &e.GrantedScope, &e.Operation, &e.Relaxed, &e.Result, &e.Repeats); err != nil {
			return AuditPage{}, err
		}
		e.Time = time.Unix(unix, 0).UTC()
		page.Entries = append(page.Entries, e)
	}
	if err := rows.Err(); err != nil {
		return AuditPage{}, err
	}
	slices.Reverse(page.Entries) // the newest came first
	return page, nil
}
