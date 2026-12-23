package api

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/enzopita/nori/internal/access"
	"github.com/enzopita/nori/internal/project"
	"github.com/enzopita/nori/internal/store"
)

// MachineContents is what projects have on a machine, all of which leaves them when the
// machine is forgotten.
type MachineContents struct {
	Apps       []MachineApp    `json:"apps" doc:"Apps on the machine, by project and by name"`
	Volumes    []MachineVolume `json:"volumes" doc:"Volumes on the machine, by project and by name"`
	Operations []OperationID   `json:"operations" doc:"IDs of the operations that the machine did not end. Forgetting it ends them as abandoned, or only its part of the ones that cover several machines"`
	Online     bool            `json:"online" doc:"Whether the agent of the machine is connected to the server. Then its apps can also be removed"`
	Seen       SeenContents    `json:"seen" doc:"What forgetting the machine takes from the projects, so that only what was seen here is forgotten. It changes whenever the machine gets or loses something"`
}

// MachineApp is an app on a machine.
type MachineApp struct {
	ID      AppID       `json:"id" doc:"ID of the app"`
	Project ProjectName `json:"project" doc:"Name of the project of the app"`
	Name    AppName     `json:"name" doc:"Name of the app"`
}

// MachineVolume is a volume on a machine.
type MachineVolume struct {
	ID      VolumeID    `json:"id" doc:"ID of the volume"`
	Project ProjectName `json:"project" doc:"Name of the project of the volume"`
	Name    VolumeName  `json:"name" doc:"Name of the volume"`
}

// Forgetting is what a caller says to forget a machine.
type Forgetting struct {
	Seen SeenContents `json:"seen" doc:"What the contents of the machine had in seen when it was confirmed that Nori forgets them. If the machine has something else now, nothing is forgotten"`
}

// ForgottenMachine is a machine that Nori forgot, with what it does not manage there
// anymore.
type ForgottenMachine struct {
	Name       MachineName     `json:"name" doc:"Name that the machine had"`
	Apps       []MachineApp    `json:"apps" doc:"Apps that left their projects, whose containers go on running on the machine"`
	Volumes    []MachineVolume `json:"volumes" doc:"Volumes that left their projects, which are still on the machine"`
	Operations []OperationID   `json:"operations" doc:"IDs of the operations of which the machine did something, or could have, and that ended there as abandoned"`
}

func machineAppOf(a store.App) MachineApp {
	return MachineApp{ID: AppID(a.ID), Project: ProjectName(a.Project.Name), Name: AppName(a.Name)}
}

func machineVolumeOf(v store.Volume) MachineVolume {
	return MachineVolume{ID: VolumeID(v.ID), Project: ProjectName(v.Project.Name), Name: VolumeName(v.Name)}
}

func operationIDOf(id string) OperationID { return OperationID(id) }

func (r routes) registerForgetting() {
	type contentsResponse struct{ Body MachineContents }
	register(r.api, huma.Operation{
		OperationID: "get-machine-contents",
		Method:      http.MethodGet,
		Path:        MachinesPath + "/{name}/contents",
		Summary:     "Show what projects have on a machine",
		Description: "It needs what forgetting the machine needs.",
	}, []failure{permissionDenied, machineNotFound}, func(ctx context.Context, request *struct {
		Name MachineName `path:"name" doc:"Name of the machine"`
	},
	) (*contentsResponse, error) {
		found, err := r.projects.ContentsOfMachine(ctx, identityFrom(ctx), string(request.Name))
		if err != nil {
			return nil, err
		}
		return &contentsResponse{Body: MachineContents{
			Apps: each(found.Apps, machineAppOf), Volumes: each(found.Volumes, machineVolumeOf), Operations: each(found.Operations(), operationIDOf),
			Online: found.Online, Seen: SeenContents(found.Seen()),
		}}, nil
	})

	forgotten := func(left project.MachineContents) ForgottenMachine {
		return ForgottenMachine{
			Name: MachineName(left.Machine.Name),
			Apps: each(left.Apps, machineAppOf), Volumes: each(left.Volumes, machineVolumeOf), Operations: each(left.Operations(), operationIDOf),
		}
	}
	registerChange(r, huma.Operation{
		OperationID: "forget-machine",
		Method:      http.MethodPost,
		Path:        MachinesPath + "/{name}/forget",
		Summary:     "Forget a machine with what projects have on it, also while it is offline",
		Description: "The machine loses its access at once, and its apps and volumes leave their projects. Nothing is deleted there, and the containers go on running. " +
			"If the machine joins again, it is a new one, and what it has shows as unmanaged.",
	}, []failure{permissionDenied, machineNotFound, machineChanged}, forgotten, func(ctx context.Context, by access.Identity, request *struct {
		Name MachineName `path:"name" doc:"Name of the machine"`
		Body Forgetting
	},
	) (project.MachineContents, error) {
		return r.projects.ForgetMachine(ctx, by, string(request.Name), string(request.Body.Seen))
	})
}
