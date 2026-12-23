package project

import (
	"context"
	"crypto/rand"
	"errors"
	"math/big"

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
)

// secretTarget is what the audit log says that an action on a secret is about.
func secretTarget(project, name string) string { return project + "/" + name }

// useSecrets records which secrets an operation uses, as the document that it gives to
// its app says. It returns an app.InvalidError if the project does not have one of them,
// or if their values are too large for where they go.
func useSecrets(ctx context.Context, change *store.ProjectChange, operation Operation) error {
	names, err := operation.Document.Secrets()
	if err != nil {
		return err
	}
	sizes, err := change.UseSecrets(ctx, operation.ID, names)
	if err != nil {
		return err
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

// CreateSecret stores a new secret of a project, encrypted. It needs admin permission
// over the project. It returns access.ErrProjectNotFound as above, and
// ErrSecretNameTaken if the project has one with the name, which stays as it is. It
// records in the audit log what it did or denied.
func (m *Manager) CreateSecret(ctx context.Context, by access.Identity, project, name string, value app.Hidden) (Secret, error) {
	var created Secret
	err := m.control.ChangeProject(ctx, by, access.PermissionAdmin, access.ActionCreateSecret, project, secretTarget(project, name),
		func(change *store.ProjectChange) (err error) {
			created, err = change.CreateSecret(ctx, name, value)
			if errors.Is(err, store.ErrNameTaken) {
				return access.RefusedError{Reason: ErrSecretNameTaken}
			}
			return err
		})
	if err != nil {
		return Secret{}, err
	}
	return created, nil
}
