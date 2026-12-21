package test

import (
	"io/fs"
	"path/filepath"
	"testing"
)

func TestFirstStartPrintsAnAccessTokenOnce(t *testing.T) {
	t.Parallel()
	c := newComputer(t)
	data := filepath.Join(t.TempDir(), "data")

	first := c.startServer("--data", data)
	if found := tokenPattern.FindAllString(first.stdout.String(), -1); len(found) != 1 {
		t.Errorf("first start printed %d access tokens, want 1:\n%s", len(found), first.stdout.String())
	}
	first.stop()

	second := c.startServer("--data", data)
	second.stop()
	if printed := second.stdout.String() + second.stderr.String(); tokenPattern.MatchString(printed) {
		t.Errorf("second start printed an access token:\n%s", printed)
	}
}

func TestServerDataIsReadableOnlyByItsOwnUser(t *testing.T) {
	t.Parallel()
	c := newComputer(t)
	c.startServer()

	files := 0
	err := filepath.WalkDir(filepath.Join(c.home, ".local", "share", "nori"), func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if !entry.IsDir() {
			files++
		}
		if info.Mode().Perm()&0o077 != 0 {
			t.Errorf("%s has mode %v, so other users can reach it", path, info.Mode())
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if files == 0 {
		t.Error("the server created no data")
	}
}
