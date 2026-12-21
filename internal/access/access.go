// Package access decides who may do what.
package access

import (
	"context"
	"crypto/sha256"
	"errors"

	"github.com/enzopita/nori/internal/store"
	"github.com/enzopita/nori/internal/trust"
)

// Permission is what an access token allows.
type Permission string

// PermissionAdmin allows everything.
const PermissionAdmin Permission = "admin"

// ErrUnauthenticated means that the access token is missing or unknown.
var ErrUnauthenticated = errors.New("unauthenticated")

// Identity is who is behind an access token, and what the token allows.
type Identity struct {
	User       string     `json:"user" doc:"Name of the user the access token acts for"`
	Permission Permission `json:"permission" enum:"read,operate,admin" doc:"What the access token allows"`
}

// firstUser is the name of the user created on the first start.
const firstUser = "admin"

// CreateFirstToken creates the first user on the first start and returns its
// access token. Later it returns an empty string. The token is not kept
// anywhere, so the caller has the only copy.
func CreateFirstToken(ctx context.Context, s *store.Store, server trust.Fingerprint) (string, error) {
	token := trust.NewCredential(server)
	created, err := s.CreateFirstUser(ctx, firstUser, string(PermissionAdmin), hash(token))
	if err != nil || !created {
		return "", err
	}
	return token, nil
}

// Authenticate returns who is behind an access token, or ErrUnauthenticated.
func Authenticate(ctx context.Context, s *store.Store, token string) (Identity, error) {
	user, permission, err := s.FindAccessToken(ctx, hash(token))
	if errors.Is(err, store.ErrNotFound) {
		return Identity{}, ErrUnauthenticated
	}
	return Identity{User: user, Permission: Permission(permission)}, err
}

// hash is what the server keeps of a token. A token is long and random, so it
// needs no slow hash to resist guessing.
func hash(token string) []byte {
	sum := sha256.Sum256([]byte(token))
	return sum[:]
}
