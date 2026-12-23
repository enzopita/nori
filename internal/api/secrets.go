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

// SecretName is the name of a secret.
type SecretName string

// Schema describes the names that the API accepts.
func (SecretName) Schema(huma.Registry) *huma.Schema { return secretNameRule.schema() }

// Check returns why the API would refuse the name, if it would. A client checks a name
// before it asks for the value, and before it puts the name in a path.
func (n SecretName) Check() error { return secretNameRule.check(string(n)) }

// SecretID is the ID of a secret.
type SecretID string

// Schema describes the IDs that the API accepts.
func (SecretID) Schema(huma.Registry) *huma.Schema { return secretIDRule.schema() }

// Secret describes a secret, without its value.
type Secret struct {
	ID        string      `json:"id" doc:"Text that no other secret ever has, not even one that gets the name of this one once it is deleted"`
	Project   ProjectName `json:"project" doc:"Name of the project of the secret"`
	Name      SecretName  `json:"name" doc:"Name of the secret, which no other secret of the project has"`
	ChangedAt time.Time   `json:"changed_at" doc:"When the secret got the value that it has"`
	Apps      []AppName   `json:"apps" doc:"Names of the apps that use the secret, in their current revision or in an operation that did not end"`
	Outdated  []AppName   `json:"outdated,omitempty" doc:"Names of the apps that have the value from before, because they did not get the new one when someone replaced the secret. It is missing if there is none"`
}

// CheckUnused returns why the API would refuse to delete the secret, if apps use it. A
// client checks it before it asks a person to confirm what cannot happen.
func (s Secret) CheckUnused() error {
	if len(s.Apps) == 0 {
		return nil
	}
	return secretInUse.answer(project.SecretInUseError{Apps: each(s.Apps, func(name AppName) string { return string(name) })})
}

func secretOf(project ProjectName, s project.Secret) Secret {
	described := Secret{
		ID: s.ID, Project: project, Name: SecretName(s.Name), ChangedAt: s.ChangedAt,
		Apps: each(s.Apps, func(name string) AppName { return AppName(name) }),
	}
	if len(s.Outdated) > 0 {
		described.Outdated = each(s.Outdated, func(name string) AppName { return AppName(name) })
	}
	return described
}

// NewSecret is what a caller chooses when creating a secret.
type NewSecret struct {
	Name     SecretName `json:"name" doc:"Name of the secret, which the apps of the project use to refer to it"`
	Value    app.Hidden `json:"value,omitempty" minLength:"1" maxLength:"262144" doc:"Value of the secret, which is a text of at most 256 KiB in UTF-8. The server encrypts it, and never shows it again. It is needed unless the server generates it"`
	Generate bool       `json:"generate,omitempty" doc:"Whether the server generates the value, of 32 letters and digits, instead of receiving one"`
	Show     bool       `json:"show,omitempty" doc:"Whether the answer has the value that the server generated. Nothing shows it again"`
}

// newValue returns the value that a request gives to a secret, which the server generates
// if the request says so.
func newValue(given app.Hidden, generate, show bool) (app.Hidden, error) {
	switch {
	case generate && given != "":
		return "", InvalidField("body.value", errors.New("the secret has either this value or one that the server generates"))
	case show && !generate:
		return "", InvalidField("body.show", errors.New("only a value that the server generates can be shown"))
	case generate:
		return project.NewSecretValue(), nil
	}
	if err := InvalidField("body.value", app.CheckSecret(given)); err != nil {
		return "", err
	}
	return given, nil
}

// CreatedSecret describes a secret that was created.
type CreatedSecret struct {
	Secret
	// Value is not app.Hidden, because someone asked to see it.
	Value string `json:"value,omitempty" doc:"Value that the server generated, only if the request asked to show it. If the request is repeated with its key, the answer does not have it again"`
}

