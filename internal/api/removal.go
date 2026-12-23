package api

import (
	"context"
	"net/http"
	"regexp"
	"slices"

	"github.com/danielgtaylor/huma/v2"

	"github.com/enzopita/nori/internal/access"
	"github.com/enzopita/nori/internal/project"
	"github.com/enzopita/nori/internal/store"
)

// SeenContents says what a project or a machine had when someone looked at it.
type SeenContents string

var seenContentsRule = textRule{
	"what someone saw of a project or a machine", regexp.MustCompile("^[0-9a-f]{64}$"), "the one that its contents have", 64,
}

// Schema describes the values that the API accepts.
func (SeenContents) Schema(huma.Registry) *huma.Schema { return seenContentsRule.schema() }

// ProjectContents is what a project has, all of which goes with it.
type ProjectContents struct {
	Apps       []ContentApp     `json:"apps" doc:"Apps of the project, by name"`
	Volumes    []ContentVolume  `json:"volumes" doc:"Volumes of the project, by name. Their data goes with them"`
	Secrets    []ContentSecret  `json:"secrets" doc:"Secrets of the project, by name"`
	Registries []RegistryName   `json:"registries" doc:"Registries that the project has a credential for"`
	Machines   []ContentMachine `json:"machines" doc:"Machines that have something of the project, by name. Each one has to be online for the project to be removed"`
	Seen       SeenContents     `json:"seen" doc:"What removing the project takes, so that only what was seen here is removed. It changes whenever the project gets or loses something"`
	Removal    OperationID      `json:"removal,omitempty" doc:"ID of the operation that is removing the project. It is missing if none is"`
}

// CheckOnline returns why the API would refuse to remove the project, if one of its
// machines is not online. A client checks it before it asks a person to confirm what
// cannot happen.
func (c ProjectContents) CheckOnline() error {
	var offline []string
	for _, machine := range c.Machines {
		if !machine.Online {
			offline = append(offline, string(machine.Name))
		}
	}
	if len(offline) == 0 {
		return nil
	}
	return machineOffline.answer(project.OfflineError{Machines: offline})
}

// ContentApp is an app that goes with its project.
type ContentApp struct {
	ID      AppID       `json:"id" doc:"ID of the app"`
	Name    AppName     `json:"name" doc:"Name of the app"`
	Machine MachineName `json:"machine" doc:"Name of the machine of the app"`
}

// ContentVolume is a volume that goes with its project.
type ContentVolume struct {
	ID      VolumeID    `json:"id" doc:"ID of the volume"`
	Name    VolumeName  `json:"name" doc:"Name of the volume"`
	Machine MachineName `json:"machine" doc:"Name of the machine where the volume is"`
}

// ContentSecret is a secret that goes with its project.
type ContentSecret struct {
	ID   SecretID   `json:"id" doc:"ID of the secret"`
	Name SecretName `json:"name" doc:"Name of the secret"`
}

// ContentMachine is a machine that has something of a project.
type ContentMachine struct {
	Name   MachineName `json:"name" doc:"Name of the machine"`
	Online bool        `json:"online" doc:"Whether the agent of the machine is connected to the server"`
}

func projectContentsOf(c project.Contents) ProjectContents {
	return ProjectContents{
		Apps: each(c.Apps, func(a store.App) ContentApp {
			return ContentApp{ID: AppID(a.ID), Name: AppName(a.Name), Machine: MachineName(a.Machine.Name)}
		}),
		Volumes: each(c.Volumes, func(v store.Volume) ContentVolume {
			return ContentVolume{ID: VolumeID(v.ID), Name: VolumeName(v.Name), Machine: MachineName(v.Machine.Name)}
		}),
		Secrets:    each(c.Secrets, func(s store.Secret) ContentSecret { return ContentSecret{ID: SecretID(s.ID), Name: SecretName(s.Name)} }),
		Registries: each(c.Registries, func(registry string) RegistryName { return RegistryName(registry) }),
		Machines: each(c.Machines, func(m store.Machine) ContentMachine {
			return ContentMachine{Name: MachineName(m.Name), Online: !slices.Contains(c.Offline, m.Name)}
		}),
		Seen: SeenContents(c.Seen()), Removal: OperationID(c.Project.Remover),
	}
}

func (r routes) registerProjectRemoval() {
	type contentsResponse struct{ Body ProjectContents }
	register(r.api, huma.Operation{
		OperationID: "get-project-contents",
		Method:      http.MethodGet,
		Path:        ProjectsPath + "/{project}/contents",
		Summary:     "Show all that removing a project deletes",
		Description: "It needs what removing the project needs.",
	}, []failure{permissionDenied, projectNotFound}, func(ctx context.Context, request *struct {
		Project ProjectName `path:"project" doc:"Name of the project"`
	},
	) (*contentsResponse, error) {
		found, err := r.projects.ContentsOf(ctx, identityFrom(ctx), string(request.Project))
		if err != nil {
			return nil, err
		}
		return &contentsResponse{Body: projectContentsOf(found)}, nil
	})

	registerChange(r, huma.Operation{
		OperationID: "remove-project",
		Method:      http.MethodDelete,
		Path:        ProjectsPath + "/{project}",
		Summary:     "Start the operation that removes a project with all that it has",
		Description: "Nothing brings it back. The operation has a part for each machine of the project, and each part ends separately. " +
			"If one does not succeed, the project stays with what is left of it, and removing it again goes on from there.",
		DefaultStatus: http.StatusAccepted,
	}, []failure{permissionDenied, projectNotFound, projectChanged, volumesNotConfirmed, operationRunning, machineOffline}, operationOf, func(ctx context.Context, by access.Identity, request *struct {
		Project       ProjectName  `path:"project" doc:"Name of the project"`
		Seen          SeenContents `query:"seen" required:"true" doc:"What the contents of the project had in seen when the removal was confirmed. If the project has something else now, nothing is removed"`
		DeleteVolumes bool         `query:"delete_volumes" doc:"Whether it was confirmed that the volumes of the project are deleted, with all their data. Without it, a project that has volumes is not removed"`
	},
	) (project.Operation, error) {
		return r.projects.Remove(ctx, by, string(request.Project), project.Confirmed{
			Seen: string(request.Seen), DeleteVolumes: request.DeleteVolumes,
		})
	})
}
