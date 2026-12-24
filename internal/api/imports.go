package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"runtime/debug"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/enzopita/nori/internal/access"
	"github.com/enzopita/nori/internal/app"
	"github.com/enzopita/nori/internal/compose"
	"github.com/enzopita/nori/internal/project"
)

// FoundKind says what a caller found beside a Compose file.
type FoundKind string

// Schema lists the kinds.
func (FoundKind) Schema(huma.Registry) *huma.Schema { return enumOf(compose.FoundKinds...) }

// FolderUse is what a folder beside a Compose file becomes.
type FolderUse string

// Schema lists the uses.
func (FolderUse) Schema(huma.Registry) *huma.Schema {
	return enumOf(compose.FolderAsFiles, compose.FolderAsVolume)
}

// ValueOrigin says where the value of a secret came from.
type ValueOrigin string

// Schema lists the origins.
func (ValueOrigin) Schema(huma.Registry) *huma.Schema {
	return enumOf(compose.FromComposeFile, compose.FromEnvFile, compose.FromFile, compose.FromPerson, compose.FromNori)
}

// ImportSource is a Compose file with what is beside it, and what a person chose. The
// server opens no file and no address that the Compose file names, so whoever asks sends
// their content.
type ImportSource struct {
	Machine  MachineName  `json:"machine,omitempty" doc:"Name of the machine for the project. It can be missing if there is only one machine"`
	File     string       `json:"file" doc:"Text of the Compose file"`
	Folder   string       `json:"folder,omitempty" doc:"Name of the folder of the Compose file, which names the project if nothing else does"`
	Beside   []BesideFile `json:"beside,omitempty" doc:"What is at each path beside the Compose file that it names, and the .env"`
	Values   []GivenValue `json:"values,omitempty" doc:"Values for the variables that have none"`
	Override string       `json:"override,omitempty" doc:"Name of the other file that Docker Compose would also read, such as compose.override.yaml. The plan only says that Nori does not"`
	// Registries have a password, as a new registry credential does.
	Registries []NewRegistryCredential `json:"registries,omitempty" maxItems:"100" doc:"Credentials for the private images, which the project keeps as its registry credentials"`
	Choices    ImportCorrection        `json:"choices,omitzero" doc:"What to change in the plan that Nori would make"`
}

// NewImport is a Compose file that a caller imports, as the plan showed it.
type NewImport struct {
	ImportSource
	Plan string `json:"plan" minLength:"1" maxLength:"64" doc:"Mark of the plan that a person saw. If the import would create anything else now, or is not possible anymore, it fails with plan-changed"`
}

// BesideFile is what is at a path beside a Compose file.
type BesideFile struct {
	Path       string    `json:"path" doc:"Path from the folder of the Compose file, without . or .. in it, such as conf/nginx.conf"`
	Kind       FoundKind `json:"kind" doc:"What is there, after following links. Only a file has content. outside is a link that leaves the folder of the Compose file, and folder is one that has something in it"`
	Content    string    `json:"content,omitempty" doc:"Text of the file"`
	Executable bool      `json:"executable,omitempty" doc:"Whether a program can run the file"`
}

// GivenValue is a value that a person gave to a variable.
type GivenValue struct {
	Name      string `json:"name" doc:"Name of the variable"`
	Value     string `json:"value" doc:"Its value"`
	Generated bool   `json:"generated,omitempty" doc:"Whether the value is a new password that nobody chose"`
}

// ImportCorrection is what a person changes in a plan.
type ImportCorrection struct {
	Project    ProjectName    `json:"project,omitempty" doc:"Name for the project"`
	Without    []string       `json:"without,omitempty" doc:"Names of the services to leave out"`
	Secrets    []string       `json:"secrets,omitempty" doc:"Names of the variables that are secrets, although they do not look like one"`
	NotSecrets []string       `json:"not_secrets,omitempty" doc:"Names of the variables that are not secrets, although they look like one"`
	Jobs       []string       `json:"jobs,omitempty" doc:"Names of the services that become jobs"`
	NotJobs    []string       `json:"not_jobs,omitempty" doc:"Names of the services that do not become jobs"`
	Folders    []FolderChoice `json:"folders,omitempty" doc:"What each folder that has something in it becomes"`
	Ports      []PortChoice   `json:"ports,omitempty" doc:"Ports of the machine for ports that the services open. They have to be free, or the import stops"`
}

