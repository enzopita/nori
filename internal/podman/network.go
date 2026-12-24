package podman

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/enzopita/nori/internal/app"
)

// belonging is what the machine has that can belong to a project, as its labels say.
type belonging struct {
	kind     kind
	name     string
	labels   map[string]string
	isolated bool     // only of a network
	app      string   // only of a unit, the name of its app
	volumes  []string // only of a unit, the names of the ones that its app has
}

// kind is what a belonging is, as a person calls it.
type kind string

const (
	kindNetwork   kind = "network"
	kindVolume    kind = "volume"
	kindUnit      kind = "unit"
	kindContainer kind = "container"
)

func (b belonging) String() string { return "the " + string(b.kind) + " " + b.name }

// ofAnother reports whether it has the range of user IDs of a project, and belongs to
// another one.
func (b belonging) ofAnother(project app.Project) bool {
	return b.labels[rangeLabel] == strconv.Itoa(project.IDRange) && b.labels[projectLabel] != project.ID
}

// networks lists the networks of the machine.
func networks(ctx context.Context) ([]belonging, error) {
	var listed []struct {
		Name    string            `json:"name"`
		Labels  map[string]string `json:"labels"`
		Options map[string]string `json:"options"`
	}
	err := answeredSoon(ctx, func(ctx context.Context) error {
		return list(ctx, &listed, "network", "ls", "--format", "json")
	})
	if err != nil {
		return nil, err
	}
	found := make([]belonging, 0, len(listed))
	for _, n := range listed {
		found = append(found, belonging{kind: kindNetwork, name: n.Name, labels: n.Labels, isolated: n.Options["isolate"] == "strict"})
	}
	return found, nil
}

// volumes lists the volumes of the machine.
func volumes(ctx context.Context) ([]belonging, error) {
	var listed []struct {
		Name   string            `json:"Name"`
		Labels map[string]string `json:"Labels"`
	}
	err := answeredSoon(ctx, func(ctx context.Context) error {
		return list(ctx, &listed, "volume", "ls", "--format", "json")
	})
	if err != nil {
		return nil, err
	}
	found := make([]belonging, 0, len(listed))
	for _, v := range listed {
		found = append(found, belonging{kind: kindVolume, name: v.Name, labels: v.Labels})
	}
	return found, nil
}

// units lists the units of apps. The container of an app that is stopped does not
// exist, and its unit does. Another operation can remove an app meanwhile.
func units() ([]belonging, error) {
	directory, err := unitDirectory()
	if err != nil {
		return nil, err
	}
	files, err := filepath.Glob(filepath.Join(directory, containerPrefix+"*.container"))
	if err != nil {
		return nil, err
	}
	found := make([]belonging, 0, len(files))
	for _, file := range files {
		content, err := os.ReadFile(file)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		unit := belonging{kind: kindUnit, name: filepath.Base(file), labels: labelsIn(string(content))}
		for line := range strings.Lines(string(content)) {
			switch key, value, _ := strings.Cut(strings.TrimSpace(line), "="); key {
			case "NetworkAlias":
				unit.app = value
			case "Volume":
				name, _, _ := strings.Cut(value, ":")
				unit.volumes = append(unit.volumes, name)
			}
		}
		found = append(found, unit)
	}
	return found, nil
}

// labelsIn returns the labels that a unit gives to its container.
func labelsIn(unit string) map[string]string {
	labels := map[string]string{}
	for line := range strings.Lines(unit) {
		if label, isLabel := strings.CutPrefix(strings.TrimSpace(line), "Label="); isLabel {
			name, value, _ := strings.Cut(label, "=")
			labels[name] = value
		}
	}
	return labels
}

// list reads what a command of Podman answers in JSON.
func list(ctx context.Context, into any, args ...string) error {
	output, err := run(ctx, args...)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(output, into); err != nil {
		return fmt.Errorf("cannot read what podman %s answered: %w", strings.Join(args, " "), err)
	}
	return nil
}

