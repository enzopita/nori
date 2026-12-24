package store_test

import (
	"bytes"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/enzopita/nori/internal/app"
	"github.com/enzopita/nori/internal/store"
)

// Whoever has the digest of a unit and knows the rest of it can try values for a secret that
// is in its command.
func TestDataDoesNotRevealTheDigestOfAUnit(t *testing.T) {
	t.Parallel()
	d := newProject(t)
	created := d.createApp(t, "web", app.Document{Image: "nginx:1.29"})
	unit := app.Unit{Digest: strings.Repeat("0123456789abcdef", 4), Starts: true}
	if err := d.ChangeOperation(t.Context(), created.ID, func(change *store.OperationChange) error {
		return change.SetUnit(t.Context(), unit)
	}); err != nil {
		t.Fatal(err)
	}

	raw, err := hex.DecodeString(unit.Digest)
	if err != nil {
		t.Fatal(err)
	}
	files, err := os.ReadDir(d.dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		content, err := os.ReadFile(filepath.Join(d.dir, file.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(content, []byte(unit.Digest)) {
			t.Errorf("%s has the digest of the unit as text", file.Name())
		}
		if bytes.Contains(content, raw) {
			t.Errorf("%s has the bytes of the digest of the unit", file.Name())
		}
	}
}

func TestServerReadsTheUnitThatItRecorded(t *testing.T) {
	t.Parallel()
	d := newProject(t)
	created := d.createApp(t, "web", app.Document{Image: "nginx:1.29"})
	want := app.Unit{Digest: strings.Repeat("0123456789abcdef", 4), Starts: true}
	if err := d.ChangeOperation(t.Context(), created.ID, func(change *store.OperationChange) error {
		return change.SetUnit(t.Context(), want)
	}); err != nil {
		t.Fatal(err)
	}

	recorded, err := d.UnfinishedOperation(t.Context(), created.ID)
	if err != nil {
		t.Fatal(err)
	}
	got, err := d.UnitOf(recorded.App)
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Errorf("the unit is %+v, want %+v", got, want)
	}
}
