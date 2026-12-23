package api

import (
	"context"
	"fmt"
	"net/http"
	"unicode/utf8"

	"github.com/danielgtaylor/huma/v2"

	"github.com/enzopita/nori/internal/app"
	"github.com/enzopita/nori/internal/project"
)

// RegistryName is the address of a registry of images, as the names of its images
// have it.
type RegistryName string

// Schema describes the registries that the API accepts, besides the ones that Check
// refuses because no image can be there.
func (RegistryName) Schema(huma.Registry) *huma.Schema { return registryNameRule.schema() }

// Check returns why the API would refuse the registry, if it would. A client checks it
// before putting it in a path, as with the name of an access token.
func (n RegistryName) Check() error {
	if err := app.CheckRegistry(string(n)); err != nil {
		return err
	}
	return registryNameRule.check(string(n))
}

// RegistryUser is the name of a user of a registry.
type RegistryUser string

// Schema describes the names that the API accepts.
func (RegistryUser) Schema(huma.Registry) *huma.Schema { return registryUserRule.schema() }

// Check returns why the API would refuse the name, if it would. A client checks it
// before it asks for the password, and an agent before it uses the credential.
func (n RegistryUser) Check() error { return registryUserRule.check(string(n)) }

// RegistryPasswordMaxLength is how long the password of a registry credential can be.
// It is more than twice what the longest known ones have, which are keys of Google
// Cloud.
const RegistryPasswordMaxLength = 8192

// CheckRegistryPassword returns why the API would refuse the password, if it would,
// without the password. An agent checks it before it uses the credential.
func CheckRegistryPassword(password app.Hidden) error {
	if length := utf8.RuneCountInString(string(password)); length == 0 || length > RegistryPasswordMaxLength {
		return fmt.Errorf("it cannot be the password of a registry: it needs to have from 1 to %d characters", RegistryPasswordMaxLength)
	}
	return nil
}

// RegistryCredential describes a registry credential, without its password, which
// the API never shows.
type RegistryCredential struct {
	Registry RegistryName `json:"registry" doc:"Registry that the credential is for, which has no other in the project"`
	User     RegistryUser `json:"user" doc:"Name of the user of the registry"`
}

func registryCredentialOf(c project.RegistryCredential) RegistryCredential {
	return RegistryCredential{Registry: RegistryName(c.Registry), User: RegistryUser(c.User)}
}

// NewRegistryCredential is what a caller chooses when adding a registry credential.
type NewRegistryCredential struct {
	Registry RegistryName `json:"registry" doc:"Registry that the credential is for, as the names of its images have it: docker.io for Docker Hub, ghcr.io, or registry.example.com:5000"`
	User     RegistryUser `json:"user" doc:"Name of the user of the registry"`
	Password app.Hidden   `json:"password" minLength:"1" maxLength:"8192" doc:"Password or token of the user. The server encrypts it, and never shows it again"`
}

// RegistryCredentialReplacement is what a caller chooses when replacing a registry
// credential.
type RegistryCredentialReplacement struct {
	User     RegistryUser `json:"user,omitempty" doc:"Name of the user of the registry. Without it, the user stays"`
	Password app.Hidden   `json:"password" minLength:"1" maxLength:"8192" doc:"Password or token of the user. The server encrypts it, and never shows it again"`
}

// RegistryCredentials lists registry credentials.
type RegistryCredentials struct {
	RegistryCredentials []RegistryCredential `json:"registry_credentials" doc:"Registry credentials, by registry"`
}

func (r routes) registerRegistryCredentials() {
	const path = ProjectsPath + "/{project}/registry-credentials"

	type listResponse struct{ Body RegistryCredentials }
	register(r.api, huma.Operation{
		OperationID: "list-registry-credentials",
		Method:      http.MethodGet,
		Path:        path,
		Summary:     "List the registry credentials of a project, without their passwords",
	}, []failure{permissionDenied, projectNotFound}, func(ctx context.Context, request *struct {
		Project ProjectName `path:"project" doc:"Name of the project"`
	},
	) (*listResponse, error) {
		found, err := r.projects.RegistryCredentials(ctx, identityFrom(ctx), string(request.Project))
		if err != nil {
			return nil, err
		}
		return &listResponse{Body: RegistryCredentials{RegistryCredentials: each(found, registryCredentialOf)}}, nil
	})

	type credentialResponse struct{ Body RegistryCredential }
	register(r.api, huma.Operation{
		OperationID:   "add-registry-credential",
		Method:        http.MethodPost,
		Path:          path,
		Summary:       "Give a project the credential of a registry, for the private images of its apps",
		Description:   "The server does not ask the registry whether the credential works. Each app that needs it does.",
		DefaultStatus: http.StatusCreated,
	}, []failure{permissionDenied, projectNotFound, registryCredentialExists}, func(ctx context.Context, request *struct {
		Project ProjectName `path:"project" doc:"Name of the project"`
		Body    NewRegistryCredential
	},
	) (*credentialResponse, error) {
		if err := InvalidField("body.registry", request.Body.Registry.Check()); err != nil {
			return nil, err
		}
		added := project.RegistryCredential{Registry: string(request.Body.Registry), User: string(request.Body.User)}
		if err := r.projects.AddRegistryCredential(ctx, identityFrom(ctx), string(request.Project), added, request.Body.Password); err != nil {
			return nil, err
		}
		return &credentialResponse{Body: registryCredentialOf(added)}, nil
	})
	register(r.api, huma.Operation{
		OperationID: "replace-registry-credential",
		Method:      http.MethodPut,
		Path:        path + "/{registry}",
		Summary:     "Replace the credential of a project for a registry",
		Description: "The apps that run go on as they are. The next download uses the new credential.",
	}, []failure{permissionDenied, projectNotFound, registryCredentialNotFound}, func(ctx context.Context, request *struct {
		Project  ProjectName  `path:"project" doc:"Name of the project"`
		Registry RegistryName `path:"registry" doc:"Registry that the credential is for"`
		Body     RegistryCredentialReplacement
	},
	) (*credentialResponse, error) {
		if err := InvalidField("path.registry", request.Registry.Check()); err != nil {
			return nil, err
		}
		replaced, err := r.projects.ReplaceRegistryCredential(ctx, identityFrom(ctx), string(request.Project),
			project.RegistryCredential{Registry: string(request.Registry), User: string(request.Body.User)}, request.Body.Password)
		if err != nil {
			return nil, err
		}
		return &credentialResponse{Body: registryCredentialOf(replaced)}, nil
	})

	register(r.api, huma.Operation{
		OperationID: "remove-registry-credential",
		Method:      http.MethodDelete,
		Path:        path + "/{registry}",
		Summary:     "Delete the credential of a project for a registry",
		Description: "The apps that run go on as they are, and also start again without it.",
	}, []failure{permissionDenied, projectNotFound, registryCredentialNotFound}, func(ctx context.Context, request *struct {
		Project  ProjectName  `path:"project" doc:"Name of the project"`
		Registry RegistryName `path:"registry" doc:"Registry that the credential is for"`
	},
	) (*struct{}, error) {
		if err := InvalidField("path.registry", request.Registry.Check()); err != nil {
			return nil, err
		}
		if err := r.projects.RemoveRegistryCredential(ctx, identityFrom(ctx), string(request.Project), string(request.Registry)); err != nil {
			return nil, err
		}
		return nil, nil //nolint:nilnil // Huma answers that there is no content
	})
}
