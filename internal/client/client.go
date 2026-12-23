// Package client talks to the API of a server.
package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/enzopita/nori/internal/api"
	"github.com/enzopita/nori/internal/trust"
)

var (
	// ErrUnreachable means that the server could not be reached or trusted, or that
	// the connection ended before the answer to a question. Nothing changed.
	ErrUnreachable = errors.New("cannot use the server")
	// ErrAnswerLost means that the connection ended after a change was sent, and
	// before its answer. The server may have made the change.
	ErrAnswerLost = errors.New("the answer was lost")
	// ErrUnexpectedAnswer means that the server answered something that is not of
	// this version of its API.
	ErrUnexpectedAnswer = errors.New("the server gave an answer that nori does not know")
)

// Client calls one server with one access token, or with the join token of a
// machine that joins.
type Client struct {
	address, token string
	http           http.Client
}

// connectTimeout is how long a server has to prove who it is.
const connectTimeout = 5 * time.Second

// New returns a client for the server at address, as host:port.
// The client sends nothing to any server but the one that created the token.
func New(address, token string) (*Client, error) {
	if err := CheckAddress(address); err != nil {
		return nil, err
	}
	server, err := trust.ParseCredential(token)
	if err != nil {
		return nil, err
	}
	return &Client{address: address, token: token, http: http.Client{
		Timeout: 30 * time.Second, // as long as the server gives to an answer
		// A redirect would send the token wherever the answer says,
		// which no fingerprint protects. The answer is taken as it is instead.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{
			DialTLSContext: func(ctx context.Context, _, address string) (net.Conn, error) {
				ctx, cancel := context.WithTimeout(ctx, connectTimeout)
				defer cancel()
				return trust.Dial(ctx, address, server)
			},
		},
	}}, nil
}

// hostNamePattern takes the names that a resolver takes: parts with letters,
// digits, - and _ between dots, and a dot to end the name where it is whole. A
// part has at most 63 characters, so a token is not a name, and no error shows one
// that was given as the address.
var hostNamePattern = regexp.MustCompile(`^` + hostNamePart + `(\.` + hostNamePart + `)*\.?$`)

// endsInNumber takes an IP address with a mistake in it, such as 10.0.0.300. No
// name ends like that, because no domain at the top is a number.
var endsInNumber = regexp.MustCompile(`(^|\.)[0-9]+\.?$`)

const hostNamePart = `[A-Za-z0-9_]([A-Za-z0-9_-]{0,61}[A-Za-z0-9_])?`

// CheckAddress returns why New would refuse an address, if it would. With it, a
// command can refuse the address before it asks for a token.
func CheckAddress(address string) error {
	if !isAddress(address) {
		return errors.New("this is not the address of a server: it needs a host name or an IP address, and a port")
	}
	return nil
}

// isAddress reports whether address is only a host and a port. The address
// starts every URL that the client calls, so a path or a query in it would send
// the requests somewhere else on the server.
func isAddress(address string) bool {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return false
	}
	// A URL takes brackets around an IPv6 address, and around nothing else.
	if net.JoinHostPort(host, port) != address {
		return false
	}
	if number, err := strconv.ParseUint(port, 10, 16); err != nil || number == 0 {
		return false
	}
	return IsHost(host)
}

// IsHost reports whether a text is a host name or an IP address that a client
// can use.
func IsHost(text string) bool {
	if ip, err := netip.ParseAddr(text); err == nil {
		return ip.Zone() == "" // a zone can be any text, and a URL would need it escaped
	}
	return hostNamePattern.MatchString(text) && !endsInNumber.MatchString(text)
}

// Address returns the address of the server, as host:port.
func (c *Client) Address() string { return c.address }

// WhoAmI returns who the server says is behind the access token.
func (c *Client) WhoAmI(ctx context.Context) (api.Identity, error) {
	return fetch[api.Identity](ctx, c, http.MethodGet, api.WhoAmIPath, nil)
}

// CreateToken creates an access token for the user of this client.
func (c *Client) CreateToken(ctx context.Context, token api.NewAccessToken) (api.CreatedAccessToken, error) {
	return fetch[api.CreatedAccessToken](ctx, c, http.MethodPost, api.AccessTokensPath, token)
}

