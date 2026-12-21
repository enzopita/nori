package api

import (
	"context"
	"fmt"
	"net/http"
	"regexp"

	"github.com/danielgtaylor/huma/v2"

	"github.com/enzopita/nori/internal/access"
)

// Permission is what an access token allows.
type Permission string

// Schema lists the permissions.
func (Permission) Schema(huma.Registry) *huma.Schema {
	return &huma.Schema{Type: huma.TypeString, Enum: []any{
		string(access.PermissionRead), string(access.PermissionOperate), string(access.PermissionAdmin),
	}}
}

// AccessTokenName is the name of an access token. Wherever the API receives
// one, it accepts only names that are easy to type and safe to show in a
// terminal, because they end up in the audit log.
type AccessTokenName string

const (
	nameMaxLength   = 64
	namePattern     = "^[A-Za-z0-9][A-Za-z0-9._-]*$"
	nameDescription = "made of letters, digits, dots, hyphens and underscores, and to start with a letter or a digit"
)

var nameRegexp = regexp.MustCompile(namePattern)

// Schema describes the names that the API accepts.
func (AccessTokenName) Schema(huma.Registry) *huma.Schema {
	maxLength := nameMaxLength
	return &huma.Schema{
		Type:               huma.TypeString,
		MaxLength:          &maxLength,
		Pattern:            namePattern,
		PatternDescription: nameDescription,
	}
}

// Check returns why the API would refuse the name, if it would. A client
// checks a name before putting it in a path, where "." and ".." would change
// the path instead of reaching the API.
func (n AccessTokenName) Check() error {
	if len(n) > nameMaxLength || !nameRegexp.MatchString(string(n)) {
		return fmt.Errorf("%q cannot be the name of an access token: a name needs to be %s, with at most %d characters",
			string(n), nameDescription, nameMaxLength)
	}
	return nil
}

// AccessToken describes an access token, without the token itself.
type AccessToken struct {
	Name       AccessTokenName `json:"name" doc:"Name that tells the access token apart from the others"`
	User       string          `json:"user" doc:"Name of the user the access token acts for"`
	Permission Permission      `json:"permission" doc:"What the access token allows"`
}

func accessTokenOf(token access.Token) AccessToken {
	return AccessToken{Name: AccessTokenName(token.Name), User: token.User, Permission: Permission(token.Permission)}
}

// NewAccessToken is what a caller chooses when creating an access token.
type NewAccessToken struct {
	Name       AccessTokenName `json:"name" doc:"Name that tells the access token apart from the others"`
	Permission Permission      `json:"permission" doc:"What the access token allows"`
}

// CreatedAccessToken is a new access token, along with its only copy.
type CreatedAccessToken struct {
	AccessToken
	Secret string `json:"access_token" doc:"The access token itself. The server does not keep it, so it cannot be shown again"`
}

// AccessTokens lists access tokens.
type AccessTokens struct {
	AccessTokens []AccessToken `json:"access_tokens" doc:"Access tokens, by name"`
}

func registerAccessTokens(api huma.API, control *access.Control) {
	type listResponse struct{ Body AccessTokens }
	huma.Register(api, huma.Operation{
		OperationID: "list-access-tokens",
		Method:      http.MethodGet,
		Path:        AccessTokensPath,
		Summary:     "List the access tokens, without the tokens themselves",
		Errors:      []int{http.StatusForbidden},
	}, func(ctx context.Context, _ *struct{}) (*listResponse, error) {
		tokens, err := control.Tokens(ctx, identityFrom(ctx))
		if err != nil {
			return nil, apiError(err)
		}
		return &listResponse{Body: AccessTokens{AccessTokens: each(tokens, accessTokenOf)}}, nil
	})

	type createResponse struct{ Body CreatedAccessToken }
	huma.Register(api, huma.Operation{
		OperationID:   "create-access-token",
		Method:        http.MethodPost,
		Path:          AccessTokensPath,
		Summary:       "Create an access token",
		DefaultStatus: http.StatusCreated,
		Errors:        []int{http.StatusForbidden, http.StatusConflict},
	}, func(ctx context.Context, request *struct{ Body NewAccessToken }) (*createResponse, error) {
		token, secret, err := control.CreateToken(ctx, identityFrom(ctx), string(request.Body.Name), access.Permission(request.Body.Permission))
		if err != nil {
			return nil, apiError(err)
		}
		return &createResponse{Body: CreatedAccessToken{AccessToken: accessTokenOf(token), Secret: secret}}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "revoke-access-token",
		Method:      http.MethodDelete,
		Path:        AccessTokensPath + "/{name}",
		Summary:     "Revoke an access token, which stops working at once",
		Errors:      []int{http.StatusForbidden, http.StatusNotFound, http.StatusConflict},
	}, func(ctx context.Context, request *struct {
		Name AccessTokenName `path:"name" doc:"Name of the access token"`
	},
	) (*struct{}, error) {
		if err := control.RevokeToken(ctx, identityFrom(ctx), string(request.Name)); err != nil {
			return nil, apiError(err)
		}
		return nil, nil //nolint:nilnil // Huma answers that there is no content
	})
}
