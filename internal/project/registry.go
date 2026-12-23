package project

import (
	"context"
	"errors"

	"github.com/enzopita/nori/internal/access"
	"github.com/enzopita/nori/internal/app"
	"github.com/enzopita/nori/internal/store"
)

// RegistryCredential is what the server shows of a registry credential, which is all
// but its password.
type RegistryCredential = store.RegistryCredential

var (
	// ErrRegistryCredentialExists means that a project has a credential for the same
	// registry.
	ErrRegistryCredentialExists = errors.New("the project already has a credential for this registry, which you can replace")
	// ErrRegistryCredentialNotFound means that a project has no credential for a
	// registry.
	ErrRegistryCredentialNotFound = errors.New("the project has no credential for this registry")
)

// credentialTarget is what the audit log says that an action on a registry credential
// is about.
func credentialTarget(project, registry string) string { return project + "/" + registry }

// RegistryCredentials describes the ones of the project with a name. It needs admin
// permission over the project. It returns access.ErrProjectNotFound if there is no
// such project that the access token covers.
func (m *Manager) RegistryCredentials(ctx context.Context, by access.Identity, project string) ([]RegistryCredential, error) {
	if _, err := m.control.ProjectNeeding(ctx, by, access.PermissionAdmin, access.ActionListRegistryCredentials, project, project); err != nil {
		return nil, err
	}
	return m.control.InProject(ctx, by, access.ActionListRegistryCredentials, project, project, func(view store.View, found store.Project) ([]RegistryCredential, error) {
		return view.RegistryCredentials(ctx, found.ID)
	})
}

// AddRegistryCredential gives a project the credential of a registry, with which its
// apps can have the private images there, and returns it. It needs admin permission
// over the project. It returns access.ErrProjectNotFound as above, and
// ErrRegistryCredentialExists if the project has one for the registry. It records in
// the audit log what it did or denied, as the functions below do.
func (m *Manager) AddRegistryCredential(ctx context.Context, by access.Identity, project string, credential RegistryCredential, password app.Hidden) (RegistryCredential, error) {
	return m.control.ChangeProject(ctx, by, access.PermissionAdmin, access.ActionAddRegistryCredential, project, credentialTarget(project, credential.Registry),
		func(change *store.ProjectChange) (RegistryCredential, error) {
			err := change.AddRegistryCredential(ctx, credential, password)
			if errors.Is(err, store.ErrNameTaken) {
				return RegistryCredential{}, access.RefusedError{Reason: ErrRegistryCredentialExists}
			}
			if err != nil {
				return RegistryCredential{}, err
			}
			return credential, nil
		})
}

// ReplaceRegistryCredential replaces the credential of a project for a registry, which
// keeps its user if the new one has none, and returns the new one. Downloads that began
// go on with the one before. It returns access.ErrProjectNotFound as above, and
// ErrRegistryCredentialNotFound if the project has none for the registry.
func (m *Manager) ReplaceRegistryCredential(ctx context.Context, by access.Identity, project string, credential RegistryCredential, password app.Hidden) (RegistryCredential, error) {
	return m.control.ChangeProject(ctx, by, access.PermissionAdmin, access.ActionReplaceRegistryCredential, project, credentialTarget(project, credential.Registry),
		func(change *store.ProjectChange) (RegistryCredential, error) {
			replaced, err := change.ReplaceRegistryCredential(ctx, credential, password)
			if errors.Is(err, store.ErrNotFound) {
				return RegistryCredential{}, ErrRegistryCredentialNotFound
			}
			return replaced, err
		})
}

// RemoveRegistryCredential deletes the credential of a project for a registry. The
// apps that run go on. It returns access.ErrProjectNotFound as above, and
// ErrRegistryCredentialNotFound if the project has none for the registry.
func (m *Manager) RemoveRegistryCredential(ctx context.Context, by access.Identity, project, registry string) error {
	_, err := m.control.ChangeProject(ctx, by, access.PermissionAdmin, access.ActionRemoveRegistryCredential, project, credentialTarget(project, registry),
		func(change *store.ProjectChange) (access.Nothing, error) {
			err := change.RemoveRegistryCredential(ctx, registry)
			if errors.Is(err, store.ErrNotFound) {
				return access.Nothing{}, ErrRegistryCredentialNotFound
			}
			return access.Nothing{}, err
		})
	return err
}