// Tokens lists the access tokens.
func (c *Client) Tokens(ctx context.Context) (api.AccessTokens, error) {
	return fetch[api.AccessTokens](ctx, c, http.MethodGet, api.AccessTokensPath, nil)
}

// RevokeToken revokes an access token.
func (c *Client) RevokeToken(ctx context.Context, name string) error {
	if err := api.InvalidField("path.name", api.AccessTokenName(name).Check()); err != nil {
		return err
	}
	return c.call(ctx, http.MethodDelete, api.AccessTokensPath+"/"+url.PathEscape(name), nil, nil)
}

// CertificateAuthority returns what another tool needs to verify the server.
func (c *Client) CertificateAuthority(ctx context.Context) (api.CertificateAuthority, error) {
	return fetch[api.CertificateAuthority](ctx, c, http.MethodGet, api.CertificateAuthorityPath, nil)
}

// AuditLog returns the newest entries of the audit log. It asks the server for as
// many parts as it needs.
func (c *Client) AuditLog(ctx context.Context, limit int) (api.AuditLog, error) {
	var parts [][]api.AuditEntry // newest first
	query := url.Values{}
	for {
		query.Set("limit", strconv.Itoa(min(limit, api.AuditLogMaxEntries)))
		part, err := fetch[api.AuditLog](ctx, c, http.MethodGet, api.AuditLogPath+"?"+query.Encode(), nil)
		if err != nil {
			return api.AuditLog{}, err
		}
		parts = append(parts, part.Entries)
		limit -= len(part.Entries)
		if limit <= 0 || part.Older == 0 {
			slices.Reverse(parts)
			return api.AuditLog{Entries: slices.Concat(parts...), Older: part.Older}, nil
		}
		query.Set("before", strconv.FormatInt(part.Older, 10))
	}
}

// Machines lists the machines.
func (c *Client) Machines(ctx context.Context) (api.Machines, error) {
	return fetch[api.Machines](ctx, c, http.MethodGet, api.MachinesPath, nil)
}

// AcceptMachine accepts the agent of a machine that the server refused. It fails
// with the code refusal-changed if the last refusal of the machine is not the one
// with this ID.
func (c *Client) AcceptMachine(ctx context.Context, name, refusal string) error {
	if err := api.InvalidField("path.name", api.MachineName(name).Check()); err != nil {
		return err
	}
	return c.call(ctx, http.MethodPost, api.MachinesPath+"/"+url.PathEscape(name)+"/accept", api.Acceptance{Refusal: refusal}, nil)
}

// RemoveMachine removes a machine.
func (c *Client) RemoveMachine(ctx context.Context, name string) error {
	if err := api.InvalidField("path.name", api.MachineName(name).Check()); err != nil {
		return err
	}
	return c.call(ctx, http.MethodDelete, api.MachinesPath+"/"+url.PathEscape(name), nil, nil)
}

// CreateProject creates a project.
func (c *Client) CreateProject(ctx context.Context, name string) (api.Project, error) {
	return fetch[api.Project](ctx, c, http.MethodPost, api.ProjectsPath, api.NewProject{Name: api.ProjectName(name)})
}

// Project returns the project with a name.
func (c *Client) Project(ctx context.Context, name string) (api.Project, error) {
	if err := api.InvalidField("path.project", api.ProjectName(name).Check()); err != nil {
		return api.Project{}, err
	}
	return fetch[api.Project](ctx, c, http.MethodGet, api.ProjectsPath+"/"+url.PathEscape(name), nil)
}

// Projects lists the projects that the access token covers.
func (c *Client) Projects(ctx context.Context) (api.Projects, error) {
	return fetch[api.Projects](ctx, c, http.MethodGet, api.ProjectsPath, nil)
}

// Apps lists the apps of every project that the access token covers.
func (c *Client) Apps(ctx context.Context) (api.Apps, error) {
	return fetch[api.Apps](ctx, c, http.MethodGet, api.AppsPath, nil)
}

// App returns the app with a name of a project.
func (c *Client) App(ctx context.Context, project, name string) (api.App, error) {
	path, err := pathOfApp(project, name)
	if err != nil {
		return api.App{}, err
	}
	return fetch[api.App](ctx, c, http.MethodGet, path, nil)
}

