package podman

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
)

// What a person reads of an operation that failed because of Podman itself.
const (
	damagedReason  = "Podman reports database damage. See “If Podman reports database damage” in the Nori guide."
	unlistedReason = "Podman could not list containers. Run nori doctor as nori on the machine that runs the app."
	uncleanReason  = "Nori could not finish cleaning up this operation."
)

// answerError is what Nori found on the machine, or what the app did, that keeps an operation
// from working. To ask again would change nothing. Any other error can be one of a moment, in
// which systemd, Podman or the disk could not do what Nori asked.
type answerError struct{ error }

func (e answerError) Unwrap() error { return e.error }

// uncleanError is why an operation failed that could not remove what it left either.
type uncleanError struct{ cause, left error }

func (e *uncleanError) Error() string { return errors.Join(e.cause, e.left).Error() }

func (e *uncleanError) Unwrap() []error { return []error{e.cause, e.left} }

// withCleanup returns why an operation failed, with what its cleanup returned.
func withCleanup(cause, cleanup error) error {
	if cleanup == nil {
		return cause
	}
	return &uncleanError{cause, cleanup}
}

// reasonOf returns why something failed, for whoever asked for it. One failure of Podman
// can make many of its commands fail, also the ones of the cleanup, and is there once.
//
// What a command of Podman said can name anything that the machine has. So if one failed,
// this asks whether Podman can list the containers, and says only that if it cannot. The log
// then has what Podman said.
func reasonOf(ctx context.Context, err error) string {
	causes, isUnclean := causesOf(err)
	unlisted := whyUnlisted(ctx, causes)
	var reasons []string
	told := map[string]bool{} // what Podman said that is in the reasons
	for _, cause := range causes {
		reason, said := cause.Error(), saidIn(cause)
		failed, isUnlisted := errors.AsType[ListingError](cause)
		switch {
		case isUnlisted:
			reason = failed.Cause.reason()
		case causeIn(cause) == Damaged:
			reason = damagedReason
		case (said != "" || errors.Is(cause, errNoAnswer)) && unlisted != nil:
			reason = unlisted.Cause.reason()
		case said != "" && told[said]:
			continue
		}
		if reason != cause.Error() {
			slog.Error("Podman failed, and whoever asked reads only a fixed text", "error", cause)
		}
		told[said] = true
		if !slices.Contains(reasons, reason) {
			reasons = append(reasons, reason)
		}
	}
	if isUnclean {
		reasons = append(reasons, uncleanReason)
	}
	return sentences(reasons...)
}

// whyUnlisted returns why Podman cannot list the containers, or nil if it can. It asks
// Podman only if a command failed for some errors and none of them says it.
func whyUnlisted(ctx context.Context, causes []error) *ListingError {
	isUnexplained := false
	for _, cause := range causes {
		if failed, ok := errors.AsType[ListingError](cause); ok {
			return &failed
		}
		isUnexplained = isUnexplained || saidIn(cause) != "" && causeIn(cause) != Damaged
	}
	if !isUnexplained {
		return nil
	}
	failed, isUnlisted := errors.AsType[ListingError](CheckListing(ctx))
	if isUnlisted && ctx.Err() == nil { // otherwise something interrupted the check, and it says nothing
		return &failed
	}
	return nil
}

// reason is what whoever asked for an operation reads.
func (c ListingCause) reason() string {
	if c == Damaged {
		return damagedReason
	}
	return unlistedReason
}

// causesOf returns the errors that were put together in one, and whether some of them are
// of a cleanup.
func causesOf(err error) (causes []error, isUnclean bool) {
	joined, ok := err.(interface{ Unwrap() []error }) // one that is inside another text belongs to that text
	if !ok {
		return []error{err}, false
	}
	_, isUnclean = err.(*uncleanError) //nolint:errorlint // see above
	for _, one := range joined.Unwrap() {
		more, unclean := causesOf(one)
		causes, isUnclean = append(causes, more...), isUnclean || unclean
	}
	return causes, isUnclean
}

// saidIn returns what Podman wrote when it failed, if that is why something failed.
func saidIn(err error) string {
	failed, _ := errors.AsType[commandError](err) // the zero one says nothing
	return failed.said
}

// sentences puts texts one after the other, each one as a sentence.
func sentences(texts ...string) string {
	var all strings.Builder
	for _, text := range texts {
		if all.Len() > 0 {
			if !strings.HasSuffix(all.String(), ".") {
				all.WriteString(".")
			}
			all.WriteString(" ")
		}
		all.WriteString(text)
	}
	return all.String()
}
