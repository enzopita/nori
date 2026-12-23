package podman

import (
	"errors"
	"slices"
	"strings"
)

// What a person reads of an operation that failed because of Podman itself.
const (
	damagedReason  = "Podman reports database damage. See “If Podman reports database damage” in the Nori guide."
	unlistedReason = "Podman could not list containers. Run nori doctor as nori on the machine that runs the app."
	uncleanReason  = "Nori could not finish cleaning up this operation."
)

// uncleanError is why an operation failed that could not remove what it left either.
type uncleanError struct{ cause, left error }

func (e *uncleanError) Error() string { return reasonOf(e) }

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
func reasonOf(err error) string {
	causes, isUnclean := causesOf(err)
	unlisted := map[string]bool{} // what Podman said when it could not list the containers
	for _, cause := range causes {
		if failed, ok := errors.AsType[ListingError](cause); ok {
			unlisted[saidIn(failed)] = true
		}
	}
	var reasons []string
	told := map[string]bool{} // what Podman said that is in the reasons
	for _, cause := range causes {
		reason, said := cause.Error(), saidIn(cause)
		failed, isUnlisted := errors.AsType[ListingError](cause)
		switch {
		case isUnlisted && failed.Cause == Damaged, !isUnlisted && causeIn(cause) == Damaged:
			reason = damagedReason
		case isUnlisted, said != "" && unlisted[said]:
			reason = unlistedReason
		case said != "" && told[said]:
			continue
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