// Logs returns the newest lines that the app with a name of a project wrote, among
// those that the query allows. It asks the server for as many parts as it needs.
func (c *Client) Logs(ctx context.Context, project, name string, query LogQuery) (api.Logs, error) {
	path, err := pathOfApp(project, name)
	if err != nil {
		return api.Logs{}, err
	}
	parameters := query.parameters()
	left := query.Lines
	var parts [][]api.LogLine // newest first
	var newest api.LogPosition
	for {
		parameters.Set("lines", strconv.Itoa(min(left, api.LogMaxLines)))
		part, err := fetch[api.Logs](ctx, c, http.MethodGet, path+"/logs?"+parameters.Encode(), nil)
		if err != nil {
			return api.Logs{}, err
		}
		if len(parts) == 0 {
			newest = part.Newest
		}
		parts = append(parts, part.Lines)
		left -= len(part.Lines)
		if left <= 0 || part.Older == "" {
			slices.Reverse(parts)
			return api.Logs{Lines: slices.Concat(parts...), Older: part.Older, Newest: newest}, nil
		}
		parameters.Set("before", string(part.Older))
	}
}

// LogQuery says which lines of the log of an app to read.
type LogQuery struct {
	Lines int       // at least 1
	Since time.Time // none that is older, unless this is zero
	LogSource
}

// LogSource says which part of the log of an app to read. The zero value is for all of
// it.
type LogSource struct {
	Revision  int64  // only what the app wrote with this revision, unless it is 0
	Operation string // only what it wrote with the configuration of this operation, unless it is empty
}

func (s LogSource) parameters() url.Values {
	parameters := url.Values{}
	if s.Revision != 0 {
		parameters.Set("revision", strconv.FormatInt(s.Revision, 10))
	}
	if s.Operation != "" {
		parameters.Set("operation", s.Operation)
	}
	return parameters
}

func (q LogQuery) parameters() url.Values {
	parameters := q.LogSource.parameters()
	if !q.Since.IsZero() {
		parameters.Set("since", q.Since.UTC().Format(time.RFC3339Nano))
	}
	return parameters
}

// CreateApp starts the operation that creates an app in a project.
func (c *Client) CreateApp(ctx context.Context, project string, app api.NewApp) (api.Operation, error) {
	path, err := appsOf(project)
	if err != nil {
		return api.Operation{}, err
	}
	return fetch[api.Operation](ctx, c, http.MethodPost, path, app)
}

// ChangeApp starts the operation that gives an app another document. It fails with the
// code revision-changed if the app is not at the revision that the change starts from.
func (c *Client) ChangeApp(ctx context.Context, project, name string, change api.ChangedApp) (api.Operation, error) {
	path, err := pathOfApp(project, name)
	if err != nil {
		return api.Operation{}, err
	}
	return fetch[api.Operation](ctx, c, http.MethodPut, path, change)
}

// StartApp starts the operation that starts an app.
func (c *Client) StartApp(ctx context.Context, project, name string) (api.Operation, error) {
	return c.changeApp(ctx, project, name, "start")
}

// StopApp starts the operation that stops an app.
func (c *Client) StopApp(ctx context.Context, project, name string) (api.Operation, error) {
	return c.changeApp(ctx, project, name, "stop")
}

// RestartApp starts the operation that stops an app and starts it again.
func (c *Client) RestartApp(ctx context.Context, project, name string) (api.Operation, error) {
	return c.changeApp(ctx, project, name, "restart")
}

// RemoveApp starts the operation that removes an app. It fails with the code
// revision-changed if the app with the name is not at the revision that was confirmed.
func (c *Client) RemoveApp(ctx context.Context, project, name string, confirmed api.SeenApp) (api.Operation, error) {
	path, err := pathOfApp(project, name)
	if err != nil {
		return api.Operation{}, err
	}
	query := url.Values{"id": {string(confirmed.ID)}, "revision": {strconv.FormatInt(confirmed.Revision, 10)}}
	return fetch[api.Operation](ctx, c, http.MethodDelete, path+"?"+query.Encode(), nil)
}

