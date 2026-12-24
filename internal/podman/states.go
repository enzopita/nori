package podman

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"time"

	"github.com/enzopita/nori/internal/app"
)

// States returns the status of each app of this machine that did not end for good, or
// that is not as the server recorded it. systemd forgets the others, or says that they
// failed. While Podman cannot list the containers, the ones that failed and the jobs that
// ended are there too, and each one has the reason.
//
// It asks Podman for the containers only if an app needs one. It then asks how they are too,
// and leaves out what is different in them if Podman does not say it in time.
func States(ctx context.Context, recorded app.Recorded) (app.Statuses, error) {
	ready, err := time.ParseDuration(readyTime)
	if err != nil {
		return nil, err
	}
	seen, err := lookAtAll(ctx, slices.Sorted(maps.Keys(recorded))...)
	if err != nil {
		return nil, err
	}
	for id, now := range seen {
		if unit, isRecorded := recorded[id]; isRecorded && !unit.Starts && now.phase == ended {
			// An app that someone stopped did not fail, also if it did not end with 0 then. The
			// server knows how a job ended.
			now.failed, now.failures = false, 0
			seen[id] = now
		}
	}
	limited, cancel := context.WithTimeout(ctx, statesLimit)
	defer cancel()
	found, err := healthOf(limited, seen)
	unlisted, isUnlisted := errors.AsType[ListingError](err)
	if err != nil && !isUnlisted {
		return nil, err
	}
	if isUnlisted {
		slog.Error("could not find out how the apps are", "error", err)
	}
	statuses := app.Statuses{}
	for id, now := range seen {
		goesOn := now.phase != ended && now.phase != endedWell
		switch {
		case isUnlisted && (goesOn || now.failed || now.phase == endedWell):
			statuses[id] = now.statusBecause(unlisted.Cause.stateReason())
		case goesOn:
			statuses[id] = now.status(ready, found[id])
		}
	}
	var containers map[string]app.Drift
	if !isUnlisted {
		containers, err = compareContainers(limited, recorded, seen)
	}
	// That Podman does not say how the containers are is no drift, and hides no other one.
	_, isUnchecked := errors.AsType[uncheckedContainerError](err)
	if err != nil && !isUnlisted && !isUnchecked {
		return nil, err
	}
	drift, err := findDrift(ctx, recorded, seen, containers)
	if _, isUnread := errors.AsType[unreadUnitError](err); isUnread {
		slog.Warn("cannot read the unit of an app, so it counts as changed", "error", err)
	} else if err != nil {
		return nil, err
	}
	for id, differences := range drift {
		status, isThere := statuses[id]
		switch {
		case isThere:
		case seen[id].failed:
			status.State = app.StateFailed
		default:
			status.State = app.StateStopped
		}
		status.Drift = differences
		statuses[id] = status
	}
	return statuses, nil
}

// healthOf is healthOfApps for the apps of a machine as systemd sees them. If none runs, it
// only finds out whether Podman can list the containers, for the ones that systemd starts
// or gave up on: that can be why they do not run. A job that ended needs it too, because
// Podman has to say how.
func healthOf(ctx context.Context, seen map[string]appearance) (map[string]health, error) {
	runs, isTried := false, false
	for _, now := range seen {
		runs = runs || now.phase == running
		isTried = isTried || now.phase != ended || now.failed
	}
	switch {
	case runs:
		return healthOfApps(ctx)
	case isTried:
		return nil, checkListingWithin(ctx, statesLimit)
	default:
		return nil, nil //nolint:nilnil // no app runs, so none has a health
	}
}

// ForgetFailures makes systemd forget how many times an app failed, once it ran for
// long enough in a row. Then the next wait is the shortest one again. The container
// goes on as it is. It does so until ctx is done.
func ForgetFailures(ctx context.Context) error {
	stable, err := time.ParseDuration(stableTime)
	if err != nil {
		return err
	}
	for ctx.Err() == nil {
		next := stable
		seen, err := lookAtAll(ctx)
		if err != nil && ctx.Err() == nil {
			slog.Error("could not see which apps run well again", "error", err)
		}
		for id, now := range seen {
			if now.phase != running || now.failures == 0 {
				continue // if it starts later than this, it is not stable before the next look
			}
			if now.ran < stable {
				next = min(next, stable-now.ran)
				continue
			}
			if err := resetFailed(ctx, id); err != nil && ctx.Err() == nil {
				slog.Error("could not forget the failures of an app that runs well again", "app", id, "error", err)
			}
		}
		if err := wait(ctx, next); err != nil {
			return nil //nolint:nilerr // the agent is stopping
		}
	}
	return nil
}
