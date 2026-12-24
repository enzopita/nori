package podman

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"github.com/enzopita/nori/internal/app"
)

// madeContainer is what the machine keeps of the container that an operation gave to an
// app, to notice that the one that it has now is different.
type madeContainer struct {
	// Podman is the version that made it. Another one can describe the same container in
	// other words.
	Podman  string   `json:"podman"`
	Options []option `json:"options"`
}

// Everything that a container has when it starts is in the command that made it, and
// podman update changes only these options after that. The list is explicit, because
// Podman also says things that are of one container, or of the machine at that moment.
//
// The options of that command come in any order, and the words of the program do not: in
// another order, they can make it do something else. So these are here too.
var (
	programConfig = []string{"Entrypoint", "Cmd"}
	updatedConfig = []string{"Healthcheck", "HealthcheckOnFailureAction"}
	updatedHost   = []string{
		"Memory", "MemoryReservation", "MemorySwap", "MemorySwappiness", "NanoCpus", "CpuShares", "CpuPeriod", "CpuQuota", "CpusetCpus",
		"CpusetMems", "PidsLimit", "BlkioWeight", "BlkioWeightDevice", "BlkioDeviceReadBps", "BlkioDeviceWriteBps", "BlkioDeviceReadIOps",
		"BlkioDeviceWriteIOps", "RestartPolicy",
	}
)

// ofOneContainer are the variables that Podman sets by itself in each container, and
// that podman update takes out of what it says.
var ofOneContainer = []string{"HOSTNAME", "HOME"}

const imageOption = "Image"

// uncheckedContainerError means that nobody knows whether the container of an app is as the
// one that Nori gave it, because Podman could not say how it is.
type uncheckedContainerError struct{ err error }

func (uncheckedContainerError) Error() string {
	return "Podman could not check the container. Run nori doctor as nori on the machine that runs the app."
}

func (e uncheckedContainerError) Unwrap() error { return e.err }

// inspectContainers returns the options of the containers of some apps, by the ID of the app. One
// that Podman does not have is not there: it can end at any moment. It fails if Podman cannot say
// how one of them is, which proves nothing about it.
func inspectContainers(ctx context.Context, ids []string) (map[string][]option, error) {
	if len(ids) == 0 {
		return map[string][]option{}, nil
	}
	command := []string{"container", "inspect"}
	for _, id := range ids {
		command = append(command, containerName(id))
	}
	var listed []struct {
		Name       string                     `json:"Name"`
		Image      string                     `json:"Image"` // its ID
		Config     map[string]json.RawMessage `json:"Config"`
		HostConfig map[string]json.RawMessage `json:"HostConfig"`
	}
	if err := list(ctx, &listed, command...); err != nil {
		if !strings.Contains(err.Error(), "no such container") {
			return nil, err
		}
		found := map[string][]option{}
		if len(ids) == 1 {
			return found, nil
		}
		// Podman says nothing of the others then, so each one has a question of its own.
		for _, id := range ids {
			one, err := inspectContainers(ctx, []string{id})
			if err != nil {
				return nil, err
			}
			found[id] = one[id]
		}
		return found, nil
	}
	found := map[string][]option{}
	for _, c := range listed {
		var variables, command []string
		if text := c.Config["Env"]; text != nil {
			if err := json.Unmarshal(text, &variables); err != nil {
				return nil, fmt.Errorf("cannot read the variables of a container: %w", err)
			}
		}
		if text := c.Config["CreateCommand"]; text != nil {
			if err := json.Unmarshal(text, &command); err != nil {
				return nil, fmt.Errorf("cannot read the command that made a container: %w", err)
			}
		}
		// Quadlet writes the same options in another order each time that it reads a unit.
		slices.Sort(command)
		options := []option{{imageOption, digestOf(c.Image)}, {"CreateCommand", digestOf(strings.Join(command, "\x00"))}}
		for _, variable := range variables {
			if name, _, _ := strings.Cut(variable, "="); !slices.Contains(ofOneContainer, name) {
				options = append(options, option{nameOf("Environment", variable), digestOf(variable)})
			}
		}
		for _, name := range slices.Concat(programConfig, updatedConfig) {
			options = append(options, option{name, digestOf(string(c.Config[name]))})
		}
		for _, name := range updatedHost {
			options = append(options, option{name, digestOf(string(c.HostConfig[name]))})
		}
		found[strings.TrimPrefix(c.Name, containerPrefix)] = options
	}
	return found, nil
}