func (c *Client) changeApp(ctx context.Context, project, name, action string) (api.Operation, error) {
	path, err := pathOfApp(project, name)
	if err != nil {
		return api.Operation{}, err
	}
	return fetch[api.Operation](ctx, c, http.MethodPost, path+"/"+action, nil)
}

// pathOfApp returns the path of an app of a project.
func pathOfApp(project, name string) (string, error) {
	path, err := appsOf(project)
	if err != nil {
		return "", err
	}
	if err := api.InvalidField("path.app", api.AppName(name).Check()); err != nil {
		return "", err
	}
	return path + "/" + url.PathEscape(name), nil
}

// RegistryCredentials lists the registry credentials of a project.
func (c *Client) RegistryCredentials(ctx context.Context, project string) (api.RegistryCredentials, error) {
	path, err := registryCredentialsOf(project)
	if err != nil {
		return api.RegistryCredentials{}, err
	}
	return fetch[api.RegistryCredentials](ctx, c, http.MethodGet, path, nil)
}

// AddRegistryCredential gives a project the credential of a registry.
func (c *Client) AddRegistryCredential(ctx context.Context, project string, credential api.NewRegistryCredential) (api.RegistryCredential, error) {
	path, err := registryCredentialsOf(project)
	if err != nil {
		return api.RegistryCredential{}, err
	}
	return fetch[api.RegistryCredential](ctx, c, http.MethodPost, path, credential)
}

// ReplaceRegistryCredential replaces the credential of a project for a registry.
func (c *Client) ReplaceRegistryCredential(ctx context.Context, project, registry string, replacement api.RegistryCredentialReplacement) (api.RegistryCredential, error) {
	path, err := registryCredentialOf(project, registry)
	if err != nil {
		return api.RegistryCredential{}, err
	}
	return fetch[api.RegistryCredential](ctx, c, http.MethodPut, path, replacement)
}

// RemoveRegistryCredential deletes the credential of a project for a registry.
func (c *Client) RemoveRegistryCredential(ctx context.Context, project, registry string) error {
	path, err := registryCredentialOf(project, registry)
	if err != nil {
		return err
	}
	return c.call(ctx, http.MethodDelete, path, nil, nil)
}

// registryCredentialOf returns the path of the credential of a project for a registry.
func registryCredentialOf(project, registry string) (string, error) {
	path, err := registryCredentialsOf(project)
	if err != nil {
		return "", err
	}
	if err := api.InvalidField("path.registry", api.RegistryName(registry).Check()); err != nil {
		return "", err
	}
	return path + "/" + url.PathEscape(registry), nil
}

// registryCredentialsOf returns the path of the registry credentials of a project.
func registryCredentialsOf(project string) (string, error) {
	if err := api.InvalidField("path.project", api.ProjectName(project).Check()); err != nil {
		return "", err
	}
	return api.ProjectsPath + "/" + url.PathEscape(project) + "/registry-credentials", nil
}

// Secrets lists the secrets of a project, without their values.
func (c *Client) Secrets(ctx context.Context, project string) (api.Secrets, error) {
	path, err := secretsOf(project)
	if err != nil {
		return api.Secrets{}, err
	}
	return fetch[api.Secrets](ctx, c, http.MethodGet, path, nil)
}

// CreateSecret stores a new secret of a project.
func (c *Client) CreateSecret(ctx context.Context, project string, secret api.NewSecret) (api.CreatedSecret, error) {
	path, err := secretsOf(project)
	if err != nil {
		return api.CreatedSecret{}, err
	}
	return fetch[api.CreatedSecret](ctx, c, http.MethodPost, path, secret)
}

// Secret returns the secret with a name of a project, without its value.
func (c *Client) Secret(ctx context.Context, project string, name api.SecretName) (api.Secret, error) {
	path, err := pathOfSecret(project, name)
	if err != nil {
		return api.Secret{}, err
	}
	return fetch[api.Secret](ctx, c, http.MethodGet, path, nil)
}

// DeleteSecret deletes a secret of a project. It fails with the code revision-changed if
// the secret with the name is not the one with this ID, and with in-use if an app uses
// it.
func (c *Client) DeleteSecret(ctx context.Context, project string, name api.SecretName, id string) error {
	path, err := pathOfSecret(project, name)
	if err != nil {
		return err
	}
	return c.call(ctx, http.MethodDelete, path+"?"+url.Values{"id": {id}}.Encode(), nil, nil)
}

