package client

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/url"
	"strconv"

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
// token has. The intent is what the person or the tool wanted, in any form that is the
// same each time. It is empty if nobody will ask about the key. The server gets only what
// stands for it, which nobody can use to guess a password in it without the access token.
func (c *Client) Change(key string, intent []byte) *Change {
	if len(intent) == 0 {
		return &Change{c, key, ""}
	}
	mac := hmac.New(sha256.New, []byte(c.token))
	mac.Write(intent)
	return &Change{c, key, hex.EncodeToString(mac.Sum(nil))}
}

// For returns the same change, with the same key, of a person or a tool that now wants
// something else.
func (c *Change) For(intent []byte) *Change { return c.client.Change(c.key, intent) }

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

// ForgetMachine forgets a machine with what projects have on it. It fails with the code
// revision-changed if that is not what was seen.
func (c *Change) ForgetMachine(ctx context.Context, name string, seen api.SeenContents) (api.ForgottenMachine, error) {
	if err := api.InvalidField("path.name", api.MachineName(name).Check()); err != nil {
		return api.ForgottenMachine{}, err
	}
	return send[api.ForgottenMachine](ctx, c, http.MethodPost, api.MachinesPath+"/"+url.PathEscape(name)+"/forget", api.Forgetting{Seen: seen})
}

// CreateProject creates a project.
func (c *Change) CreateProject(ctx context.Context, name string) (api.Project, error) {
	return send[api.Project](ctx, c, http.MethodPost, api.ProjectsPath, api.NewProject{Name: api.ProjectName(name)})
}

// Import starts the operation that creates a project from a Compose file. It fails with
// the code plan-changed if that would not create what the plan with the mark showed.
func (c *Change) Import(ctx context.Context, wanted api.NewImport) (api.Operation, error) {
	return send[api.Operation](ctx, c, http.MethodPost, api.ImportsPath, wanted)
}

// RemoveProject starts the operation that removes a project with all that it has. It
// fails with the code revision-changed if the project does not have what was seen.
func (c *Change) RemoveProject(ctx context.Context, name string, seen api.SeenContents, deleteVolumes bool) (api.Operation, error) {
	if err := api.InvalidField("path.project", api.ProjectName(name).Check()); err != nil {
		return api.Operation{}, err
	}
	query := url.Values{"seen": {string(seen)}, "delete_volumes": {strconv.FormatBool(deleteVolumes)}}
	return send[api.Operation](ctx, c, http.MethodDelete, api.ProjectsPath+"/"+url.PathEscape(name)+"?"+query.Encode(), nil)
}

// CreateApp starts the operation that creates an app in a project.
func (c *Change) CreateApp(ctx context.Context, project string, app api.NewApp) (api.Operation, error) {
	path, err := appsOf(project)
	if err != nil {
		return api.Operation{}, err
	}
	return send[api.Operation](ctx, c, http.MethodPost, path, app)
}

// ChangeApp starts the operation that gives an app another document. It fails with the
// code revision-changed if the app is not at the revision that the change starts from.
func (c *Change) ChangeApp(ctx context.Context, project, name string, change api.ChangedApp) (api.Operation, error) {
	path, err := pathOfApp(project, name)
	if err != nil {
		return api.Operation{}, err
	}
	return send[api.Operation](ctx, c, http.MethodPut, path, change)
}

// GoBack starts the operation that gives an app again what an older revision had. It
// fails with the code revision-changed as ChangeApp does.
func (c *Change) GoBack(ctx context.Context, project, name string, to api.BackToRevision) (api.Operation, error) {
	path, err := pathOfApp(project, name)
	if err != nil {
		return api.Operation{}, err
	}
	return send[api.Operation](ctx, c, http.MethodPost, path+"/go-back", to)
}

// UpdateImage starts the operation that gives an app the newest version of its image. It
// fails with the code revision-changed as ChangeApp does.
func (c *Change) UpdateImage(ctx context.Context, project, name string, from api.SeenApp) (api.Operation, error) {
	path, err := pathOfApp(project, name)
	if err != nil {
		return api.Operation{}, err
	}
	return send[api.Operation](ctx, c, http.MethodPost, path+"/update-image", from)
}

// StartApp starts the operation that starts an app.
func (c *Change) StartApp(ctx context.Context, project, name string) (api.Operation, error) {
	return c.changeApp(ctx, project, name, "start")
}

// StopApp starts the operation that stops an app.
func (c *Change) StopApp(ctx context.Context, project, name string) (api.Operation, error) {
	return c.changeApp(ctx, project, name, "stop")
}

// RestartApp starts the operation that stops an app and starts it again.
func (c *Change) RestartApp(ctx context.Context, project, name string) (api.Operation, error) {
	return c.changeApp(ctx, project, name, "restart")
}

