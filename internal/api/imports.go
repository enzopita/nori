package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"runtime/debug"
	"strconv"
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

// WaitCondition is what an app waits for.
type WaitCondition string

// Schema lists the conditions.
func (WaitCondition) Schema(huma.Registry) *huma.Schema {
	return enumOf(app.UntilStarted, app.UntilHealthy, app.UntilEndedWell)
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
	Name              string              `json:"name" doc:"Name of the app"`
	Job               bool                `json:"job" doc:"Whether it is a job, which runs once"`
	Image             string              `json:"image" doc:"Image of the app"`
	Entrypoint        *[]string           `json:"entrypoint,omitempty" doc:"What the container runs, before the command. An empty list is none, not even the one of the image"`
	Command           *[]string           `json:"command,omitempty" doc:"Command of the container. An empty list is none, not even the one of the image"`
	Variables         []PlannedVariable   `json:"variables,omitempty" doc:"Variables, by name"`
	Volumes           []PlannedMount      `json:"volumes,omitempty" doc:"Volumes in the folders of the app"`
	Files             []PlannedFile       `json:"files,omitempty" doc:"Configuration files, without what they have"`
	SecretFiles       []PlannedSecretFile `json:"secret_files,omitempty" doc:"Secrets that the app has as files"`
	Ports             []PlannedPort       `json:"ports,omitempty" doc:"Ports that open on 127.0.0.1 of the machine"`
	HealthCheck       *PlannedHealthCheck `json:"health_check,omitempty" doc:"How to find out whether the app works"`
	Dependencies      []PlannedDependency `json:"dependencies,omitempty" doc:"Apps that have to get somewhere before this one starts"`
	User              string              `json:"user,omitempty" doc:"User of the container"`
	WorkingDirectory  string              `json:"working_directory,omitempty" doc:"Folder where the command runs"`
	Memory            int64               `json:"memory,omitempty" doc:"Limit of memory, in bytes"`
	CPUs              float64             `json:"cpus,omitempty" doc:"Limit of CPUs"`
	Processes         int64               `json:"processes,omitempty" doc:"Limit of processes"`
	ShmSize           int64               `json:"shm_size,omitempty" doc:"Size of /dev/shm, in bytes"`
	Tmpfs             []PlannedTmpfs      `json:"tmpfs,omitempty" doc:"Folders in memory"`
	Ulimits           []PlannedUlimit     `json:"ulimits,omitempty" doc:"Limits of the kernel for its processes"`
	Init              bool                `json:"init,omitempty" doc:"Whether a small program takes care of the processes that end"`
	ReadOnly          bool                `json:"read_only,omitempty" doc:"Whether the app cannot write in the files of its image"`
	ExtraHosts        []PlannedHost       `json:"extra_hosts,omitempty" doc:"Names that the app finds at an address"`
	StopSignal        string              `json:"stop_signal,omitempty" doc:"Signal that stops the app"`
	StopTimeout       string              `json:"stop_timeout,omitempty" doc:"How long the app has to stop, such as 1m30s"`
	AddCapabilities   []string            `json:"add_capabilities,omitempty" doc:"Capabilities that the app has besides the ones of every app"`
	DropCapabilities  []string            `json:"drop_capabilities,omitempty" doc:"Capabilities that the app does not have"`
	GainNewPrivileges bool                `json:"gain_new_privileges,omitempty" doc:"Whether no-new-privileges is off"`
	Hidden            []HiddenOption      `json:"hidden,omitempty" doc:"Options that are not here because the .env gives them"`
}

// HiddenOption is an option that is not text, with a value that the plan does not show.
type HiddenOption struct {
	Option    string   `json:"option" doc:"Option of the app, such as memory, init or ports.0.machine"`
	Variables []string `json:"variables" doc:"Names of the variables that give it"`
}

// PlannedVariable is a variable of an app.
type PlannedVariable struct {
	Name  string `json:"name" doc:"Name of the variable"`
	Value string `json:"value" doc:"Its value, with the names of what is not shown. $${ is the text ${"`
}

// PlannedMount is a volume in a folder of an app.
type PlannedMount struct {
	Volume string `json:"volume" doc:"Name of the volume"`
	Folder string `json:"folder" doc:"Folder in the container"`
}

