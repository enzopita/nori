// Package access decides who may do what, and records it in the audit log.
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

// The permissions, from the one that allows the least to the one that allows
// the most.
const (
	PermissionRead    Permission = "read"
	PermissionOperate Permission = "operate"
	PermissionAdmin   Permission = "admin"
)

// ErrUnauthenticated means that nobody could be identified: the access token is
// missing, unknown or revoked, the join token cannot be used, or the machine is
// unknown.
var ErrUnauthenticated = errors.New("unauthenticated")

// ErrDenied is what every DeniedError is.
var ErrDenied = errors.New("the permission is not enough")

// DeniedError means that an access token does not have the permission that an
// action needs.
type DeniedError struct{ Has, Needs Permission }

func (e DeniedError) Error() string {
	return fmt.Sprintf("this needs %s permission, and the access token has %s permission", e.Needs, e.Has)
}

// Is reports whether target is ErrDenied.
func (DeniedError) Is(target error) bool { return target == ErrDenied }

// Identity is who is behind an access token, and what the token allows.
type Identity struct {
	User            string // name of the user the access token acts for
	Permission      Permission
	AccessTokenName string
	accessTokenID   int64
}

// nobody acts without an access token: the server itself, or a caller that could
// not be identified.
var nobody Identity

// Control decides who may do what on one server, and records it in the audit
// log.
type Control struct {
	store     *store.Store
	authority *trust.Authority
	agents    Agents
	refusals  *refusals
}

// New returns the access control of the server with this authority and these
// agents.
func New(s *store.Store, authority *trust.Authority, agents Agents) *Control {
	return &Control{store: s, authority: authority, agents: agents, refusals: newRefusals(s)}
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
func (c *Control) CreateFirstToken(ctx context.Context, show func(token string) error) (created bool, err error) {
	token := trust.NewCredential(c.authority.Fingerprint())
	first := store.AccessToken{Name: firstToken, User: firstUser, Permission: string(PermissionAdmin)}
	entry := nobody.entry(actionCreateToken, firstToken, resultSuccess)
	return c.store.CreateFirstUser(ctx, first, hash(token), entry, func() error { return show(token) })
}

// Authenticate returns who is behind an access token. If the token is missing,
// unknown or revoked, it records the attempt in the audit log and returns
// ErrUnauthenticated.
func (c *Control) Authenticate(ctx context.Context, token string) (Identity, error) {
	found, err := c.store.FindAccessToken(ctx, hash(token))
	switch {
	case errors.Is(err, store.ErrNotFound):
		return Identity{}, c.refuse(ctx, nobody, actionAuthenticate)
	case err != nil:
		return Identity{}, err
	}
	identity := Identity{
		User:            found.User,
		Permission:      Permission(found.Permission),
		AccessTokenName: found.Name,
		accessTokenID:   found.ID,
	}
	if found.Revoked {
		return Identity{}, c.refuse(ctx, identity, actionAuthenticate)
	}
	return identity, nil
}

// requireAdmin returns a DeniedError, and records it in the audit log, unless
// the access token has admin permission.
func (c *Control) requireAdmin(ctx context.Context, by Identity, action, target string) error {
	if by.Permission == PermissionAdmin {
		return nil
	}
	return c.deny(ctx, by, action, target, DeniedError{Has: by.Permission, Needs: PermissionAdmin})
}

// deny records in the audit log that an action was denied. It returns why, or
// why it could not record it.
func (c *Control) deny(ctx context.Context, by Identity, action, target string, why error) error {
	if err := c.recordDenied(ctx, by, action, target); err != nil {
		return err
	}
	return why
}

func (c *Control) recordDenied(ctx context.Context, by Identity, action, target string) error {
	// The caller can hang up as soon as it is denied, which must not erase the
	// attempt.
	return c.store.AddAuditEntry(context.WithoutCancel(ctx), by.entry(action, target, resultDenied))
}

// entry is what the audit log says about an action of this identity.
func (i Identity) entry(action, target, result string) store.AuditEntry {
	return store.AuditEntry{
		User:            i.User,
		AccessTokenName: i.AccessTokenName,
		AccessTokenID:   i.accessTokenID,
		Action:          action,
		Target:          target,
		Result:          result,
	}
}

// hash is what the server keeps of a token. A token is long and random, so it
// needs no slow hash to resist guessing.
func hash(token string) []byte {
	sum := sha256.Sum256([]byte(token))
	return sum[:]
}
