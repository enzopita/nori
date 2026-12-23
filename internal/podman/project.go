package podman

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/enzopita/nori/internal/app"
	"github.com/enzopita/nori/internal/systemd"
)

// removeProject removes all that Nori manages of a project on the machine: its apps, its
// volumes and its network. It looks for them by itself, because the server does not know what an
// operation left whose end nobody knows. What it finds out before the first step keeps it
// from changing anything. Doing it again after it failed removes what is left.
func (o *operation) removeProject(ctx context.Context) (applied bool, err error) {
	project := o.order.App.Project
	made, err := o.notes.Made()
	if err != nil {
		return false, err
	}
	kept, lost, err := o.apps.volumesOfProject(ctx, project)
	if err != nil {
		return false, err
	}
	if len(kept) > 0 && !o.order.DeleteVolumes {
		return false, fmt.Errorf("the machine has volumes that the server did not know, and nobody confirmed that their data goes too, so nothing was removed there. "+
			"Removing the project with --delete-volumes deletes them: %s", strings.Join(kept, ", "))
	}
	isDoomed := func(name string) bool { return slices.Contains(made.Doomed, name) }
	if unknown := slices.DeleteFunc(slices.Clone(lost), isDoomed); len(unknown) > 0 {
		return false, lostVolumesError{unknown} // some of them can be of the project
	}
	if err := o.apps.refuseOthersInNetwork(ctx, project); err != nil {
		return false, err
	}
	apps, err := o.apps.appsOfProject(ctx, o.order)
	if err != nil {
		return false, err
	}
	if err := o.notes.Begin(app.Stopping); err != nil {
		return false, err
	}
	if err := stopUnits(ctx, apps); err != nil {
		return false, err
	}
	for _, id := range apps {
		if err := o.apps.removeApp(ctx, id); err != nil {
			return false, err
		}
	}
	if len(kept)+len(lost) > 0 {
		if err := o.notes.Begin(app.Deleting); err != nil {
			return false, err
		}
		if err := o.doom(kept...); err != nil {
			return false, err
		}
		for _, volume := range kept {
			if err := deleteData(ctx, volume); err != nil {
				return false, err
			}
		}
		for _, volume := range lost { // which this operation doomed before something interrupted it
			if err := finishDeleting(ctx, o.order, volume); err != nil {
				return false, err
			}
		}
	}
	o.apps.reserving.Lock()
	defer o.apps.reserving.Unlock()
	if err := removeNetwork(ctx, project); err != nil {
		return false, err
	}
	return true, nil
}

// Existing returns the IDs of the apps and of the volumes that Nori created on this
// machine, also for a server that it does not have anymore, and also if Podman does not know
// a volume anymore.
func Existing(ctx context.Context) ([]string, error) {
	kept, lost, err := volumesAndLost(ctx)
	if err != nil {
		return nil, err
	}
	written, err := units()
	if err != nil {
		return nil, err
	}
	listed, err := listContainers(ctx)
	if err != nil {
		return nil, err
	}
	found := []string{}
	for _, volume := range kept {
		found = append(found, volumeIDOf(volume))
	}
	for _, name := range lost {
		found = append(found, strings.TrimPrefix(name, volumeName("")))
	}
	for _, unit := range written {
		found = append(found, appIDOf(unit))
	}
	for _, c := range listed {
		found = append(found, c.appID())
	}
	slices.Sort(found)
	return slices.DeleteFunc(slices.Compact(found), func(id string) bool { return id == "" }), nil
}

// volumeIDOf returns the ID of a volume that Nori created, or nothing for any other one. A
// label alone proves nothing, because anyone can copy it.
func volumeIDOf(volume belonging) string {
	id, named := strings.CutPrefix(volume.name, volumeName(""))
	if !named || !app.IsID(id) || volume.labels[projectLabel] == "" {
		return ""
	}
	return id
}

// appIDOf returns the ID of the app of a unit that Nori created, or nothing for any other
// one.
func appIDOf(unit belonging) string {
	id := unit.labels[appLabel]
	if !app.IsID(id) || unit.name != containerName(id)+".container" {
		return ""
	}
	return id
}

// volumesOfProject returns the names of the volumes that Nori manages for a project, and the
// ones that can be of any project, as volumesAndLost says it.
func (a *Apps) volumesOfProject(ctx context.Context, project app.Project) (names, lost []string, err error) {
	kept, lost, err := volumesAndLost(ctx)
	if err != nil {
		return nil, nil, err
	}
	for _, volume := range kept {
		if id := volumeIDOf(volume); id != "" && !slices.Contains(a.Unmanaged, id) && volume.labels[projectLabel] == project.ID {
			names = append(names, volume.name)
		}
	}
	return names, slices.DeleteFunc(lost, func(name string) bool {
		return slices.Contains(a.Unmanaged, strings.TrimPrefix(name, volumeName("")))
	}), nil
}

// appsOfProject returns the IDs of the apps that an order to remove a project is about:
// the ones that the server knows, which can have left only a secret here, and the ones
// that the machine has.
func (a *Apps) appsOfProject(ctx context.Context, order app.Order) ([]string, error) {
	found := slices.Clone(order.Apps)
	written, err := units()
	if err != nil {
		return nil, err
	}
	for _, unit := range written {
		if id := appIDOf(unit); id != "" && unit.labels[projectLabel] == order.App.Project.ID {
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
	return slices.DeleteFunc(slices.Compact(found), func(id string) bool { return slices.Contains(a.Unmanaged, id) }), nil
}

// refuseOthersInNetwork fails if something that Nori does not manage uses the network of a
// project, which removing the network would break: a container that Nori did not create, or
// an app from before the machine joined, which can be stopped.
func (a *Apps) refuseOthersInNetwork(ctx context.Context, project app.Project) error {
	listed, err := listContainers(ctx)
	if err != nil {
		return err
	}
	written, err := units()
	if err != nil {
		return err
	}
	var others []string
	for _, c := range listed {
		if id := c.appID(); (id == "" || slices.Contains(a.Unmanaged, id)) && slices.Contains(c.Networks, networkName(project.ID)) {
			others = append(others, belonging{kind: kindContainer, name: c.name()}.String())
		}
	}
	for _, unit := range written {
		if unit.labels[projectLabel] == project.ID && slices.Contains(a.Unmanaged, appIDOf(unit)) {
			others = append(others, unit.String())
		}
	}
	if len(others) == 0 {
		return nil
	}
	return fmt.Errorf("the network %s of the project is used by what Nori does not manage, so nothing was removed there. "+
		"Disconnect or remove it first: %s", networkName(project.ID), strings.Join(others, ", "))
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
