package api

import (
	"context"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/enzopita/nori/internal/access"
	"github.com/enzopita/nori/internal/app"
	"github.com/enzopita/nori/internal/project"
	"github.com/enzopita/nori/internal/store"
)

// OperationAction is what an operation does to an app, to a volume, to a project or to a
// secret.
type OperationAction string

// Schema lists the actions.
func (OperationAction) Schema(huma.Registry) *huma.Schema {
	return enumOf(app.Create, app.Change, app.GoBack, app.UpdateImage, app.Start, app.Stop, app.Restart, app.Run, app.Apply, app.Remove, app.DeleteVolume, app.RemoveProject, app.ReplaceSecret, app.Import, app.Download)
}

// OperationResult is how an operation ended, or that it did not.
type OperationResult string

// The results.
const (
	OperationRunning   OperationResult = OperationResult(app.Running)
	OperationSucceeded OperationResult = OperationResult(app.Succeeded)
	OperationUndone    OperationResult = OperationResult(app.Undone)
	OperationFailed    OperationResult = OperationResult(app.Failed)
	OperationCancelled OperationResult = OperationResult(app.Cancelled)
	OperationUnknown   OperationResult = OperationResult(app.Unknown)
	OperationAbandoned OperationResult = OperationResult(app.Abandoned)
)

// Schema lists the results.
func (OperationResult) Schema(huma.Registry) *huma.Schema {
	return enumOf(OperationRunning, OperationSucceeded, OperationUndone, OperationFailed, OperationCancelled, OperationUnknown, OperationAbandoned)
}

// OperationStep is a part of an operation that takes time.
type OperationStep string

// The steps.
const (
	StepDownloading OperationStep = OperationStep(app.Downloading)
	StepWaiting     OperationStep = OperationStep(app.Waiting)
	StepStopping    OperationStep = OperationStep(app.Stopping)
	StepStarting    OperationStep = OperationStep(app.Starting)
	StepChecking    OperationStep = OperationStep(app.Checking)
	StepRunning     OperationStep = OperationStep(app.RunningJob)
	StepGoingBack   OperationStep = OperationStep(app.GoingBack)
	StepDeleting    OperationStep = OperationStep(app.Deleting)
)

// Schema lists the steps.
func (OperationStep) Schema(huma.Registry) *huma.Schema {
	return enumOf(StepDownloading, StepWaiting, StepStopping, StepStarting, StepChecking, StepRunning, StepGoingBack, StepDeleting)
}

// BegunStep is a step that an operation began. It ends when the next one begins, or
// with the operation.
type BegunStep struct {
	Step    OperationStep `json:"step" doc:"With downloading, the machine gets the image. With waiting, it waits for the apps that this one depends on. With stopping, it stops the container. With starting, it starts the container. With checking, it waits until the app is ready. With running, it waits until the job ends, however long that takes. With going-back, the app did not become ready after a change, and the machine puts the revision from before back and waits until the app is ready. With deleting, it deletes the data of volumes"`
	BeganAt time.Time     `json:"began_at" doc:"When the server learned that the step began"`
}

