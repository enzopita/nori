package api

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/enzopita/nori/internal/project"
)

// ProjectName is the name of a project.
type ProjectName string

// Schema describes the names that the API accepts.
func (ProjectName) Schema(huma.Registry) *huma.Schema { return projectNameRule.schema() }

// Check returns why the API would refuse the name, if it would. A client checks a
// name before putting it in a path, as with the name of an access token.
func (n ProjectName) Check() error { return projectNameRule.check(string(n)) }

// Project describes a project.
type Project struct {
	ID       string        `json:"id" doc:"Text that no other project ever has, not even one that gets the name of this one once it is removed"`
	Name     ProjectName   `json:"name" doc:"Name that tells the project apart from the others"`
	IDRange  int           `json:"id_range" minimum:"0" maximum:"255" doc:"Number of the range of user IDs of the project, the same on every machine. A range has 65,536 IDs, and starts 65,536 times this number after the first ID that the system of the machine gives to the user nori. The group IDs are the same"`
	State    ProjectState  `json:"state" doc:"Whether the project is active or not. While it is removing, an operation is removing it. It is partly-removed if some of its machines removed what they had, and the rest needs a machine to come back or someone to remove the project again. Nothing else can change a project that is not active"`
	Apps     []AppName     `json:"apps" doc:"Names of the apps of the project"`
	Machines []MachineName `json:"machines" doc:"Names of the machines where the project has apps"`
}

// ProjectState says whether a project is there to stay.
type ProjectState string

// Schema lists the states.
func (ProjectState) Schema(huma.Registry) *huma.Schema {
	return enumOf(project.Active, project.Removing, project.PartlyRemoved)
}

func projectOf(p project.Project) Project {
	return Project{
		ID: p.ID, Name: ProjectName(p.Name), IDRange: p.IDRange, State: ProjectState(p.State),
		Apps:     each(p.Apps, func(name string) AppName { return AppName(name) }),
		Machines: each(p.Machines, func(name string) MachineName { return MachineName(name) }),
	}
}

// NewProject is what a caller chooses when creating a project.
type NewProject struct {
	Name ProjectName `json:"name" doc:"Name that tells the project apart from the others"`
}

// Projects lists projects.
type Projects struct {
	Projects []Project `json:"projects" doc:"Projects, by name"`
}

func (r routes) registerProjects() {
	type listResponse struct{ Body Projects }
	register(r.api, huma.Operation{
		OperationID: "list-projects",
		Method:      http.MethodGet,
		Path:        ProjectsPath,
		Summary:     "List the projects that the access token covers, with their apps and machines",
	}, nil, func(ctx context.Context, _ *struct{}) (*listResponse, error) {
		projects, err := r.projects.Projects(ctx, identityFrom(ctx))
		if err != nil {
			return nil, err
		}
		return &listResponse{Body: Projects{Projects: each(projects, projectOf)}}, nil
	})

	type showResponse struct{ Body Project }
	register(r.api, huma.Operation{
		OperationID: "get-project",
		Method:      http.MethodGet,
		Path:        ProjectsPath + "/{project}",
		Summary:     "Show a project, with its apps and machines",
	}, []failure{projectNotFound}, func(ctx context.Context, request *struct {
		Project ProjectName `path:"project" doc:"Name of the project"`
	},
	) (*showResponse, error) {
		found, err := r.projects.Project(ctx, identityFrom(ctx), string(request.Project))
		if err != nil {
			return nil, err
		}
		return &showResponse{Body: projectOf(found)}, nil
	})

	type createResponse struct{ Body Project }
	register(r.api, huma.Operation{
		OperationID:   "create-project",
		Method:        http.MethodPost,
		Path:          ProjectsPath,
		Summary:       "Create a project",
		DefaultStatus: http.StatusCreated,
	}, []failure{permissionDenied, projectNameTaken, tooManyProjects}, func(ctx context.Context, request *struct{ Body NewProject }) (*createResponse, error) {
		created, err := r.projects.Create(ctx, identityFrom(ctx), string(request.Body.Name))
		if err != nil {
			return nil, err
		}
		return &createResponse{Body: projectOf(created)}, nil
	})
}
