// Package access decides who may do what.
package access

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"

	"github.com/enzopita/nori/internal/store"
	"github.com/enzopita/nori/internal/trust"
)

// Permission is what an access token allows.
type Permission string

// Each permission allows what the ones before it allow, and more.
const (
	PermissionRead    Permission = "read"
	PermissionOperate Permission = "operate"
	PermissionAdmin   Permission = "admin"
)

// allows reports whether a permission is at least the needed one.
func (p Permission) allows(needed Permission) bool {
	order := []Permission{PermissionRead, PermissionOperate, PermissionAdmin}
	return slices.Contains(order, needed) && slices.Index(order, p) >= slices.Index(order, needed)
}

// ErrUnauthenticated means that the access token is missing or unknown.
var ErrUnauthenticated = errors.New("unauthenticated")

// DeniedError means that an access token does not have the permission that an
// action needs.
type DeniedError struct{ Has, Needs Permission }

func (e DeniedError) Error() string {
	return fmt.Sprintf("this needs %s permission, and the access token has %s permission", e.Needs, e.Has)
}

// Identity is who is behind an access token, and what the token allows.
type Identity struct {
	User       string     `json:"user" doc:"Name of the user the access token acts for"`
	Permission Permission `json:"permission" enum:"read,operate,admin" doc:"What the access token allows"`
}

// Names of what the first start creates.
const (
	firstUser  = "admin"
	firstToken = "first"
)

// CreateFirstToken creates the first user and its access token, unless a user
// already exists. It reports whether it did. The token is not kept anywhere, so
// show receives the only copy. If show fails, nothing is created, and the next
// start tries again.
func CreateFirstToken(ctx context.Context, s *store.Store, server trust.Fingerprint, show func(token string) error) (created bool, err error) {
	token := trust.NewCredential(server)
	first := store.AccessToken{Name: firstToken, User: firstUser, Permission: string(PermissionAdmin)}
	return s.CreateFirstUser(ctx, first, hash(token), func() error { return show(token) })
}

// Authenticate returns who is behind an access token, or ErrUnauthenticated.
func Authenticate(ctx context.Context, s *store.Store, token string) (Identity, error) {
	found, err := s.FindAccessToken(ctx, hash(token))
	if errors.Is(err, store.ErrNotFound) {
		return Identity{}, ErrUnauthenticated
	}
	return Identity{User: found.User, Permission: Permission(found.Permission)}, err
}

// authorize returns a DeniedError unless the permission is enough.
func (i Identity) authorize(needed Permission) error {
	if !i.Permission.allows(needed) {
		return DeniedError{Has: i.Permission, Needs: needed}
	}
	return nil
}

// hash is what the server keeps of a token. A token is long and random, so it
// needs no slow hash to resist guessing.
func hash(token string) []byte {
	sum := sha256.Sum256([]byte(token))
	return sum[:]
}