// Operation describes an operation.
type Operation struct {
	ID              string            `json:"id" doc:"Text that no other operation ever has"`
	Action          OperationAction   `json:"action" doc:"What the operation does"`
	Project         ProjectName       `json:"project" doc:"Name of the project that the operation is about, or of its app, its volume or its secret"`
	App             AppName           `json:"app,omitempty" doc:"Name of the app. It is missing if the operation is not about one"`
	AppID           string            `json:"app_id,omitempty" doc:"ID of the app. Another app can have the name later"`
	Job             bool              `json:"job,omitempty" doc:"Whether the app is a job"`
	Volume          VolumeName        `json:"volume,omitempty" doc:"Name of the volume that the operation deletes. It is missing if the operation is not about one"`
	VolumeID        string            `json:"volume_id,omitempty" doc:"ID of the volume that the operation deletes. Another volume can have the name later"`
	Secret          SecretName        `json:"secret,omitempty" doc:"Name of the secret that the operation replaces. It is missing if the operation is not about one"`
	SecretID        string            `json:"secret_id,omitempty" doc:"ID of the secret that the operation replaces. Another secret can have the name later"`
	Machine         MachineName       `json:"machine,omitempty" doc:"Name of the machine where the operation happens. It is missing if the operation has parts, which then have it"`
	Document        *app.Document     `json:"document,omitempty" doc:"What the operation gives to the app. It is missing if the operation does not change what the app is"`
	Exposed         []string          `json:"exposed_secrets,omitempty" doc:"Names of the secrets that every user of the machine can see, because the operation puts them in the entrypoint, the command or the health check of the app"`
	Ports           []OpenPort        `json:"ports" doc:"Ports that the document opens on the machine, with the ones that Nori chose. Those are missing once the app does not exist"`
	Volumes         []OperationVolume `json:"volumes" doc:"Volumes that the operation gives to the app. The ones that the image keeps data in are known only once the operation ends. If the operation failed before the app had them, the ones that it created are gone"`
	Revision        int64             `json:"revision,omitempty" doc:"Number of the revision that the operation made. It is missing if it made none, or did not yet"`
	BackTo          int64             `json:"back_to,omitempty" doc:"Number of the older revision that the operation gives to the app again, if it goes back to one"`
	Result          OperationResult   `json:"result" doc:"How the operation ended, or running while it did not. With undone, the app did not become ready after a change, and it is ready again as it was before. With unknown, it did not end either: the machine may be doing it, and the server cannot ask until the machine is back. With abandoned, nobody will ever know what the machine did"`
	Reason          string            `json:"reason,omitempty" doc:"Why the operation did not succeed, or why it does not go on now while it runs, for a person"`
	Unrestored      bool              `json:"unrestored,omitempty" doc:"Whether a change failed and its machine could not give the app back what it had either, so the app can still have the configuration or the container of the change, or be stopped. Applying the app again makes it as Nori recorded it"`
	CancelRequested bool              `json:"cancel_requested,omitempty" doc:"Whether someone cancelled the operation, and it did not end since. It still ends with another result if it began to replace the container before its machine heard that"`
	StopRequested   bool              `json:"stop_requested,omitempty" doc:"Whether someone stopped the job that the operation runs, and the operation did not end since"`
	Steps           []BegunStep       `json:"steps" doc:"Steps that the operation began, in order. If it has parts, they have the steps"`
	Apps            []ReplacedApp     `json:"apps,omitempty" doc:"What happened to each app that used the secret when the operation began to replace it, by name. It is missing for any other operation"`
	Parts           []OperationPart   `json:"parts" doc:"What ends separately in an operation on more than one app. A removal of a project has one part for each machine. A replacement of a secret has one for each app, by machine and by app. An import has one that downloads every image, and then one for each app, after the ones that it depends on. The result of the operation is unknown while the one of a part is, then running while a part runs, and then abandoned if a part was. Otherwise it succeeded only if every part did"`
	Gone            bool              `json:"gone,omitempty" doc:"Whether the app, the volume, the secret or the project that the operation is about does not exist anymore. Only the answer about an operation that ended, to whoever asks for it by its ID, says it"`
	Drift           []Drift           `json:"drift,omitempty" doc:"What is not as Nori recorded it in the app. Only the answer to a change that asks for what the app has already can have it, because that repairs nothing"`
	CreatedAt       time.Time         `json:"created_at" doc:"When the operation was accepted"`
	EndedAt         *time.Time        `json:"ended_at,omitempty" doc:"When the server recorded the result. It is missing until then"`
}

// OperationPart is something that ends separately in an operation on more than one app.
type OperationPart struct {
	ID       string            `json:"id" doc:"Text that no other operation or part ever has"`
	Action   OperationAction   `json:"action" doc:"What the part does"`
	Machine  MachineName       `json:"machine" doc:"Name of the machine"`
	App      AppName           `json:"app,omitempty" doc:"Name of the app that the part is about. It is missing if the part is not about one"`
	Image    string            `json:"image,omitempty" doc:"Exact version of the image that an import downloaded for the app. It is missing until then"`
	Ports    []OpenPort        `json:"ports" doc:"Ports that the part gives to the app on the machine"`
	Volumes  []OperationVolume `json:"volumes" doc:"Volumes that the part gives to the app. The ones that the image keeps data in are known only once the part ends"`
	Revision int64             `json:"revision,omitempty" doc:"Number of the revision that the part made. It is missing if it made none, or did not yet"`
	Result   OperationResult   `json:"result" doc:"How the part ended, or running or unknown while it did not"`
	Reason   string            `json:"reason,omitempty" doc:"Why the part did not succeed, or why it does not go on now while it runs, for a person"`
	Gone     bool              `json:"gone,omitempty" doc:"Whether the app does not exist anymore. It is only where the operation can say the same"`
	Steps    []BegunStep       `json:"steps" doc:"Steps that the machine began, in order"`
}

func operationPartOf(o project.Operation) OperationPart {
	part := OperationPart{
		ID: o.ID, Action: OperationAction(o.Action), Machine: MachineName(o.App.Machine.Name), App: AppName(o.App.Name), Image: o.Image,
		Ports: []OpenPort{}, Volumes: each(o.Volumes, operationVolumeOf), Revision: o.Revision, Result: OperationResult(o.Result), Reason: o.Reason, Steps: each(o.Steps, begunStepOf),
	}
	if o.Document != nil {
		part.Ports = openPorts(*o.Document, o.App)
	}
	return part
}

