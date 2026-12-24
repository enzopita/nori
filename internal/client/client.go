// Package client talks to the API of a server.
package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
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
	return fetch[api.Identity](ctx, c, api.WhoAmIPath)
}

// Tokens lists the access tokens.
func (c *Client) Tokens(ctx context.Context) (api.AccessTokens, error) {
	return fetch[api.AccessTokens](ctx, c, api.AccessTokensPath)
}

// CertificateAuthority returns what another tool needs to verify the server.
func (c *Client) CertificateAuthority(ctx context.Context) (api.CertificateAuthority, error) {
	return fetch[api.CertificateAuthority](ctx, c, api.CertificateAuthorityPath)
}

// AuditLog returns the newest entries of the audit log. It asks the server for as
// many parts as it needs.
func (c *Client) AuditLog(ctx context.Context, limit int) (api.AuditLog, error) {
	var parts [][]api.AuditEntry // newest first
	query := url.Values{}
	for {
		query.Set("limit", strconv.Itoa(min(limit, api.AuditLogMaxEntries)))
		part, err := fetch[api.AuditLog](ctx, c, api.AuditLogPath+"?"+query.Encode())
		if err != nil {
			return api.AuditLog{}, err
		}
		parts = append(parts, part.Entries)
		limit -= len(part.Entries)
		if limit <= 0 || part.Older == 0 {
			return api.AuditLog{Entries: inOrder(parts), Older: part.Older}, nil
		}
		query.Set("before", strconv.FormatInt(part.Older, 10))
	}
}

// inOrder joins the parts of a list that came with the newest one first. It is not nil if
// they have nothing, so that it is [] in JSON, and not null.
func inOrder[T any](parts [][]T) []T {
	all := []T{}
	for _, part := range slices.Backward(parts) {
		all = append(all, part...)
	}
	return all
}

// Machines lists the machines.
func (c *Client) Machines(ctx context.Context) (api.Machines, error) {
	return fetch[api.Machines](ctx, c, api.MachinesPath)
}

// Project returns the project with a name.
func (c *Client) Project(ctx context.Context, name string) (api.Project, error) {
	return fetch[api.Project](ctx, c, projectPath, api.ProjectName(name))
}

// ProjectContents returns what removing the project with a name deletes.
func (c *Client) ProjectContents(ctx context.Context, name string) (api.ProjectContents, error) {
	return fetch[api.ProjectContents](ctx, c, projectPath+"/contents", api.ProjectName(name))
}

// MachineContents returns what projects have on the machine with a name.
func (c *Client) MachineContents(ctx context.Context, name string) (api.MachineContents, error) {
	return fetch[api.MachineContents](ctx, c, machinePath+"/contents", api.MachineName(name))
}

// Projects lists the projects that the access token covers.
func (c *Client) Projects(ctx context.Context) (api.Projects, error) {
	return fetch[api.Projects](ctx, c, api.ProjectsPath)
}

// Apps lists the apps of every project that the access token covers.
func (c *Client) Apps(ctx context.Context) (api.Apps, error) {
	return fetch[api.Apps](ctx, c, api.AppsPath)
}

// App returns the app with a name of a project.
func (c *Client) App(ctx context.Context, project, name string) (api.App, error) {
	return fetch[api.App](ctx, c, appPath, api.ProjectName(project), api.AppName(name))
}

// Revisions lists the revisions of an app, without their documents.
func (c *Client) Revisions(ctx context.Context, project, name string) (api.Revisions, error) {
	return fetch[api.Revisions](ctx, c, appPath+"/revisions", api.ProjectName(project), api.AppName(name))
}

// Revision returns all of a revision of an app.
func (c *Client) Revision(ctx context.Context, project, name string, number int64) (api.WholeRevision, error) {
	return fetch[api.WholeRevision](ctx, c, revisionPath, api.ProjectName(project), api.AppName(name), revisionNumber(number))
}

// CompareRevisions says what the revision to of an app has in another way than the
// revision from.
func (c *Client) CompareRevisions(ctx context.Context, project, name string, from, to int64) (api.RevisionDifferences, error) {
	return fetch[api.RevisionDifferences](ctx, c, revisionPath+"/differences?from="+strconv.FormatInt(from, 10), api.ProjectName(project), api.AppName(name), revisionNumber(to))
}

