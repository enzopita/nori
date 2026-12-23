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

	"github.com/enzopita/nori/internal/private"
)

// ErrNotFound means that the store has no such record.
var ErrNotFound = errors.New("not found")

const databaseName = "nori.db"

// firstVersion is the version of the data that the first migration makes. Nori
// does not read the ones before it, which no release had.
const firstVersion = 7

// migrations bring a database from any version since the first one to the current
// one. A released migration never changes: add a new one instead.
var migrations = []string{
	// A revoked access token, a join token that was used or that expired, and a
	// machine that was removed are kept, so that the audit log can name them when
	// someone still uses them. The name of the access token or of the machine can
	// go to a new one, but the ID of an access token never does. Entries of the
	// audit log keep names rather than references, so that they stay as they were
	// written.
	`CREATE TABLE certificate_authority (
		id                INTEGER PRIMARY KEY CHECK (id = 1),
		mldsa_certificate BLOB NOT NULL,
		sealed_mldsa_key  BLOB NOT NULL,
		ecdsa_certificate BLOB NOT NULL,
		sealed_ecdsa_key  BLOB NOT NULL
	) STRICT;
	CREATE TABLE users (
		id   INTEGER PRIMARY KEY,
		name TEXT NOT NULL UNIQUE
	) STRICT;
	CREATE TABLE access_tokens (
		id         INTEGER PRIMARY KEY,
		user_id    INTEGER NOT NULL REFERENCES users (id),
		name       TEXT NOT NULL,
		permission TEXT NOT NULL CHECK (permission IN ('read', 'operate', 'admin')),
		hash       BLOB NOT NULL UNIQUE,
		revoked_at INTEGER
	) STRICT;
	CREATE UNIQUE INDEX access_token_names ON access_tokens (name) WHERE revoked_at IS NULL;
	CREATE TABLE join_tokens (
		id              INTEGER PRIMARY KEY,
		access_token_id INTEGER NOT NULL REFERENCES access_tokens (id),
		hash            BLOB NOT NULL UNIQUE,
		expires_at      INTEGER NOT NULL,
		used_at         INTEGER
	) STRICT;
	CREATE TABLE machines (
		id             INTEGER PRIMARY KEY,
		name           TEXT NOT NULL,
		architecture   TEXT NOT NULL,
		podman_version TEXT NOT NULL,
		fingerprint    BLOB NOT NULL UNIQUE,
		last_seen_at   INTEGER NOT NULL,
		removed_at     INTEGER
	) STRICT;
	CREATE UNIQUE INDEX machine_names ON machines (name) WHERE removed_at IS NULL;
	CREATE TABLE audit_log (
		id                INTEGER PRIMARY KEY,
		time              INTEGER NOT NULL,
		user_name         TEXT NOT NULL,
		access_token_name TEXT NOT NULL,
		access_token_id   INTEGER NOT NULL, -- 0 without an access token
		action            TEXT NOT NULL,
		target            TEXT NOT NULL,
		result            TEXT NOT NULL,
		repeats           INTEGER NOT NULL
	) STRICT;`,
	// A project that was removed is kept, so that its ID never goes to another one.
	// Its name and its range of user IDs can.
	`CREATE TABLE projects (
		id         INTEGER PRIMARY KEY,
		name       TEXT NOT NULL,
		id_range   INTEGER NOT NULL CHECK (id_range BETWEEN 0 AND 255),
		removed_at INTEGER
	) STRICT;
	CREATE UNIQUE INDEX project_names ON projects (name) WHERE removed_at IS NULL;
	CREATE UNIQUE INDEX project_id_ranges ON projects (id_range) WHERE removed_at IS NULL;`,
	// An access token covers the whole installation, or only its projects, and none
	// if it has none. Every one that was there covers the installation. A table that
	// another one refers to can be made again only while nothing refers to it. In the
	// audit log, a scope is empty if there is no access token, or if none was created.
	`CREATE TABLE new_access_tokens (
		id         INTEGER PRIMARY KEY,
		user_id    INTEGER NOT NULL REFERENCES users (id),
		name       TEXT NOT NULL,
		permission TEXT NOT NULL CHECK (permission IN ('read', 'operate', 'admin')),
		scope      TEXT NOT NULL CHECK (scope IN ('installation', 'projects')),
		hash       BLOB NOT NULL UNIQUE,
		revoked_at INTEGER
	) STRICT;
	INSERT INTO new_access_tokens (id, user_id, name, permission, scope, hash, revoked_at)
		SELECT id, user_id, name, permission, 'installation', hash, revoked_at FROM access_tokens;
	CREATE TABLE new_join_tokens (
		id              INTEGER PRIMARY KEY,
		access_token_id INTEGER NOT NULL REFERENCES new_access_tokens (id),
		hash            BLOB NOT NULL UNIQUE,
		expires_at      INTEGER NOT NULL,
		used_at         INTEGER
	) STRICT;
	INSERT INTO new_join_tokens (id, access_token_id, hash, expires_at, used_at)
		SELECT id, access_token_id, hash, expires_at, used_at FROM join_tokens;
	DROP TABLE join_tokens;
	DROP TABLE access_tokens;
	ALTER TABLE new_access_tokens RENAME TO access_tokens; -- also where new_join_tokens refers to it
	ALTER TABLE new_join_tokens RENAME TO join_tokens;
	CREATE UNIQUE INDEX access_token_names ON access_tokens (name) WHERE revoked_at IS NULL;
	CREATE TABLE access_token_projects (
		access_token_id INTEGER NOT NULL REFERENCES access_tokens (id),
		project_id      INTEGER NOT NULL REFERENCES projects (id),
		PRIMARY KEY (access_token_id, project_id)
	) STRICT, WITHOUT ROWID;
	CREATE TABLE new_audit_log (
		id                 INTEGER PRIMARY KEY,
		time               INTEGER NOT NULL,
		user_name          TEXT NOT NULL,
		access_token_name  TEXT NOT NULL,
		access_token_id    INTEGER NOT NULL, -- 0 without an access token
		access_token_scope TEXT NOT NULL,
		action             TEXT NOT NULL,
		target             TEXT NOT NULL,
		granted_scope      TEXT NOT NULL,
		result             TEXT NOT NULL,
		repeats            INTEGER NOT NULL
	) STRICT;
	INSERT INTO new_audit_log
		SELECT id, time, user_name, access_token_name, access_token_id, iif(access_token_id = 0, '', '{"installation":true}'),
			action, target, iif(action = 'create-access-token' AND result = 'success', '{"installation":true}', ''), result, repeats
		FROM audit_log;
	DROP TABLE audit_log;
	ALTER TABLE new_audit_log RENAME TO audit_log;`,
	// The last connection of a machine gave its agent a number, and the next one
	// has to show it. The offered number is one that the agent may have or not,
	// because the connection broke before it said so. Both are NULL until there is
	// one. The refused columns are of the agent that was refused last, unless one
	// was accepted since.
	`ALTER TABLE machines ADD COLUMN number INTEGER;
	ALTER TABLE machines ADD COLUMN offered_number INTEGER;
	ALTER TABLE machines ADD COLUMN refused_number INTEGER;
	ALTER TABLE machines ADD COLUMN refused_reason TEXT;
	ALTER TABLE machines ADD COLUMN refusal_id TEXT;`,
}