// PlannedFile is a configuration file of an app.
type PlannedFile struct {
	Path       string `json:"path" doc:"Path in the container"`
	From       string `json:"from,omitempty" doc:"Path beside the Compose file. It is missing if the Compose file has the content"`
	Executable bool   `json:"executable,omitempty" doc:"Whether a program can run it"`
}

// PlannedSecretFile is a secret that an app has as a file.
type PlannedSecretFile struct {
	Secret string `json:"secret" doc:"Name of the secret"`
	Path   string `json:"path" doc:"Path in the container"`
	User   string `json:"user,omitempty" doc:"ID of its user in the container. It is root if this is missing"`
	Group  string `json:"group,omitempty" doc:"ID of its group in the container. It is root if this is missing"`
	Mode   string `json:"mode,omitempty" doc:"Who can read it, in octal, such as 0444"`
}

// PlannedPort is a port of an app that opens on 127.0.0.1 of its machine.
type PlannedPort struct {
	Container int `json:"container,omitempty" doc:"Port where the app listens in its container, over TCP"`
	Machine   int `json:"machine,omitempty" doc:"Port of 127.0.0.1 of the machine that leads there"`
}

// PlannedHealthCheck says how to find out whether an app works.
type PlannedHealthCheck struct {
	Disabled    bool     `json:"disabled,omitempty" doc:"Whether there is none, not even the one of the image"`
	Test        []string `json:"test,omitempty" doc:"What to run. It starts with CMD, or with CMD-SHELL for a shell to run it"`
	Interval    string   `json:"interval,omitempty" doc:"Time between two checks, such as 30s"`
	Timeout     string   `json:"timeout,omitempty" doc:"How long a check can take"`
	StartPeriod string   `json:"start_period,omitempty" doc:"How long failures do not count after the start"`
	Retries     uint64   `json:"retries,omitempty" doc:"How many failures in a row make the app unhealthy"`
}

// PlannedDependency is an app that another one waits for.
type PlannedDependency struct {
	App   string        `json:"app" doc:"Name of the app"`
	Until WaitCondition `json:"until" doc:"What to wait for"`
}

// PlannedTmpfs is a folder in memory.
type PlannedTmpfs struct {
	Folder string `json:"folder" doc:"Folder in the container"`
	Size   int64  `json:"size,omitempty" doc:"How many bytes it can have"`
	Mode   string `json:"mode,omitempty" doc:"Who can use it, as chmod takes it"`
}

// PlannedUlimit is a limit of the kernel.
type PlannedUlimit struct {
	Name string `json:"name" doc:"Name of the limit, such as nofile"`
	Soft int    `json:"soft,omitempty" doc:"Limit at the start"`
	Hard int    `json:"hard,omitempty" doc:"Limit up to which the app can raise the other"`
}

