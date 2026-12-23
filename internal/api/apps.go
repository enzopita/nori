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
	"github.com/enzopita/nori/internal/store"
)

// AppName is the name of an app, which is also its host name for the other apps of
// its project.
type AppName string

// Schema describes the names that the API accepts, besides the ones that Check
// refuses because a program would take them for an address.
func (AppName) Schema(huma.Registry) *huma.Schema { return appNameRule.schema() }

// AppID is the ID of an app.
type AppID string

// Check returns why no app has the ID, if none can.
func (id AppID) Check() error { return appIDRule.check(string(id)) }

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

// StateReason is why the machine of an app cannot tell or change how the app is.
type StateReason string

// Schema lists the reasons.
func (StateReason) Schema(huma.Registry) *huma.Schema {
	return enumOf(app.PodmanDamaged, app.PodmanUnavailable)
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
	State    AppState     `json:"state" doc:"What happens to the app now. It is starting until it is ready for the first time. Then an app with a health check is healthy or unhealthy, and one without it is running. It is restarting if it ended by itself and is not ready again yet, failed if nothing starts it again although nobody stopped it, and unknown if its machine does not answer, or if Podman there cannot list the containers. A job that does not run is finished if it ended well the last time that it ran, failed if it did not, and unknown if nobody will ever know"`
	Reason   StateReason  `json:"state_reason,omitempty" doc:"Why the machine cannot tell or change how the app is, although it answers. With podman-database-damaged, Podman there reports that its database is damaged. With podman-unavailable, it cannot list the containers for another reason. It is missing if Podman answers, if the machine does not, and for an app that is stopped or a job of which the server knows how it ended"`
	Failures int          `json:"failures,omitempty" doc:"How many times the app ended by itself, since someone started it or since it last ran for 10 minutes in a row. It is missing if it did not"`
	Drift    []Drift      `json:"drift,omitempty" doc:"What is not as Nori recorded it, because someone changed it outside Nori, or because of an operation that was abandoned. It is missing if nothing is, or if the machine does not answer. Until someone applies the app again, Nori only does that or removes it"`
	Outdated []SecretName `json:"outdated,omitempty" doc:"Names of the secrets of which the app has the value from before, because it did not get the new one when someone replaced them. It is missing if there is none. Applying the app again gives it the values of now"`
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

// Drift is one way in which an app is not as Nori recorded it.
type Drift struct {
	Kind    app.DriftKind `json:"kind" enum:"unit-missing,unit-changed,container-changed,stopped,started,file-missing,file-changed" doc:"What is different. With unit-missing, the file from which systemd runs the app is gone. With unit-changed, a file changes how systemd runs it. With container-changed, the container is not as the revision says. With stopped, the app is stopped and should run. With started, it runs and should be stopped. With file-missing or file-changed, a config file is gone or is another one"`
	File    string        `json:"file,omitempty" doc:"Path of the file on the machine, if the difference is in one"`
	Options []string      `json:"options,omitempty" doc:"Names of what is different, as systemd or Podman calls them. It never has a value, which can be a password. It is missing if nobody knows"`
}

func outdatedOf(secrets []string) []SecretName {
	if len(secrets) == 0 {
		return nil
	}
	return each(secrets, func(name string) SecretName { return SecretName(name) })
}

func driftOf(drift []app.Drift) []Drift {
	if len(drift) == 0 {
		return nil
	}
	return each(drift, func(d app.Drift) Drift { return Drift(d) })
}

// Revision describes a revision of an app.
type Revision struct {
	Number    int64     `json:"number" doc:"Number of the revision, which counts from 1 for each app"`
	Tried     bool      `json:"tried" doc:"Whether the app was started with this revision. A change of a stopped app makes one that was not, until someone starts the app"`
	Ready     bool      `json:"ready" doc:"Whether the app became ready with this revision"`
	Operation string    `json:"operation" doc:"ID of the operation that made the revision"`
	CreatedAt time.Time `json:"created_at" doc:"When the revision was made"`
}

func revisionOf(r store.Revision) Revision {
	return Revision{Number: r.Number, Tried: r.Tried, Ready: r.Ready, Operation: r.Operation, CreatedAt: r.CreatedAt}
}

func appOf(a project.App) App {
	described := App{
		ID: a.ID, Project: ProjectName(a.Project.Name), Name: AppName(a.Name), Machine: MachineName(a.Machine.Name),
		State: AppState(a.State), Reason: StateReason(a.Reason), Failures: a.Failures, Drift: driftOf(a.Drift), Outdated: outdatedOf(a.Outdated), Document: a.Document, Ports: openPorts(a.Document, a.App),
		Volumes: each(a.Volumes, appVolumeOf),
	}
	if a.Revision != nil {
		described.Image = a.Revision.Image
		current := revisionOf(*a.Revision)
		described.Revision = &current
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
	// documentTimeout is how long a document, or the files of an import, can take to arrive.
	// The server ends the connection 30 seconds after the request began, and has to answer
	// before that.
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

// RevisionChanged is the error of the server for an app that is not at the revision that a
// caller read.
func RevisionChanged(read, now SeenApp) *Error {
	return revisionChanged.answer(project.OtherRevisionError{
		Seen:    project.Seen{App: string(read.ID), Revision: read.Revision},
		Current: project.Seen{App: string(now.ID), Revision: now.Revision},
	})
}

// ChangedApp is what a caller sends to change an app.
type ChangedApp struct {
	SeenApp               // from which the document was made
	Document app.Document `json:"document" doc:"What the app will be. It replaces the whole document that the app has"`
	Run      bool         `json:"run,omitempty" doc:"Whether a job also runs once with the document, even if it has that one already. Without this, a change never runs a job. An app that is not a job cannot have it"`
}

// BackToRevision is what a caller sends to make an app go back.
type BackToRevision struct {
	SeenApp       // that the caller knows
	BackTo  int64 `json:"back_to" minimum:"1" doc:"Number of the older revision that the app will be like"`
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
		if err != nil {
			return project.Operation{}, whyNotStarted(err)
		}
		return started, nil
	})

	registerChange(r, huma.Operation{
		OperationID: "change-app",
		Method:      http.MethodPut,
		Path:        ProjectsPath + "/{project}/apps/{app}",
		Summary:     "Start the operation that changes an app",
		Description: "The document replaces the whole one of the app. The ID and the revision are the ones that the app had when the caller read it. " +
			"If they are not the current ones anymore, nothing changes, and the answer says which ones are. " +
			"The operation succeeds once the app is ready. If it does not become ready in time, the machine goes back to the revision that the app had. " +
			"If the app has this document already, the operation of the answer ended, without any step, and nothing changed. The answer then says what is not as Nori recorded it, if anything. " +
			"Any other change of an app like that is refused, until someone applies it again. " +
			"In a folder where the document has no volume, the app keeps the one that it got there because of an image. " +
			"A job runs only if the request says so. The operation then lasts until the job ends, and nothing goes back if the job fails.",
		DefaultStatus: http.StatusAccepted,
		MaxBodyBytes:  maxWithDocument,
		Middlewares:   huma.Middlewares{waitFor(documentTimeout)},
	}, []failure{permissionDenied, projectNotFound, appNotFound, revisionChanged, secretNotFound, volumeElsewhere, operationRunning, drift, dependencyGone, appOutdated, machineOffline, portInUse}, startedOf, func(ctx context.Context, by access.Identity, request *struct {
		Project ProjectName `path:"project" doc:"Name of the project"`
		App     AppName     `path:"app" doc:"Name of the app"`
		Body    ChangedApp
	},
	) (project.StartedChange, error) {
		if err := InvalidDocument(request.Body.Document.Check()); err != nil {
			return project.StartedChange{}, err
		}
		from := project.Seen{App: string(request.Body.ID), Revision: request.Body.Revision}
		started, err := r.projects.ChangeApp(ctx, by, string(request.Project), string(request.App), from, request.Body.Document, request.Body.Run)
		if errors.Is(err, project.ErrRunsOnlyJob) {
			return project.StartedChange{}, InvalidField("body.run", project.ErrRunsOnlyJob)
		}
		if err != nil {
			return project.StartedChange{}, whyNotStarted(err)
		}
		return started, nil
	})

	registerChange(r, huma.Operation{
		OperationID: "go-back-app",
		Method:      http.MethodPost,
		Path:        ProjectsPath + "/{project}/apps/{app}/go-back",
		Summary:     "Start the operation that gives an app again what an older revision had",
		Description: "The app gets the document and the exact version of the image of that revision, as a new revision. Its data stays as it is. " +
			"It cannot if a volume or a secret of that revision was deleted, if something else has one of its ports, or if the app cannot wait for the apps that it depended on. " +
			"Everything else is as when an app changes, with the ID and the revision that the caller knows. A job does not run because of this.",
		DefaultStatus: http.StatusAccepted,
	}, []failure{permissionDenied, projectNotFound, appNotFound, revisionNotFound, cannotGoBack, revisionChanged, drift, appOutdated, operationRunning, machineOffline}, startedOf, func(ctx context.Context, by access.Identity, request *struct {
		Project ProjectName `path:"project" doc:"Name of the project"`
		App     AppName     `path:"app" doc:"Name of the app"`
		Body    BackToRevision
	},
	) (project.StartedChange, error) {
		from := project.Seen{App: string(request.Body.ID), Revision: request.Body.Revision}
		return r.projects.GoBack(ctx, by, string(request.Project), string(request.App), from, request.Body.BackTo)
	})

	registerChange(r, huma.Operation{
		OperationID: "update-image-app",
		Method:      http.MethodPost,
		Path:        ProjectsPath + "/{project}/apps/{app}/update-image",
		Summary:     "Start the operation that gives an app the newest version of its image",
		Description: "The machine asks the registry which version the name of the image has now. If the app has another one, it gets that one, as a new revision. " +
			"Otherwise, the operation succeeds without a revision, and nothing changed. " +
			"Everything else is as when an app changes, with the ID and the revision that the caller knows. A job does not run because of this.",
		DefaultStatus: http.StatusAccepted,
	}, []failure{permissionDenied, projectNotFound, appNotFound, revisionChanged, drift, appOutdated, dependencyGone, operationRunning, machineOffline}, startedOf, func(ctx context.Context, by access.Identity, request *struct {
		Project ProjectName `path:"project" doc:"Name of the project"`
		App     AppName     `path:"app" doc:"Name of the app"`
		Body    SeenApp
	},
	) (project.StartedChange, error) {
		from := project.Seen{App: string(request.Body.ID), Revision: request.Body.Revision}
		return r.projects.UpdateImage(ctx, by, string(request.Project), string(request.App), from)
	})

	r.registerAppChange("start", "Start the operation that starts an app", []failure{drift, dependencyGone, appIsJob},
		"The operation succeeds once the app is ready. If it does not become ready in time, the operation fails, and the machine goes on starting it.",
		r.projects.StartApp)
	r.registerAppChange("stop", "Start the operation that stops an app", []failure{drift},
		"The app stays stopped until someone starts it, also when its machine starts again. "+
			"If an operation runs a job, the job stops, and the answer is that operation. It ends as cancelled if it did nothing else, and otherwise as if the job had not ended well. "+
			"For a job that does not run, the operation of the answer ended, without any step.",
		r.projects.StopApp)
	r.registerAppChange("restart", "Start the operation that stops an app and starts it again", []failure{drift, dependencyGone, appIsJob},
		"It also starts an app that was stopped, and ends as the operation that starts an app does.", r.projects.RestartApp)
	r.registerAppChange("run", "Start the operation that runs a job once", []failure{drift, dependencyGone, appIsNotJob},
		"The operation lasts until the job ends, however long that takes. It succeeds if the job ends well, and fails if it does not. Nothing runs the job again by itself.",
		r.projects.RunApp)
	r.registerAppChange("apply", "Start the operation that makes an app as Nori recorded it again", []failure{dependencyGone},
		"The app gets its current revision again with a new container, and loses what is not as Nori recorded it. "+
			"It keeps its volumes, and nothing changes if the machine does not have one of them. "+
			"An app that should be stopped stays stopped, and a job does not run. Otherwise, the operation ends as the one that starts an app does.", r.projects.ApplyApp)

	registerChange(r, huma.Operation{
		OperationID:   "remove-app",
		Method:        http.MethodDelete,
		Path:          ProjectsPath + "/{project}/apps/{app}",
		Summary:       "Start the operation that removes an app",
		Description:   "It removes the container of the app and what Nori created for it on the machine, except its volumes, which stay with their data. The name is then free for another app. An app that others depend on cannot be removed.",
		DefaultStatus: http.StatusAccepted,
	}, []failure{permissionDenied, projectNotFound, appNotFound, revisionChanged, appInUse, operationRunning, machineOffline}, startedOf, func(ctx context.Context, by access.Identity, request *struct {
		Project  ProjectName `path:"project" doc:"Name of the project"`
		App      AppName     `path:"app" doc:"Name of the app"`
		ID       AppID       `query:"id" required:"true" doc:"ID of the app that was confirmed. If another app has the name now, nothing is removed"`
		Revision int64       `query:"revision" required:"true" minimum:"0" doc:"Number of the revision that the app had when it was confirmed, or 0 if it had none. If it has another one now, nothing is removed"`
	},
	) (project.StartedChange, error) {
		confirmed := project.Seen{App: string(request.ID), Revision: request.Revision}
		return r.projects.RemoveApp(ctx, by, string(request.Project), string(request.App), confirmed)
	})
}

// registerAppChange registers an operation that starts one of Nori, on an app that
// exists.
func (r routes) registerAppChange(action, summary string, also []failure, description string, start func(ctx context.Context, by access.Identity, project, name string) (project.StartedChange, error)) {
	registerChange(r, huma.Operation{
		OperationID:   action + "-app",
		Method:        http.MethodPost,
		Path:          ProjectsPath + "/{project}/apps/{app}/" + action,
		Summary:       summary,
		Description:   description,
		DefaultStatus: http.StatusAccepted,
	}, append([]failure{permissionDenied, projectNotFound, appNotFound, operationRunning, machineOffline}, also...), startedOf, func(ctx context.Context, by access.Identity, request *struct {
		Project ProjectName `path:"project" doc:"Name of the project"`
		App     AppName     `path:"app" doc:"Name of the app"`
	},
	) (project.StartedChange, error) {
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
