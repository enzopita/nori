package access

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/enzopita/nori/internal/store"
	"github.com/enzopita/nori/internal/trust"
)

// Token is what the server keeps of an access token, which is never the token
// itself.
type Token = store.AccessToken

var (
	// ErrTokenNotFound means that no access token has the name that was given.
	ErrTokenNotFound = errors.New("no access token has this name")
	// ErrTokenNameTaken means that another access token has the same name.
	ErrTokenNameTaken = errors.New("another access token already has this name")
	// ErrLastAdminToken means that revoking an access token would leave nobody
	// who can manage access.
	ErrLastAdminToken = errors.New("this is the last access token with admin permission over the whole installation: " +
		"create another one before revoking it")
)

// Tokens describes every access token that is not revoked.
func (c *Control) Tokens(ctx context.Context, by Identity) ([]Token, error) {
	if err := c.requireAdmin(ctx, by, actionListTokens, ""); err != nil {
		return nil, err
	}
	return c.store.AccessTokens(ctx)
}

// UnknownProjectError means that an access token cannot cover one of the projects
// that were given, because no project has that name. It is an ErrProjectNotFound.
type UnknownProjectError struct {
	Position int // in the list, from 1 on
}

func (e UnknownProjectError) Error() string {
	return fmt.Sprintf("no project has the name in position %d of the list", e.Position)
}

// Is reports whether target is ErrProjectNotFound.
func (UnknownProjectError) Is(target error) bool { return target == ErrProjectNotFound }

// Grant is what a new access token allows, and over what.
type Grant struct {
	Permission   Permission
	Installation bool     // whether it covers the whole installation
	Projects     []string // names of the only projects that it covers otherwise
}

// CreateToken creates an access token that acts for the user who creates it.
// The token is not kept anywhere, so the caller receives the only copy. It needs
// admin permission over the whole installation. It returns ErrTokenNameTaken if
// another access token has the name, an UnknownProjectError if there is no project
// with one of the names, and ErrUnauthenticated if the access token that asks has
// the permission, and was revoked since it was authenticated. It records what was
// denied in the audit log.
func (c *Control) CreateToken(ctx context.Context, by Identity, name string, grant Grant) (Token, string, error) {
	token := trust.NewCredential(c.authority.Fingerprint())
	created := Token{Name: name, User: by.User, Permission: string(grant.Permission), Scope: Scope{Installation: grant.Installation}}
	err := c.ChangeInstallation(ctx, by, actionCreateToken, name, func(change *store.InstallationChange) (err error) {
		if !grant.Installation {
			if created.Scope.Projects, err = projectsNamed(ctx, change, grant.Projects); err != nil {
				return err
			}
		}
		created.ID, err = change.CreateAccessToken(ctx, created, hash(token))
		if errors.Is(err, store.ErrNameTaken) {
			return RefusedError{ErrTokenNameTaken}
		}
		return err
	})
	if err != nil {
		return Token{}, "", err
	}
	return created, token, nil
}

// projectsNamed returns the projects with these names, each one once, by name.
func projectsNamed(ctx context.Context, change *store.InstallationChange, names []string) ([]store.ScopeProject, error) {
	var projects []store.ScopeProject
	for i, name := range names {
		project, err := change.Project(ctx, name)
		if errors.Is(err, store.ErrProjectNotFound) {
			return nil, UnknownProjectError{Position: i + 1}
		}
		if err != nil {
			return nil, err
		}
		projects = append(projects, store.ScopeProject{ID: project.ID, Name: project.Name})
	}
	slices.SortFunc(projects, func(a, b store.ScopeProject) int { return strings.Compare(a.Name, b.Name) })
	return slices.Compact(projects), nil
}

// RevokeToken revokes an access token, which stops working at once, also for a request
// that goes on, as WhileValid says. It needs admin
// permission over the whole installation. It returns ErrLastAdminToken if nobody
// could manage access without it, and ErrUnauthenticated if the access token that
// asks has the permission, and was revoked since it was authenticated. It records
// both in the audit log.
func (c *Control) RevokeToken(ctx context.Context, by Identity, name string) error {
	var revoked int64
	err := c.ChangeInstallation(ctx, by, actionRevokeToken, name, func(change *store.InstallationChange) (err error) {
		revoked, err = change.RevokeAccessToken(ctx, name)
		switch {
		case errors.Is(err, store.ErrNotFound):
			return ErrTokenNotFound
		case errors.Is(err, store.ErrLastAdmin):
			return RefusedError{ErrLastAdminToken}
		default:
			return err
		}
	})
	if err != nil {
		return err
	}
	c.lasting.endOf(revoked)
	return nil
}
