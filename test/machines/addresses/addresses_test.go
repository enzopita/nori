package addresses_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/enzopita/nori/test/machines/addresses"
)

// computer is a Windows whose service gives addresses until it dies.
type computer struct {
	mutex      sync.Mutex
	locks      map[string]chan struct{} // each has room for the one that has the lock
	dead       bool
	cannotHeal bool // the service stays dead
	noTask     bool // nobody can start it without an administrator
	restarts   int
	asked      []string // the machines that asked for an address, in order
}

func newComputer() *computer { return &computer{locks: map[string]chan struct{}{}} }

func (c *computer) Lock(ctx context.Context, name string) (func(), error) {
	c.mutex.Lock()
	lock, found := c.locks[name]
	if !found {
		lock = make(chan struct{}, 1)
		c.locks[name] = lock
	}
	c.mutex.Unlock()
	select {
	case lock <- struct{}{}:
		return func() { <-lock }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (c *computer) CanRestart(context.Context) bool { return !c.noTask }

func (c *computer) Restart(context.Context) error {
	c.mutex.Lock()
	defer c.mutex.Unlock()
	c.restarts++
	c.dead = c.cannotHeal
	return nil
}

// machine returns a function that creates a machine, which asks for an address.
func (c *computer) machine(name string) func() error {
	return func() error {
		c.mutex.Lock()
		defer c.mutex.Unlock()
		c.asked = append(c.asked, name)
		if c.dead {
			return addresses.ErrNone
		}
		return nil
	}
}

// begin begins a run in the first of two zones, or in the second one.
func (c *computer) begin(t *testing.T, zone, other string) *addresses.Run {
	t.Helper()
	r, err := addresses.Begin(t.Context(), c, func(context.Context) (string, []string, error) {
		return zone, []string{other}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func (c *computer) checkRestarts(t *testing.T, want int) {
	t.Helper()
	c.mutex.Lock()
	defer c.mutex.Unlock()
	if c.restarts != want {
		t.Errorf("the service was started again %d times, want %d", c.restarts, want)
	}
}

func TestMachineWithAnAddressIsCreatedOnce(t *testing.T) {
	t.Parallel()
	c := newComputer()
	if err := c.begin(t, "zone2", "zone3").Create(t.Context(), c.machine("web")); err != nil {
		t.Error(err)
	}
	if want := []string{"web"}; !slices.Equal(c.asked, want) {
		t.Errorf("created %v, want %v", c.asked, want)
	}
	c.checkRestarts(t, 0)
}

// The kernel of a new machine can panic before it asks for an address.
func TestOneMachineWithoutAnAddressDoesNotRestartTheService(t *testing.T) {
	t.Parallel()
	c := newComputer()
	tries := 0
	err := c.begin(t, "zone2", "zone3").Create(t.Context(), func() error {
		tries++
		if tries == 1 {
			return addresses.ErrNone
		}
		return nil
	})
	if err != nil {
		t.Error(err)
	}
	if tries != 2 {
		t.Errorf("created %d times, want 2", tries)
	}
	c.checkRestarts(t, 0)
}

func TestMachineGetsItsAddressAfterTheServiceStartsAgain(t *testing.T) {
	t.Parallel()
	c := newComputer()
	c.dead = true
	if err := c.begin(t, "zone2", "zone3").Create(t.Context(), c.machine("web")); err != nil {
		t.Error(err)
	}
	if len(c.asked) != 3 {
		t.Errorf("created %d times, want 3", len(c.asked))
	}
	c.checkRestarts(t, 1)
}

func TestRunRestartsTheServiceOnlyOnce(t *testing.T) {
	t.Parallel()
	c := newComputer()
	c.dead = true
	r := c.begin(t, "zone2", "zone3")
	if err := r.Create(t.Context(), c.machine("web")); err != nil {
		t.Error(err)
	}
	c.dead = true
	if err := r.Create(t.Context(), c.machine("db")); !errors.Is(err, addresses.ErrNone) {
		t.Errorf("the second machine returned %v, want %v", err, addresses.ErrNone)
	}
	c.checkRestarts(t, 1)
}

func TestRunEndsIfTheRestartDoesNotHelp(t *testing.T) {
	t.Parallel()
	c := newComputer()
	c.dead, c.cannotHeal = true, true
	if err := c.begin(t, "zone2", "zone3").Create(t.Context(), c.machine("web")); !errors.Is(err, addresses.ErrNone) {
		t.Errorf("returned %v, want %v", err, addresses.ErrNone)
	}
	c.checkRestarts(t, 1)
}

func TestRunEndsIfTheUserCannotRestartTheService(t *testing.T) {
	t.Parallel()
	c := newComputer()
	c.dead, c.noTask = true, true
	if err := c.begin(t, "zone2", "zone3").Create(t.Context(), c.machine("web")); !errors.Is(err, addresses.ErrNone) {
		t.Errorf("returned %v, want %v", err, addresses.ErrNone)
	}
	if len(c.asked) != 2 {
		t.Errorf("created %d times, want 2", len(c.asked))
	}
	c.checkRestarts(t, 0)
}

// Another failure, such as an image that is not there, has nothing to do with the service.
func TestOtherFailureIsNotTriedAgain(t *testing.T) {
	t.Parallel()
	c := newComputer()
	failure, tries := errors.New("no such image"), 0
	err := c.begin(t, "zone2", "zone3").Create(t.Context(), func() error { tries++; return failure })
	if !errors.Is(err, failure) {
		t.Errorf("returned %v, want %v", err, failure)
	}
	if tries != 1 {
		t.Errorf("created %d times, want 1", tries)
	}
	c.checkRestarts(t, 0)
}

func TestServiceStaysWhileAnotherRunUsesItsMachines(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := newComputer()
		other := c.begin(t, "zone3", "zone2")
		if err := other.Use(t.Context()); err != nil {
			t.Fatal(err)
		}
		c.dead = true
		created := make(chan error)
		go func() { created <- c.begin(t, "zone2", "zone3").Create(t.Context(), c.machine("web")) }()

		synctest.Wait()
		c.checkRestarts(t, 0)
		other.End()
		if err := <-created; err != nil {
			t.Error(err)
		}
		c.checkRestarts(t, 1)
	})
}

func TestTwoRunsRestartTheServiceOnce(t *testing.T) {
	t.Parallel()
	c := newComputer()
	c.dead = true
	var runs sync.WaitGroup
	for zone, other := range map[string]string{"zone2": "zone3", "zone3": "zone2"} {
		runs.Go(func() {
			r := c.begin(t, zone, other)
			defer r.End()
			for _, name := range []string{"web", "db"} {
				if err := r.Create(t.Context(), c.machine(name)); err != nil {
					t.Errorf("%s in %s: %v", name, zone, err)
				}
			}
			if err := r.Use(t.Context()); err != nil {
				t.Error(err)
			}
		})
	}
	runs.Wait()
	c.checkRestarts(t, 1)
}

func TestRunsCreateTheirMachinesOneAfterAnother(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := newComputer()
		first := c.begin(t, "zone2", "zone3")
		began := make(chan *addresses.Run)
		go func() { began <- c.begin(t, "zone3", "zone2") }()

		synctest.Wait()
		select {
		case <-began:
			t.Error("the second run began while the first one creates its machines")
		default:
		}
		if err := first.Use(t.Context()); err != nil {
			t.Fatal(err)
		}
		(<-began).End() // it would wait forever if Use did not let it begin
		first.End()
	})
}

func TestRunWithoutAZoneLetsTheNextOneBegin(t *testing.T) {
	t.Parallel()
	c := newComputer()
	full := errors.New("no zone")
	if _, err := addresses.Begin(t.Context(), c, func(context.Context) (string, []string, error) { return "", nil, full }); !errors.Is(err, full) {
		t.Errorf("returned %v, want %v", err, full)
	}
	c.begin(t, "zone2", "zone3").End()
}
