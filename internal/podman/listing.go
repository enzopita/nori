package podman

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/enzopita/nori/internal/app"
)

// checkLimit is how long Podman has to list the containers, or to read an image, when Nori
// only checks that it can. The tests set a shorter one when they build nori.
var checkLimit = "10s"

// ListingCause is why Podman cannot list the containers.
type ListingCause int

// The causes that Nori tells apart.
const (
	UnknownCause  ListingCause = iota
	Damaged                    // the database of Podman is damaged
	Denied                     // the user cannot read or write a file of Podman
	Misconfigured              // Podman cannot read its configuration
	TimedOut                   // Podman did not answer in time
)

// ListingError means that Podman cannot list the containers, which whatever Nori does with
// an app needs. Its text has what Podman said, which can name anything that the machine has,
// so it is only for whoever is there. The others get the cause.
type ListingError struct {
	Cause ListingCause
	err   error
}

func (e ListingError) Error() string { return "cannot list the containers: " + e.err.Error() }

func (e ListingError) Unwrap() error { return e.err }

// CheckListing returns a ListingError if Podman cannot list the containers of the user who
// runs nori. It opens no file of Podman itself. Podman creates its storage if there is none.
func CheckListing(ctx context.Context) error {
	limit, err := time.ParseDuration(checkLimit)
	if err != nil {
		return err
	}
	return checkListingWithin(ctx, limit)
}

// inCheckLimit asks something of Podman, which has the checkLimit to answer.
func inCheckLimit(ctx context.Context, ask func(context.Context) error) error {
	limit, err := time.ParseDuration(checkLimit)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	return ask(ctx)
}

var errNoAnswer = errors.New("no answer from Podman in time")

// answeredSoon asks something that Podman can say at once, and returns errNoAnswer if it does
// not within the checkLimit. An operation that waits for ever is in the way of each later one
// on its app. What is about images can take longer, while Podman writes one that it downloads.
func answeredSoon(ctx context.Context, ask func(context.Context) error) error {
	return inCheckLimit(ctx, func(ctx context.Context) error {
		err := ask(ctx)
		if err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return errNoAnswer // whatever it said until then
		}
		return err
	})
}

// statesLimit is how long Podman has for all that the states of the apps need. The server
// waits for less than 2 seconds more.
const statesLimit = 3 * time.Second

func checkListingWithin(ctx context.Context, limit time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	if err := act(ctx, nil, "ps", "--all", "--quiet"); err != nil {
		return ListingError{CauseOf(ctx, err), err}
	}
	return nil
}

// stateReason is what the server is told of the apps that need the containers.
func (c ListingCause) stateReason() app.StateReason {
	if c == Damaged {
		return app.PodmanDamaged
	}
	return app.PodmanUnavailable
}

// CauseOf returns why a command that only asks the Podman of this machine failed, which
// ran with ctx. A command that downloads can fail with the words of a registry, and one
// that runs a container with the ones of an app, so this is not for them.
func CauseOf(ctx context.Context, err error) ListingCause {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(err, errNoAnswer) {
		return TimedOut // whatever it said until then
	}
	return causeIn(err)
}

// causeIn is CauseOf for a command that had all the time that it wanted.
func causeIn(err error) ListingCause {
	for line := range strings.Lines(saidIn(err)) {
		// The log of Podman has what it went past, before the error that ended it.
		if strings.HasPrefix(line, "time=") {
			continue
		}
		switch {
		case strings.Contains(line, "database disk image is malformed"):
			return Damaged
		case strings.Contains(line, "permission denied"):
			return Denied
		case strings.Contains(line, "Failed to obtain podman configuration"):
			return Misconfigured
		}
	}
	return UnknownCause
}
