// Package addresses gets addresses from Windows for the virtual machines of the runs that
// share it: one machine at a time, and by starting its service again if that stopped giving them.
package addresses

import (
	"context"
	"errors"
	"fmt"
)

// ErrNone says that Windows gave no address to a new machine.
var ErrNone = errors.New("no address from Windows")

// Windows is what the runs share.
type Windows interface {
	// Lock waits until no other run has the lock with this name. The lock ends with unlock, or
	// with the run, however it ends.
	Lock(ctx context.Context, name string) (unlock func(), err error)
	// CanRestart reports whether this user may start the service that gives the addresses again.
	CanRestart(ctx context.Context) bool
	// Restart does it, and waits until the service runs. Every machine loses its network meanwhile.
	Restart(ctx context.Context) error
}

// creating is the lock of the run that creates machines.
const creating = "creating"

// using is the lock of the run that uses the machines of a zone.
func using(zone string) string { return "using-" + zone }

// Run is a run that creates machines in a zone, and then uses them.
type Run struct {
	windows   Windows
	zone      string   // where its machines are
	others    []string // the other zones
	unlock    func()
	restarted bool
}

// Begin waits until no other run creates machines, and makes the next ones wait. Then it chooses
// the zone of this run, with a function that also returns the other zones. End ends the run.
func Begin(ctx context.Context, windows Windows, choose func(context.Context) (zone string, others []string, err error)) (*Run, error) {
	unlock, err := windows.Lock(ctx, creating)
	if err != nil {
		return nil, err
	}
	zone, others, err := choose(ctx)
	if err != nil {
		unlock()
		return nil, err
	}
	return &Run{windows: windows, zone: zone, others: others, unlock: unlock}, nil
}

// Use lets the next run create its machines, because this one has all of its own. Until End, no
// run starts the service again.
func (r *Run) Use(ctx context.Context) error {
	unlock, err := r.windows.Lock(ctx, using(r.zone))
	if err != nil {
		return err
	}
	r.unlock()
	r.unlock = unlock
	return nil
}

// Zone returns the zone for the machines.
func (r *Run) Zone() string { return r.zone }

// End ends the run.
func (r *Run) End() { r.unlock() }

// Create creates a machine with a function that returns ErrNone if it got no address, and that
// replaces the machine if there is one from before.
//
// The first machine without an address says nothing about Windows, because the kernel can panic
// before it asks for one. It hardly does so twice. After the second one, Create starts the service
// again, at most once in a run, and tries for the last time.
func (r *Run) Create(ctx context.Context, create func() error) error {
	err := create()
	if errors.Is(err, ErrNone) {
		err = create()
	}
	if !errors.Is(err, ErrNone) {
		return err
	}
	if r.restarted {
		return fmt.Errorf("%w, also after its service started again", err)
	}
	if err := r.restart(ctx); err != nil {
		return fmt.Errorf("%w: %w", ErrNone, err)
	}
	return create()
}

// restart starts the service again once no run uses its machines, which would lose their network.
// No other run does it at the same time, because none creates machines meanwhile.
func (r *Run) restart(ctx context.Context) error {
	if !r.windows.CanRestart(ctx) {
		return errors.New("this user cannot start its service again")
	}
	var unlocks []func()
	defer func() {
		for _, unlock := range unlocks {
			unlock()
		}
	}()
	for _, zone := range r.others {
		unlock, err := r.windows.Lock(ctx, using(zone))
		if err != nil {
			return err
		}
		unlocks = append(unlocks, unlock)
	}
	r.restarted = true
	return r.windows.Restart(ctx)
}
