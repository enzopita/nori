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
	"syscall"
	"testing"
	"time"

	_ "modernc.org/sqlite" // to prepare data that only another version of Nori would write
)

// changeData runs a statement on the data of a server. If the server runs, it can be
// recording something, so the statement waits for that.
func changeData(t *testing.T, dir, statement string, args ...any) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(dir, "nori.db")+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ExecContext(t.Context(), statement, args...); err != nil {
		t.Fatal(err)
	}
}

// countInData returns what a query counts in the data of a server.
func countInData(t *testing.T, dir, query string) (count int) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(dir, "nori.db")+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.QueryRowContext(t.Context(), query).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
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

func TestServerStartsAfterAFirstStartThatWasCutShort(t *testing.T) {
	t.Parallel()
	for name, written := range map[string]int{
		"before it wrote the key": 0,
		"while it wrote the key":  10,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := newComputer(t)
			data := t.TempDir()
			c.write(filepath.Join(data, "nori.key"), strings.Repeat("k", written), 0o600)

			s := c.startServer("--data", data)
			token := s.token()
			s.stop()
			// This needs the key that the start before made.
			c.signInWith(token, c.startServer("--data", data))
		})
	}
}

func TestFirstStartsAtTheSameTimeUseTheSameKey(t *testing.T) {
	t.Parallel()
	c := newComputer(t)
	data := t.TempDir()
	// This stands for another first start, which has written half of the key.
	const key = "0123456789abcdef0123456789ABCDEF"
	c.write(filepath.Join(data, "nori.key"), key[:16], 0o600)
	other, err := os.OpenFile(filepath.Join(data, "nori.key"), os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if err := syscall.Flock(int(other.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	p := start(t, c.command(t.Context(), "server", "--listen", "127.0.0.1:0", "--data", data))
	// Nothing shows that the server waits. This only gives it the time to take the
	// key for one that nobody will finish.
	time.Sleep(time.Second)
	if _, err := other.WriteString(key[16:]); err != nil {
		t.Fatal(err)
	}
	if err := other.Close(); err != nil {
		t.Fatal(err)
	}

	p.waitFor(readyPattern)
	p.stop()
	c.startServer("--data", data).stop() // it fails if the data belongs to another key
	if now := readFiles(t, data)["nori.key"]; now != key {
		t.Errorf("the key is %q, want the one of the other start", now)
	}
}

func TestServerDoesNotOverwriteAKeyThatItCannotUse(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		key     string
		without string // a file that is missing
	}{
		"when it is cut short and there is data":   {strings.Repeat("k", 10), ""},
		"when it is empty and there is data":       {"", ""},
		"when it is too long and there is data":    {strings.Repeat("k", 33), ""},
		"when it is too long and there is no data": {strings.Repeat("k", 33), "nori.db"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := newComputer(t)
			data := t.TempDir()
			c.startServer("--data", data).stop()
			c.write(filepath.Join(data, "nori.key"), test.key, 0o600)
			if test.without != "" {
				if err := os.Remove(filepath.Join(data, test.without)); err != nil {
					t.Fatal(err)
				}
			}
			before := readFiles(t, data)

			r := c.nori("", "server", "--listen", "127.0.0.1:0", "--data", data)
			if r.exitCode != exitFailure {
				t.Errorf("the server exited with %d, want %d", r.exitCode, exitFailure)
			}
			if !strings.Contains(r.stderr, "nori.key is damaged") {
				t.Errorf("printed %q, want it to say that the key is damaged", r.stderr)
			}
			if !maps.Equal(readFiles(t, data), before) {
				t.Error("the server changed what it cannot use")
			}
		})
	}
}

func TestServerRefusesDataOfAVersionItDoesNotKnow(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		version int
		message string
	}{
		"newer":          {1000, "newer version of Nori"},
		"older":          {10, "older version of Nori"},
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
	changeData(t, data, "PRAGMA user_version = 10")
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
