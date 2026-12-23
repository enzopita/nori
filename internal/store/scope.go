package store

import (
	"encoding/json"
	"fmt"
	"slices"
)

// Scope is what an access token covers. The zero value covers nothing.
type Scope struct {
	// Installation covers everything: every project, also the ones that come later,
	// and what belongs to no project.
	Installation bool `json:"installation"`
	// Projects are the only ones that are covered, without Installation.
	Projects []ScopeProject `json:"projects,omitempty"`
}

// ScopeProject is a project that an access token covers. The ID says which one,
// because another one can get the name once this one is removed.
type ScopeProject struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// Covers reports whether the project with an ID is covered.
func (s Scope) Covers(project string) bool {
	return s.Installation || slices.ContainsFunc(s.Projects, func(p ScopeProject) bool { return p.ID == project })
}

// WrittenScope is a scope as an entry of the audit log keeps it, which is as it
// was at that moment. It is empty if the entry has none.
type WrittenScope string

// Written returns the scope as an entry of the audit log keeps it.
func (s Scope) Written() WrittenScope {
	text, _ := json.Marshal(s) //nolint:errcheck // it cannot fail with only numbers, texts and booleans
	return WrittenScope(text)
}

// Read returns the scope that was written, or nil if there is none.
func (w WrittenScope) Read() (*Scope, error) {
	if w == "" {
		return nil, nil //nolint:nilnil // most entries of the audit log have none
	}
	scope := new(Scope)
	if err := json.Unmarshal([]byte(w), scope); err != nil {
		return nil, fmt.Errorf("a scope in the audit log is damaged: %w", err)
	}
	return scope, nil
}

// How the database names the scopes.
const (
	scopeInstallation = "installation"
	scopeProjects     = "projects"
)

// scopeColumns are what scannedScope reads of an access token. A project that was
// removed is not covered anymore, because there is nothing to cover.
const scopeColumns = `access_tokens.scope, (SELECT json_group_array(json_object('id', projects.id, 'name', projects.name) ORDER BY projects.name)
	FROM access_token_projects JOIN projects ON projects.id = access_token_projects.project_id
	WHERE access_token_projects.access_token_id = access_tokens.id AND projects.removed_at IS NULL)`

// scannedScope reads the scopeColumns of an access token from the database.
type scannedScope struct{ kind, projects string }

func (s scannedScope) scope() (Scope, error) {
	switch s.kind {
	case scopeInstallation:
		return Scope{Installation: true}, nil
	case scopeProjects:
		var scope Scope
		if err := json.Unmarshal([]byte(s.projects), &scope.Projects); err != nil {
			return Scope{}, err
		}
		return scope, nil
	default:
		return Scope{}, fmt.Errorf("an access token has the scope %q", s.kind)
	}
}

// coveredByToken is the condition for the access token with the ID ?1 to cover a
// project.
const coveredByToken = `(EXISTS (SELECT 1 FROM access_tokens WHERE id = ?1 AND scope = 'installation')` +
	` OR projects.id IN (SELECT project_id FROM access_token_projects WHERE access_token_id = ?1))`
