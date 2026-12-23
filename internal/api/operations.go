package api

import (
	"context"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/enzopita/nori/internal/app"
	"github.com/enzopita/nori/internal/project"
	"github.com/enzopita/nori/internal/store"
)

// OperationAction is what an operation does to an app.
type OperationAction string

// Schema lists the actions.
func (OperationAction) Schema(huma.Registry) *huma.Schema {
	return enumOf(app.Create, app.Change, app.Start, app.Stop, app.Restart, app.Run, app.Remove)
}

// OperationResult is how an operation ended, or that it did not.
type OperationResult string

// The results.
const (
	OperationRunning   OperationResult = OperationResult(app.Running)
	OperationSucceeded OperationResult = OperationResult(app.Succeeded)
	OperationUndone    OperationResult = OperationResult(app.Undone)
	OperationFailed    OperationResult = OperationResult(app.Failed)
	OperationUnknown   OperationResult = OperationResult(app.Unknown)
	OperationAbandoned OperationResult = OperationResult(app.Abandoned)
)

// Schema lists the results.
func (OperationResult) Schema(huma.Registry) *huma.Schema {
	return enumOf(OperationRunning, OperationSucceeded, OperationUndone, OperationFailed, OperationUnknown, OperationAbandoned)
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
)

// Schema lists the steps.
func (OperationStep) Schema(huma.Registry) *huma.Schema {
	return enumOf(StepDownloading, StepWaiting, StepStopping, StepStarting, StepChecking, StepRunning, StepGoingBack)
}

// BegunStep is a step that an operation began. It ends when the next one begins, or
// with the operation.
type BegunStep struct {
	Step    OperationStep `json:"step" doc:"With downloading, the machine gets the image. With waiting, it waits for the apps that this one depends on. With stopping, it stops the container. With starting, it starts the container. With checking, it waits until the app is ready. With running, it waits until the job ends, however long that takes. With going-back, the app did not become ready after a change, and the machine puts the revision from before back and waits until the app is ready"`
	BeganAt time.Time     `json:"began_at" doc:"When the server learned that the step began"`
}

// Operation describes an operation.
type Operation struct {
	ID        string          `json:"id" doc:"Text that no other operation ever has"`
	Action    OperationAction `json:"action" doc:"What the operation does to the app"`
	Project   ProjectName     `json:"project" doc:"Name of the project of the app"`
	App       AppName         `json:"app" doc:"Name of the app"`
	AppID     string          `json:"app_id" doc:"ID of the app. Another app can have the name later"`
	Machine   MachineName     `json:"machine" doc:"Name of the machine where the app is"`
	Document  *app.Document   `json:"document,omitempty" doc:"What the operation gives to the app. It is missing if the operation does not change what the app is"`
	Revision  int64           `json:"revision,omitempty" doc:"Number of the revision that the operation made. It is missing if it made none, or did not yet"`
	Result    OperationResult `json:"result" doc:"How the operation ended, or running while it did not. With undone, the app did not become ready after a change, and it is ready again as it was before. With unknown, it did not end either: the machine may be doing it, and the server cannot ask until the machine is back. With abandoned, nobody will ever know what the machine did"`
	Reason    string          `json:"reason,omitempty" doc:"Why the operation did not succeed, for a person"`
	Steps     []BegunStep     `json:"steps" doc:"Steps that the operation began, in order"`
	CreatedAt time.Time       `json:"created_at" doc:"When the operation was accepted"`
	EndedAt   *time.Time      `json:"ended_at,omitempty" doc:"When the server recorded the result. It is missing until then"`
}

func operationOf(o project.Operation) Operation {
	described := Operation{
		ID: o.ID, Action: OperationAction(o.Action), Project: ProjectName(o.App.Project.Name), App: AppName(o.App.Name), AppID: o.App.ID,
		Machine: MachineName(o.App.Machine.Name), Document: o.Document, Revision: o.Revision, Result: OperationResult(o.Result), Reason: o.Reason,
		Steps: each(o.Steps, func(s store.BegunStep) BegunStep {
			return BegunStep{Step: OperationStep(s.Step), BeganAt: time.Unix(s.At, 0).UTC()}
		}),
		CreatedAt: o.CreatedAt,
	}
	if !o.EndedAt.IsZero() {
		described.EndedAt = &o.EndedAt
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
		return &operationResponse{Body: operationOf(found)}, nil
	})
}
