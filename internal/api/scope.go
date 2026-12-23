package api

import (
	"errors"

	"github.com/danielgtaylor/huma/v2"

	"github.com/enzopita/nori/internal/access"
	"github.com/enzopita/nori/internal/store"
)

// ScopeKind says whether an access token covers the whole installation. It is
// always there, so that nobody takes an empty list of projects for all of them.
type ScopeKind string

// What an access token can cover.
const (
	ScopeInstallation ScopeKind = "installation"
	ScopeProjects     ScopeKind = "projects"
)

// Schema lists what an access token can cover.
func (ScopeKind) Schema(huma.Registry) *huma.Schema {
	return &huma.Schema{Type: huma.TypeString, Enum: []any{string(ScopeInstallation), string(ScopeProjects)}}
}

// Scope is what an access token covers.
type Scope struct {
	Kind     ScopeKind        `json:"kind" doc:"With installation, the access token covers everything, also the projects that are created later. With projects, it covers only the ones in the list"`
	Projects []CoveredProject `json:"projects,omitzero" doc:"The only projects that are covered, by name. It can be empty, and then nothing is covered. It is missing if the whole installation is"`
}

// CoveredProject is a project that an access token covers.
type CoveredProject struct {
	ID   int64       `json:"id" doc:"Number of the project. A new project with the same name has another one, and is not covered"`
	Name ProjectName `json:"name" doc:"Name of the project"`
}

func scopeOf(scope access.Scope) Scope {
	if scope.Installation {
		return Scope{Kind: ScopeInstallation}
	}
	return Scope{Kind: ScopeProjects, Projects: each(scope.Projects, func(p store.ScopeProject) CoveredProject {
		return CoveredProject{ID: p.ID, Name: ProjectName(p.Name)}
	})}
}

// NewScope is what a new access token is asked to cover.
type NewScope struct {
	Kind     ScopeKind     `json:"kind" doc:"With installation, the access token covers everything, also the projects that are created later. With projects, it covers only the ones in the list"`
	Projects []ProjectName `json:"projects,omitzero" maxItems:"256" doc:"Names of the only projects to cover. It is needed with projects, where an empty list covers nothing, and refused with installation"`
}

// check returns why the scope is not clear, if it is not.
func (s NewScope) check() error {
	const location = "body.scope.projects"
	switch {
	case s.Kind == ScopeProjects && s.Projects == nil:
		return InvalidField(location, errors.New("the kind projects needs a list of projects, which can be empty"))
	case s.Kind == ScopeInstallation && s.Projects != nil:
		return InvalidField(location, errors.New("the kind installation covers every project, so it takes no list of projects"))
	default:
		return nil
	}
}
