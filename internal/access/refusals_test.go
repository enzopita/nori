package access_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/enzopita/nori/internal/access"
	"github.com/enzopita/nori/internal/store"
	"github.com/enzopita/nori/internal/trust"
)

// control is the access control of a server, with what the tests need of it. No
// test with the real server can wait for an hour.
type control struct {
	*access.Control
	store *store.Store
	first access.Identity // who has the first access token
}

// began is outside of every bubble of synctest, whose clock starts in 2000.
var began = time.Now()

func newControl(t *testing.T) control {
	t.Helper()
	time.Sleep(time.Until(began)) // the store has the time of SQLite, which is the real one
	s, err := store.Open(t.Context(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	authority, err := trust.OpenAuthority(t.Context(), s)
	if err != nil {
		t.Fatal(err)
	}
	c := control{Control: access.New(s, authority, noAgents{}), store: s}
	var token string
	if _, err := c.CreateFirstToken(t.Context(), func(created string) error { token = created; return nil }); err != nil {
		t.Fatal(err)
	}
	if c.first, err = c.Authenticate(t.Context(), token); err != nil {
		t.Fatal(err)
	}
	return c
}

// entries returns the audit log, without what created the first access token.
func (c control) entries(t *testing.T) []access.AuditEntry {
	t.Helper()
	page, err := c.store.AuditLog(t.Context(), 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	return page.Entries[1:]
}

// denied returns how many entries say that something was denied.
func (c control) denied(t *testing.T) int {
	t.Helper()
	count := 0
	entries := c.entries(t)
	for i := range entries {
		if entries[i].Result == "denied" {
			count++
		}
	}
	return count
}

// countRefusals counts refusals until the test ends, or until stop is called.
func (c control) countRefusals(t *testing.T) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	stopped := make(chan struct{})
	go func() { defer close(stopped); c.CountRefusals(ctx) }()
	stop = func() { cancel(); <-stopped }
	t.Cleanup(stop)
	return stop
}

// refuse makes a stranger try to get in, this many times.
func (c control) refuse(t *testing.T, times int) {
	t.Helper()
	for range times {
		if _, err := c.Authenticate(t.Context(), "unknown"); !errors.Is(err, access.ErrUnauthenticated) {
			t.Fatalf("the stranger got %v, want %v", err, access.ErrUnauthenticated)
		}
	}
}

// checkRepeats checks how often each refusal in the audit log repeated.
func (c control) checkRepeats(t *testing.T, when string, want ...int64) {
	t.Helper()
	synctest.Wait()
	var got []int64
	entries := c.entries(t)
	for i := range entries {
		got = append(got, entries[i].Repeats)
	}
	if !slices.Equal(got, want) {
		t.Errorf("%s, the audit log has refusals that repeated %v times, want %v", when, got, want)
	}
}

func TestRefusalsThatRepeatBecomeOneEntryPerHour(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := newControl(t)
		c.countRefusals(t)

		c.refuse(t, 5)
		c.checkRepeats(t, "at once", 0)
		time.Sleep(time.Hour)
		c.checkRepeats(t, "after an hour", 0, 4)
		c.refuse(t, 3)
		c.checkRepeats(t, "while they go on", 0, 4)
		time.Sleep(time.Hour)
		c.checkRepeats(t, "after another hour", 0, 4, 3)
	})
}

func TestRefusalAfterAQuietHourIsRecordedAtOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := newControl(t)
		c.countRefusals(t)

		c.refuse(t, 1)
		time.Sleep(time.Hour)
		c.checkRepeats(t, "after a quiet hour", 0)
		c.refuse(t, 1)
		c.checkRepeats(t, "after another refusal", 0, 0)
	})
}

func TestRefusalsAreCountedWhenTheServerStops(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := newControl(t)
		stop := c.countRefusals(t)

		c.refuse(t, 5)
		stop()
		c.checkRepeats(t, "once it stopped", 0, 4)
	})
}

// callers are the kinds of callers that the server does not accept. Each one
// returns what makes one of its kind try to get in.
var callers = map[string]func(*testing.T, control) (attempt func() error){
	"without a known access token": func(t *testing.T, c control) func() error {
		t.Helper()
		return func() error { _, err := c.Authenticate(t.Context(), "unknown"); return err }
	},
	"with a revoked access token": func(t *testing.T, c control) func() error {
		t.Helper()
		revoked, _ := c.leak(t)
		return func() error { _, err := c.Authenticate(t.Context(), revoked); return err }
	},
	"without a known join token": func(t *testing.T, c control) func() error {
		t.Helper()
		return func() error { _, err := c.AuthenticateJoinToken(t.Context(), "unknown"); return err }
	},
	"with a join token that cannot be used": func(t *testing.T, c control) func() error {
		t.Helper()
		_, joinToken := c.leak(t)
		return func() error { _, err := c.AuthenticateJoinToken(t.Context(), joinToken); return err }
	},
	"without the certificate of a machine": func(t *testing.T, c control) func() error {
		t.Helper()
		return func() error { return errors.Join(c.RefuseMachine(t.Context()), access.ErrUnauthenticated) }
	},
	"with a certificate of other data": func(t *testing.T, c control) func() error {
		t.Helper()
		return func() error { _, err := c.AuthenticateMachine(t.Context(), trust.Fingerprint{}); return err }
	},
	"with the certificate of a removed machine": func(t *testing.T, c control) func() error {
		t.Helper()
		removed := c.joinAndRemove(t, "web")
		return func() error { _, err := c.AuthenticateMachine(t.Context(), removed); return err }
	},
}

