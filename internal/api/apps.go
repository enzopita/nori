package api

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/enzopita/nori/internal/access"
	"github.com/enzopita/nori/internal/app"
	"github.com/enzopita/nori/internal/project"
)

// AppName is the name of an app, which is also its host name for the other apps of
// its project.
type AppName string

// Schema describes the names that the API accepts, besides the ones that Check
// refuses because a program would take them for an address.
func (AppName) Schema(huma.Registry) *huma.Schema { return appNameRule.schema() }

// AppID is the ID of an app.
type AppID string

// Schema describes the IDs that the API accepts.
func (AppID) Schema(huma.Registry) *huma.Schema { return appIDRule.schema() }

// Check returns why the API would refuse the name, if it would. A client checks a
// name before putting it in a path, as with the name of an access token.
func (n AppName) Check() error { return app.CheckName(string(n)) }

// AppState is what happens to an app at the moment of the answer.
type AppState string

// Schema lists the states.
func (AppState) Schema(huma.Registry) *huma.Schema {
	return enumOf(app.StateStarting, app.StateRunning, app.StateHealthy, app.StateUnhealthy, app.StateRestarting,
		app.StateStopped, app.StateFinished, app.StateFailed, app.StateUnknown)
}

// enumOf is a text that is one of these values.
func enumOf[T ~string](values ...T) *huma.Schema {
	return &huma.Schema{Type: huma.TypeString, Enum: each(values, func(value T) any { return string(value) })}
}

// App describes an app.
type App struct {
	ID       string       `json:"id" doc:"Text that no other app ever has, not even one that gets the name of this one once it is removed"`
	Project  ProjectName  `json:"project" doc:"Name of the project of the app"`
	Name     AppName      `json:"name" doc:"Name of the app, which no other app of the project has. The other apps of the project on the same machine reach it by this name"`
	Machine  MachineName  `json:"machine" doc:"Name of the machine where the app is"`
	State    AppState     `json:"state" doc:"What happens to the app now. It is starting until it is ready for the first time. Then an app with a health check is healthy or unhealthy, and one without it is running. It is restarting if it ended by itself and is not ready again yet, failed if nothing starts it again although nobody stopped it, and unknown if its machine does not answer. A job that does not run is finished if it ended well the last time that it ran, failed if it did not, and unknown if nobody will ever know"`
	Failures int          `json:"failures,omitempty" doc:"How many times the app ended by itself, since someone started it or since it last ran for 10 minutes in a row. It is missing if it did not"`
	Document app.Document `json:"document" doc:"What a person chose for the app"`
	Ports    []OpenPort   `json:"ports" doc:"Ports of the app that are open on its machine, with the ones that Nori chose"`
	Volumes  []AppVolume  `json:"volumes" doc:"Which volume is in each folder of the app, also the ones that nobody chose. The document has only the ones that a person chose"`
	Image    string       `json:"image,omitempty" doc:"Exact version of the image that the app runs. It is missing while the app is being created"`
	Revision *Revision    `json:"revision,omitempty" doc:"Current revision, which has the document. It is missing while the app is being created"`
	LastRun  *JobRun      `json:"last_run,omitempty" doc:"Last time that the job ran, or the one that is running, whichever revision it had. It is missing if the app is not a job, or if it never ran"`
}

// JobRun describes a time that a job ran.
type JobRun struct {
	Operation string          `json:"operation" doc:"ID of the operation that ran the job. It says why the job did not end well, and the log has only its lines if it is asked for"`
	Result    OperationResult `json:"result" doc:"How the operation ended, which is succeeded if the job ended well, or running while it did not end"`
	EndedAt   *time.Time      `json:"ended_at,omitempty" doc:"When the server recorded the result. It is missing until then"`
}

// Revision describes a revision of an app.
type Revision struct {
	Number    int64     `json:"number" doc:"Number of the revision, which counts from 1 for each app"`
	Tried     bool      `json:"tried" doc:"Whether the app was started with this revision. A change of a stopped app makes one that was not, until someone starts the app"`
	Ready     bool      `json:"ready" doc:"Whether the app became ready with this revision"`
	Operation string    `json:"operation" doc:"ID of the operation that made the revision"`
	CreatedAt time.Time `json:"created_at" doc:"When the revision was made"`
}

