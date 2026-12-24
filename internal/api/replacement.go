package api

import (
	"context"
	"errors"
	"net/http"
	"slices"

	"github.com/danielgtaylor/huma/v2"

	"github.com/enzopita/nori/internal/access"
	"github.com/enzopita/nori/internal/app"
	"github.com/enzopita/nori/internal/project"
)

// SeenUses says which apps used a secret when someone looked at it.
type SeenUses string

var seenUsesRule = seenRule("what someone saw of a secret", "the one that the uses of a secret have")

// Schema describes the values that the API accepts.
func (SeenUses) Schema(huma.Registry) *huma.Schema { return seenUsesRule.schema() }

// SecretUses says which apps get a new value of a secret.
type SecretUses struct {
	Apps        []SecretUser `json:"apps" doc:"Apps that use the secret, in their current revision or in an operation that did not end, by name"`
	Seen        SeenUses     `json:"seen" doc:"What replacing the secret takes, so that only what was seen here happens. It changes whenever an app starts or stops using the secret, or someone replaces it"`
	Replacement OperationID  `json:"replacement,omitempty" doc:"ID of the operation that is replacing the secret. It is missing if none is"`
}

// CheckReplaceable returns why the API would refuse to replace the secret, which has this
// name, if it is being replaced, or if an app is on a machine that is not online and not to
// be skipped. A client checks it before it asks a person to confirm what cannot happen.
func (u SecretUses) CheckReplaceable(name SecretName, skipOffline bool) error {
	if u.Replacement != "" {
		return operationRunning.answer(project.BusyError{What: "the secret " + string(name), Operation: string(u.Replacement)})
	}
	var offline []string
	for i := range u.Apps {
		if !u.Apps[i].Online {
			offline = append(offline, string(u.Apps[i].Machine))
		}
	}
	if len(offline) == 0 || skipOffline {
		return nil
	}
	slices.Sort(offline)
	return machineOffline.answer(project.UsersOfflineError{Machines: slices.Compact(offline)})
}

// SecretUser is an app that uses a secret.
type SecretUser struct {
	ID      AppID       `json:"id" doc:"ID of the app"`
	Name    AppName     `json:"name" doc:"Name of the app"`
	Machine MachineName `json:"machine" doc:"Name of the machine of the app"`
	Online  bool        `json:"online" doc:"Whether the agent of the machine is connected to the server"`
	Runs    bool        `json:"runs" doc:"Whether the app should run. It then gets a new container with the new value, and otherwise it gets the value the next time that it starts. It is false for a job"`
	Job     bool        `json:"job" doc:"Whether the app is a job, which gets the new value the next time that it runs, and is not run because of it"`
	Running bool        `json:"running" doc:"Whether it is a job that runs now. This run goes on with the value that it received"`
}

func secretUsesOf(u project.SecretUses) SecretUses {
	return SecretUses{
		Apps: each(u.Users, func(a project.SecretUser) SecretUser {
			return SecretUser{ID: AppID(a.ID), Name: AppName(a.Name), Machine: MachineName(a.Machine.Name), Online: a.Online, Runs: a.ShouldRun, Job: a.Document.Job, Running: a.RunsJob()}
		}),
		Seen: SeenUses(u.Seen()), Replacement: OperationID(u.Replacer),
	}
}

// SecretReplacement is what a caller chooses when replacing a secret.
type SecretReplacement struct {
	Seen        SeenUses   `json:"seen" doc:"What the uses of the secret had in seen when the replacement was confirmed. If other apps use the secret now, or if someone replaced it, nothing changes"`
	Value       app.Hidden `json:"value,omitempty" minLength:"1" maxLength:"262144" doc:"New value of the secret, which is a text of at most 256 KiB in UTF-8. The server encrypts it, and never shows it again. It is needed unless the server generates it"`
	Generate    bool       `json:"generate,omitempty" doc:"Whether the server generates the value, of 32 letters and digits, instead of receiving one"`
	Show        bool       `json:"show,omitempty" doc:"Whether the answer has the value that the server generated. Nothing shows it again"`
	SkipOffline bool       `json:"skip_offline,omitempty" doc:"Whether the apps on machines that are not online keep the value that they have, until someone applies them again. Without it, the secret is not replaced if there is one"`
}

// StartedReplacement describes the operation that replaces a secret.
type StartedReplacement struct {
	Operation
	// Value is not app.Hidden, because someone asked to see it.
	Value string `json:"value,omitempty" doc:"Value that the server generated, only if the request asked to show it. If the request is repeated with its key, the answer does not have it again"`
}

func startedReplacementOf(r project.StartedReplacement) StartedReplacement {
	return StartedReplacement{Operation: operationOf(r.Operation), Value: string(r.Shown)}
}

// SecretResult is what the replacement of a secret did to an app.
type SecretResult string

