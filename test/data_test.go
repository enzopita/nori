package test

import (
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite" // to prepare data that only another version of Nori would write
)

// changeData runs a statement on the data of a server that is not running.
func changeData(t *testing.T, dir, statement string, args ...any) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(dir, "nori.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ExecContext(t.Context(), statement, args...); err != nil {
		t.Fatal(err)
	}
}

func TestServerRefusesDataWithoutItsKey(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		damage  func(key string) error
		message string
	}{
		"when the key is missing":               {os.Remove, "is missing"},
		"when the key is cut short":             {func(key string) error { return os.Truncate(key, 10) }, "is damaged"},
		"when the key is the one of other data": {func(key string) error { return os.WriteFile(key, make([]byte, 32), 0o600) }, "does not belong to this data"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := newComputer(t)
			data := t.TempDir()
			c.startServer("--data", data).stop()
			if err := test.damage(filepath.Join(data, "nori.key")); err != nil {
				t.Fatal(err)
			}

			r := c.nori("", "server", "--listen", "127.0.0.1:0", "--data", data)
			if r.exitCode != 1 {
				t.Errorf("the server exited with %d, want 1", r.exitCode)
			}
			if !strings.Contains(r.stderr, test.message) {
				t.Errorf("printed %q, want it to say that the key %s", r.stderr, test.message)
			}
		})
	}
}

func TestServerDoesNotReplaceAMissingKey(t *testing.T) {
	t.Parallel()
	c := newComputer(t)
	data := t.TempDir()
	c.startServer("--data", data).stop()
	key := filepath.Join(data, "nori.key")
	if err := os.Remove(key); err != nil {
		t.Fatal(err)
	}

	c.nori("", "server", "--listen", "127.0.0.1:0", "--data", data)
	if _, err := os.Stat(key); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the server made a new key, which cannot open the data: %v", err)
	}
}

func TestServerRefusesDataOfAVersionItDoesNotKnow(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		version int
		message string
	}{
		"newer":          {1000, "newer version of Nori"},
		"that cannot be": {-1, "is damaged"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := newComputer(t)
			data := t.TempDir()
			c.startServer("--data", data).stop()
			changeData(t, data, fmt.Sprintf("PRAGMA user_version = %d", test.version))

			r := c.nori("", "server", "--listen", "127.0.0.1:0", "--data", data)
			if r.exitCode != 1 {
				t.Errorf("the server exited with %d, want 1", r.exitCode)
			}
			if !strings.Contains(r.stderr, test.message) {
				t.Errorf("printed %q, want it to mention %q", r.stderr, test.message)
			}
		})
	}
}

// The first version of the data, in which access tokens had no name and could
// not be revoked.
const firstVersion = `
	CREATE TABLE certificate_authority (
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
	) STRICT;
	INSERT INTO users (id, name) VALUES (1, 'admin');
	PRAGMA user_version = 1;`

func TestServerKeepsTheAccessTokenOfTheFirstVersion(t *testing.T) {
	t.Parallel()
	data := t.TempDir()
	if err := os.WriteFile(filepath.Join(data, "nori.key"), make([]byte, 32), 0o600); err != nil {
		t.Fatal(err)
	}
	const token = "the access token of the first version"
	hash := sha256.Sum256([]byte(token))
	changeData(t, data, firstVersion)
	changeData(t, data, `INSERT INTO access_tokens (user_id, permission, hash) VALUES (1, 'admin', ?)`, hash[:])

	s := newComputer(t).startServer("--data", data)

	// nori login would refuse the access token, which does not carry the
	// fingerprint of the server, so this calls the server as another tool would.
	response := newTool(t, s).call(http.MethodGet, "/api/v1/access-tokens", "Bearer "+token)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("the server answered %s to the access token it had", response.Status)
	}
	var list struct {
		AccessTokens []map[string]string `json:"access_tokens"`
	}
	if err := json.NewDecoder(response.Body).Decode(&list); err != nil {
		t.Fatal(err)
	}
	want := []map[string]string{{"name": "first", "user": "admin", "permission": "admin"}}
	if !slices.EqualFunc(list.AccessTokens, want, maps.Equal[map[string]string]) {
		t.Errorf("the server has the access tokens %v, want %v", list.AccessTokens, want)
	}
}

// machinesOfVersion4 puts the machines back as they were in version 4 of the
// data, which did not say when they were last seen.
const machinesOfVersion4 = `
	CREATE TABLE machines_of_version_4 (
		id             INTEGER PRIMARY KEY,
		name           TEXT NOT NULL UNIQUE,
		architecture   TEXT NOT NULL,
		podman_version TEXT NOT NULL,
		fingerprint    BLOB NOT NULL UNIQUE
	) STRICT;
	INSERT INTO machines_of_version_4 SELECT id, name, architecture, podman_version, fingerprint FROM machines;
	DROP TABLE machines;
	ALTER TABLE machines_of_version_4 RENAME TO machines;
	PRAGMA user_version = 4;`

func TestServerKeepsTheMachinesOfVersion4(t *testing.T) {
	t.Parallel()
	admin, data := newComputer(t), t.TempDir()
	s := admin.startServer("--data", data, "--listen", ownAddress())
	admin.signIn(s)
	m := newMachine(t, "5.4.2")
	m.join(admin, "web").stop()
	s.stop()
	changeData(t, data, machinesOfVersion4)
	// The only time that such data has is the one in the audit log.
	changeData(t, data, `UPDATE audit_log SET time = 1700000000 WHERE action = 'join-machine'`)
	admin.startServer("--data", data, "--listen", s.address)

	if got, want := admin.waitForMachine("web", false).LastSeen, time.Unix(1700000000, 0); !got.Equal(want) {
		t.Errorf("the machine was last seen at %v, want %v, when it joined", got, want)
	}
	m.startAgent("agent")
	admin.waitForMachine("web", true)
}