// FolderChoice says what a folder becomes.
type FolderChoice struct {
	Path string    `json:"path" doc:"Path of the folder, as the plan shows it"`
	Use  FolderUse `json:"use" doc:"files makes each file in it a configuration file. volume makes a new volume, without what the folder has"`
}

// PortChoice says which port of the machine leads to one of a service.
type PortChoice struct {
	Service   string `json:"service" minLength:"1" doc:"Name of the service"`
	Machine   int    `json:"machine" minimum:"80" maximum:"65535" doc:"Port of 127.0.0.1 of the machine"`
	Container int    `json:"container" minimum:"1" maximum:"65535" doc:"Port of the container, over TCP, which has to be in ports of the service"`
}

// ImportPlan is what importing a Compose file would create.
type ImportPlan struct {
	Project     string            `json:"project" doc:"Name that the project would have"`
	Machine     MachineName       `json:"machine" doc:"Name of the machine where the project would be"`
	Importable  bool              `json:"importable" doc:"Whether nothing stops the import, and no value is missing"`
	Mark        string            `json:"mark,omitempty" doc:"Text that stands for the plan with all that it does not show, which the import needs. Only the server can make it. It is missing if the plan is not importable"`
	Apps        []PlannedApp      `json:"apps" doc:"Apps and jobs, each one after the ones that it needs. A value in ${} is a secret, or comes from the .env, and is never here"`
	Volumes     []PlannedVolume   `json:"volumes" doc:"Volumes. Every one starts without the data that it has in Docker"`
	Secrets     []PlannedSecret   `json:"secrets" doc:"Secrets of the project, without their values"`
	Registries  []PlannedRegistry `json:"registries" doc:"Registries that the project would have a credential for, without the passwords"`
	Missing     []MissingValue    `json:"missing" doc:"Variables that have no value. The import needs one for each"`
	Stops       []Finding         `json:"stops" doc:"Everything that stops the import"`
	Differences []Finding         `json:"differences" doc:"Everything that is different from Docker"`
	Warnings    []Finding         `json:"warnings" doc:"What to know before the import"`
	Choices     []Finding         `json:"choices" doc:"Choices made by Nori or requested with an option. Each choice Nori makes lists the options that change it. Only a choice you supplied can omit that list."`
}

// Finding is something that the plan says about a Compose file.
type Finding struct {
	Service string   `json:"service,omitempty" doc:"Name of the service. It is missing if it is about the whole file"`
	Option  string   `json:"option,omitempty" doc:"Option of the service or of the file, such as healthcheck.test"`
	Text    string   `json:"text" doc:"What it is, for a person"`
	Fixes   []string `json:"fixes,omitempty" doc:"Options of nori import, each of which changes it. A person fills in what is in <>, as in --secret <variable>. It is missing if no option changes it"`
}

// MissingValue is a variable without a value.
type MissingValue struct {
	Name      string   `json:"name" doc:"Name of the variable"`
	Secret    bool     `json:"secret" doc:"Whether it looks like a secret"`
	Services  []string `json:"services" doc:"Names of the services that use it"`
	MayBePath bool     `json:"may_be_path,omitempty" doc:"Whether the app may need the path of a file there, because the name of the variable, or of one that it gives a value to, ends in _FILE. A new password is no value for it. It is missing if not"`
}

// PlannedVolume is a volume that a project would have.
type PlannedVolume struct {
	Name   string   `json:"name" doc:"Name of the volume"`
	Folder string   `json:"folder,omitempty" doc:"Folder beside the Compose file that it takes the place of, if any. What the folder has stays there"`
	Apps   []string `json:"apps" doc:"Names of the apps that use it"`
}

// PlannedSecret is a secret that a project would have.
type PlannedSecret struct {
	Name string      `json:"name" doc:"Name of the secret"`
	From ValueOrigin `json:"from" doc:"Where its value comes from"`
	Apps []string    `json:"apps" doc:"Names of the apps that use it"`
}

// PlannedRegistry is a registry that a project would have a credential for.
type PlannedRegistry struct {
	Registry RegistryName `json:"registry" doc:"Name of the registry"`
	User     RegistryUser `json:"user" doc:"Name of the user of the registry"`
	Apps     []string     `json:"apps" doc:"Names of the apps whose image is there"`
}