// PlannedHost is a name that an app finds at an address.
type PlannedHost struct {
	Name    string `json:"name" doc:"Name"`
	Address string `json:"address" doc:"Address, or host-gateway for the machine"`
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

// importPlanOf is the only way of a plan to an answer. It takes from each text only
// what Shown gives, and leaves out the numbers of the .env.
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

// hiddenOptions are the options that the plan of an app does not show.
type hiddenOptions []HiddenOption

// shownNumber returns a number of a plan, or 0 if the plan has to hide it. It then says
// so in hidden.
func shownNumber[T any](hidden *hiddenOptions, option string, number compose.Number[T]) T {
	if len(number.Given) == 0 {
		return number.Value
	}
	*hidden = append(*hidden, HiddenOption{Option: option, Variables: number.Given})
	var nothing T
	return nothing
}

func shownTime(hidden *hiddenOptions, option string, number compose.Number[time.Duration]) string {
	if shown := shownNumber(hidden, option, number); shown != 0 {
		return shown.String()
	}
	return ""
}

func shownTexts(texts []compose.Text) []string {
	if len(texts) == 0 {
		return nil
	}
	return each(texts, compose.Text.Shown)
}

// shownWords is shownTexts for what can be empty on purpose.
func shownWords(texts []compose.Text) *[]string {
	if texts == nil {
		return nil
	}
	words := each(texts, compose.Text.Shown)
	return &words
}

func plannedAppOf(a *compose.App) PlannedApp {
	d := &a.Document
	var hidden hiddenOptions
	planned := PlannedApp{
		Name: a.Name, Job: d.Job, Image: d.Image.Shown(), Entrypoint: shownWords(d.Entrypoint), Command: shownWords(d.Command),
		User: d.User.Shown(), WorkingDirectory: d.WorkingDirectory.Shown(),
		Memory: shownNumber(&hidden, "memory", d.Memory), CPUs: shownNumber(&hidden, "cpus", d.CPUs),
		Processes: shownNumber(&hidden, "processes", d.Processes), ShmSize: shownNumber(&hidden, "shm_size", d.ShmSize),
		Init: shownNumber(&hidden, "init", d.Init), ReadOnly: shownNumber(&hidden, "read_only", d.ReadOnly), StopSignal: d.StopSignal.Shown(), StopTimeout: shownTime(&hidden, "stop_timeout", d.StopTimeout),
		AddCapabilities: shownTexts(d.AddCapabilities), DropCapabilities: shownTexts(d.DropCapabilities),
		GainNewPrivileges: shownNumber(&hidden, "gain_new_privileges", d.GainNewPrivileges),
	}
	for _, v := range d.Variables {
		planned.Variables = append(planned.Variables, PlannedVariable{Name: v.Name, Value: v.Value.Shown()})
	}
	for _, m := range d.Volumes {
		planned.Volumes = append(planned.Volumes, PlannedMount{Volume: m.Volume, Folder: m.Folder.Shown()})
	}
	for i, f := range d.Files {
		planned.Files = append(planned.Files, PlannedFile{
			Path: f.Path.Shown(), From: f.From.Shown(), Executable: shownNumber(&hidden, "files."+strconv.Itoa(i)+".executable", f.Executable),
		})
	}
	for i, f := range d.SecretFiles {
		file := PlannedSecretFile{Secret: f.Secret, Path: f.Path.Shown(), User: f.User.Shown(), Group: f.Group.Shown()}
		if mode := shownNumber(&hidden, "secret_files."+strconv.Itoa(i)+".mode", f.Mode); mode != 0 {
			file.Mode = "0" + strconv.FormatInt(mode, 8)
		}
		planned.SecretFiles = append(planned.SecretFiles, file)
	}
	for i, p := range d.Ports {
		at := "ports." + strconv.Itoa(i)
		planned.Ports = append(planned.Ports, PlannedPort{
			Container: shownNumber(&hidden, at+".container", p.Container), Machine: shownNumber(&hidden, at+".machine", p.Machine),
		})
	}
	if h := d.HealthCheck; h != nil {
		planned.HealthCheck = &PlannedHealthCheck{
			Disabled: shownNumber(&hidden, "health_check.disabled", h.Disabled), Test: shownTexts(h.Test), Interval: shownTime(&hidden, "health_check.interval", h.Interval),
			Timeout: shownTime(&hidden, "health_check.timeout", h.Timeout), StartPeriod: shownTime(&hidden, "health_check.start_period", h.StartPeriod),
			Retries: shownNumber(&hidden, "health_check.retries", h.Retries),
		}
	}
	for _, dependency := range d.Dependencies {
		planned.Dependencies = append(planned.Dependencies, PlannedDependency{App: dependency.App, Until: WaitCondition(dependency.Until)})
	}
	for i, t := range d.Tmpfs {
		planned.Tmpfs = append(planned.Tmpfs, PlannedTmpfs{
			Folder: t.Folder.Shown(), Size: shownNumber(&hidden, "tmpfs."+strconv.Itoa(i)+".size", t.Size), Mode: t.Mode.Shown(),
		})
	}
	for i, u := range d.Ulimits {
		at := "ulimits." + strconv.Itoa(i)
		planned.Ulimits = append(planned.Ulimits, PlannedUlimit{
			Name: u.Name, Soft: shownNumber(&hidden, at+".soft", u.Soft), Hard: shownNumber(&hidden, at+".hard", u.Hard),
		})
	}
	for _, h := range d.ExtraHosts {
		planned.ExtraHosts = append(planned.ExtraHosts, PlannedHost{Name: h.Name.Shown(), Address: h.Address.Shown()})
	}
	planned.Hidden = hidden
	return planned
}