// keepContainer keeps how the container of an app is once an operation ended. An app that
// does not run then has none, and the one from before counts while its unit is the same. It
// also counts if the operation gave the app no other one, or went on after an interruption with
// one that is not only of the unit that Nori wrote: what is different in the container is then
// what someone changed.
//
// Without it, only a difference in the container goes unnoticed, so a failure is only for
// the log. Later, someone can have changed the container, so this tries again for a while,
// unless Podman fails because of something that does not pass by itself.
func keepContainer(ctx context.Context, appID string, isNew bool) {
	err := inCheckLimit(ctx, func(ctx context.Context) error {
		for {
			err := tryToKeepContainer(ctx, appID, isNew)
			if err == nil || causeIn(err) != UnknownCause || wait(ctx, checkInterval) != nil {
				return err
			}
		}
	})
	if err != nil && ctx.Err() == nil {
		slog.Warn("could not keep how the container of an app is, so what someone changes in it goes unnoticed", "app", appID, "error", err)
	}
}

func tryToKeepContainer(ctx context.Context, appID string, isNew bool) error {
	kept, err := readWritten(appID)
	if err != nil || kept.Container != nil && !isNew {
		return err
	}
	now, err := look(ctx, appID)
	if err != nil || now.phase != running {
		return err
	}
	found, err := inspectContainers(ctx, []string{appID})
	if err != nil || found[appID] == nil {
		return err
	}
	if !kept.isUnitOf(appID) || len(now.changes) > 0 {
		return nil
	}
	version, err := Version(ctx)
	if err != nil {
		return err
	}
	kept.Container = &madeContainer{version, found[appID]}
	return keep(appID, kept)
}

// isUnitOf reports whether an app still has this unit, and no file of Quadlet that adds to it.
func (w written) isUnitOf(appID string) bool {
	unit, err := readUnit(appID)
	if err != nil || unitOf(unit).Digest != w.Unit.Digest {
		return false
	}
	added, err := unitAdditions(appID)
	return err == nil && len(added) == 0
}

// compareContainers returns how the container of each app that runs is not as the one that
// Nori gave it, if it is not. It returns an uncheckedContainerError if Podman cannot say how
// they are.
func compareContainers(ctx context.Context, recorded app.Recorded, seen map[string]appearance) (map[string]app.Drift, error) {
	expected := map[string]madeContainer{}
	var ids []string
	for id := range recorded {
		if seen[id].phase != running {
			continue
		}
		kept, err := readWritten(id)
		if err != nil {
			return nil, err
		}
		if kept.Container != nil && kept.Unit.Digest == recorded[id].Digest { // otherwise, it is of another revision
			expected[id] = *kept.Container
			ids = append(ids, id)
		}
	}
	found, err := inspectContainers(ctx, ids)
	if err != nil {
		slog.Error("could not check the containers of apps", "error", err)
		return nil, uncheckedContainerError{err}
	}
	version := ""
	different := map[string]app.Drift{}
	for id, options := range found {
		if options == nil || slices.Equal(expected[id].Options, options) {
			continue
		}
		if version == "" { // most of the time, nobody needs it
			if version, err = Version(ctx); err != nil {
				slog.Error("could not check the containers of apps", "error", err)
				return nil, uncheckedContainerError{err}
			}
		}
		before := expected[id].Options
		if version != expected[id].Podman {
			before, options = onlyImage(before), onlyImage(options)
		}
		if names := changedOptions(before, options); len(names) > 0 {
			different[id] = app.Drift{Kind: app.ContainerChanged, Options: names}
		}
	}
	return different, nil
}

// onlyImage returns the option of a container that every version of Podman says in the
// same words.
func onlyImage(options []option) []option {
	return slices.DeleteFunc(slices.Clone(options), func(o option) bool { return o.Name != imageOption })
}
