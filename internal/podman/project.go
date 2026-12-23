package podman

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/enzopita/nori/internal/app"
	"github.com/enzopita/nori/internal/systemd"
)

// removeProject removes all that a project has on the machine: its apps, its volumes and
// its network. It looks for them by itself, because the server does not know what an
// operation left whose end nobody knows. What it finds out before the first step keeps it
// from changing anything. Doing it again after it failed removes what is left.
func (a *Apps) removeProject(ctx context.Context, order app.Order, journal Journal) (applied bool, err error) {
	project := order.App.Project
	kept, err := volumesOfProject(ctx, project)
	if err != nil {
		return false, err
	}
	if len(kept) > 0 && !order.DeleteVolumes {
		return false, fmt.Errorf("the machine has volumes that the server did not know, and nobody confirmed that their data goes too, so nothing was removed there. "+
			"Removing the project with --delete-volumes deletes them: %s", strings.Join(kept, ", "))
	}
	if err := refuseOthersInNetwork(ctx, project); err != nil {
		return false, err
	}
	apps, err := appsOfProject(ctx, order)
	if err != nil {
		return false, err
	}
	if err := journal.Begin(app.Stopping); err != nil {
		return false, err
	}
	if err := stopUnits(ctx, apps); err != nil {
		return false, err
	}
	for _, id := range apps {
		if err := a.removeApp(ctx, id); err != nil {
			return false, err
		}
	}
	if len(kept) > 0 {
		if err := journal.Begin(app.Deleting); err != nil {
			return false, err
		}
		for _, volume := range kept {
			if _, err := run(ctx, "volume", "rm", volume); err != nil {
				return false, err
			}
		}
	}
	a.reserving.Lock()
	defer a.reserving.Unlock()
	if err := removeNetwork(ctx, project); err != nil {
		return false, err
	}
	return true, nil
}

// volumesOfProject returns the names of the volumes that Nori created for a project. A
// label alone proves nothing, because anyone can copy it.
func volumesOfProject(ctx context.Context, project app.Project) ([]string, error) {
	kept, err := volumes(ctx)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, volume := range kept {
		id, named := strings.CutPrefix(volume.name, volumeName(""))
		if named && app.IsID(id) && volume.labels[projectLabel] == project.ID {
			names = append(names, volume.name)
		}
	}
	return names, nil
}

// appsOfProject returns the IDs of the apps that an order to remove a project is about:
// the ones that the server knows, which can have left only a secret here, and the ones
// that the machine has.
func appsOfProject(ctx context.Context, order app.Order) ([]string, error) {
	found := slices.Clone(order.Apps)
	written, err := units()
	if err != nil {
		return nil, err
	}
	for _, unit := range written {
		id := unit.labels[appLabel]
		if app.IsID(id) && unit.name == containerName(id)+".container" && unit.labels[projectLabel] == order.App.Project.ID {
			found = append(found, id)
		}
	}
	listed, err := listContainers(ctx)
	if err != nil {
		return nil, err
	}
	for _, c := range listed {
		if id := c.appID(); id != "" && c.Labels[projectLabel] == order.App.Project.ID {
			found = append(found, id)
		}
	}
	slices.Sort(found)
	return slices.Compact(found), nil
}

// refuseOthersInNetwork fails if a container that Nori did not create is in the network of
// a project. Removing the network would take it from the container.
func refuseOthersInNetwork(ctx context.Context, project app.Project) error {
	listed, err := listContainers(ctx)
	if err != nil {
		return err
	}
	var others []string
	for _, c := range listed {
		if c.appID() == "" && slices.Contains(c.Networks, networkName(project.ID)) {
			others = append(others, c.name())
		}
	}
	if len(others) == 0 {
		return nil
	}
	return fmt.Errorf("the network %s of the project has containers that Nori did not create, so nothing was removed there. "+
		"Disconnect them first: %s", networkName(project.ID), strings.Join(others, ", "))
}

// stopUnits stops the apps with these IDs that did not end, all of them at once: systemd
// knows which one has to stop before another.
func stopUnits(ctx context.Context, appIDs []string) error {
	seen, err := lookAtAll(ctx)
	if err != nil {
		return err
	}
	command := []string{"stop"}
	for _, id := range appIDs {
		if now, known := seen[id]; known && now.phase != ended {
			command = append(command, service(id))
		}
	}
	if len(command) == 1 {
		return nil
	}
	_, err = systemd.Control(ctx, command...)
	return err
}
