package test

import (
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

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
		"older":          {5, "older version of Nori"},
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

func TestServerChangesNothingInTheDataOfAnOlderVersion(t *testing.T) {
	t.Parallel()
	c := newComputer(t)
	data := t.TempDir()
	c.startServer("--data", data).stop()
	changeData(t, data, "PRAGMA user_version = 5")
	before := readFiles(t, data)

	c.nori("", "server", "--listen", "127.0.0.1:0", "--data", data)
	if !maps.Equal(readFiles(t, data), before) {
		t.Error("the server changed data that it cannot use")
	}
}

// readFiles returns what each file in a directory has, by name.
func readFiles(t *testing.T, dir string) map[string]string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{}
	for _, entry := range entries {
		content, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		files[entry.Name()] = string(content)
	}
	return files
}