// workloads lists the units and the containers of the machine.
func workloads(ctx context.Context) ([]belonging, error) {
	found, err := units()
	if err != nil {
		return nil, err
	}
	containers, err := listContainers(ctx)
	if err != nil {
		return nil, err
	}
	for _, c := range containers {
		found = append(found, belonging{kind: kindContainer, name: c.name(), labels: c.Labels})
	}
	return found, nil
}

// reserve makes sure that a new app has its name and its range of user IDs for
// itself on a machine with these volumes, and that its project has its network. What
// an interrupted attempt left of the same app is not in the way. If the app gets another
// unit, whatever the one that it has says is not in the way either. It fails if nobody can
// tell of which project a volume is.
func reserve(ctx context.Context, a app.App, replacesUnit bool) error {
	working, err := workloads(ctx)
	if err != nil {
		return err
	}
	if replacesUnit {
		working = slices.DeleteFunc(working, func(b belonging) bool { return b.kind == kindUnit && b.name == containerName(a.ID)+".container" })
	}
	connected, err := networks(ctx)
	if err != nil {
		return err
	}
	kept, lost, err := volumesAndLost(ctx)
	if err != nil {
		return err
	}
	if len(lost) > 0 {
		return answerError{lostVolumesError{lost}} // one of them can have the same range
	}
	all := slices.Concat(connected, working, kept)
	// Starting a unit of Quadlet removes the container that has its name.
	for _, b := range working {
		if name := containerName(a.ID); (b.name == name || b.name == name+".container") && b.labels[appLabel] != a.ID {
			return answerError{fmt.Errorf("the machine has %s, which Nori did not create for this app and does not replace", b)}
		}
	}
	var others []string
	for _, b := range all {
		if b.ofAnother(a.Project) {
			others = append(others, b.String())
		}
	}
	if len(others) > 0 {
		return answerError{fmt.Errorf("the machine still has something of another project with the same range of user IDs, which could read what this app writes. "+
			"Remove it from the machine first: %s", strings.Join(others, ", "))}
	}
	name := networkName(a.Project.ID)
	for _, n := range connected {
		if n.name != name {
			continue
		}
		if !n.isolated || n.labels[projectLabel] != a.Project.ID || n.labels[rangeLabel] != strconv.Itoa(a.Project.IDRange) {
			return answerError{fmt.Errorf("the machine has %s, which is not as Nori creates it, so it could connect the app to others", n)}
		}
		return nil
	}
	// Without the option, the apps of another network can reach these by address.
	err = act(ctx, nil, "network", "create", "--opt", "isolate=strict", "--label", projectLabel+"="+a.Project.ID,
		"--label", rangeLabel+"="+strconv.Itoa(a.Project.IDRange), name)
	return err
}

// removeUnusedNetwork removes the network of a project that has no app on the machine
// anymore. A network that has a container of someone else stays, because the container
// would lose it.
func removeUnusedNetwork(ctx context.Context, project app.Project) error {
	onDisk, err := units()
	if err != nil {
		return err
	}
	ofProject := func(b belonging) bool { return b.labels[projectLabel] == project.ID }
	if slices.ContainsFunc(onDisk, ofProject) {
		return nil
	}
	err = removeNetwork(ctx, project)
	const inUse = 2 // how podman network rm exits then
	if exit, ok := errors.AsType[*exec.ExitError](err); ok && exit.ExitCode() == inUse {
		slog.Warn("the network of a project without apps stays, because a container of someone else uses it", "network", networkName(project.ID))
		return nil
	}
	return err
}

// removeNetwork removes the network of a project, if the machine has it. It fails if a
// container uses it.
func removeNetwork(ctx context.Context, project app.Project) error {
	connected, err := networks(ctx)
	if err != nil {
		return err
	}
	name := networkName(project.ID)
	if !slices.ContainsFunc(connected, func(b belonging) bool { return b.name == name && b.labels[projectLabel] == project.ID }) {
		return nil
	}
	err = act(ctx, nil, "network", "rm", name)
	return err
}
