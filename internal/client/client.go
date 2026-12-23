// Package client talks to the API of a server.
package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/enzopita/nori/internal/api"
	"github.com/enzopita/nori/internal/trust"
)

var (
	// ErrTokenRefused means that the server does not accept the access token.
	ErrTokenRefused = errors.New("the server refused the access token")
	// ErrDenied means that the access token is valid but may not do this.
	ErrDenied = errors.New("the permission is not enough")
	// ErrJoinTokenRefused means that the server does not accept the join token.
	ErrJoinTokenRefused = errors.New("the server refused the join token")
)

// ConflictError means that the server changed nothing, because what it has does
// not go with the request.
type ConflictError struct{ Message string }

func (e ConflictError) Error() string { return e.Message }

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
// digits, - and _ between dots, and a dot to end the name where it is whole.
var hostNamePattern = regexp.MustCompile(`^` + hostNamePart + `(\.` + hostNamePart + `)*\.?$`)

// endsInNumber takes an IP address with a mistake in it, such as 10.0.0.300. No
// name ends like that, because no domain at the top is a number.
var endsInNumber = regexp.MustCompile(`(^|\.)[0-9]+\.?$`)

const hostNamePart = `[A-Za-z0-9_]([A-Za-z0-9_-]*[A-Za-z0-9_])?`

// CheckAddress returns why New would refuse an address, if it would. With it, a
// command can refuse the address before it asks for a token.
func CheckAddress(address string) error {
	if !isAddress(address) {
		return fmt.Errorf("%q is not the address of a server: it needs a host name or an IP address, and a port", address)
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
func (c *Client) CreateToken(ctx context.Context, name string, permission api.Permission) (api.CreatedAccessToken, error) {
	return fetch[api.CreatedAccessToken](ctx, c, http.MethodPost, api.AccessTokensPath,
		api.NewAccessToken{Name: api.AccessTokenName(name), Permission: permission})
}

// Tokens lists the access tokens.
func (c *Client) Tokens(ctx context.Context) (api.AccessTokens, error) {
	return fetch[api.AccessTokens](ctx, c, http.MethodGet, api.AccessTokensPath, nil)
}

// RevokeToken revokes an access token.
func (c *Client) RevokeToken(ctx context.Context, name string) error {
	if err := api.AccessTokenName(name).Check(); err != nil {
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

// AcceptMachine accepts the agent of a machine that the server refused. It returns
// a ConflictError if the last refusal of the machine is not the one with this ID.
func (c *Client) AcceptMachine(ctx context.Context, name, refusal string) error {
	if err := api.MachineName(name).Check(); err != nil {
		return err
	}
	return c.call(ctx, http.MethodPost, api.MachinesPath+"/"+url.PathEscape(name)+"/accept", api.Acceptance{Refusal: refusal}, nil)
}

// RemoveMachine removes a machine.
func (c *Client) RemoveMachine(ctx context.Context, name string) error {
	if err := api.MachineName(name).Check(); err != nil {
		return err
	}
	return c.call(ctx, http.MethodDelete, api.MachinesPath+"/"+url.PathEscape(name), nil, nil)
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
	if errors.Is(err, ErrTokenRefused) {
		return api.JoinedMachine{}, fmt.Errorf("%w: it was used already, it expired, or %s does not know it. "+
			"Create another one with nori machine add", ErrJoinTokenRefused, c.address)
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
		if err := json.NewEncoder(&content).Encode(body); err != nil {
			return err
		}
	}
	request, err := http.NewRequestWithContext(ctx, method, "https://"+c.address+path, &content)
	if err != nil {
		return err
	}
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	request.Header.Set("Authorization", "Bearer "+c.token)
	response, err := c.http.Do(request)
	if err != nil {
		if e, ok := errors.AsType[*url.Error](err); ok {
			err = e.Err // without the method and the URL, which mean nothing to a person
		}
		return fmt.Errorf("cannot use the server at %s: %w", c.address, err)
	}
	defer response.Body.Close()
	if response.StatusCode >= http.StatusMultipleChoices {
		return c.refusal(response)
	}
	if answer == nil {
		return nil
	}
	return json.NewDecoder(response.Body).Decode(answer)
}

// refusal explains why the server did not do what it was asked. It never says
// "cannot use the server", which is for a server that cannot be reached or
// trusted: this one answered.
func (c *Client) refusal(response *http.Response) error {
	if response.StatusCode == http.StatusUnauthorized {
		return fmt.Errorf("%w: %s does not know it, or it was revoked", ErrTokenRefused, c.address)
	}
	var problem huma.ErrorModel
	if err := json.NewDecoder(response.Body).Decode(&problem); err != nil || problem.Detail == "" {
		return fmt.Errorf("the server at %s answered %s", c.address, response.Status)
	}
	var message strings.Builder
	message.WriteString(problem.Detail)
	for _, detail := range problem.Errors {
		// The value is whatever was sent, so it is quoted: as it is, it could
		// take control of the terminal that shows it.
		fmt.Fprintf(&message, ": %s (%s: %q)", detail.Message, detail.Location, fmt.Sprint(detail.Value))
	}
	if response.StatusCode == http.StatusForbidden {
		return fmt.Errorf("%w: %s", ErrDenied, message.String())
	}
	if response.StatusCode == http.StatusConflict {
		return ConflictError{message.String()}
	}
	return errors.New(message.String())
}
