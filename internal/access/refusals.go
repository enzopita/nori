package access

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/enzopita/nori/internal/store"
	"github.com/enzopita/nori/internal/trust"
)

// countInterval is how often the refusals that repeat become an entry.
const countInterval = time.Hour

// refusals records the callers that the server does not accept. Anyone who
// reaches the server can be refused as often as they want, so only the first time
// becomes an entry of the audit log at once. The ones that follow are counted.
type refusals struct {
	store *store.Store
	mu    sync.Mutex
	// repeats is how often each one happened again since its last entry. Its size
	// does not depend on strangers, because only a caller that the server knows
	// is told apart from the others.
	repeats map[refusal]int64
}

// refusal is what makes two refusals the same.
type refusal struct {
	entry store.AuditEntry
	// machine is the one whose agent was refused, if the server knows it. Another
	// one could have the same name, which is all that the entry says.
	machine trust.Fingerprint
	// reason tells apart why an agent of a machine that was not removed was
	// refused, so that each reason is recorded at once.
	reason string
}

func newRefusals(s *store.Store) *refusals {
	return &refusals{store: s, repeats: map[refusal]int64{}}
}

// record adds a refusal to the audit log, or counts it if it was added already.
func (r *refusals) record(ctx context.Context, refused refusal) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, added := r.repeats[refused]; added {
		r.repeats[refused]++
		return nil
	}
	// The caller can hang up as soon as it is refused, which must not erase the
	// attempt.
	if err := r.store.AddAuditEntry(context.WithoutCancel(ctx), refused.entry); err != nil {
		return err
	}
	r.repeats[refused] = 0
	return nil
}

// recordRepeats adds an entry for each refusal that happened again, with how
// often. One that did not is forgotten, so that the next time is recorded at once.
func (r *refusals) recordRepeats(ctx context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for refused, repeats := range r.repeats {
		if repeats == 0 {
			delete(r.repeats, refused)
			continue
		}
		counted := refused.entry
		counted.Repeats = repeats
		if err := r.store.AddAuditEntry(ctx, counted); err != nil {
			return err // what was not added yet is still counted
		}
		r.repeats[refused] = 0
	}
	return nil
}

// CountRefusals adds to the audit log, every hour, how often the callers that the
// server does not accept came back. It does so until ctx is done, and then a last
// time.
func (c *Control) CountRefusals(ctx context.Context) {
	ticker := time.NewTicker(countInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
		case <-ctx.Done():
		}
		if err := c.refusals.recordRepeats(context.WithoutCancel(ctx)); err != nil {
			slog.Error("could not record how often callers were refused", "error", err)
		}
		if ctx.Err() != nil {
			return
		}
	}
}

// refuse records that the server does not accept a caller, and returns
// ErrUnauthenticated, or why it could not record it.
func (c *Control) refuse(ctx context.Context, by Identity, action string) error {
	if err := c.refusals.record(ctx, refusal{entry: by.entry(action, "", resultDenied)}); err != nil {
		return err
	}
	return ErrUnauthenticated
}
