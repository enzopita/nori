// Package store keeps everything the server remembers in one SQLite file. No
// other package knows about SQLite.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"

	_ "modernc.org/sqlite" // registers the "sqlite" driver
)

// ErrNotFound means that the store has no such record.
var ErrNotFound = errors.New("not found")

const databaseName = "nori.db"

// migrations bring a database from any earlier version to the current one. A
// released migration never changes: add a new one instead.
var migrations = []string{
	`CREATE TABLE certificate_authority (
		id          INTEGER PRIMARY KEY CHECK (id = 1),
		certificate BLOB NOT NULL,
		sealed_key  BLOB NOT NULL
	) STRICT;
	CREATE TABLE users (
		id   INTEGER PRIMARY KEY,
		name TEXT NOT NULL UNIQUE
	) STRICT;
	CREATE TABLE access_tokens (
		id         INTEGER PRIMARY KEY,
		user_id    INTEGER NOT NULL REFERENCES users (id),
		permission TEXT NOT NULL CHECK (permission IN ('read', 'operate', 'admin')),
		hash       BLOB NOT NULL UNIQUE
	) STRICT;`,
	// Access tokens get a name. Until now, the only one was the one of the
	// first start. SQLite adds a column that cannot be null only with a default,
	// which would outlive this migration, so the table is made again. A revoked
	// token is kept, so that the audit log can name it when someone still uses
	// it. Its name can go to a new token.
	`CREATE TABLE named_access_tokens (
		id         INTEGER PRIMARY KEY,
		user_id    INTEGER NOT NULL REFERENCES users (id),
		name       TEXT NOT NULL,
		permission TEXT NOT NULL CHECK (permission IN ('read', 'operate', 'admin')),
		hash       BLOB NOT NULL UNIQUE,
		revoked_at INTEGER
	) STRICT;
	INSERT INTO named_access_tokens (id, user_id, name, permission, hash)
		SELECT id, user_id, 'first', permission, hash FROM access_tokens;
	DROP TABLE access_tokens;
	ALTER TABLE named_access_tokens RENAME TO access_tokens;
	CREATE UNIQUE INDEX access_token_names ON access_tokens (name) WHERE revoked_at IS NULL;`,
	// Entries keep names rather than references, so that they stay as they
	// were written.
	`CREATE TABLE audit_log (
		id                INTEGER PRIMARY KEY,
		time              INTEGER NOT NULL DEFAULT (unixepoch()),
		user_name         TEXT NOT NULL,
		access_token_name TEXT NOT NULL,
		action            TEXT NOT NULL,
		target            TEXT NOT NULL,
		result            TEXT NOT NULL
	) STRICT;`,
	// A join token that was used or that expired is kept, so that the audit log
	// can say who created it when someone still uses it.
	`CREATE TABLE join_tokens (
		id              INTEGER PRIMARY KEY,
		access_token_id INTEGER NOT NULL REFERENCES access_tokens (id),
		hash            BLOB NOT NULL UNIQUE,
		expires_at      INTEGER NOT NULL,
		used_at         INTEGER
	) STRICT;
	CREATE TABLE machines (
		id             INTEGER PRIMARY KEY,
		name           TEXT NOT NULL UNIQUE,
		architecture   TEXT NOT NULL,
		podman_version TEXT NOT NULL,
		fingerprint    BLOB NOT NULL UNIQUE
	) STRICT;`,
	// Machines get the time when they were last seen. For the ones that are there
	// already, that is when they joined, which the audit log says. A machine that
	// was removed is kept, so that the audit log can name it when its agent still
	// connects. Its name can go to a new machine.
	`CREATE TABLE seen_machines (
		id             INTEGER PRIMARY KEY,
		name           TEXT NOT NULL,
		architecture   TEXT NOT NULL,
		podman_version TEXT NOT NULL,
		fingerprint    BLOB NOT NULL UNIQUE,
		last_seen_at   INTEGER NOT NULL,
		removed_at     INTEGER
	) STRICT;
	INSERT INTO seen_machines (id, name, architecture, podman_version, fingerprint, last_seen_at)
		SELECT id, name, architecture, podman_version, fingerprint,
			(SELECT max(time) FROM audit_log
				WHERE action = 'join-machine' AND target = machines.name AND result = 'success')
		FROM machines;
	DROP TABLE machines;
	ALTER TABLE seen_machines RENAME TO machines;
	CREATE UNIQUE INDEX machine_names ON machines (name) WHERE removed_at IS NULL;`,
}

// Store is an open database.
type Store struct {
	db     *sql.DB
	sealer sealer
}

// Open opens the data in dir, creating it when dir has none. Only the current
// user can read what it creates.
func Open(ctx context.Context, dir string) (*Store, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, databaseName)
	sealer, err := openSealer(dir, path)
	if err != nil {
		return nil, err
	}

	// SQLite would create the file readable by everyone, and gives its other
	// files the permissions of this one.
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := file.Close(); err != nil {
		return nil, err
	}

	dsn := url.URL{Scheme: "file", Path: filepath.ToSlash(path), RawQuery: url.Values{
		"_pragma": {"busy_timeout(5000)", "journal_mode(WAL)", "foreign_keys(1)"},
		"_txlock": {"immediate"},
	}.Encode()}
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		return nil, err
	}
	s := &Store{db: db, sealer: sealer}
	if err := s.migrate(ctx); err != nil {
		return nil, errors.Join(fmt.Errorf("open %s: %w", path, err), db.Close())
	}
	return s, nil
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

func (s *Store) migrate(ctx context.Context) error {
	return s.inTransaction(ctx, func(tx *sql.Tx) error {
		var version int
		if err := tx.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil {
			return err
		}
		if version < 0 {
			return fmt.Errorf("the data is damaged: its version is %d", version)
		}
		if version > len(migrations) {
			return errors.New("the data was written by a newer version of Nori")
		}
		if version == len(migrations) {
			return nil
		}
		for _, migration := range migrations[version:] {
			if _, err := tx.ExecContext(ctx, migration); err != nil {
				return err
			}
		}
		_, err := tx.ExecContext(ctx, fmt.Sprintf(`PRAGMA user_version = %d`, len(migrations)))
		return err
	})
}

func (s *Store) inTransaction(ctx context.Context, do func(*sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := do(tx); err != nil {
		return errors.Join(err, tx.Rollback())
	}
	return tx.Commit()
}

// changesRow runs a statement, and reports whether it changed any row.
func changesRow(ctx context.Context, tx *sql.Tx, statement string, args ...any) (bool, error) {
	result, err := tx.ExecContext(ctx, statement, args...)
	if err != nil {
		return false, err
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	return rows > 0, nil
}
