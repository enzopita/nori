// Package access decides who may do what.
package access

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"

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

// ErrUnauthenticated means that the access token is missing, unknown or revoked.
var ErrUnauthenticated = errors.New("unauthenticated")

// DeniedError means that an access token does not have the permission that an
// action needs.
type DeniedError struct{ Has, Needs Permission }

func (e DeniedError) Error() string {
	return fmt.Sprintf("this needs %s permission, and the access token has %s permission", e.Needs, e.Has)
}

// Identity is who is behind an access token, and what the token allows.
type Identity struct {
	User            string     `json:"user" doc:"Name of the user the access token acts for"`
	Permission      Permission `json:"permission" enum:"read,operate,admin" doc:"What the access token allows"`
	AccessTokenName string     `json:"-"`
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
	entry := Identity{}.entry(actionCreateToken, firstToken, resultSuccess)
	return s.CreateFirstUser(ctx, first, hash(token), entry, func() error { return show(token) })
}

// Authenticate returns who is behind an access token. If the token is missing,
// unknown or revoked, it records the attempt in the audit log and returns
// ErrUnauthenticated.
func Authenticate(ctx context.Context, s *store.Store, token string) (Identity, error) {
	found, err := s.FindAccessToken(ctx, hash(token))
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return Identity{}, err
	}
	identity := Identity{User: found.User, Permission: Permission(found.Permission), AccessTokenName: found.Name}
	if err != nil || found.Revoked {
		return Identity{}, identity.deny(ctx, s, actionAuthenticate, "", ErrUnauthenticated)
	}
	return identity, nil
}

// requireAdmin returns a DeniedError, and records it in the audit log, unless
// the access token has admin permission.
func (i Identity) requireAdmin(ctx context.Context, s *store.Store, action, target string) error {
	if i.Permission == PermissionAdmin {
		return nil
	}
	return i.deny(ctx, s, action, target, DeniedError{Has: i.Permission, Needs: PermissionAdmin})
}

// deny records in the audit log that an action was denied, and returns why.
func (i Identity) deny(ctx context.Context, s *store.Store, action, target string, why error) error {
	// The caller can hang up as soon as it is denied, which must not erase the
	// attempt.
	if err := s.AddAuditEntry(context.WithoutCancel(ctx), i.entry(action, target, resultDenied)); err != nil {
		return err
	}
	return why
}

// entry is what the audit log says about an action of this identity.
func (i Identity) entry(action, target, result string) store.AuditEntry {
	return store.AuditEntry{User: i.User, AccessTokenName: i.AccessTokenName, Action: action, Target: target, Result: result}
}

// hash is what the server keeps of a token. A token is long and random, so it
// needs no slow hash to resist guessing.
func hash(token string) []byte {
	sum := sha256.Sum256([]byte(token))
	return sum[:]
}
