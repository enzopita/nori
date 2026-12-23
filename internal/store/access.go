package store

import (
	"context"
	"database/sql"
	"errors"
)

// AccessToken is what the store keeps of an access token, besides its hash.
type AccessToken struct {
	ID         int64  // set by the store, and never the one of another access token
	Name       string // which another access token can have once this one is revoked
	User       string // name of the user it acts for
	Permission string // over what the scope covers
	Scope      Scope
	Revoked    bool
}

// CreateFirstUser creates the user of an access token, and the token, unless a
// user already exists. It reports whether it did, and adds entry to the audit
// log if it did. Nothing is created if beforeSaving fails.
func (s *Store) CreateFirstUser(ctx context.Context, token AccessToken, hash []byte, entry AuditEntry, beforeSaving func() error) (created bool, err error) {
	err = s.inTransaction(ctx, func(tx *sql.Tx) error {
		first, err := changesRow(ctx, tx, `INSERT INTO users (name) SELECT ? WHERE NOT EXISTS (SELECT 1 FROM users)`, token.User)
		if err != nil {
			return err
		}
		if !first {
			return nil // a user already exists
		}
		if _, err := createAccessToken(ctx, tx, token, hash); err != nil {
			return err
		}
		entry.GrantedScope = token.Scope.Written()
		if err := addAuditEntry(ctx, tx, entry); err != nil {
			return err
		}
		created = true
		return beforeSaving()
	})
	return created && err == nil, err
}

// ErrNameTaken means that another access token, another machine or another project
// has the same name, or that a project has another thing like this with it.
var ErrNameTaken = errors.New("name taken")

// ErrRevoked means that the access token that asks was revoked.
var ErrRevoked = errors.New("access token revoked")

// requireActive returns ErrRevoked if the access token with an id was revoked.
// A request can wait, already authenticated, while its access token is revoked.
// Checking in the transaction that changes the data leaves no moment in between.
func requireActive(ctx context.Context, db querier, id int64) error {
	var revoked bool
	if err := db.QueryRowContext(ctx, `SELECT revoked_at IS NOT NULL FROM access_tokens WHERE id = ?`, id).Scan(&revoked); err != nil {
		return err
	}
	if revoked {
		return ErrRevoked
	}
	return nil
}

// CheckActive returns ErrRevoked if the access token was revoked.
func (v View) CheckActive(ctx context.Context) error { return requireActive(ctx, v.db, v.by) }

// CreateAccessToken creates an access token for a user, which covers what its scope
// says, and writes that in the entry of the change. It returns the ID of the new
// one. It returns ErrNotFound if there is no such user, and ErrNameTaken if another
// access token has the same name.
func (c *InstallationChange) CreateAccessToken(ctx context.Context, token AccessToken, hash []byte) (id int64, err error) {
	if id, err = createAccessToken(ctx, c.tx, token, hash); err != nil {
		return 0, err
	}
	c.entry.GrantedScope = token.Scope.Written()
	return id, nil
}

func createAccessToken(ctx context.Context, tx *sql.Tx, token AccessToken, hash []byte) (id int64, err error) {
	var user int64
	err = tx.QueryRowContext(ctx, `SELECT id FROM users WHERE name = ?`, token.User).Scan(&user)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrNotFound
	}
	if err != nil {
		return 0, err
	}
	scope := scopeProjects
	if token.Scope.Installation {
		scope = scopeInstallation
	}
	err = tx.QueryRowContext(ctx, `INSERT INTO access_tokens (user_id, name, permission, scope, hash) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT (name) WHERE revoked_at IS NULL DO NOTHING RETURNING id`, user, token.Name, token.Permission, scope, hash).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrNameTaken
	}
	if err != nil {
		return 0, err
	}
	for _, project := range token.Scope.Projects {
		if _, err := tx.ExecContext(ctx, `INSERT INTO access_token_projects (access_token_id, project_id) VALUES (?, ?)`, id, project.ID); err != nil {
			return 0, err
		}
	}
	return id, nil
}

// AccessTokens returns every access token that is not revoked, by name.
func (s *Store) AccessTokens(ctx context.Context) ([]AccessToken, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT access_tokens.id, access_tokens.name, users.name, access_tokens.permission, `+scopeColumns+`
		FROM access_tokens JOIN users ON users.id = access_tokens.user_id
		WHERE access_tokens.revoked_at IS NULL
		ORDER BY access_tokens.name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var tokens []AccessToken
	for rows.Next() {
		var token AccessToken
		var scope scannedScope
		if err := rows.Scan(&token.ID, &token.Name, &token.User, &token.Permission, &scope.kind, &scope.projects); err != nil {
			return nil, err
		}
		if token.Scope, err = scope.scope(); err != nil {
			return nil, err
		}
		tokens = append(tokens, token)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return tokens, nil
}

// ErrLastAdmin means that an access token is the last one with admin permission
// over the whole installation. Without it, nobody could manage access anymore.
var ErrLastAdmin = errors.New("last access token with admin permission over the whole installation")

// RevokeAccessToken revokes the access token with a name, and returns its ID. It returns
// ErrNotFound if no access token has the name, and ErrLastAdmin instead of revoking the
// last access token with admin permission over the whole installation.
func (c *InstallationChange) RevokeAccessToken(ctx context.Context, name string) (id int64, err error) {
	const admin = `permission = 'admin' AND scope = 'installation'`
	var isLast bool
	err = c.tx.QueryRowContext(ctx, `SELECT id, `+admin+` AND
			(SELECT count(*) FROM access_tokens WHERE `+admin+` AND revoked_at IS NULL) = 1
		FROM access_tokens WHERE name = ? AND revoked_at IS NULL`, name).Scan(&id, &isLast)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return 0, ErrNotFound
	case err != nil:
		return 0, err
	case isLast:
		return 0, ErrLastAdmin
	}
	if _, err := c.tx.ExecContext(ctx, `UPDATE access_tokens SET revoked_at = unixepoch() WHERE id = ?`, id); err != nil {
		return 0, err
	}
	return id, nil
}

// FindAccessToken returns the access token with a hash, even if it is revoked,
// or ErrNotFound.
func (s *Store) FindAccessToken(ctx context.Context, hash []byte) (AccessToken, error) {
	var token AccessToken
	var scope scannedScope
	err := s.db.QueryRowContext(ctx, `SELECT access_tokens.id, access_tokens.name, users.name, access_tokens.permission, `+scopeColumns+`,
			access_tokens.revoked_at IS NOT NULL
		FROM access_tokens JOIN users ON users.id = access_tokens.user_id
		WHERE access_tokens.hash = ?`, hash).Scan(&token.ID, &token.Name, &token.User, &token.Permission,
		&scope.kind, &scope.projects, &token.Revoked)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return AccessToken{}, ErrNotFound
	case err != nil:
		return AccessToken{}, err
	}
	if token.Scope, err = scope.scope(); err != nil {
		return AccessToken{}, err
	}
	return token, nil
}
