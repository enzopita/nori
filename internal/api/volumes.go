package api

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/enzopita/nori/internal/project"
	"github.com/enzopita/nori/internal/store"
)

// VolumeName is the name of a volume.
type VolumeName string

// Schema describes the names that the API accepts.
func (VolumeName) Schema(huma.Registry) *huma.Schema { return volumeNameRule.schema() }

// Check returns why the API would refuse the name, if it would. A client checks a
// name before putting it in a path, as with the name of an access token.
func (n VolumeName) Check() error { return volumeNameRule.check(string(n)) }

// Volume describes a volume.
type Volume struct {
	ID      string      `json:"id" doc:"Text that no other volume ever has, not even one that gets the name of this one once it is deleted"`
	Project ProjectName `json:"project" doc:"Name of the project of the volume, which outlives the apps that use it"`
	Name    VolumeName  `json:"name" doc:"Name of the volume, which no other volume of the project has"`
	Machine MachineName `json:"machine" doc:"Name of the machine where the volume is. Only the apps of this machine can use it"`
	Apps    []AppName   `json:"apps" doc:"Names of the apps that use the volume, also while they are stopped or being created"`
}

func volumeOf(v project.Volume) Volume {
	return Volume{
		ID: v.ID, Project: ProjectName(v.Project.Name), Name: VolumeName(v.Name), Machine: MachineName(v.Machine.Name),
		Apps: each(v.Apps, func(name string) AppName { return AppName(name) }),
	}
}

// Volumes lists volumes.
type Volumes struct {
	Volumes []Volume `json:"volumes" doc:"Volumes, by project and by name"`
}

// AppVolume describes a volume in a folder of an app.
type AppVolume struct {
	ID        string     `json:"id" doc:"ID of the volume. Another one can have the name later"`
	Name      VolumeName `json:"name" doc:"Name of the volume"`
	Folder    string     `json:"folder" doc:"Folder of the app where the volume is"`
	FromImage bool       `json:"from_image" doc:"Whether nobody chose the volume: Nori put it there because the image keeps data in the folder"`
}

func appVolumeOf(v store.PlacedVolume) AppVolume {
	return AppVolume{ID: v.ID, Name: VolumeName(v.Name), Folder: v.Folder, FromImage: v.FromImage}
}

// OperationVolume describes a volume that an operation uses.
type OperationVolume struct {
	AppVolume
	Created bool `json:"created" doc:"Whether the operation created the volume"`
}

func operationVolumeOf(v store.PlacedVolume) OperationVolume {
	return OperationVolume{AppVolume: appVolumeOf(v), Created: v.Created}
}

func (r routes) registerVolumes() {
	type listResponse struct{ Body Volumes }
	register(r.api, huma.Operation{
		OperationID: "list-volumes",
		Method:      http.MethodGet,
		Path:        VolumesPath,
		Summary:     "List the volumes of every project that the access token covers, with the apps that use them",
	}, nil, func(ctx context.Context, _ *struct{}) (*listResponse, error) {
		volumes, err := r.projects.Volumes(ctx, identityFrom(ctx))
		if err != nil {
			return nil, err
		}
		return &listResponse{Body: Volumes{Volumes: each(volumes, volumeOf)}}, nil
	})
}