// Store is an open database.
type Store struct {
	db     *sql.DB
	sealer sealer
	files  []string // where the data and its key are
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
	// SQLite keeps the newest data in the second file, and creates the third with it.
	files := []string{path, path + "-wal", path + "-shm", filepath.Join(dir, keyName)}
	s := &Store{db: db, sealer: sealer, files: files}
	if err := s.migrate(ctx, dir); err != nil {
		return nil, errors.Join(fmt.Errorf("open %s: %w", path, err), db.Close())
	}
	return s, nil
}

// Exposed returns the files with the data, or with its key, that other users can
// read.
func (s *Store) Exposed() []string { return private.Exposed(s.files...) }

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

func (s *Store) migrate(ctx context.Context, dir string) error {
	return s.inTransaction(ctx, func(tx *sql.Tx) error {
		var version int
		if err := tx.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil {
			return err
		}
		const none = 0 // the version of a database that was just created
		current := firstVersion + len(migrations) - 1
		if version < none {
			return fmt.Errorf("the data is damaged: its version is %d", version)
		}
		if version > current {
			return errors.New("the data was written by a newer version of Nori")
		}
		if version == current {
			return nil
		}
		if version > none && version < firstVersion {
			return fmt.Errorf("the data was written by an older version of Nori, and this one cannot use it. "+
				"Move %s away to start with new data", dir)
		}
		done := max(version-firstVersion+1, 0)
		for _, migration := range migrations[done:] {
			if _, err := tx.ExecContext(ctx, migration); err != nil {
				return err
			}
		}
		_, err := tx.ExecContext(ctx, fmt.Sprintf(`PRAGMA user_version = %d`, current))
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