// Logs returns the newest lines that the app with a name of a project wrote, among
// those that the query allows. It asks the server for as many parts as it needs.
func (c *Client) Logs(ctx context.Context, project, name string, query LogQuery) (api.Logs, error) {
	parameters := query.parameters()
	left := query.Lines
	var parts [][]api.LogLine // newest first
	var newest api.LogPosition
	for {
		parameters.Set("lines", strconv.Itoa(min(left, api.LogMaxLines)))
		part, err := fetch[api.Logs](ctx, c, appPath+"/logs?"+parameters.Encode(), api.ProjectName(project), api.AppName(name))
		if err != nil {
			return api.Logs{}, err
		}
		if len(parts) == 0 {
			newest = part.Newest
		}
		parts = append(parts, part.Lines)
		left -= len(part.Lines)
		if left <= 0 || part.Older == "" {
			return api.Logs{Lines: inOrder(parts), Older: part.Older, Newest: newest}, nil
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

// RegistryCredentials lists the registry credentials of a project.
func (c *Client) RegistryCredentials(ctx context.Context, project string) (api.RegistryCredentials, error) {
	return fetch[api.RegistryCredentials](ctx, c, registryCredentialsPath, api.ProjectName(project))
}

// Secrets lists the secrets of a project, without their values.
func (c *Client) Secrets(ctx context.Context, project string) (api.Secrets, error) {
	return fetch[api.Secrets](ctx, c, secretsPath, api.ProjectName(project))
}

// Secret returns the secret with a name of a project, without its value.
func (c *Client) Secret(ctx context.Context, project string, name api.SecretName) (api.Secret, error) {
	return fetch[api.Secret](ctx, c, secretPath, api.ProjectName(project), name)
}

// SecretUses returns the apps that get a new value of the secret with a name.
func (c *Client) SecretUses(ctx context.Context, project string, name api.SecretName) (api.SecretUses, error) {
	return fetch[api.SecretUses](ctx, c, secretPath+"/uses", api.ProjectName(project), name)
}

// Volumes lists the volumes of every project that the access token covers.
func (c *Client) Volumes(ctx context.Context) (api.Volumes, error) {
	return fetch[api.Volumes](ctx, c, api.VolumesPath)
}

// Volume returns the volume with a name of a project.
func (c *Client) Volume(ctx context.Context, project, name string) (api.Volume, error) {
	return fetch[api.Volume](ctx, c, volumePath, api.ProjectName(project), api.VolumeName(name))
}

// Operation returns the operation with an ID, as it is now.
func (c *Client) Operation(ctx context.Context, id string) (api.Operation, error) {
	return fetch[api.Operation](ctx, c, operationPath, api.OperationID(id))
}

// PlanImport returns what importing a Compose file would create, and creates nothing.
func (c *Client) PlanImport(ctx context.Context, source api.ImportSource) (api.ImportPlan, error) {
	var plan api.ImportPlan
	if err := c.call(ctx, http.MethodPost, api.ImportPlansPath, nil, source, &plan); err != nil {
		return api.ImportPlan{}, err
	}
	return plan, nil
}

// Containers lists the containers of the machine with a name, or of every machine
// if the name is empty.
func (c *Client) Containers(ctx context.Context, machine string) (api.Containers, error) {
	path := api.ContainersPath
	if machine != "" {
		path += "?" + url.Values{"machine": {machine}}.Encode()
	}
	return fetch[api.Containers](ctx, c, path)
}

// Join joins a machine. It needs a client with a join token.
func (c *Client) Join(ctx context.Context, machine api.JoiningMachine) (api.JoinedMachine, error) {
	// The agent then opens a connection of another kind, and needs no other.
	defer c.http.CloseIdleConnections()
	var joined api.JoinedMachine
	err := c.call(ctx, http.MethodPost, api.JoinPath, nil, machine, &joined)
	if refused, ok := errors.AsType[*api.Error](err); ok && refused.Status == http.StatusUnauthorized {
		return api.JoinedMachine{}, explainedError{fmt.Sprintf("the server refused the join token: it was used already, it expired, or %s does not know it. "+
			"Create another one with nori machine add", c.address), refused}
	}
	if errors.Is(err, ErrAnswerLost) {
		return api.JoinedMachine{}, fmt.Errorf("%w. Look before you repeat the command", err)
	}
	if err != nil {
		return api.JoinedMachine{}, err
	}
	return joined, nil
}

// The paths of what a name leads to, as pathOf takes them.
const (
	projectPath             = api.ProjectsPath + "/{project}"
	appsPath                = projectPath + "/apps"
	appPath                 = appsPath + "/{app}"
	revisionPath            = appPath + "/revisions/{revision}"
	volumePath              = projectPath + "/volumes/{volume}"
	secretsPath             = projectPath + "/secrets"
	secretPath              = secretsPath + "/{secret}"
	registryCredentialsPath = projectPath + "/registry-credentials"
	registryCredentialPath  = registryCredentialsPath + "/{registry}"
	machinePath             = api.MachinesPath + "/{name}"
	accessTokenPath         = api.AccessTokensPath + "/{name}"
	operationPath           = api.OperationsPath + "/{operation}"
	requestKeyPath          = api.RequestKeysPath + "/{key}"
)

// segment is a value for a part of a path, which knows what the API would refuse.
type segment interface{ Check() error }

// pathOf puts each value in the place of the next name in brackets of a path. It checks
// them, because the server cleans a path before it can check what is in it.
func pathOf(path string, values []segment) (string, error) {
	var whole strings.Builder
	for _, value := range values {
		before, rest, _ := strings.Cut(path, "{")
		name, after, _ := strings.Cut(rest, "}")
		if err := api.InvalidField("path."+name, value.Check()); err != nil {
			return "", err
		}
		whole.WriteString(before + url.PathEscape(fmt.Sprint(value)))
		path = after
	}
	return whole.String() + path, nil
}

// revisionNumber is the number of a revision in a path.
type revisionNumber int64

// Check returns why no revision has the number, if none can.
func (n revisionNumber) Check() error {
	if n < 1 {
		return errors.New("the first revision has the number 1")
	}
	return nil
}

// fetch asks the server something and returns its answer, or only an error.
func fetch[T any](ctx context.Context, c *Client, path string, in ...segment) (T, error) {
	var answer T
	path, err := pathOf(path, in)
	if err != nil {
		return answer, err
	}
	if err := c.call(ctx, http.MethodGet, path, nil, nil, &answer); err != nil {
		var nothing T
		return nothing, err
	}
	return answer, nil
}

// call sends body, if there is one, and reads the answer into answer, if there
// is one.
func (c *Client) call(ctx context.Context, method, path string, headers http.Header, body, answer any) error {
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
	maps.Copy(request.Header, headers)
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
		err := c.refusal(response)
		if changes && errors.Is(err, ErrUnexpectedAnswer) {
			// Something between nori and the server can answer like that after the
			// server made the change.
			return c.disconnected(changes, err)
		}
		return err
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
		return fmt.Errorf("%w, so %s may have made the change or not (%w)", ErrAnswerLost, c.address, why)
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
