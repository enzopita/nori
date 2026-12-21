// Package client talks to the API of a server.
package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"time"

	"github.com/enzopita/nori/internal/access"
	"github.com/enzopita/nori/internal/api"
	"github.com/enzopita/nori/internal/trust"
)

// ErrTokenRefused means that the server does not accept the access token.
var ErrTokenRefused = errors.New("it refused the access token")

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
	err := c.get(ctx, api.WhoAmIPath, &identity)
	return identity, err
}

func (c *Client) get(ctx context.Context, path string, into any) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+c.address+path, http.NoBody)
	if err != nil {
		return err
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
	switch response.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized:
		return c.failure(ErrTokenRefused)
	default:
		return c.failure(fmt.Errorf("it answered %s", response.Status))
	}
	return json.NewDecoder(response.Body).Decode(into)
}

func (c *Client) failure(err error) error {
	return fmt.Errorf("cannot use the server at %s: %w", c.address, err)
}