// pathOfSecret returns the path of a secret of a project.
func pathOfSecret(project string, name api.SecretName) (string, error) {
	path, err := secretsOf(project)
	if err != nil {
		return "", err
	}
	if err := api.InvalidField("path.secret", name.Check()); err != nil {
		return "", err
	}
	return path + "/" + url.PathEscape(string(name)), nil
}

// secretsOf returns the path of the secrets of a project.
func secretsOf(project string) (string, error) {
	if err := api.InvalidField("path.project", api.ProjectName(project).Check()); err != nil {
		return "", err
	}
	return api.ProjectsPath + "/" + url.PathEscape(project) + "/secrets", nil
}

// appsOf returns the path of the apps of a project.
func appsOf(project string) (string, error) {
	if err := api.InvalidField("path.project", api.ProjectName(project).Check()); err != nil {
		return "", err
	}
	return api.ProjectsPath + "/" + url.PathEscape(project) + "/apps", nil
}

// Volumes lists the volumes of every project that the access token covers.
func (c *Client) Volumes(ctx context.Context) (api.Volumes, error) {
	return fetch[api.Volumes](ctx, c, http.MethodGet, api.VolumesPath, nil)
}

// Volume returns the volume with a name of a project.
func (c *Client) Volume(ctx context.Context, project, name string) (api.Volume, error) {
	path, err := pathOfVolume(project, name)
	if err != nil {
		return api.Volume{}, err
	}
	return fetch[api.Volume](ctx, c, http.MethodGet, path, nil)
}

// DeleteVolume starts the operation that deletes a volume with its data. It fails with
// the code revision-changed if the volume with the name is not the one with this ID.
func (c *Client) DeleteVolume(ctx context.Context, project, name, id string) (api.Operation, error) {
	path, err := pathOfVolume(project, name)
	if err != nil {
		return api.Operation{}, err
	}
	return fetch[api.Operation](ctx, c, http.MethodDelete, path+"?"+url.Values{"id": {id}}.Encode(), nil)
}

func pathOfVolume(project, name string) (string, error) {
	if err := api.InvalidField("path.project", api.ProjectName(project).Check()); err != nil {
		return "", err
	}
	if err := api.InvalidField("path.volume", api.VolumeName(name).Check()); err != nil {
		return "", err
	}
	return api.ProjectsPath + "/" + url.PathEscape(project) + "/volumes/" + url.PathEscape(name), nil
}

// Operation returns the operation with an ID, as it is now.
func (c *Client) Operation(ctx context.Context, id string) (api.Operation, error) {
	if err := api.InvalidField("path.operation", api.OperationID(id).Check()); err != nil {
		return api.Operation{}, err
	}
	return fetch[api.Operation](ctx, c, http.MethodGet, api.OperationsPath+"/"+url.PathEscape(id), nil)
}

// PlanImport returns what importing a Compose file would create, and creates nothing.
func (c *Client) PlanImport(ctx context.Context, source api.ImportSource) (api.ImportPlan, error) {
	return fetch[api.ImportPlan](ctx, c, http.MethodPost, api.ImportPlansPath, source)
}

// Containers lists the containers of the machine with a name, or of every machine
// if the name is empty.
func (c *Client) Containers(ctx context.Context, machine string) (api.Containers, error) {
	path := api.ContainersPath
	if machine != "" {
		path += "?" + url.Values{"machine": {machine}}.Encode()
	}
	return fetch[api.Containers](ctx, c, http.MethodGet, path, nil)
}

// CreateJoinToken creates a join token, with which one machine can join.
func (c *Client) CreateJoinToken(ctx context.Context) (api.CreatedJoinToken, error) {
	return fetch[api.CreatedJoinToken](ctx, c, http.MethodPost, api.JoinTokensPath, nil)
}

