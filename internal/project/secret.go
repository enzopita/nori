package project

import (
	"context"
	"crypto/rand"
	"errors"
	"math/big"
	"strings"

	"github.com/enzopita/nori/internal/access"
	"github.com/enzopita/nori/internal/app"
	"github.com/enzopita/nori/internal/store"
)

// Secret is what the server shows of a secret, which is all but its value.
type Secret = store.Secret

var (
	// ErrSecretNotFound means that a project has no secret with a name.
	ErrSecretNotFound = errors.New("the project has no secret with this name")
	// ErrSecretNameTaken means that another secret of the project has the same name.
	ErrSecretNameTaken = errors.New("another secret of the project already has this name, and nothing changed")
	// ErrSecretInUse means that a secret cannot be deleted. A SecretInUseError says who
	// uses it.
	ErrSecretInUse = errors.New("apps use the secret, and nothing changed")
	// ErrOtherSecret means that the secret that was confirmed is not the one that has the
	// name now.
	ErrOtherSecret = errors.New("another secret has this name now, and nothing was deleted")
)

// SecretInUseError is ErrSecretInUse with the names of the apps, in their current
// revision or in an operation that did not end.
type SecretInUseError struct{ Apps []string }

func (e SecretInUseError) Error() string {
	return "these apps use the secret, and nothing changed: " + strings.Join(e.Apps, ", ")
}

func (SecretInUseError) Unwrap() error { return ErrSecretInUse }

// secretTarget is what the audit log says that an action on a secret is about.
func secretTarget(project, name string) string { return project + "/" + name }

// secretRefusal returns the BusyError that whoever asked for a change receives if a secret
// that it uses is being replaced, and any other error as it is.
func secretRefusal(err error) error {
	if busy, ok := errors.AsType[store.BusySecretError](err); ok {
		return access.RefusedError{Reason: BusyError{What: "the secret " + busy.Secret, Operation: busy.Operation}}
	}
	return err
}

// useSecrets records which secrets an operation uses, as the document that it gives to
// its app says. It returns an app.InvalidError if the project does not have one of them,
// or if their values are too large for where they go, and a BusyError if one is being
// replaced.
func useSecrets(ctx context.Context, change *store.ProjectChange, operation Operation) error {
	names, err := operation.Document.Secrets()
	if err != nil {
		return err
	}
	sizes, err := change.UseSecrets(ctx, operation.ID, names)
	if err != nil {
		return secretRefusal(err)
	}
	return operation.Document.CheckSecrets(sizes)
}

// NewSecretValue returns a value that nobody can guess, of 32 letters and digits. Every
// program and every address takes these characters as they are.
func NewSecretValue() app.Hidden {
	const characters = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
	value := make([]byte, 32)
	for i := range value {
		chosen, _ := rand.Int(rand.Reader, big.NewInt(int64(len(characters)))) //nolint:errcheck // reading from rand.Reader never fails
		value[i] = characters[chosen.Int64()]
	}
	return app.Hidden(value)
}

// Secrets describes the ones of the project with a name. It returns
// access.ErrProjectNotFound if there is no such project that the access token covers.
func (m *Manager) Secrets(ctx context.Context, by access.Identity, project string) ([]Secret, error) {
	found, err := m.control.Project(ctx, by, access.ActionListSecrets, project, project)
	if err != nil {
		return nil, err
	}
	return m.control.View(by).Secrets(ctx, found.ID)
}

// NewSecret is a secret that was created.
type NewSecret struct {
	Secret
	Project string // name of the project
	// Shown is the value, if someone asked to see it. CreateSecret never sets it, because
	// the server keeps what CreateSecret returns, for when the request is repeated.
	Shown app.Hidden
}

// CreateSecret stores a new secret of a project, encrypted. It needs admin permission
// over the project. It returns access.ErrProjectNotFound as above, and
// ErrSecretNameTaken if the project has one with the name, which stays as it is. It
// records in the audit log what it did or denied.
func (m *Manager) CreateSecret(ctx context.Context, by access.Identity, project, name string, value app.Hidden) (NewSecret, error) {
	return m.control.ChangeProject(ctx, by, access.PermissionAdmin, access.ActionCreateSecret, project, secretTarget(project, name),
		func(change *store.ProjectChange) (NewSecret, error) {
			created, err := change.CreateSecret(ctx, name, value)
			if errors.Is(err, store.ErrNameTaken) {
				return NewSecret{}, access.RefusedError{Reason: ErrSecretNameTaken}
			}
			if err != nil {
				return NewSecret{}, err
			}
			return NewSecret{Secret: created, Project: project}, nil
		})
}

// Secret describes a secret of the project with a name. It returns
// access.ErrProjectNotFound as above, and ErrSecretNotFound if the project has no such
// secret.
func (m *Manager) Secret(ctx context.Context, by access.Identity, project, name string) (Secret, error) {
	found, err := m.control.Project(ctx, by, access.ActionReadSecret, project, secretTarget(project, name))
	if err != nil {
		return Secret{}, err
	}
	secret, err := m.control.View(by).Secret(ctx, found.ID, name)
	if errors.Is(err, store.ErrNotFound) {
		return Secret{}, ErrSecretNotFound
	}
	if err != nil {
		return Secret{}, err
	}
	return secret, nil
}

// DeleteSecret deletes a secret of a project for good. It needs admin permission over
// the project. The ID is of the secret that a person confirmed. It returns
// access.ErrProjectNotFound as above, ErrSecretNotFound if the project has no such
// secret, ErrOtherSecret if another one has the name since then, and a SecretInUseError
// if an app uses it. It records in the audit log what it did or denied.
func (m *Manager) DeleteSecret(ctx context.Context, by access.Identity, project, name, id string) error {
	_, err := m.control.ChangeProject(ctx, by, access.PermissionAdmin, access.ActionDeleteSecret, project, secretTarget(project, name),
		func(change *store.ProjectChange) (access.Nothing, error) {
			found, err := change.Secret(ctx, name)
			switch {
			case errors.Is(err, store.ErrNotFound):
				return access.Nothing{}, ErrSecretNotFound
			case err != nil:
				return access.Nothing{}, err
			case found.ID != id:
				return access.Nothing{}, access.RefusedError{Reason: ErrOtherSecret}
			case len(found.Apps) > 0:
				return access.Nothing{}, access.RefusedError{Reason: SecretInUseError{found.Apps}}
			}
			return access.Nothing{}, change.DeleteSecret(ctx, id)
		})
	return err
}