func appOf(a project.App) App {
	described := App{
		ID: a.ID, Project: ProjectName(a.Project.Name), Name: AppName(a.Name), Machine: MachineName(a.Machine.Name),
		State: AppState(a.State), Failures: a.Failures, Document: a.Document, Ports: openPorts(a.Document, a.App),
		Volumes: each(a.Volumes, appVolumeOf),
	}
	if a.Revision != nil {
		described.Image = a.Revision.Image
		described.Revision = &Revision{
			Number: a.Revision.Number, Tried: a.Revision.Tried, Ready: a.Revision.Ready, Operation: a.Revision.Operation, CreatedAt: a.Revision.CreatedAt,
		}
	}
	if run := a.LastRun; run != nil {
		described.LastRun = &JobRun{Operation: run.Operation, Result: OperationResult(run.Result)}
		if !run.EndedAt.IsZero() {
			described.LastRun.EndedAt = &run.EndedAt
		}
	}
	return described
}

// Apps lists apps.
type Apps struct {
	Apps []App `json:"apps" doc:"Apps, by project and by name"`
}

// NewApp is what a caller chooses when creating an app.
type NewApp struct {
	Name     AppName      `json:"name" doc:"Name for the app, which no other app of the project has. It cannot be localhost or a number"`
	Machine  MachineName  `json:"machine,omitempty" doc:"Name of the machine for the app. It can be missing if there is only one machine"`
	Document app.Document `json:"document" doc:"What the app is"`
}

const (
	// maxWithDocument is how many bytes a request with the document of an app can have:
	// a whole document, and room for what is beside it.
	maxWithDocument = app.MaxDocument + 16<<10
	// documentTimeout is how long a document can take to arrive. The server ends the
	// connection 30 seconds after the request began, and has to answer before that.
	documentTimeout = 20 * time.Second
)

// SeenApp says which revision of an app someone knows.
type SeenApp struct {
	ID       AppID `json:"id" doc:"ID of the app"`
	Revision int64 `json:"revision" minimum:"0" doc:"Number of its current revision, or 0 if it has none yet"`
}

// Seen says which revision of the app this is.
func (a *App) Seen() SeenApp {
	seen := SeenApp{ID: AppID(a.ID)}
	if a.Revision != nil {
		seen.Revision = a.Revision.Number
	}
	return seen
}

// ChangedApp is what a caller sends to change an app.
type ChangedApp struct {
	SeenApp               // from which the document was made
	Document app.Document `json:"document" doc:"What the app will be. It replaces the whole document that the app has"`
	Run      bool         `json:"run,omitempty" doc:"Whether a job also runs once with the document, even if it has that one already. Without this, a change never runs a job. An app that is not a job cannot have it"`
}

// whyNotStarted is why an operation with a document did not start. If a port of the
// document is not free, or the app cannot depend on another one, it says which one.
func whyNotStarted(err error) error {
	if inUse, ok := errors.AsType[project.PortInUseError](err); ok {
		return portInUse.inField("body.document."+inUse.Option, inUse.Reason)
	}
	return InvalidDocument(err)
}