func begunStepOf(s store.BegunStep) BegunStep {
	return BegunStep{Step: OperationStep(s.Step), BeganAt: time.Unix(s.At, 0).UTC()}
}

// startedOf describes an operation on an app that existed, with what is not as Nori
// recorded it in the app.
func startedOf(started project.StartedChange) Operation {
	described := operationOf(started.Operation)
	described.Drift = driftOf(started.Drift)
	return described
}

func operationOf(o project.Operation) Operation {
	described := Operation{
		ID: o.ID, Action: OperationAction(o.Action), Project: ProjectName(o.App.Project.Name), App: AppName(o.App.Name), AppID: o.App.ID, Job: o.App.Document.Job,
		Volume: VolumeName(o.Deletes.Name), VolumeID: o.Deletes.ID,
		Secret: SecretName(o.Replaces.Name), SecretID: o.Replaces.ID, Machine: MachineName(o.App.Machine.Name), Document: o.Document, Ports: []OpenPort{},
		Volumes: each(o.Volumes, operationVolumeOf), Revision: o.Revision, Result: OperationResult(o.Result), Reason: o.Reason, Unrestored: o.Unrestored, CancelRequested: o.CancelRequested, StopRequested: o.StopRequested,
		Steps: each(o.Steps, begunStepOf), Apps: replacedAppsOf(o), Parts: each(o.Parts, operationPartOf),
		CreatedAt: o.CreatedAt,
	}
	if o.Document != nil {
		described.Ports, described.Exposed = openPorts(*o.Document, o.App), o.Document.ExposedSecrets()
	}
	if o.BackTo != nil {
		described.BackTo = o.BackTo.Number
	}
	if !o.EndedAt.IsZero() {
		described.EndedAt = &o.EndedAt
	}
	return described
}

// endedOperationOf describes an operation with what does not exist anymore, if it ended.
func endedOperationOf(o project.EndedOperation) Operation {
	described := operationOf(o.Operation)
	described.Gone = o.IsGone(project.Subject(o.Operation))
	for i := range described.Parts {
		id := o.Parts[i].App.ID
		described.Parts[i].Gone = id != "" && o.IsGone(id)
	}
	for i := range described.Apps {
		described.Apps[i].Gone = o.IsGone(string(described.Apps[i].AppID))
	}
	return described
}

type operationResponse struct{ Body Operation }

// OperationID is the ID of an operation.
type OperationID string

// Check returns why no operation has the ID, if none can. A client checks an ID
// before putting it in a path, as with the name of an access token.
func (id OperationID) Check() error { return operationIDRule.check(string(id)) }

// Schema describes the IDs that the API accepts.
func (OperationID) Schema(huma.Registry) *huma.Schema { return operationIDRule.schema() }

func (r routes) registerOperations() {
	register(r.api, huma.Operation{
		OperationID: "get-operation",
		Method:      http.MethodGet,
		Path:        OperationsPath + "/{operation}",
		Summary:     "Show how an operation goes, or how it ended",
	}, []failure{operationNotFound}, func(ctx context.Context, request *struct {
		Operation OperationID `path:"operation" doc:"ID of the operation"`
	},
	) (*operationResponse, error) {
		found, err := r.projects.Operation(ctx, identityFrom(ctx), string(request.Operation))
		if err != nil {
			return nil, err
		}
		ended, err := r.projects.AsNow(ctx, identityFrom(ctx), found)
		if err != nil {
			return nil, err
		}
		return &operationResponse{Body: endedOperationOf(ended)}, nil
	})

	registerChange(r, huma.Operation{
		OperationID:   "cancel-operation",
		Method:        http.MethodPost,
		Path:          OperationsPath + "/{operation}/cancel",
		Summary:       "Cancel an operation that did not begin to replace the container",
		Description:   "It needs the permission that starting the operation needs. The answer comes before the machine stops. The operation says whether it was cancelled, or went on because it was too late. An import can be cancelled until it ends: while it downloads the images, nothing of its project stays, and later the job that runs stops, nothing else starts, and what was created stays.",
		DefaultStatus: http.StatusAccepted,
	}, []failure{permissionDenied, operationNotFound, projectNotFound, tooLateToCancel}, operationOf, func(ctx context.Context, by access.Identity, request *struct {
		Operation OperationID `path:"operation" doc:"ID of the operation"`
	},
	) (project.Operation, error) {
		return r.projects.Cancel(ctx, by, string(request.Operation))
	})
}
