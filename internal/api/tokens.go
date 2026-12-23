package api

import (
	"context"
	"net/http"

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

// Schema describes the names that the API accepts.
func (AccessTokenName) Schema(huma.Registry) *huma.Schema { return accessTokenNameRule.schema() }

// Check returns why the API would refuse the name, if it would. A client
// checks a name before putting it in a path, where "." and ".." would change
// the path instead of reaching the API.
func (n AccessTokenName) Check() error { return accessTokenNameRule.check(string(n)) }

// AccessToken describes an access token, without the token itself.
type AccessToken struct {
	ID         int64           `json:"id" doc:"Number that no other access token ever has, not even one that gets the name of this one once it is revoked"`
	Name       AccessTokenName `json:"name" doc:"Name that tells the access token apart from the others"`
	User       string          `json:"user" doc:"Name of the user the access token acts for"`
	Permission Permission      `json:"permission" doc:"What the access token allows, over what its scope covers"`
	Scope      Scope           `json:"scope" doc:"What the access token covers"`
}

func accessTokenOf(token access.Token) AccessToken {
	return AccessToken{
		ID: token.ID, Name: AccessTokenName(token.Name), User: token.User,
		Permission: Permission(token.Permission), Scope: scopeOf(token.Scope),
	}
}

// NewAccessToken is what a caller chooses when creating an access token.
type NewAccessToken struct {
	Name       AccessTokenName `json:"name" doc:"Name that tells the access token apart from the others"`
	Permission Permission      `json:"permission" doc:"What the access token allows, over what its scope covers"`
	Scope      NewScope        `json:"scope" doc:"What the access token covers"`
}

// CreatedAccessToken is a new access token, along with its only copy. A request that
// repeats the one that created it does not get the copy.
type CreatedAccessToken struct {
	AccessToken
	Secret string `json:"access_token,omitempty" doc:"The access token itself. The server does not keep it, so only the first answer to a request has it. If it was lost, revoke the access token and create another"`
}

// AccessTokens lists access tokens.
type AccessTokens struct {
	AccessTokens []AccessToken `json:"access_tokens" doc:"Access tokens, by name"`
}

func (r routes) registerAccessTokens() {
	type listResponse struct{ Body AccessTokens }
	register(r.api, huma.Operation{
		OperationID: "list-access-tokens",
		Method:      http.MethodGet,
		Path:        AccessTokensPath,
		Summary:     "List the access tokens, without the tokens themselves",
	}, []failure{permissionDenied}, func(ctx context.Context, _ *struct{}) (*listResponse, error) {
		tokens, err := r.control.Tokens(ctx, identityFrom(ctx))
		if err != nil {
			return nil, err
		}
		return &listResponse{Body: AccessTokens{AccessTokens: each(tokens, accessTokenOf)}}, nil
	})

	created := func(token access.NewToken) CreatedAccessToken {
		return CreatedAccessToken{AccessToken: accessTokenOf(token.Token), Secret: token.Secret}
	}
	registerChange(r, huma.Operation{
		OperationID:   "create-access-token",
		Method:        http.MethodPost,
		Path:          AccessTokensPath,
		Summary:       "Create an access token",
		DefaultStatus: http.StatusCreated,
	}, []failure{permissionDenied, projectNotFound, accessTokenNameTaken}, created, func(ctx context.Context, by access.Identity, request *struct{ Body NewAccessToken }) (access.NewToken, error) {
		if err := request.Body.Scope.check(); err != nil {
			return access.NewToken{}, err
		}
		return r.control.CreateToken(ctx, by, string(request.Body.Name), access.Grant{
			Permission:   access.Permission(request.Body.Permission),
			Installation: request.Body.Scope.Kind == ScopeInstallation,
			Projects:     each(request.Body.Scope.Projects, func(name ProjectName) string { return string(name) }),
		})
	})

	registerChangeWithoutAnswer(r, huma.Operation{
		OperationID: "revoke-access-token",
		Method:      http.MethodDelete,
		Path:        AccessTokensPath + "/{name}",
		Summary:     "Revoke an access token, which stops working at once",
	}, []failure{permissionDenied, accessTokenNotFound, lastAdminToken}, func(ctx context.Context, by access.Identity, request *struct {
		Name AccessTokenName `path:"name" doc:"Name of the access token"`
	},
	) error {
		return r.control.RevokeToken(ctx, by, string(request.Name))
	})
}
