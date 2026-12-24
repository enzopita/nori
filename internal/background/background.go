// Package background runs work that goes on after whoever asked for it left.
package background

import (
	"context"
	"errors"
	"sync"
)

// Group is work that ends with the process.
type Group struct {
	start func(work func(context.Context))
	stop  context.CancelFunc

	mu      sync.Mutex
	stopped bool
	working sync.WaitGroup
}

// ErrStopped means that the process is ending, and starts no more work.
var ErrStopped = errors.New("nori is stopping")

// NewGroup returns a group without work. The work receives what ctx has, but not
// its end: only Stop ends it.
func NewGroup(ctx context.Context) *Group {
	ctx, stop := context.WithCancel(context.WithoutCancel(ctx))
	g := &Group{stop: stop}
	g.start = func(work func(context.Context)) { g.working.Go(func() { work(ctx) }) }
	return g
}

// Go runs work at the same time as the rest. It returns ErrStopped after Stop.
func (g *Group) Go(work func(context.Context)) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.stopped {
		return ErrStopped
	}
	g.start(work)
	return nil
}

// Stop asks the work to end, and waits until it did.
func (g *Group) Stop() {
	g.mu.Lock()
	g.stopped = true
	g.mu.Unlock()
	g.stop()
	g.working.Wait()
}
