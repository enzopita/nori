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
	"net/url"
	"strconv"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/enzopita/nori/internal/access"
	"github.com/enzopita/nori/internal/api"
	"github.com/enzopita/nori/internal/trust"
)

var (
	// ErrTokenRefused means that the server does not accept the access token.
	ErrTokenRefused = errors.New("it refused the access token")
	// ErrDenied means that the access token is valid but may not do this.
	ErrDenied = errors.New("the permission is not enough")
)

// Client calls one server with one access token.
type Client struct {
	address, token string
	http           http.Client
}

// New returns a client for the server at address, as host:port.
// The client sends nothing to any server but the one that created the token.
func New(address, token string) (*Client, error) {
	server, err := trust.ParseCredential(token)
	if err != nil {
		return nil, err
	}
	return &Client{address: address, token: token, http: http.Client{
		Timeout: 30 * time.Second,
		Transport: &http.Transport{
			DialTLSContext: func(ctx context.Context, _, address string) (net.Conn, error) {
				ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
				defer cancel()
				return trust.Dial(ctx, address, server)
			},
		},
	}}, nil
}

// WhoAmI returns who the server says is behind the access token.
func (c *Client) WhoAmI(ctx context.Context) (access.Identity, error) {
	var identity access.Identity
	err := c.call(ctx, http.MethodGet, api.WhoAmIPath, nil, &identity)
	return identity, err
}

// CreateToken creates an access token for the user of this client.
func (c *Client) CreateToken(ctx context.Context, name string, permission access.Permission) (api.CreatedAccessToken, error) {
	var created api.CreatedAccessToken
	err := c.call(ctx, http.MethodPost, api.AccessTokensPath, api.NewAccessToken{Name: api.AccessTokenName(name), Permission: permission}, &created)
	return created, err
}

// Tokens lists the access tokens.
func (c *Client) Tokens(ctx context.Context) (api.AccessTokens, error) {
	var tokens api.AccessTokens
	err := c.call(ctx, http.MethodGet, api.AccessTokensPath, nil, &tokens)
	return tokens, err
}

// RevokeToken revokes an access token.
func (c *Client) RevokeToken(ctx context.Context, name string) error {
	if err := api.AccessTokenName(name).Check(); err != nil {
		return err
	}
	return c.call(ctx, http.MethodDelete, api.AccessTokensPath+"/"+url.PathEscape(name), nil, nil)
}

// AuditLog returns the newest entries of the audit log, oldest first.
func (c *Client) AuditLog(ctx context.Context, limit int) (api.AuditLog, error) {
	var log api.AuditLog
	path := api.AuditLogPath + "?" + url.Values{"limit": {strconv.Itoa(limit)}}.Encode()
	err := c.call(ctx, http.MethodGet, path, nil, &log)
	return log, err
}

// call sends body, unless it is nil, and reads the answer into answer, unless
// it is nil.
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
		return c.failure(err)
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

// refusal explains why the server did not do what it was asked.
func (c *Client) refusal(response *http.Response) error {
	if response.StatusCode == http.StatusUnauthorized {
		return c.failure(ErrTokenRefused)
	}
	var problem huma.ErrorModel
	if err := json.NewDecoder(response.Body).Decode(&problem); err != nil || problem.Detail == "" {
		// Not "cannot use the server", which is for a server that cannot be
		// reached or trusted: this one answered.
		return fmt.Errorf("the server at %s answered %s", c.address, response.Status)
	}
	message := problem.Detail
	for _, detail := range problem.Errors {
		message += ": " + detail.Error()
	}
	if response.StatusCode == http.StatusForbidden {
		return fmt.Errorf("%w: %s", ErrDenied, message)
	}
	return errors.New(message)
}

func (c *Client) failure(err error) error {
	return fmt.Errorf("cannot use the server at %s: %w", c.address, err)
}
