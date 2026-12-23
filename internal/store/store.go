// Package store keeps everything the server remembers in one SQLite file. No
// other package knows about SQLite.
package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	_ "modernc.org/sqlite" // registers the "sqlite" driver

	"github.com/enzopita/nori/internal/memory"
	"github.com/enzopita/nori/internal/private"
)

// ErrNotFound means that the store has no such record.
var ErrNotFound = errors.New("not found")

const databaseName = "nori.db"

// firstVersion is the version of the data that the first migration makes. Nori
// does not read the ones before it, which no release had.
const firstVersion = 80

// migrations bring a database from any version since the first one to the current
// one. A released migration never changes: add a new one instead.
var migrations = []string{
	// What was removed, revoked, used or expired is kept, so that the audit log can
	// name it when someone still uses it, and so that its ID never goes to anything
	// else. Its name can, and so can the range of user IDs of a project. Entries of
	// the audit log keep names rather than references, so that they stay as they were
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
	-- An access token covers the whole installation, or only its projects, and none
	-- if it has none.
	CREATE TABLE access_tokens (
		id         INTEGER PRIMARY KEY,
		user_id    INTEGER NOT NULL REFERENCES users (id),
		name       TEXT NOT NULL,
		permission TEXT NOT NULL CHECK (permission IN ('read', 'operate', 'admin')),
		scope      TEXT NOT NULL CHECK (scope IN ('installation', 'projects')),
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
	-- The last connection of a machine gave its agent a number, and the next one has
	-- to show it. The offered number is one that the agent may have or not, because
	-- the connection broke before it said so. Both are NULL until there is one. The
	-- refused columns are of the agent that was refused last, unless one was accepted
	-- since.
	CREATE TABLE machines (
		id             INTEGER PRIMARY KEY,
		name           TEXT NOT NULL,
		architecture   TEXT NOT NULL,
		podman_version TEXT NOT NULL,
		fingerprint    BLOB NOT NULL UNIQUE,
		last_seen_at   INTEGER NOT NULL,
		removed_at     INTEGER,
		number         INTEGER,
		offered_number INTEGER,
		refused_number INTEGER,
		refused_reason TEXT,
		refusal_id     TEXT
	) STRICT;
	CREATE UNIQUE INDEX machine_names ON machines (name) WHERE removed_at IS NULL;
	CREATE TABLE projects (
		id         TEXT PRIMARY KEY,
		name       TEXT NOT NULL,
		id_range   INTEGER NOT NULL CHECK (id_range BETWEEN 0 AND 255),
		removed_at INTEGER
	) STRICT;
	CREATE UNIQUE INDEX project_names ON projects (name) WHERE removed_at IS NULL;
	CREATE UNIQUE INDEX project_id_ranges ON projects (id_range) WHERE removed_at IS NULL;
	CREATE TABLE access_token_projects (
		access_token_id INTEGER NOT NULL REFERENCES access_tokens (id),
		project_id      TEXT NOT NULL REFERENCES projects (id),
		PRIMARY KEY (access_token_id, project_id)
	) STRICT, WITHOUT ROWID;
	-- An app has no revision while it is being created. Whether it should run is what
	-- a person wants. Whether it does, only its machine knows.
	CREATE TABLE apps (
		id         TEXT PRIMARY KEY,
		project_id TEXT NOT NULL REFERENCES projects (id),
		machine_id INTEGER NOT NULL REFERENCES machines (id),
		name       TEXT NOT NULL,
		revision   INTEGER,
		should_run INTEGER NOT NULL,
		removed_at INTEGER,
		FOREIGN KEY (id, revision) REFERENCES revisions (app_id, number)
	) STRICT;
	CREATE UNIQUE INDEX app_names ON apps (project_id, name) WHERE removed_at IS NULL;
	-- A volume belongs to a project, and not to the apps that use it.
	CREATE TABLE volumes (
		id         TEXT PRIMARY KEY,
		project_id TEXT NOT NULL REFERENCES projects (id),
		machine_id INTEGER NOT NULL REFERENCES machines (id),
		name       TEXT NOT NULL,
		removed_at INTEGER
	) STRICT;
	CREATE UNIQUE INDEX volume_names ON volumes (project_id, name) WHERE removed_at IS NULL;
	-- A document never changes, and an operation and the revision that it makes have the
	-- same one. The outline is the document without what can be large. Both are in JSON.
	-- The content is the last column, because SQLite reads all that comes before a column.
	CREATE TABLE documents (
		id      INTEGER PRIMARY KEY,
		outline TEXT NOT NULL,
		content TEXT NOT NULL
	) STRICT;
	-- An operation is about an app, about the volume that it deletes, or about a project.
	-- It is allowed once its machine wrote it down, and only from then on can the machine
	-- change anything. The document is NULL if the operation gives none to the app. The
	-- steps are a list in JSON.
	--
	-- An operation that covers several machines is about a project, has no machine, and is
	-- never allowed. Each of its parts is an operation too, which one machine carries out.
	CREATE TABLE operations (
		id         TEXT PRIMARY KEY,
		part_of    TEXT REFERENCES operations (id),
		app_id     TEXT REFERENCES apps (id),
		volume_id  TEXT REFERENCES volumes (id),
		project_id TEXT REFERENCES projects (id),
		machine_id INTEGER REFERENCES machines (id), -- only of a part that is about a project
		deletes_volumes INTEGER, -- only of one that removes a project: whether a person confirmed that
		action     TEXT NOT NULL,
		document_id INTEGER REFERENCES documents (id),
		steps      TEXT NOT NULL,
		result     TEXT NOT NULL,
		reason     TEXT NOT NULL,
		created_at INTEGER NOT NULL,
		allowed_at INTEGER,
		ended_at   INTEGER,
		CHECK ((app_id IS NOT NULL) + (volume_id IS NOT NULL) + (project_id IS NOT NULL) = 1),
		CHECK (machine_id IS NULL OR project_id IS NOT NULL AND part_of IS NOT NULL)
	) STRICT;
	CREATE INDEX operations_of_apps ON operations (app_id);
	CREATE INDEX operations_of_projects ON operations (project_id) WHERE project_id IS NOT NULL;
	CREATE INDEX parts_of_operations ON operations (part_of) WHERE part_of IS NOT NULL;
	CREATE INDEX unfinished_operations ON operations (id) WHERE ended_at IS NULL;
	CREATE INDEX deletions_of_volumes ON operations (volume_id) WHERE volume_id IS NOT NULL;
	-- An operation reserves these volumes while it runs, each one in a folder of its
	-- app. Afterwards, the revision that it made has them. They are kept by their IDs,
	-- so that no old revision ever has another volume that got the same name.
	CREATE TABLE operation_volumes (
		operation_id TEXT NOT NULL REFERENCES operations (id),
		folder       TEXT NOT NULL,
		volume_id    TEXT NOT NULL REFERENCES volumes (id),
		created      INTEGER NOT NULL, -- whether the operation created it
		from_image   INTEGER NOT NULL, -- whether it is there only because the image keeps data in the folder
		PRIMARY KEY (operation_id, folder)
	) STRICT, WITHOUT ROWID;
	CREATE INDEX operations_of_volumes ON operation_volumes (volume_id);
	-- The image is the exact version. A revision that is not ready never worked.
	CREATE TABLE revisions (
		app_id       TEXT NOT NULL REFERENCES apps (id),
		number       INTEGER NOT NULL,
		operation_id TEXT NOT NULL REFERENCES operations (id),
		document_id  INTEGER NOT NULL REFERENCES documents (id),
		image        TEXT NOT NULL,
		ready        INTEGER NOT NULL,
		created_at   INTEGER NOT NULL,
		PRIMARY KEY (app_id, number)
	) STRICT, WITHOUT ROWID;
	-- A scope is empty if there is no access token, or if none was created. The
	-- operation is empty if the action is not one.
	CREATE TABLE audit_log (
		id                 INTEGER PRIMARY KEY,
		time               INTEGER NOT NULL,
		user_name          TEXT NOT NULL,
		access_token_name  TEXT NOT NULL,
		access_token_id    INTEGER NOT NULL, -- 0 without an access token
		access_token_scope TEXT NOT NULL,
		action             TEXT NOT NULL,
		target             TEXT NOT NULL,
		granted_scope      TEXT NOT NULL,
		operation_id       TEXT NOT NULL,
		result             TEXT NOT NULL,
		repeats            INTEGER NOT NULL
	) STRICT;
	CREATE INDEX audit_log_operations ON audit_log (operation_id) WHERE operation_id <> '';`,

	// An app has at most one operation that did not end.
	`DROP INDEX unfinished_operations;
	CREATE UNIQUE INDEX unfinished_operations ON operations (app_id) WHERE ended_at IS NULL;`,

	// The operations that the agent that was refused last had no permission for, as a
	// list of IDs in JSON.
	`ALTER TABLE machines ADD COLUMN refused_without TEXT;`,

	// A credential is deleted for good, because nothing that is left could use it.
	`CREATE TABLE registry_credentials (
		project_id      TEXT NOT NULL REFERENCES projects (id),
		registry        TEXT NOT NULL,
		user_name       TEXT NOT NULL,
		sealed_password BLOB NOT NULL,
		PRIMARY KEY (project_id, registry)
	) STRICT, WITHOUT ROWID;`,

	// A revision of an app that was stopped was not tried until the app starts.
	`ALTER TABLE revisions ADD COLUMN tried_at INTEGER;
	UPDATE revisions SET tried_at = created_at;`,

	// Whether the image of a revision has a health check, or NULL if nobody knows.
	`ALTER TABLE revisions ADD COLUMN image_has_check INTEGER;`,

	// A port of a machine belongs to one app, whether the app runs or not. One that
	// Nori chose stays with the app until the app is removed, also while its current
	// revision does not use it, so that going back finds it again. The operation is the
	// one that gave the port to the app, and takes it away if it changes nothing.
	`CREATE TABLE ports (
		machine_id     INTEGER NOT NULL REFERENCES machines (id),
		port           INTEGER NOT NULL CHECK (port BETWEEN 1 AND 65535),
		app_id         TEXT NOT NULL REFERENCES apps (id),
		container_port INTEGER NOT NULL,
		chosen_by_nori INTEGER NOT NULL,
		operation_id   TEXT NOT NULL REFERENCES operations (id),
		PRIMARY KEY (machine_id, port)
	) STRICT, WITHOUT ROWID;
	CREATE INDEX ports_of_apps ON ports (app_id);
	CREATE UNIQUE INDEX ports_that_nori_chose ON ports (app_id, container_port) WHERE chosen_by_nori;`,

	// What a request with a key did, and what the server answered. The content and the
	// intent are digests that need the key of the data, because they can have a secret
	// that is easy to guess. The project is NULL if the change belongs to none, and the
	// operation is empty if it started none.
	`CREATE TABLE request_keys (
		access_token_id INTEGER NOT NULL REFERENCES access_tokens (id),
		key             TEXT NOT NULL,
		content         BLOB NOT NULL,
		intent          BLOB NOT NULL,
		project_id      TEXT REFERENCES projects (id),
		action          TEXT NOT NULL,
		target          TEXT NOT NULL,
		operation_id    TEXT NOT NULL,
		answer          TEXT NOT NULL,
		used_at         INTEGER NOT NULL,
		PRIMARY KEY (access_token_id, key)
	) STRICT, WITHOUT ROWID;
	CREATE INDEX request_keys_by_age ON request_keys (used_at);`,
	`ALTER TABLE operations ADD COLUMN cancelled_at INTEGER;`,

	// A secret that was deleted keeps its row without its value, so that an old
	// revision never takes another one with the same name for it.
	`CREATE TABLE secrets (
		id           TEXT PRIMARY KEY,
		project_id   TEXT NOT NULL REFERENCES projects (id),
		name         TEXT NOT NULL,
		version      INTEGER NOT NULL,
		sealed_value BLOB,
		changed_at   INTEGER NOT NULL,
		removed_at   INTEGER
	) STRICT;
	CREATE UNIQUE INDEX secret_names ON secrets (project_id, name) WHERE removed_at IS NULL;

	-- The secrets that the document of an operation uses, and which version of each one.
	-- They belong to the revision that the operation makes, if it makes one.
	CREATE TABLE operation_secrets (
		operation_id TEXT NOT NULL REFERENCES operations (id),
		secret_id    TEXT NOT NULL REFERENCES secrets (id),
		version      INTEGER NOT NULL,
		PRIMARY KEY (operation_id, secret_id)
	) STRICT, WITHOUT ROWID;
	CREATE INDEX secret_uses ON operation_secrets (secret_id);`,

	// What an action relaxed in an app, in JSON, or NULL if it relaxed nothing.
	`ALTER TABLE audit_log ADD COLUMN relaxed TEXT;`,

	// Number of the revision of the app that the operation goes back to, if it does.
	`ALTER TABLE operations ADD COLUMN back_to INTEGER;`,

	// How Nori left the unit of an app on its machine, and whether the machine starts the
	// app, which is not so for one that a person wants to run and that was never ready.
	// Both are NULL while nobody knows.
	`ALTER TABLE apps ADD COLUMN unit TEXT;
	ALTER TABLE apps ADD COLUMN starts INTEGER;`,

	// Each time that a job ran, or may do so because of an operation that did not end. The
	// ID grows with each one, and never comes back. The operation says how it ended. The
	// revision is the one that the job had already, or NULL if the operation makes it.
	// Someone stopped the job at stopped_at, or never if it is NULL.
	`CREATE TABLE job_runs (
		id           INTEGER PRIMARY KEY AUTOINCREMENT,
		app_id       TEXT NOT NULL REFERENCES apps (id),
		operation_id TEXT NOT NULL UNIQUE REFERENCES operations (id),
		revision     INTEGER,
		stopped_at   INTEGER
	) STRICT;
	CREATE INDEX job_runs_of_apps ON job_runs (app_id);`,

	// The images that an operation downloads for an import, as an object in JSON with the
	// exact version of each one, which is empty until the machine has it. It is NULL for
	// every other operation.
	`ALTER TABLE operations ADD COLUMN images TEXT;`,

	// The secret that an operation of a project replaces. Only the whole operation has it,
	// and not its parts. A secret has at most one that did not end.
	`ALTER TABLE operations ADD COLUMN secret_id TEXT REFERENCES secrets (id);
	CREATE UNIQUE INDEX unfinished_replacements ON operations (secret_id) WHERE ended_at IS NULL;

	-- The apps that a replacement names although it has no part for them, because no machine
	-- had to do anything for them then.
	CREATE TABLE replacements_without_part (
		operation_id TEXT NOT NULL REFERENCES operations (id),
		app_id       TEXT NOT NULL REFERENCES apps (id),
		runs         INTEGER NOT NULL, -- whether it is a job that ran then, which gets the value later
		PRIMARY KEY (operation_id, app_id)
	) STRICT, WITHOUT ROWID;

	-- Which version of each secret an app uses the next time that it starts, and which one its
	-- machine has. An app is outdated while the first one is older than the secret. Both are
	-- the same, unless someone replaced the secret of a job that ran: the machine then gets
	-- the version for the next time together with the order to run the job.
	CREATE TABLE app_secrets (
		app_id     TEXT NOT NULL REFERENCES apps (id),
		secret_id  TEXT NOT NULL REFERENCES secrets (id),
		version    INTEGER NOT NULL,
		on_machine INTEGER NOT NULL,
		PRIMARY KEY (app_id, secret_id)
	) STRICT, WITHOUT ROWID;
	CREATE INDEX apps_of_secrets ON app_secrets (secret_id);
	INSERT INTO app_secrets SELECT apps.id, used.secret_id, used.version, used.version FROM apps
		JOIN revisions ON revisions.app_id = apps.id AND revisions.number = apps.revision
		JOIN operation_secrets AS used ON used.operation_id = revisions.operation_id
		WHERE apps.removed_at IS NULL;

	-- The version for the next time, if someone replaced the secret while the operation ran a
	-- job with the one that it received.
	ALTER TABLE operation_secrets ADD COLUMN next_version INTEGER;`,

	// The digest of the unit of an app is sealed: whoever knows the rest of the unit could try
	// values for a secret in it. The one from before is forgotten, as if nobody knew it.
	`ALTER TABLE apps DROP COLUMN unit;
	ALTER TABLE apps ADD COLUMN sealed_unit BLOB;`,

	// Whether a change failed whose machine could not give the app back what it had.
	`ALTER TABLE operations ADD COLUMN unrestored INTEGER NOT NULL DEFAULT 0;`,
}

// Store is an open database.
type Store struct {
	db     *database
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

	db, err := openDatabase(path)
	if err != nil {
		return nil, err
	}
	// SQLite keeps the newest data in the second file, and creates the third with it.
	files := []string{path, path + "-wal", path + "-shm", filepath.Join(dir, keyName)}
	s := &Store{db: db, sealer: sealer, files: files}
	if err := s.migrate(ctx, dir); err != nil {
		return nil, errors.Join(fmt.Errorf("open %s: %w", path, err), db.Close())
	}
	memory.AlsoGiveBack(s.giveBackMemory)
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

// newID returns an ID for something that a person or a machine sees. It never goes
// to anything else, not even after the data is restored from a backup, and it does
// not tell how many others there are.
func newID() string { return strings.ToLower(rand.Text()[:12]) }

// inTransaction calls do with a transaction once it is its turn to write. No other write
// can begin until do returns, so do must not wait for anything outside the store, nor use
// the store but through the transaction.
func (s *Store) inTransaction(ctx context.Context, do func(*sql.Tx) error) error {
	return s.db.inTransaction(ctx, do)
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
