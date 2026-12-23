package access

import (
	"context"
	"errors"
	"sync"

	"github.com/enzopita/nori/internal/store"
)

// ErrStopping means that the server ends what would otherwise go on for as long as its
// caller wants.
var ErrStopping = errors.New("the server is stopping")

// lasting are the requests that go on for as long as their callers want. The access
// token of each was valid when it began, and has to be valid until it ends.
type lasting struct {
	mu       sync.Mutex
	requests map[*lastingRequest]struct{}
	stopping bool
}

type lastingRequest struct {
	accessTokenID int64
	end           context.CancelCauseFunc
}

func newLasting() *lasting { return &lasting{requests: map[*lastingRequest]struct{}{}} }

// add holds a request until remove is called.
func (l *lasting) add(request *lastingRequest) (remove func()) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.stopping {
		request.end(ErrStopping)
		return func() {}
	}
	l.requests[request] = struct{}{}
	return func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		delete(l.requests, request)
	}
}

// endOf ends the requests of an access token.
func (l *lasting) endOf(accessTokenID int64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for request := range l.requests {
		if request.accessTokenID == accessTokenID {
			request.end(ErrUnauthenticated)
		}
	}
}

// stop ends every request, and the ones that come later.
func (l *lasting) stop() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.stopping = true
	for request := range l.requests {
		request.end(ErrStopping)
	}
}

// WhileValid returns a context for a request that goes on for as long as its caller
// wants. It is done, with ErrUnauthenticated as its cause, as soon as the access token
// is revoked, and with ErrStopping when the server stops. The caller calls release at
// the end. If the access token was revoked since it was authenticated, it records the
// attempt in the audit log, as an action on target, and returns ErrUnauthenticated.
func (c *Control) WhileValid(ctx context.Context, by Identity, action, target string) (valid context.Context, release func(), err error) {
	valid, end := context.WithCancelCause(ctx)
	remove := c.lasting.add(&lastingRequest{accessTokenID: by.accessTokenID, end: end})
	release = func() {
		remove()
		end(nil)
	}
	// From here on, revoking the access token ends the request, so only what happened
	// before is left to find out.
	if err := c.View(by).CheckActive(ctx); err != nil {
		release()
		if errors.Is(err, store.ErrRevoked) {
			err = c.deny(ctx, by, action, target, ErrUnauthenticated)
		}
		return nil, nil, err
	}
	return valid, release, nil
}

// EndLasting ends what WhileValid lets go on, because the server stops.
func (c *Control) EndLasting() { c.lasting.stop() }
