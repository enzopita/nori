package access

import (
	"context"
	"testing"

	"github.com/enzopita/nori/internal/store"
)

// No caller can make the store fail, so this asks for the entries itself.
func TestRefusalsAreStillCountedWhenTheyCouldNotBeRecorded(t *testing.T) {
	t.Parallel()
	s, err := store.Open(t.Context(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	r := newRefusals(s)
	for range 5 {
		if err := r.record(t.Context(), refusal{entry: nobody.entry(actionAuthenticate, "", resultDenied)}); err != nil {
			t.Fatal(err)
		}
	}
	failing, fail := context.WithCancel(t.Context())
	fail()
	if err := r.recordRepeats(failing); err == nil {
		t.Fatal("the store did not fail")
	}

	if err := r.recordRepeats(t.Context()); err != nil {
		t.Fatal(err)
	}
	page, err := s.AuditLog(t.Context(), 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	if last := page.Entries[len(page.Entries)-1]; last.Repeats != 4 {
		t.Errorf("the refusal repeated %d times, want 4", last.Repeats)
	}
}