// RunApp starts the operation that runs a job once.
func (c *Change) RunApp(ctx context.Context, project, name string) (api.Operation, error) {
	return c.changeApp(ctx, project, name, "run")
}

// ApplyApp starts the operation that makes an app as Nori recorded it again.
func (c *Change) ApplyApp(ctx context.Context, project, name string) (api.Operation, error) {
	return c.changeApp(ctx, project, name, "apply")
}

func (c *Change) changeApp(ctx context.Context, project, name, action string) (api.Operation, error) {
	path, err := pathOfApp(project, name)
	if err != nil {
		return api.Operation{}, err
	}
	return send[api.Operation](ctx, c, http.MethodPost, path+"/"+action, nil)
}

// RemoveApp starts the operation that removes an app. It fails with the code
// revision-changed if the app with the name is not at the revision that was confirmed.
func (c *Change) RemoveApp(ctx context.Context, project, name string, confirmed api.SeenApp) (api.Operation, error) {
	path, err := pathOfApp(project, name)
	if err != nil {
		return api.Operation{}, err
	}
	query := url.Values{"id": {string(confirmed.ID)}, "revision": {strconv.FormatInt(confirmed.Revision, 10)}}
	return send[api.Operation](ctx, c, http.MethodDelete, path+"?"+query.Encode(), nil)
}

// DeleteVolume starts the operation that deletes a volume with its data. It fails with
// the code revision-changed if the volume with the name is not the one with this ID.
func (c *Change) DeleteVolume(ctx context.Context, project, name, id string) (api.Operation, error) {
	path, err := pathOfVolume(project, name)
	if err != nil {
		return api.Operation{}, err
	}
	return send[api.Operation](ctx, c, http.MethodDelete, path+"?"+url.Values{"id": {id}}.Encode(), nil)
}

// CancelOperation cancels the operation with an ID.
func (c *Change) CancelOperation(ctx context.Context, id string) (api.Operation, error) {
	if err := api.InvalidField("path.operation", api.OperationID(id).Check()); err != nil {
		return api.Operation{}, err
	}
	return send[api.Operation](ctx, c, http.MethodPost, api.OperationsPath+"/"+url.PathEscape(id)+"/cancel", nil)
}

// AddRegistryCredential gives a project the credential of a registry.
func (c *Change) AddRegistryCredential(ctx context.Context, project string, credential api.NewRegistryCredential) (api.RegistryCredential, error) {
	path, err := registryCredentialsOf(project)
	if err != nil {
		return api.RegistryCredential{}, err
	}
	return send[api.RegistryCredential](ctx, c, http.MethodPost, path, credential)
}

// ReplaceRegistryCredential replaces the credential of a project for a registry.
func (c *Change) ReplaceRegistryCredential(ctx context.Context, project, registry string, replacement api.RegistryCredentialReplacement) (api.RegistryCredential, error) {
	path, err := registryCredentialOf(project, registry)
	if err != nil {
		return api.RegistryCredential{}, err
	}
	return send[api.RegistryCredential](ctx, c, http.MethodPut, path, replacement)
}

// RemoveRegistryCredential deletes the credential of a project for a registry.
func (c *Change) RemoveRegistryCredential(ctx context.Context, project, registry string) error {
	path, err := registryCredentialOf(project, registry)
	if err != nil {
		return err
	}
	return c.send(ctx, http.MethodDelete, path, nil, nil)
}

// CreateSecret stores a new secret of a project.
func (c *Change) CreateSecret(ctx context.Context, project string, secret api.NewSecret) (api.CreatedSecret, error) {
	path, err := secretsOf(project)
	if err != nil {
		return api.CreatedSecret{}, err
	}
	return send[api.CreatedSecret](ctx, c, http.MethodPost, path, secret)
}

// ReplaceSecret starts the operation that gives a secret another value in every app that
// uses it. It fails with the code revision-changed if other apps than the ones that were
// seen use the secret, or if someone replaced it since.
func (c *Change) ReplaceSecret(ctx context.Context, project string, name api.SecretName, replacement api.SecretReplacement) (api.StartedReplacement, error) {
	path, err := pathOfSecret(project, name)
	if err != nil {
		return api.StartedReplacement{}, err
	}
	return send[api.StartedReplacement](ctx, c, http.MethodPost, path+"/replace", replacement)
}

// DeleteSecret deletes a secret of a project. It fails with the code revision-changed if
// the secret with the name is not the one with this ID, and with in-use if an app uses
// it.
func (c *Change) DeleteSecret(ctx context.Context, project string, name api.SecretName, id string) error {
	path, err := pathOfSecret(project, name)
	if err != nil {
		return err
	}
	return c.send(ctx, http.MethodDelete, path+"?"+url.Values{"id": {id}}.Encode(), nil, nil)
}
