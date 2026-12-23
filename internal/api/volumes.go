package api

import (
	"context"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/enzopita/nori/internal/access"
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

// VolumeID is the ID of a volume.
type VolumeID string

// Schema describes the IDs that the API accepts.
func (VolumeID) Schema(huma.Registry) *huma.Schema { return volumeIDRule.schema() }

// Volume describes a volume.
type Volume struct {
	ID      string      `json:"id" doc:"Text that no other volume ever has, not even one that gets the name of this one once it is deleted"`
	Project ProjectName `json:"project" doc:"Name of the project of the volume, which outlives the apps that use it"`
	Name    VolumeName  `json:"name" doc:"Name of the volume, which no other volume of the project has"`
	Machine MachineName `json:"machine" doc:"Name of the machine where the volume is. Only the apps of this machine can use it"`
	Apps    []AppName   `json:"apps" doc:"Names of the apps that use the volume, also while they are stopped or being created"`
	LastUse *VolumeUse  `json:"last_use,omitempty" doc:"The app that used the volume last, also if it only had it during a change that did not work. It is missing while an app uses the volume"`
}

// CheckUnused returns why the API would refuse to delete the volume, if apps use it. A
// client checks it before it asks a person to confirm what cannot happen.
func (v Volume) CheckUnused() error {
	if len(v.Apps) == 0 {
		return nil
	}
	return volumeInUse.answer(project.VolumeInUseError{Apps: each(v.Apps, func(name AppName) string { return string(name) })})
}

// VolumeUse says which app used a volume, and when it stopped.
type VolumeUse struct {
	App   AppName   `json:"app" doc:"Name of the app, which can be removed by now"`
	AppID string    `json:"app_id" doc:"ID of the app. Another app can have the name now"`
	Until time.Time `json:"until" doc:"When the app stopped having the volume"`
}

func volumeOf(v project.Volume) Volume {
	described := Volume{
		ID: v.ID, Project: ProjectName(v.Project.Name), Name: VolumeName(v.Name), Machine: MachineName(v.Machine.Name),
		Apps: each(v.Apps, func(name string) AppName { return AppName(name) }),
	}
	if use := v.LastUse; use != nil {
		described.LastUse = &VolumeUse{App: AppName(use.App), AppID: use.AppID, Until: use.Until}
	}
	return described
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

	type response struct{ Body Volume }
	register(r.api, huma.Operation{
		OperationID: "get-volume",
		Method:      http.MethodGet,
		Path:        ProjectsPath + "/{project}/volumes/{volume}",
		Summary:     "Show a volume, with the apps that use it",
	}, []failure{projectNotFound, volumeNotFound}, func(ctx context.Context, request *struct {
		Project ProjectName `path:"project" doc:"Name of the project"`
		Volume  VolumeName  `path:"volume" doc:"Name of the volume"`
	},
	) (*response, error) {
		found, err := r.projects.Volume(ctx, identityFrom(ctx), string(request.Project), string(request.Volume))
		if err != nil {
			return nil, err
		}
		return &response{Body: volumeOf(found)}, nil
	})

	registerChange(r, huma.Operation{
		OperationID:   "delete-volume",
		Method:        http.MethodDelete,
		Path:          ProjectsPath + "/{project}/volumes/{volume}",
		Summary:       "Start the operation that deletes a volume with its data",
		Description:   "Nothing brings the data back. A volume that an app uses is not deleted, also if the app is stopped or being created. The name is then free for another volume.",
		DefaultStatus: http.StatusAccepted,
	}, []failure{permissionDenied, projectNotFound, volumeNotFound, volumeChanged, volumeInUse, operationRunning, machineOffline}, operationOf, func(ctx context.Context, by access.Identity, request *struct {
		Project ProjectName `path:"project" doc:"Name of the project"`
		Volume  VolumeName  `path:"volume" doc:"Name of the volume"`
		ID      VolumeID    `query:"id" required:"true" doc:"ID of the volume that was confirmed. If another volume has the name now, nothing is deleted"`
	},
	) (project.Operation, error) {
		return r.projects.DeleteVolume(ctx, by, string(request.Project), string(request.Volume), string(request.ID))
	})
}
