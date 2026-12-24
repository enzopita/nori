package podman

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"

	"github.com/enzopita/nori/internal/app"
)

// findDrift returns what is not as the server recorded it in each app that has something
// like that. How systemd sees each of the apps is in seen, and what compareContainers found
// is in containers. It changes nothing.
func findDrift(ctx context.Context, recorded app.Recorded, seen map[string]appearance, containers map[string]app.Drift) (map[string][]app.Drift, error) {
	drift := map[string][]app.Drift{}
	stops := false
	for _, id := range slices.Sorted(maps.Keys(recorded)) {
		found, err := compareUnit(id, recorded[id], seen[id])
		if err != nil {
			return nil, err
		}
		if different, ok := containers[id]; ok {
			found = append(found, different)
		}
		if len(found) > 0 {
			drift[id] = found
		}
		stops = stops || slices.ContainsFunc(found, func(d app.Drift) bool { return d.Kind == app.NotRunning })
	}
	// systemd stops every app with the machine, and nobody else did it then.
	if stops && interrupted(ctx) {
		return nil, ErrInterrupted
	}
	return drift, nil
}

// compareUnit returns how the unit of an app, the config files that it names, and whether
// the app runs, are not as the server recorded them. It leaves room for what is different
// in the container.
func compareUnit(appID string, recorded app.Unit, now appearance) ([]app.Drift, error) {
	path, err := unitPath(appID)
	if err != nil {
		return nil, err
	}
	content, err := os.ReadFile(path)
	exists := !errors.Is(err, os.ErrNotExist)
	unit := unitOf(string(content))
	var found []app.Drift
	switch {
	case !exists:
		found = append(found, app.Drift{Kind: app.UnitMissing, File: path})
	case err != nil: // Nori gave the app one that it can read
		slog.Warn("cannot read the unit of an app, so someone changed it", "app", appID, "error", err)
		found = append(found, app.Drift{Kind: app.UnitChanged, File: path})
	case unit.Digest != recorded.Digest:
		kept, err := readWritten(appID)
		if err != nil {
			return nil, err
		}
		changed := app.Drift{Kind: app.UnitChanged, File: path}
		if kept.Unit.Digest == recorded.Digest { // otherwise, the machine is an older copy
			changed.Options = changedOptions(kept.Lines, linesOf(string(content)))
		}
		found = append(found, changed)
	}
	additions, err := additionsTo(appID, now)
	if err != nil {
		return nil, err
	}
	for _, file := range additions {
		// One that is gone since, or that Nori cannot read, still changes the app.
		added, _ := os.ReadFile(file) //nolint:errcheck // see above
		found = append(found, app.Drift{Kind: app.UnitChanged, File: app.Printable(file), Options: changedOptions(nil, linesOf(string(added)))})
	}
	files, err := compareFiles(appID, string(content))
	if err != nil {
		return nil, err
	}
	found = append(found, files...)
	switch runs := now.phase != ended; {
	case recorded.Starts && !runs && !now.failed: // systemd gave up on one that failed
		found = append(found, app.Drift{Kind: app.NotRunning})
	case !recorded.Starts && runs:
		found = append(found, app.Drift{Kind: app.NotStopped})
	case exists && unit.Digest == recorded.Digest && unit.Starts != recorded.Starts:
		found = append(found, app.Drift{Kind: app.UnitChanged, File: path, Options: []string{"WantedBy"}})
	}
	return found[:min(len(found), app.MaxDrift-1)], nil
}

// additionsTo returns the files that change how an app runs, besides its unit: the ones that
// systemd read last, and the ones of unitAdditions.
func additionsTo(appID string, now appearance) ([]string, error) {
	more, err := unitAdditions(appID)
	return slices.Concat(now.changes, more), err
}

// unitAdditions returns the files that Quadlet adds to the unit of an app alone. Nori
// never writes one.
func unitAdditions(appID string) ([]string, error) {
	path, err := unitPath(appID)
	if err != nil {
		return nil, err
	}
	return filepath.Glob(filepath.Join(path+".d", "*.conf"))
}