// The results.
const (
	SecretReplacing SecretResult = SecretResult(project.SecretReplacing)
	SecretUpdated   SecretResult = SecretResult(project.SecretUpdated)
	SecretNotReady  SecretResult = SecretResult(project.SecretNotReady)
	SecretPrepared  SecretResult = SecretResult(project.SecretPrepared)
	SecretOutdated  SecretResult = SecretResult(project.SecretOutdated)
	SecretUnknown   SecretResult = SecretResult(project.SecretUnknown)
)

// Schema lists the results.
func (SecretResult) Schema(huma.Registry) *huma.Schema {
	return enumOf(SecretReplacing, SecretUpdated, SecretNotReady, SecretPrepared, SecretOutdated, SecretUnknown)
}

// ReplacedApp says what the replacement of a secret did to an app.
type ReplacedApp struct {
	App     AppName      `json:"app" doc:"Name of the app"`
	AppID   AppID        `json:"app_id" doc:"ID of the app. Another app can have the name later"`
	Machine MachineName  `json:"machine" doc:"Name of the machine of the app"`
	Result  SecretResult `json:"result" doc:"With replacing, the machine did not end its part. With updated, the app runs with the new value. With not-ready, it has the new value, and did not become ready with it. With prepared, it gets the new value the next time that it starts. With outdated, Nori did not confirm that it has the new value, and applying it again gives it that one: until then, it has the value from before, unless it is unrestored. With unknown, nobody knows which value it has"`
	Reason  string       `json:"reason,omitempty" doc:"Why the app does not run with the new value, for a person"`
	// Unrestored is only with SecretOutdated.
	Unrestored bool `json:"unrestored,omitempty" doc:"Whether nobody knows which value an outdated app has, or whether it still runs, because its machine failed after it began to give it the new one, or because someone changed it there. Applying the app again gives it the new value"`
	Gone       bool `json:"gone,omitempty" doc:"Whether the app does not exist anymore. It is only where the operation can say the same"`
}

func replacedAppsOf(o project.Operation) []ReplacedApp {
	replaced := project.ReplacedApps(o)
	if len(replaced) == 0 {
		return nil
	}
	return each(replaced, func(a project.ReplacedApp) ReplacedApp {
		return ReplacedApp{App: AppName(a.Name), AppID: AppID(a.ID), Machine: MachineName(a.Machine), Result: SecretResult(a.Result), Reason: a.Reason, Unrestored: a.Unrestored}
	})
}

func (r routes) registerSecretReplacement() {
	const path = ProjectsPath + "/{project}/secrets/{secret}"

	type usesResponse struct{ Body SecretUses }
	register(r.api, huma.Operation{
		OperationID: "get-secret-uses",
		Method:      http.MethodGet,
		Path:        path + "/uses",
		Summary:     "Show the apps that get a new value of a secret",
		Description: "It needs what replacing the secret needs.",
	}, []failure{permissionDenied, projectNotFound, secretNotFound}, func(ctx context.Context, request *struct {
		Project ProjectName `path:"project" doc:"Name of the project"`
		Secret  SecretName  `path:"secret" doc:"Name of the secret"`
	},
	) (*usesResponse, error) {
		found, err := r.projects.SecretUses(ctx, identityFrom(ctx), string(request.Project), string(request.Secret))
		if err != nil {
			return nil, err
		}
		return &usesResponse{Body: secretUsesOf(found)}, nil
	})

	registerChange(r, huma.Operation{
		OperationID: "replace-secret",
		Method:      http.MethodPost,
		Path:        path + "/replace",
		Summary:     "Start the operation that replaces a secret in every app that uses it",
		Description: "The apps that should run get a new container with the new value. The others get it for the next time that they start. " +
			"It changes nothing outside Nori, such as the password that a database has. " +
			"The operation has a part for each app, and each part ends separately. If one does not succeed, the others keep the new value.",
		DefaultStatus: http.StatusAccepted,
		MaxBodyBytes:  newSecretMaxBody,
	}, []failure{permissionDenied, projectNotFound, secretNotFound, secretUsesChanged, operationRunning, machineOffline, drift, dependencyGone}, startedReplacementOf,
		func(ctx context.Context, by access.Identity, request *struct {
			Project ProjectName `path:"project" doc:"Name of the project"`
			Secret  SecretName  `path:"secret" doc:"Name of the secret"`
			Body    SecretReplacement
		},
		) (project.StartedReplacement, error) {
			body := request.Body
			value, err := newValue(body.Value, body.Generate, body.Show)
			if err != nil {
				return project.StartedReplacement{}, err
			}
			started, err := r.projects.ReplaceSecret(ctx, by, string(request.Project), string(request.Secret), project.Replacement{
				Value: value, Seen: string(body.Seen), SkipOffline: body.SkipOffline,
			})
			if tooLarge, ok := errors.AsType[project.ValueForAppError](err); ok {
				return project.StartedReplacement{}, InvalidField("body.value", tooLarge)
			}
			if err != nil {
				return project.StartedReplacement{}, err
			}
			if body.Show {
				started.Shown = value
			}
			return started, nil
		})
}