func createdSecretOf(s project.NewSecret) CreatedSecret {
	return CreatedSecret{Secret: secretOf(ProjectName(s.Project), s.Secret), Value: string(s.Shown)}
}

// newSecretMaxBody is more than the longest value takes in JSON, which writes some
// characters in six bytes.
const newSecretMaxBody = 6*app.MaxSecret + 64<<10

// Secrets lists secrets.
type Secrets struct {
	Secrets []Secret `json:"secrets" doc:"Secrets, by name"`
}

func (r routes) registerSecrets() {
	const path = ProjectsPath + "/{project}/secrets"

	type listResponse struct{ Body Secrets }
	register(r.api, huma.Operation{
		OperationID: "list-secrets",
		Method:      http.MethodGet,
		Path:        path,
		Summary:     "List the secrets of a project, without their values",
	}, []failure{projectNotFound}, func(ctx context.Context, request *struct {
		Project ProjectName `path:"project" doc:"Name of the project"`
	},
	) (*listResponse, error) {
		found, err := r.projects.Secrets(ctx, identityFrom(ctx), string(request.Project))
		if err != nil {
			return nil, err
		}
		return &listResponse{Body: Secrets{Secrets: each(found, func(s project.Secret) Secret { return secretOf(request.Project, s) })}}, nil
	})

	type showResponse struct{ Body Secret }
	register(r.api, huma.Operation{
		OperationID: "get-secret",
		Method:      http.MethodGet,
		Path:        path + "/{secret}",
		Summary:     "Show a secret, without its value",
	}, []failure{projectNotFound, secretNotFound}, func(ctx context.Context, request *struct {
		Project ProjectName `path:"project" doc:"Name of the project"`
		Secret  SecretName  `path:"secret" doc:"Name of the secret"`
	},
	) (*showResponse, error) {
		found, err := r.projects.Secret(ctx, identityFrom(ctx), string(request.Project), string(request.Secret))
		if err != nil {
			return nil, err
		}
		return &showResponse{Body: secretOf(request.Project, found)}, nil
	})

	registerChange(r, huma.Operation{
		OperationID:   "create-secret",
		Method:        http.MethodPost,
		Path:          path,
		Summary:       "Store a secret that the apps of a project can use",
		Description:   "It never changes a secret that exists.",
		DefaultStatus: http.StatusCreated,
		MaxBodyBytes:  newSecretMaxBody,
	}, []failure{permissionDenied, projectNotFound, secretNameTaken}, createdSecretOf, func(ctx context.Context, by access.Identity, request *struct {
		Project ProjectName `path:"project" doc:"Name of the project"`
		Body    NewSecret
	},
	) (project.NewSecret, error) {
		value, err := newValue(request.Body.Value, request.Body.Generate, request.Body.Show)
		if err != nil {
			return project.NewSecret{}, err
		}
		created, err := r.projects.CreateSecret(ctx, by, string(request.Project), string(request.Body.Name), value)
		if err != nil {
			return project.NewSecret{}, err
		}
		if request.Body.Show {
			created.Shown = value
		}
		return created, nil
	})

	registerChangeWithoutAnswer(r, huma.Operation{
		OperationID: "delete-secret",
		Method:      http.MethodDelete,
		Path:        path + "/{secret}",
		Summary:     "Delete a secret that no app uses",
		Description: "Another secret can then have the name. It is another one also for the revisions that used this one.",
	}, []failure{permissionDenied, projectNotFound, secretNotFound, secretInUse, secretChanged}, func(ctx context.Context, by access.Identity, request *struct {
		Project ProjectName `path:"project" doc:"Name of the project"`
		Secret  SecretName  `path:"secret" doc:"Name of the secret"`
		ID      SecretID    `query:"id" required:"true" doc:"ID of the secret that was confirmed. If another secret has the name now, nothing is deleted"`
	},
	) error {
		return r.projects.DeleteSecret(ctx, by, string(request.Project), string(request.Secret), string(request.ID))
	})
}