// PlannedApp is an app that a project would have, with only the options that the
// Compose file gives it.
type PlannedApp struct {
	Name     string         `json:"name" doc:"Name of the app"`
	Document app.Document   `json:"document" doc:"What the app would be. What has ${} in it is the name of a secret or of a variable of the .env. The files are not here"`
	Files    []PlannedFile  `json:"files,omitempty" doc:"Config files, without what they have"`
	Hidden   []HiddenOption `json:"hidden,omitempty" doc:"Options that are not in the document because the .env gives them"`
}

// PlannedFile is a config file of an app.
type PlannedFile struct {
	Path       string `json:"path" doc:"Path in the container"`
	From       string `json:"from,omitempty" doc:"Path beside the Compose file. It is missing if the Compose file has the content"`
	Executable bool   `json:"executable,omitempty" doc:"Whether a program can run it"`
}

// HiddenOption is an option that is not text, with a value that the plan does not show.
type HiddenOption struct {
	Option    string   `json:"option" doc:"Option of the app, such as memory, init or ports.0.machine"`
	Variables []string `json:"variables" doc:"Names of the variables that give it"`
}

// maxImport is how many bytes the request of a plan can have. Text grows inside JSON,
// where a quote or the end of a line takes two bytes.
const maxImport = 2*compose.MaxSize + 1<<20

// giveBackAfter is how long the server waits after a plan before it gives the memory that
// it took back to the system. A person who corrects a plan asks for several in a row.
const giveBackAfter = 2 * time.Second

func (r routes) registerImports() {
	// Go would keep the memory of a large plan for minutes, and an idle server has to
	// leave it to the apps.
	giveBack := time.AfterFunc(giveBackAfter, debug.FreeOSMemory)
	giveBack.Stop() // until the first plan
	middlewares := huma.Middlewares{waitFor(documentTimeout), func(ctx huma.Context, next func(huma.Context)) {
		defer giveBack.Reset(giveBackAfter)
		next(ctx)
	}}
	type planResponse struct{ Body ImportPlan }
	register(r.api, huma.Operation{
		OperationID:   "plan-import",
		Method:        http.MethodPost,
		Path:          ImportPlansPath,
		Summary:       "Show what importing a Compose file would create",
		Description:   "It creates nothing, and keeps nothing of what it receives. The plan has everything that stops the import, at once.",
		DefaultStatus: http.StatusOK,
		MaxBodyBytes:  maxImport,
		Middlewares:   middlewares,
	}, []failure{permissionDenied, machineNotFound, machineRequired, machineOffline}, func(ctx context.Context, request *struct{ Body ImportSource }) (*planResponse, error) {
		wanted, err := importOf(request.Body)
		if err != nil {
			return nil, err
		}
		plan, err := r.projects.PlanImport(ctx, identityFrom(ctx), wanted)
		if err != nil {
			return nil, err
		}
		return &planResponse{Body: importPlanOf(plan)}, nil
	})

	registerChange(r, huma.Operation{
		OperationID:   "import-project",
		Method:        http.MethodPost,
		Path:          ImportsPath,
		Summary:       "Create a project from a Compose file, as its plan showed it",
		Description:   "The machine downloads every image first, and if one fails, nothing is created. Then it creates every app, and starts each one after the ones that it depends on. If one does not become ready, the others stay, and the ones that need it are created without being started.",
		DefaultStatus: http.StatusAccepted,
		MaxBodyBytes:  maxImport,
		Middlewares:   middlewares,
	}, []failure{permissionDenied, machineNotFound, machineRequired, machineOffline, planChanged, tooManyProjects}, operationOf, func(ctx context.Context, by access.Identity, request *struct{ Body NewImport }) (project.Operation, error) {
		wanted, err := importOf(request.Body.ImportSource)
		if err != nil {
			return project.Operation{}, err
		}
		return r.projects.Import(ctx, by, wanted, request.Body.Plan)
	})
}

// importOf returns what a caller sent as the server uses it.
func importOf(sent ImportSource) (project.NewImport, error) {
	wanted := project.NewImport{
		Machine: string(sent.Machine), Passwords: map[string]app.Hidden{},
	}
	wanted.Source, wanted.Choices = sent.ForConverter()
	if sizeOf(wanted.Source) > compose.MaxSize {
		return project.NewImport{}, InvalidField("body.beside", errors.New("the Compose file and the files beside it have more than 4 MiB together"))
	}
	for i, credential := range sent.Registries {
		at, registry := fmt.Sprintf("body.registries[%d].registry", i), string(credential.Registry)
		if err := InvalidField(at, credential.Registry.Check()); err != nil {
			return project.NewImport{}, err
		}
		if _, isThere := wanted.Passwords[registry]; isThere {
			return project.NewImport{}, InvalidField(at, errors.New("the registry is there twice, and a project has only one credential for each"))
		}
		wanted.Choices.Registries[registry] = string(credential.User)
		wanted.Passwords[registry] = credential.Password
	}
	return wanted, nil
}

