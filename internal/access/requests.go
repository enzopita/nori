package access

import (
	"context"
	"errors"
	"fmt"

	"github.com/enzopita/nori/internal/store"
)

// Request is a request that has a key, so that it can be repeated without making the
// change twice. The key belongs to the access token.
type Request struct {
	store.KeyedRequest
	// Answer returns what is kept with the key of what the caller receives for what the
	// change returned. It never has an access token or anything else that is shown only
	// once, and it has no document, which the operation keeps already.
	Answer func(result any) ([]byte, error)
}

// Asking returns the identity as the one that makes a request with a key. Whatever
// changes something on its behalf then does it only once.
func (i Identity) Asking(request Request) Identity {
	i.request = &request
	return i
}

// RepeatedError means that a request with the same key made the change already, and
// that nothing changed now. It has what that one did. Whoever asks for a change returns
// it as any other error, so that nothing that follows a change happens twice.
type RepeatedError struct{ Used UsedKey }

func (RepeatedError) Error() string { return "the request was made already" }

// ErrRequestKeyReused means that a request has the key of another one, which asked
// something else.
var ErrRequestKeyReused = errors.New("this request key was used for something else, so nothing changed now. Use a new one")

// ErrRequestKeyNotFound means that an access token used no such key in the last days.
var ErrRequestKeyNotFound = errors.New("this access token did not use this request key in the last 7 days, so the request changed nothing")

// UsedKey is what a request with a key did.
type UsedKey = store.UsedKey

// RequestKeyLifetime is how long a key says what its request did.
const RequestKeyLifetime = store.RequestKeyLifetime

// RequestKey returns what a request of the same access token with a key did. It
// returns ErrRequestKeyNotFound if none changed anything, and ErrRequestKeyReused if
// the intent, unless it is nil, is not the one that the request had.
func (c *Control) RequestKey(ctx context.Context, by Identity, key string, intent []byte) (UsedKey, error) {
	used, err := c.View(by).RequestKey(ctx, key, intent)
	switch {
	case errors.Is(err, store.ErrKeyNotUsed):
		return UsedKey{}, ErrRequestKeyNotFound
	case errors.Is(err, store.ErrKeyReused):
		return UsedKey{}, ErrRequestKeyReused
	default:
		return used, err
	}
}

// keys are what an open change knows of the keys of its access token.
type keys interface {
	UsedKey(ctx context.Context, request store.KeyedRequest) (store.UsedKey, error)
	UseKey(ctx context.Context, request store.KeyedRequest, answer []byte) error
}

// once makes an open change. If the request has a key, it keeps what the change did
// with it. It returns a RepeatedError if that happened already, and ErrRequestKeyReused
// if the key was used for something else.
func once[T any](ctx context.Context, by Identity, open keys, change func() (T, error)) (T, error) {
	var nothing T
	request := by.request
	if request == nil {
		return change()
	}
	used, err := open.UsedKey(ctx, request.KeyedRequest)
	switch {
	case errors.Is(err, store.ErrKeyReused):
		return nothing, RefusedError{ErrRequestKeyReused}
	case err == nil:
		return nothing, RepeatedError{used}
	case !errors.Is(err, store.ErrKeyNotUsed):
		return nothing, err
	}
	result, err := change()
	if err != nil {
		return nothing, err
	}
	answer, err := request.Answer(result)
	if err != nil {
		return nothing, fmt.Errorf("describe what a request did: %w", err)
	}
	if err := open.UseKey(ctx, request.KeyedRequest, answer); err != nil {
		return nothing, err
	}
	return result, nil
}