func TestEveryCallerThatIsNotAcceptedIsCounted(t *testing.T) {
	t.Parallel()
	for name, caller := range callers {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				c := newControl(t)
				stop := c.countRefusals(t)
				attempt := caller(t, c)
				start := len(c.entries(t))
				for range 3 {
					if err := attempt(); !errors.Is(err, access.ErrUnauthenticated) {
						t.Fatalf("the caller got %v, want %v", err, access.ErrUnauthenticated)
					}
				}
				stop()

				entries := c.entries(t)[start:]
				if len(entries) != 2 {
					t.Fatalf("three refusals left %d entries, want 2: %+v", len(entries), entries)
				}
				if entries[1].Repeats != 2 {
					t.Errorf("the refusal repeated %d times, want 2", entries[1].Repeats)
				}
			})
		})
	}
}

func TestCallerIsNotHiddenByOthersThatTriedBefore(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		before, caller func(*testing.T, control)
	}{
		"an agent, by a stranger": {
			func(t *testing.T, c control) { t.Helper(); c.refuse(t, 1) },
			func(t *testing.T, c control) {
				t.Helper()
				if err := c.RefuseMachine(t.Context()); err != nil {
					t.Fatal(err)
				}
			},
		},
		"a removed machine, by one with the same name": {removedMachineTries, removedMachineTries},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				c := newControl(t)
				test.before(t, c)
				start := c.denied(t)
				test.caller(t, c)
				if got := c.denied(t) - start; got != 1 {
					t.Errorf("the refusal left %d entries, want 1", got)
				}
			})
		})
	}
}

func removedMachineTries(t *testing.T, c control) {
	t.Helper()
	removed := c.joinAndRemove(t, "web")
	if _, err := c.AuthenticateMachine(t.Context(), removed); !errors.Is(err, access.ErrUnauthenticated) {
		t.Fatalf("the removed machine got %v, want %v", err, access.ErrUnauthenticated)
	}
}

func TestRefusalOfACallerThatHungUpIsRecorded(t *testing.T) {
	t.Parallel()
	c := newControl(t)
	hungUp, hangUp := context.WithCancel(t.Context())
	hangUp()
	if err := c.RefuseMachine(hungUp); err != nil {
		t.Error(err)
	}
	if got := c.denied(t); got != 1 {
		t.Errorf("the refusal left %d entries, want 1", got)
	}
}

func TestEntriesAboutAMachineThatJoinsHaveTheIDOfTheAccessToken(t *testing.T) {
	t.Parallel()
	c := newControl(t)
	c.joinAndRemove(t, "web")
	for _, entry := range c.entries(t) {
		if entry.Action == "join-machine" && entry.AccessTokenID == 0 {
			t.Errorf("the entry has no ID of an access token: %+v", entry)
		}
	}
}

// joinAndRemove joins a machine and removes it, and returns the fingerprint of
// its certificate.
func (c control) joinAndRemove(t *testing.T, name string) trust.Fingerprint {
	t.Helper()
	admin := c.first
	created, err := c.CreateJoinToken(t.Context(), admin)
	if err != nil {
		t.Fatal(err)
	}
	joining, err := c.AuthenticateJoinToken(t.Context(), created.Secret)
	if err != nil {
		t.Fatal(err)
	}
	_, request, err := trust.NewAgentKey()
	if err != nil {
		t.Fatal(err)
	}
	certificate, err := c.Join(t.Context(), joining, access.Machine{Name: name}, request)
	if err != nil {
		t.Fatal(err)
	}
	fingerprint := sha256.Sum256(certificate)
	if _, err := c.ChangeInstallation(t.Context(), admin, access.ActionRemoveMachine, name, func(change *store.InstallationChange) (access.Nothing, error) {
		return access.Nothing{}, change.RemoveMachine(t.Context(), fingerprint)
	}); err != nil {
		t.Fatal(err)
	}
	return fingerprint
}

// leak returns an access token that was revoked, and a join token that it
// created.
func (c control) leak(t *testing.T) (revoked, joinToken string) {
	t.Helper()
	admin := c.first
	created, err := c.CreateToken(t.Context(), admin, "leaked", access.Grant{Permission: access.PermissionAdmin, Installation: true})
	if err != nil {
		t.Fatal(err)
	}
	leaked, err := c.Authenticate(t.Context(), created.Secret)
	if err != nil {
		t.Fatal(err)
	}
	createdToJoin, err := c.CreateJoinToken(t.Context(), leaked)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.RevokeToken(t.Context(), admin, "leaked"); err != nil {
		t.Fatal(err)
	}
	return created.Secret, createdToJoin.Secret
}

// noAgents is a server that no agent is connected to.
type noAgents struct{}

func (noAgents) LastSeen() map[trust.Fingerprint]time.Time { return nil }

func TestDeniedPermissionLeavesOneEntryPerAttempt(t *testing.T) {
	t.Parallel()
	c := newControl(t)
	reader := c.first
	reader.Permission = access.PermissionRead
	for range 3 {
		if _, err := c.Tokens(t.Context(), reader); err == nil {
			t.Fatal("the access token was enough")
		}
	}
	if got := c.denied(t); got != 3 {
		t.Errorf("three attempts left %d entries, want 3", got)
	}
}