func (r routes) registerApps() {
	type listResponse struct{ Body Apps }
	register(r.api, huma.Operation{
		OperationID: "list-apps",
		Method:      http.MethodGet,
		Path:        AppsPath,
		Summary:     "List the apps of every project that the access token covers",
	}, nil, func(ctx context.Context, _ *struct{}) (*listResponse, error) {
		apps, err := r.projects.Apps(ctx, identityFrom(ctx))
		if err != nil {
			return nil, err
		}
		return &listResponse{Body: Apps{Apps: each(apps, appOf)}}, nil
	})

	register(r.api, huma.Operation{
		OperationID: "list-apps-of-project",
		Method:      http.MethodGet,
		Path:        ProjectsPath + "/{project}/apps",
		Summary:     "List the apps of a project",
	}, []failure{projectNotFound}, func(ctx context.Context, request *struct {
		Project ProjectName `path:"project" doc:"Name of the project"`
	},
	) (*listResponse, error) {
		apps, err := r.projects.AppsOfProject(ctx, identityFrom(ctx), string(request.Project))
		if err != nil {
			return nil, err
		}
		return &listResponse{Body: Apps{Apps: each(apps, appOf)}}, nil
	})

	type showResponse struct{ Body App }
	register(r.api, huma.Operation{
		OperationID: "get-app",
		Method:      http.MethodGet,
		Path:        ProjectsPath + "/{project}/apps/{app}",
		Summary:     "Show an app",
	}, []failure{projectNotFound, appNotFound}, func(ctx context.Context, request *struct {
		Project ProjectName `path:"project" doc:"Name of the project"`
		App     AppName     `path:"app" doc:"Name of the app"`
	},
	) (*showResponse, error) {
		found, err := r.projects.App(ctx, identityFrom(ctx), string(request.Project), string(request.App))
		if err != nil {
			return nil, err
		}
		return &showResponse{Body: appOf(found)}, nil
	})

	registerChange(r, huma.Operation{
		OperationID:   "create-app",
		Method:        http.MethodPost,
		Path:          ProjectsPath + "/{project}/apps",
		Summary:       "Start the operation that creates an app",
		Description:   "The answer comes before the app exists. The operation says when the app is ready, or why it is not.",
		DefaultStatus: http.StatusAccepted,
		MaxBodyBytes:  maxWithDocument,
		Middlewares:   huma.Middlewares{waitFor(documentTimeout)},
	}, []failure{permissionDenied, projectNotFound, appNameTaken, machineNotFound, machineRequired, machineOffline, secretNotFound, volumeElsewhere, operationRunning, portInUse}, operationOf, func(ctx context.Context, by access.Identity, request *struct {
		Project ProjectName `path:"project" doc:"Name of the project"`
		Body    NewApp
	},
	) (project.Operation, error) {
		if err := InvalidField("body.name", request.Body.Name.Check()); err != nil {
			return project.Operation{}, err
		}
		if err := InvalidDocument(request.Body.Document.Check()); err != nil {
			return project.Operation{}, err
		}
		started, err := r.projects.CreateApp(ctx, by, string(request.Project), project.NewApp{
			Name: string(request.Body.Name), Machine: string(request.Body.Machine), Document: request.Body.Document,
		})
		return started, whyNotStarted(err)
	})

	registerChange(r, huma.Operation{
		OperationID: "change-app",
		Method:      http.MethodPut,
		Path:        ProjectsPath + "/{project}/apps/{app}",
		Summary:     "Start the operation that changes an app",
		Description: "The document replaces the whole one of the app. The ID and the revision are the ones that the app had when the caller read it. " +
			"If they are not the current ones anymore, nothing changes, and the answer says which ones are. " +
			"The operation succeeds once the app is ready. If it does not become ready in time, the machine goes back to the revision that the app had. " +
			"If the app has this document already, the operation of the answer ended, without any step, and nothing changed. " +
			"In a folder where the document has no volume, the app keeps the one that it got there because of an image. " +
			"A job runs only if the request says so. The operation then lasts until the job ends, and nothing goes back if the job fails.",
		DefaultStatus: http.StatusAccepted,
		MaxBodyBytes:  maxWithDocument,
		Middlewares:   huma.Middlewares{waitFor(documentTimeout)},
	}, []failure{permissionDenied, projectNotFound, appNotFound, revisionChanged, secretNotFound, volumeElsewhere, operationRunning, machineOffline, portInUse}, operationOf, func(ctx context.Context, by access.Identity, request *struct {
		Project ProjectName `path:"project" doc:"Name of the project"`
		App     AppName     `path:"app" doc:"Name of the app"`
		Body    ChangedApp
	},
	) (project.Operation, error) {
		if err := InvalidDocument(request.Body.Document.Check()); err != nil {
			return project.Operation{}, err
		}
		from := project.Seen{App: string(request.Body.ID), Revision: request.Body.Revision}
		started, err := r.projects.ChangeApp(ctx, by, string(request.Project), string(request.App), from, request.Body.Document, request.Body.Run)
		if errors.Is(err, project.ErrRunsOnlyJob) {
			return project.Operation{}, InvalidField("body.run", project.ErrRunsOnlyJob)
		}
		return started, whyNotStarted(err)
	})

	r.registerAppChange("start", "Start the operation that starts an app", []failure{dependencyGone, appIsJob},
		"The operation succeeds once the app is ready. If it does not become ready in time, the operation fails, and the machine goes on starting it.",
		r.projects.StartApp)
	r.registerAppChange("stop", "Start the operation that stops an app", nil,
		"The app stays stopped until someone starts it, also when its machine starts again. "+
			"If an operation runs a job, the job stops, and the answer is that operation. It ends as cancelled if it did nothing else, and otherwise as if the job had not ended well. "+
			"For a job that does not run, the operation of the answer ended, without any step.",
		r.projects.StopApp)
	r.registerAppChange("restart", "Start the operation that stops an app and starts it again", []failure{dependencyGone, appIsJob},
		"It also starts an app that was stopped, and ends as the operation that starts an app does.", r.projects.RestartApp)
	r.registerAppChange("run", "Start the operation that runs a job once", []failure{dependencyGone, appIsNotJob},
		"The operation lasts until the job ends, however long that takes. It succeeds if the job ends well, and fails if it does not. Nothing runs the job again by itself.",
		r.projects.RunApp)

	registerChange(r, huma.Operation{
		OperationID:   "remove-app",
		Method:        http.MethodDelete,
		Path:          ProjectsPath + "/{project}/apps/{app}",
		Summary:       "Start the operation that removes an app",
		Description:   "It removes the container of the app and what Nori created for it on the machine, except its volumes, which stay with their data. The name is then free for another app. An app that others depend on cannot be removed.",
		DefaultStatus: http.StatusAccepted,
	}, []failure{permissionDenied, projectNotFound, appNotFound, revisionChanged, appInUse, operationRunning, machineOffline}, operationOf, func(ctx context.Context, by access.Identity, request *struct {
		Project  ProjectName `path:"project" doc:"Name of the project"`
		App      AppName     `path:"app" doc:"Name of the app"`
		ID       AppID       `query:"id" required:"true" doc:"ID of the app that was confirmed. If another app has the name now, nothing is removed"`
		Revision int64       `query:"revision" required:"true" minimum:"0" doc:"Number of the revision that the app had when it was confirmed, or 0 if it had none. If it has another one now, nothing is removed"`
	},
	) (project.Operation, error) {
		confirmed := project.Seen{App: string(request.ID), Revision: request.Revision}
		return r.projects.RemoveApp(ctx, by, string(request.Project), string(request.App), confirmed)
	})
}

