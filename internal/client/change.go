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
	"github.com/enzopita/nori/internal/app"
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
	path, err := pathOf(requestKeyPath, []segment{api.RequestKey(c.key)})
	if err != nil {
		return api.UsedRequestKey{}, err
	}
	var used api.UsedRequestKey
	if err := c.client.call(ctx, http.MethodGet, path, c.intentHeader(), nil, &used); err != nil {
		return api.UsedRequestKey{}, err
	}
	return used, nil
}

// send makes the request of a change, and returns its answer or only an error.
func send[T any](ctx context.Context, c *Change, method string, body any, path string, in ...segment) (T, error) {
	var answer T
	if err := c.send(ctx, method, body, &answer, path, in...); err != nil {
		var nothing T
		return nothing, err
	}
	return answer, nil
}

func (c *Change) send(ctx context.Context, method string, body, answer any, path string, in ...segment) error {
	path, err := pathOf(path, in)
	if err != nil {
		return err
	}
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
	return send[api.CreatedAccessToken](ctx, c, http.MethodPost, token, api.AccessTokensPath)
}

// RevokeToken revokes an access token.
func (c *Change) RevokeToken(ctx context.Context, name string) error {
	return c.send(ctx, http.MethodDelete, nil, nil, accessTokenPath, api.AccessTokenName(name))
}

// CreateJoinToken creates a join token, with which one machine can join.
func (c *Change) CreateJoinToken(ctx context.Context) (api.CreatedJoinToken, error) {
	return send[api.CreatedJoinToken](ctx, c, http.MethodPost, nil, api.JoinTokensPath)
}

// AcceptMachine accepts the agent of a machine that the server refused. It fails
// with the code refusal-changed if the last refusal of the machine is not the one
// with this ID.
func (c *Change) AcceptMachine(ctx context.Context, name, refusal string) (api.AcceptedAgent, error) {
	return send[api.AcceptedAgent](ctx, c, http.MethodPost, api.Acceptance{Refusal: refusal}, machinePath+"/accept", api.MachineName(name))
}

// RemoveMachine removes a machine.
func (c *Change) RemoveMachine(ctx context.Context, name string) error {
	return c.send(ctx, http.MethodDelete, nil, nil, machinePath, api.MachineName(name))
}

// ForgetMachine forgets a machine with what projects have on it. It fails with the code
// revision-changed if that is not what was seen.
func (c *Change) ForgetMachine(ctx context.Context, name string, seen api.SeenContents) (api.ForgottenMachine, error) {
	return send[api.ForgottenMachine](ctx, c, http.MethodPost, api.Forgetting{Seen: seen}, machinePath+"/forget", api.MachineName(name))
}

// CreateProject creates a project.
func (c *Change) CreateProject(ctx context.Context, name string) (api.Project, error) {
	return send[api.Project](ctx, c, http.MethodPost, api.NewProject{Name: api.ProjectName(name)}, api.ProjectsPath)
}

// Import starts the operation that creates a project from a Compose file. It fails with
// the code plan-changed if that would not create what the plan with the mark showed.
func (c *Change) Import(ctx context.Context, wanted api.NewImport) (api.Operation, error) {
	return send[api.Operation](ctx, c, http.MethodPost, wanted, api.ImportsPath)
}

// RemoveProject starts the operation that removes a project with all that it has. It
// fails with the code revision-changed if the project does not have what was seen.
func (c *Change) RemoveProject(ctx context.Context, name string, seen api.SeenContents, deleteVolumes bool) (api.Operation, error) {
	query := url.Values{"seen": {string(seen)}, "delete_volumes": {strconv.FormatBool(deleteVolumes)}}
	return send[api.Operation](ctx, c, http.MethodDelete, nil, projectPath+"?"+query.Encode(), api.ProjectName(name))
}

// CreateApp starts the operation that creates an app in a project.
func (c *Change) CreateApp(ctx context.Context, project string, created api.NewApp) (api.Operation, error) {
	return send[api.Operation](ctx, c, http.MethodPost, created, appsPath, api.ProjectName(project))
}

// ChangeApp starts the operation that gives an app another document. It fails with the
// code revision-changed if the app is not at the revision that the change starts from.
func (c *Change) ChangeApp(ctx context.Context, project, name string, change api.ChangedApp) (api.Operation, error) {
	return send[api.Operation](ctx, c, http.MethodPut, change, appPath, api.ProjectName(project), api.AppName(name))
}

