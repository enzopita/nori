// Package access decides who may do what, and records it in the audit log.
package access

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"

	"github.com/enzopita/nori/internal/app"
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

// includes reports whether whoever has a permission can do what needs another one.
// Nobody can do what needs one that does not exist.
func (p Permission) includes(needed Permission) bool {
	levels := []Permission{PermissionRead, PermissionOperate, PermissionAdmin}
	has, needs := slices.Index(levels, p), slices.Index(levels, needed)
	return needs >= 0 && has >= needs
}

// Scope is what an access token covers: the whole installation, or only some
// projects. The zero value covers nothing.
type Scope = store.Scope

// ErrUnauthenticated means that nobody could be identified: the access token is
// missing, unknown or revoked, the join token cannot be used, or the machine is
// unknown.
var ErrUnauthenticated = errors.New("unauthenticated")

// ErrDenied is what every DeniedError is.
var ErrDenied = errors.New("the permission is not enough")

// DeniedError means that an access token does not have the permission that an
// action needs, over what the action is about.
type DeniedError struct {
	Has, Needs Permission
	// OnlyProjects means that the access token covers only some projects.
	OnlyProjects bool
	// WholeInstallation means that the action needs the permission over the whole
	// installation, and not only over a project.
	WholeInstallation bool
	// Relaxes is which protections of an app the action would have relaxed, if that is
	// what needs the permission.
	Relaxes app.Relaxed
	// Cancels is the same for an action that would have cancelled an operation that
	// relaxes them.
	Cancels app.Relaxed
}

func (e DeniedError) Error() string {
	what, needs, has := "this", "", ""
	if e.WholeInstallation {
		needs = " over the whole installation"
	}
	if e.Relaxes.Any() {
		what = "relaxing a protection with " + e.Relaxes.String()
		needs += ", each time that the app changes" // also if it has them already
	}
	if e.Cancels.Any() {
		what = "canceling an operation that relaxes a protection with " + e.Cancels.String()
	}
	if e.OnlyProjects {
		has = ", only over some projects"
	}
	return fmt.Sprintf("%s needs %s permission%s, and the access token has %s permission%s", what, e.Needs, needs, e.Has, has)
}

// Is reports whether target is ErrDenied.
func (DeniedError) Is(target error) bool { return target == ErrDenied }

// Identity is who is behind an access token, and what the token allows.
type Identity struct {
	User            string // name of the user the access token acts for
	Permission      Permission
	Scope           Scope // over what the permission is
	AccessTokenName string
	accessTokenID   int64
	request         *Request // the one that it makes, or nil if that has no key
	operation       string   // ID of the one that it wants to change, or empty
}

// Changing returns the identity as the one that wants to change an operation, which the
// audit log then names also if that is denied.
func (i Identity) Changing(operation string) Identity {
	i.operation = operation
	return i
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
	lasting   *lasting
}

// New returns the access control of the server with this authority and these
// agents.
func New(s *store.Store, authority *trust.Authority, agents Agents) *Control {
	return &Control{store: s, authority: authority, agents: agents, refusals: newRefusals(s), lasting: newLasting()}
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
	first := store.AccessToken{Name: firstToken, User: firstUser, Permission: string(PermissionAdmin), Scope: Scope{Installation: true}}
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
		Scope:           found.Scope,
		AccessTokenName: found.Name,
		accessTokenID:   found.ID,
	}
	if found.Revoked {
		return Identity{}, c.refuse(ctx, identity, actionAuthenticate)
	}
	return identity, nil
}

// requireAdmin returns a DeniedError, and records it in the audit log, unless
// the access token has admin permission over the whole installation.
func (c *Control) requireAdmin(ctx context.Context, by Identity, action, target string) error {
	if by.managesInstallation() {
		return nil
	}
	return c.deny(ctx, by, action, target, by.deniedOverInstallation())
}

func (i Identity) managesInstallation() bool {
	return i.Permission == PermissionAdmin && i.Scope.Installation
}

// deniedOverInstallation says that the action needs admin permission over the whole
// installation.
func (i Identity) deniedOverInstallation() DeniedError {
	return DeniedError{Has: i.Permission, Needs: PermissionAdmin, OnlyProjects: !i.Scope.Installation, WholeInstallation: true}
}

// deny records in the audit log that an action was denied. It returns why, or
// why it could not record it.
func (c *Control) deny(ctx context.Context, by Identity, action, target string, why error) error {
	entry := by.entry(action, target, resultDenied)
	if denied, ok := errors.AsType[DeniedError](why); ok {
		entry.Relaxed = store.WrittenRelaxed(app.RelaxedByAction{Relaxed: denied.Relaxes})
	}
	// The caller can hang up as soon as it is denied, which must not erase the
	// attempt.
	if err := c.store.AddAuditEntry(context.WithoutCancel(ctx), entry); err != nil {
		return err
	}
	return why
}

// entry is what the audit log says about an action of this identity.
func (i Identity) entry(action, target, result string) store.AuditEntry {
	entry := store.AuditEntry{User: i.User, Action: action, Target: target, Operation: i.operation, Result: result}
	if i.accessTokenID != nobody.accessTokenID {
		entry.AccessTokenName, entry.AccessTokenID, entry.AccessTokenScope = i.AccessTokenName, i.accessTokenID, i.Scope.Written()
	}
	return entry
}

// hash is what the server keeps of a token. A token is long and random, so it
// needs no slow hash to resist guessing.
func hash(token string) []byte {
	sum := sha256.Sum256([]byte(token))
	return sum[:]
}