// registerAppChange registers an operation that starts one of Nori, on an app that
// exists.
func (r routes) registerAppChange(action, summary string, also []failure, description string, start func(ctx context.Context, by access.Identity, project, name string) (project.Operation, error)) {
	registerChange(r, huma.Operation{
		OperationID:   action + "-app",
		Method:        http.MethodPost,
		Path:          ProjectsPath + "/{project}/apps/{app}/" + action,
		Summary:       summary,
		Description:   description,
		DefaultStatus: http.StatusAccepted,
	}, append([]failure{permissionDenied, projectNotFound, appNotFound, operationRunning, machineOffline}, also...), operationOf, func(ctx context.Context, by access.Identity, request *struct {
		Project ProjectName `path:"project" doc:"Name of the project"`
		App     AppName     `path:"app" doc:"Name of the app"`
	},
	) (project.Operation, error) {
		return start(ctx, by, string(request.Project), string(request.App))
	})
}

// InvalidDocument is how the API refuses a document, if that is what the error is about.
// A client that checks a document itself fails in the same way.
func InvalidDocument(err error) error {
	invalid, ok := errors.AsType[app.InvalidError](err)
	if !ok {
		return err
	}
	location := "body.document." + invalid.Option
	if errors.Is(invalid, app.ErrUnknownSecret) {
		refused := secretNotFound.answer(errors.New("the app uses a secret that the project does not have, and nothing changed"))
		refused.Errors = []FieldError{{Location: location, Message: invalid.Reason.Error()}}
		return refused
	}
	return InvalidField(location, invalid.Reason)
}