// GoBack starts the operation that gives an app again what an older revision had. It
// fails with the code revision-changed as ChangeApp does.
func (c *Change) GoBack(ctx context.Context, project, name string, to api.BackToRevision) (api.Operation, error) {
	return send[api.Operation](ctx, c, http.MethodPost, to, appPath+"/go-back", api.ProjectName(project), api.AppName(name))
}

// UpdateImage starts the operation that gives an app the newest version of its image. It
// fails with the code revision-changed as ChangeApp does.
func (c *Change) UpdateImage(ctx context.Context, project, name string, from api.SeenApp) (api.Operation, error) {
	return send[api.Operation](ctx, c, http.MethodPost, from, appPath+"/update-image", api.ProjectName(project), api.AppName(name))
}

// StartOnApp starts the operation of an action that needs to know nothing of an app but its
// name, such as start.
func (c *Change) StartOnApp(ctx context.Context, project, name string, action app.Action) (api.Operation, error) {
	return send[api.Operation](ctx, c, http.MethodPost, nil, appPath+"/"+string(action), api.ProjectName(project), api.AppName(name))
}

// RemoveApp starts the operation that removes an app. It fails with the code
// revision-changed if the app with the name is not at the revision that was confirmed.
func (c *Change) RemoveApp(ctx context.Context, project, name string, confirmed api.SeenApp) (api.Operation, error) {
	query := url.Values{"id": {string(confirmed.ID)}, "revision": {strconv.FormatInt(confirmed.Revision, 10)}}
	return send[api.Operation](ctx, c, http.MethodDelete, nil, appPath+"?"+query.Encode(), api.ProjectName(project), api.AppName(name))
}

// DeleteVolume starts the operation that deletes a volume with its data. It fails with
// the code revision-changed if the volume with the name is not the one with this ID.
func (c *Change) DeleteVolume(ctx context.Context, project, name, id string) (api.Operation, error) {
	return send[api.Operation](ctx, c, http.MethodDelete, nil, volumePath+"?"+url.Values{"id": {id}}.Encode(), api.ProjectName(project), api.VolumeName(name))
}

// CancelOperation cancels the operation with an ID.
func (c *Change) CancelOperation(ctx context.Context, id string) (api.Operation, error) {
	return send[api.Operation](ctx, c, http.MethodPost, nil, operationPath+"/cancel", api.OperationID(id))
}

// AddRegistryCredential gives a project the credential of a registry.
func (c *Change) AddRegistryCredential(ctx context.Context, project string, credential api.NewRegistryCredential) (api.RegistryCredential, error) {
	return send[api.RegistryCredential](ctx, c, http.MethodPost, credential, registryCredentialsPath, api.ProjectName(project))
}

// ReplaceRegistryCredential replaces the credential of a project for a registry.
func (c *Change) ReplaceRegistryCredential(ctx context.Context, project, registry string, replacement api.RegistryCredentialReplacement) (api.RegistryCredential, error) {
	return send[api.RegistryCredential](ctx, c, http.MethodPut, replacement, registryCredentialPath, api.ProjectName(project), api.RegistryName(registry))
}

// RemoveRegistryCredential deletes the credential of a project for a registry.
func (c *Change) RemoveRegistryCredential(ctx context.Context, project, registry string) error {
	return c.send(ctx, http.MethodDelete, nil, nil, registryCredentialPath, api.ProjectName(project), api.RegistryName(registry))
}

// CreateSecret stores a new secret of a project.
func (c *Change) CreateSecret(ctx context.Context, project string, secret api.NewSecret) (api.CreatedSecret, error) {
	return send[api.CreatedSecret](ctx, c, http.MethodPost, secret, secretsPath, api.ProjectName(project))
}

// ReplaceSecret starts the operation that gives a secret another value in every app that
// uses it. It fails with the code revision-changed if other apps than the ones that were
// seen use the secret, or if someone replaced it since.
func (c *Change) ReplaceSecret(ctx context.Context, project string, name api.SecretName, replacement api.SecretReplacement) (api.StartedReplacement, error) {
	return send[api.StartedReplacement](ctx, c, http.MethodPost, replacement, secretPath+"/replace", api.ProjectName(project), name)
}

// DeleteSecret deletes a secret of a project. It fails with the code revision-changed if
// the secret with the name is not the one with this ID, and with in-use if an app uses
// it.
func (c *Change) DeleteSecret(ctx context.Context, project string, name api.SecretName, id string) error {
	return c.send(ctx, http.MethodDelete, nil, nil, secretPath+"?"+url.Values{"id": {id}}.Encode(), api.ProjectName(project), name)
}
