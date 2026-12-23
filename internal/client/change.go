package client

import (
	"context"
	"net/http"
	"net/url"

	"github.com/enzopita/nori/internal/api"
)

// Change asks a server to change something. Its requests have a key, so whoever loses
// the answer can ask what the request did, or repeat it without doing it twice. A
// request that changes something is always a method of Change, and only Join, which has
// no access token, is one of Client.
type Change struct {
	client      *Client
	key, intent string
}

// Change returns what makes one change, with a key that no other change of the access
// token has. The intent stands for what the person or the tool wanted. It is empty if
// nobody will ask about the key.
func (c *Client) Change(key, intent string) *Change { return &Change{c, key, intent} }

// Did returns what a request with the key did. It fails with the code
// request-key-not-found if it changed nothing, and with request-key-reused if it was
// made with another intent.
func (c *Change) Did(ctx context.Context) (api.UsedRequestKey, error) {
	if err := api.InvalidField("path.key", api.RequestKey(c.key).Check()); err != nil {
		return api.UsedRequestKey{}, err
	}
	var used api.UsedRequestKey
	err := c.client.call(ctx, http.MethodGet, api.RequestKeysPath+"/"+url.PathEscape(c.key), c.intentHeader(), nil, &used)
	if err != nil {
		return api.UsedRequestKey{}, err
	}
	return used, nil
}

// send makes the request of a change, and returns its answer or only an error.
func send[T any](ctx context.Context, c *Change, method, path string, body any) (T, error) {
	var answer T
	if err := c.send(ctx, method, path, body, &answer); err != nil {
		var nothing T
		return nothing, err
	}
	return answer, nil
}

func (c *Change) send(ctx context.Context, method, path string, body, answer any) error {
	headers := c.intentHeader()
	headers.Set(api.RequestKeyHeader, c.key)
	return c.client.call(ctx, method, path, headers, body, answer)
}

func (c *Change) intentHeader() http.Header {
	if c.intent == "" {
		return http.Header{}
	}
	return http.Header{api.RequestIntentHeader: {c.intent}}
}

// CreateToken creates an access token for the user of the client.
func (c *Change) CreateToken(ctx context.Context, token api.NewAccessToken) (api.CreatedAccessToken, error) {
	return send[api.CreatedAccessToken](ctx, c, http.MethodPost, api.AccessTokensPath, token)
}

// RevokeToken revokes an access token.
func (c *Change) RevokeToken(ctx context.Context, name string) error {
	if err := api.InvalidField("path.name", api.AccessTokenName(name).Check()); err != nil {
		return err
	}
	return c.send(ctx, http.MethodDelete, api.AccessTokensPath+"/"+url.PathEscape(name), nil, nil)
}

// CreateJoinToken creates a join token, with which one machine can join.
func (c *Change) CreateJoinToken(ctx context.Context) (api.CreatedJoinToken, error) {
	return send[api.CreatedJoinToken](ctx, c, http.MethodPost, api.JoinTokensPath, nil)
}

// AcceptMachine accepts the agent of a machine that the server refused. It fails
// with the code refusal-changed if the last refusal of the machine is not the one
// with this ID.
func (c *Change) AcceptMachine(ctx context.Context, name, refusal string) (api.AcceptedAgent, error) {
	if err := api.InvalidField("path.name", api.MachineName(name).Check()); err != nil {
		return api.AcceptedAgent{}, err
	}
	return send[api.AcceptedAgent](ctx, c, http.MethodPost, api.MachinesPath+"/"+url.PathEscape(name)+"/accept", api.Acceptance{Refusal: refusal})
}

// RemoveMachine removes a machine.
func (c *Change) RemoveMachine(ctx context.Context, name string) error {
	if err := api.InvalidField("path.name", api.MachineName(name).Check()); err != nil {
		return err
	}
	return c.send(ctx, http.MethodDelete, api.MachinesPath+"/"+url.PathEscape(name), nil, nil)
}

// CreateProject creates a project.
func (c *Change) CreateProject(ctx context.Context, name string) (api.Project, error) {
	return send[api.Project](ctx, c, http.MethodPost, api.ProjectsPath, api.NewProject{Name: api.ProjectName(name)})
}

// CreateApp starts the operation that creates an app in a project.
func (c *Change) CreateApp(ctx context.Context, project string, app api.NewApp) (api.Operation, error) {
	path, err := appsOf(project)
	if err != nil {
		return api.Operation{}, err
	}
	return send[api.Operation](ctx, c, http.MethodPost, path, app)
}

// CancelOperation cancels the operation with an ID.
func (c *Change) CancelOperation(ctx context.Context, id string) (api.Operation, error) {
	if err := api.InvalidField("path.operation", api.OperationID(id).Check()); err != nil {
		return api.Operation{}, err
	}
	return send[api.Operation](ctx, c, http.MethodPost, api.OperationsPath+"/"+url.PathEscape(id)+"/cancel", nil)
}