// Join joins a machine. It needs a client with a join token.
func (c *Client) Join(ctx context.Context, machine api.JoiningMachine) (api.JoinedMachine, error) {
	// The agent then opens a connection of another kind, and needs no other.
	defer c.http.CloseIdleConnections()
	joined, err := fetch[api.JoinedMachine](ctx, c, http.MethodPost, api.JoinPath, machine)
	if refused, ok := errors.AsType[*api.Error](err); ok && refused.Status == http.StatusUnauthorized {
		return api.JoinedMachine{}, explainedError{fmt.Sprintf("the server refused the join token: it was used already, it expired, or %s does not know it. "+
			"Create another one with nori machine add", c.address), refused}
	}
	return joined, err
}

// fetch calls the server and returns its answer, or only an error.
func fetch[T any](ctx context.Context, c *Client, method, path string, body any) (T, error) {
	var answer T
	if err := c.call(ctx, method, path, body, &answer); err != nil {
		var nothing T
		return nothing, err
	}
	return answer, nil
}

// call sends body, if there is one, and reads the answer into answer, if there
// is one.
func (c *Client) call(ctx context.Context, method, path string, body, answer any) error {
	var content bytes.Buffer
	if body != nil {
		encoder := json.NewEncoder(&content)
		encoder.SetEscapeHTML(false) // nobody shows the request in a page, and each < of a file would take 6 bytes
		if err := encoder.Encode(body); err != nil {
			return err
		}
	}
	// Nothing is sent before there is a connection to a server that proved who it is.
	var connected atomic.Bool
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) { connected.Store(true) }})
	request, err := http.NewRequestWithContext(ctx, method, "https://"+c.address+path, &content)
	if err != nil {
		return err
	}
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	request.Header.Set("Authorization", "Bearer "+c.token)
	changes := method != http.MethodGet && path != api.ImportPlansPath
	response, err := c.http.Do(request)
	if err != nil {
		return c.disconnected(changes && connected.Load(), withoutURL(err))
	}
	defer response.Body.Close()
	if response.StatusCode >= http.StatusMultipleChoices {
		return c.refusal(response)
	}
	if answer == nil {
		return nil
	}
	received, err := io.ReadAll(response.Body)
	if err != nil {
		return c.disconnected(changes, err)
	}
	if err := json.Unmarshal(received, answer); err != nil {
		if changes {
			return c.disconnected(changes, ErrUnexpectedAnswer)
		}
		return fmt.Errorf("%w: %s sent it", ErrUnexpectedAnswer, c.address)
	}
	return nil
}

// withoutURL returns why a request failed without its method and its URL, which mean
// nothing to a person.
func withoutURL(err error) error {
	if e, ok := errors.AsType[*url.Error](err); ok {
		return e.Err
	}
	return err
}

// disconnected explains why there is no answer. If the request was a change that
// may have reached the server, nobody knows whether it was made.
func (c *Client) disconnected(sentChange bool, why error) error {
	if sentChange {
		return fmt.Errorf("%w, so %s may have made the change or not (%w). Look before you repeat the command", ErrAnswerLost, c.address, why)
	}
	return fmt.Errorf("%w at %s: %w", ErrUnreachable, c.address, why)
}

// explainedError is an error of the API, in words for whoever ran the command.
type explainedError struct {
	text    string
	refused *api.Error
}

func (e explainedError) Error() string { return e.text }
func (e explainedError) Unwrap() error { return e.refused }

// refusal explains why the server did not do what it was asked. The error has the
// one of the API. It is never ErrUnreachable, because this server answered.
func (c *Client) refusal(response *http.Response) error {
	refused := new(api.Error)
	if err := json.NewDecoder(response.Body).Decode(refused); err != nil || refused.Code == "" {
		return fmt.Errorf("%w: %s answered %s", ErrUnexpectedAnswer, c.address, response.Status)
	}
	return c.explain(refused)
}

// explain says in the words of a person why the server did not do what it was asked.
func (c *Client) explain(refused *api.Error) error {
	switch refused.Status {
	case http.StatusUnauthorized:
		return explainedError{fmt.Sprintf("the server refused the access token: %s does not know it, or it was revoked", c.address), refused}
	case http.StatusForbidden:
		return explainedError{"the permission is not enough: " + refused.Error(), refused}
	case http.StatusConflict:
		if refused.Operation == "" {
			return refused
		}
		return explainedError{refused.Error() + ". To follow that one: nori operation watch " + refused.Operation, refused}
	default:
		return refused
	}
}