func sizeOf(source compose.Source) int {
	size := len(source.File)
	for _, found := range source.Found {
		size += len(found.Content)
	}
	return size
}

// ForConverter returns the source and the choices as the converter takes them. Whoever
// collects the files uses it too, so the paths that the plan needs are the same for both.
func (s ImportSource) ForConverter() (compose.Source, compose.Choices) {
	return s.source(), s.Choices.forConverter()
}

func (s ImportSource) source() compose.Source {
	source := compose.Source{
		File: s.File, Folder: s.Folder, Override: s.Override,
		Found: map[string]compose.Found{}, Values: map[string]compose.Answer{},
	}
	for _, file := range s.Beside {
		source.Found[file.Path] = compose.Found{Kind: compose.FoundKind(file.Kind), Content: file.Content, Executable: file.Executable}
	}
	for _, value := range s.Values {
		source.Values[value.Name] = compose.Answer{Value: value.Value, Generated: value.Generated}
	}
	return source
}

func (c ImportCorrection) forConverter() compose.Choices {
	choices := compose.Choices{
		Project: string(c.Project), Without: c.Without, Secrets: c.Secrets, NotSecrets: c.NotSecrets,
		Jobs: c.Jobs, NotJobs: c.NotJobs, Registries: map[string]string{},
	}
	for _, folder := range c.Folders {
		choices.Folders = append(choices.Folders, compose.FolderChoice{Path: folder.Path, Use: compose.FolderUse(folder.Use)})
	}
	for _, port := range c.Ports {
		choices.Ports = append(choices.Ports, compose.PortChoice(port))
	}
	return choices
}

// importPlanOf is the only way of a plan to an answer. It takes from each app and each text
// only what Shown has.
func importPlanOf(p project.ImportPlan) ImportPlan {
	plan := ImportPlan{
		Project: p.Project, Machine: MachineName(p.Machine), Importable: len(p.Stops) == 0 && len(p.Missing) == 0, Mark: p.Mark,
		Apps: []PlannedApp{},
		Volumes: each(p.Volumes, func(v compose.Volume) PlannedVolume {
			return PlannedVolume{Name: v.Name, Folder: v.Folder.Shown(), Apps: v.Apps}
		}),
		Secrets: each(p.Secrets, func(s compose.Secret) PlannedSecret {
			return PlannedSecret{Name: s.Name, From: ValueOrigin(s.From), Apps: s.Apps}
		}),
		Registries: each(p.Registries, func(r compose.Registry) PlannedRegistry {
			return PlannedRegistry{Registry: RegistryName(r.Name), User: RegistryUser(r.User), Apps: r.Apps}
		}),
		Missing: each(p.Missing, func(m compose.Missing) MissingValue {
			return MissingValue{Name: m.Name, Secret: m.Secret, Services: each(m.Services, func(s string) string { return s }), MayBePath: m.MayBePath}
		}),
		Stops: each(p.Stops, findingOf), Differences: each(p.Differences, findingOf),
		Warnings: each(p.Warnings, findingOf), Choices: each(p.Choices, findingOf),
	}
	for i := range p.Apps {
		plan.Apps = append(plan.Apps, plannedAppOf(&p.Apps[i]))
	}
	return plan
}

func findingOf(f compose.Finding) Finding {
	return Finding{Service: f.Service, Option: f.Key, Text: f.Text, Fixes: f.Options}
}

func plannedAppOf(a *compose.App) PlannedApp {
	planned := PlannedApp{Name: a.Name, Document: a.Shown}
	planned.Document.Files = nil
	for i, file := range a.Shown.Files {
		planned.Files = append(planned.Files, PlannedFile{Path: file.Path, From: a.Document.Files[i].From.Shown(), Executable: file.Executable})
	}
	for _, option := range a.Hidden {
		planned.Hidden = append(planned.Hidden, HiddenOption(option))
	}
	return planned
}
