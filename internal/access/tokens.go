package access

import (
	"context"
	"errors"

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
	ErrLastAdminToken = errors.New("this is the last access token with admin permission: " +
		"create another one before revoking it")
)

// Tokens describes every access token that is not revoked.
func (c *Control) Tokens(ctx context.Context, by Identity) ([]Token, error) {
	if err := c.requireAdmin(ctx, by, actionListTokens, ""); err != nil {
		return nil, err
	}
	return c.store.AccessTokens(ctx)
}

// CreateToken creates an access token that acts for the user who creates it.
// The token is not kept anywhere, so the caller receives the only copy.
func (c *Control) CreateToken(ctx context.Context, by Identity, name string, permission Permission) (Token, string, error) {
	if err := c.requireAdmin(ctx, by, actionCreateToken, name); err != nil {
		return Token{}, "", err
	}
	token := trust.NewCredential(c.server)
	created := Token{Name: name, User: by.User, Permission: string(permission)}
	switch err := c.store.CreateAccessToken(ctx, created, hash(token), by.entry(actionCreateToken, name, resultSuccess)); {
	case errors.Is(err, store.ErrNameTaken):
		return Token{}, "", ErrTokenNameTaken
	case err != nil:
		return Token{}, "", err
	}
	return created, token, nil
}

// RevokeToken revokes an access token, which stops working at once.
func (c *Control) RevokeToken(ctx context.Context, by Identity, name string) error {
	if err := c.requireAdmin(ctx, by, actionRevokeToken, name); err != nil {
		return err
	}
	switch err := c.store.RevokeAccessToken(ctx, name, by.entry(actionRevokeToken, name, resultSuccess)); {
	case errors.Is(err, store.ErrNotFound):
		return ErrTokenNotFound
	case errors.Is(err, store.ErrLastAdmin):
		return ErrLastAdminToken
	default:
		return err
	}
}
