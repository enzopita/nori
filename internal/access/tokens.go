package access

import (
	"context"
	"errors"

	"github.com/enzopita/nori/internal/store"
	"github.com/enzopita/nori/internal/trust"
)

// Token describes an access token. It never holds the token itself.
type Token struct {
	Name       string     `json:"name" doc:"Name that tells the access token apart from the others"`
	User       string     `json:"user" doc:"Name of the user the access token acts for"`
	Permission Permission `json:"permission" enum:"read,operate,admin" doc:"What the access token allows"`
}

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
func Tokens(ctx context.Context, s *store.Store, by Identity) ([]Token, error) {
	if err := by.requireAdmin(ctx, s, actionListTokens, ""); err != nil {
		return nil, err
	}
	stored, err := s.AccessTokens(ctx)
	tokens := make([]Token, 0, len(stored))
	for _, token := range stored {
		tokens = append(tokens, Token{Name: token.Name, User: token.User, Permission: Permission(token.Permission)})
	}
	return tokens, err
}

// CreateToken creates an access token that acts for the user who creates it.
// The token is not kept anywhere, so the caller receives the only copy.
func CreateToken(ctx context.Context, s *store.Store, by Identity, server trust.Fingerprint, name string, permission Permission) (Token, string, error) {
	if err := by.requireAdmin(ctx, s, actionCreateToken, name); err != nil {
		return Token{}, "", err
	}
	token := trust.NewCredential(server)
	err := s.CreateAccessToken(ctx, store.AccessToken{Name: name, User: by.User, Permission: string(permission)}, hash(token),
		by.entry(actionCreateToken, name, resultSuccess))
	if errors.Is(err, store.ErrNameTaken) {
		err = ErrTokenNameTaken
	}
	return Token{Name: name, User: by.User, Permission: permission}, token, err
}

// RevokeToken revokes an access token, which stops working at once.
func RevokeToken(ctx context.Context, s *store.Store, by Identity, name string) error {
	if err := by.requireAdmin(ctx, s, actionRevokeToken, name); err != nil {
		return err
	}
	switch err := s.RevokeAccessToken(ctx, name, by.entry(actionRevokeToken, name, resultSuccess)); {
	case errors.Is(err, store.ErrNotFound):
		return ErrTokenNotFound
	case errors.Is(err, store.ErrLastAdmin):
		return ErrLastAdminToken
	default:
		return err
	}
}
