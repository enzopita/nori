package compose

import (
	"cmp"
	"errors"
	"io"
	"maps"
	"slices"
	"strings"

	"github.com/compose-spec/compose-go/v2/loader"
	"github.com/compose-spec/compose-go/v2/override"
	"github.com/sirupsen/logrus"
	"go.yaml.in/yaml/v4"
)

// converter makes one plan.
type converter struct {
	source  Source
	choices Choices
	machine Machine
	plan    Plan

	file     map[string]any            // the Compose file
	services map[string]map[string]any // the ones that the plan has, as the file has them
	names    []string                  // of those services, in order
	left     map[string]bool           // the ones that --without leaves out

	own      map[string]string // variables that Compose sets by itself, which have nothing to hide
	given    map[string]string // and the ones of the .env and of a person
	origins  map[string]Origin // of the given ones
	promoted map[string]bool   // names that are secrets because of where they are used
	missing  map[string]*Missing
	used     map[string]bool // names of the variables that the services have or use

	secrets     []*secret
	secretFiles []secretFile
	filePaths   map[string][]string // of the files of a service, by its name
	volumes     map[string]*Volume  // by what they come from
	ports       []*wantedPort
	readChecks  map[string]bool // services with a healthcheck that is in the plan, or that says nothing
	unreadPorts map[string]bool // services with a port that the plan does not have, because it has no value or is not valid
	apps        map[string]*App
	runsOnce    map[string]said // services that Docker never starts again, with the key that says so
	runsAlways  map[string]bool // services that Docker always starts again
	wanted      map[string]bool // paths beside the Compose file
	asFiles     map[string]bool // the ones that become files if a folder is there
	usedFolders map[string]bool // of Choices.Folders, by path
}

// Convert returns the plan of a Compose file. It is a function of what it receives, so
// the same file and choices give the same plan.
func Convert(source Source, choices Choices, machine Machine) Plan {
	c := newConverter(source, choices, machine)
	c.convert()
	return c.plan
}

// Paths returns the paths beside a Compose file that its plan needs, for a caller to
// say what is there. None leaves the folder of the file, unless a link there does.
func Paths(source Source, choices Choices) []Wanted {
	c := newConverter(source, choices, Machine{})
	c.convert()
	paths := make([]Wanted, 0, len(c.wanted))
	for _, name := range slices.Sorted(maps.Keys(c.wanted)) {
		paths = append(paths, Wanted{Path: name, HasFiles: c.asFiles[name]})
	}
	return paths
}

func newConverter(source Source, choices Choices, machine Machine) *converter {
	// The library writes warnings to the log of the process, for whoever runs Docker.
	logrus.SetOutput(io.Discard)
	return &converter{
		source: source, choices: choices, machine: machine,
		services: map[string]map[string]any{}, left: map[string]bool{},
		own: map[string]string{}, given: map[string]string{}, origins: map[string]Origin{}, promoted: map[string]bool{},
		missing: map[string]*Missing{}, used: map[string]bool{}, filePaths: map[string][]string{}, volumes: map[string]*Volume{}, unreadPorts: map[string]bool{}, readChecks: map[string]bool{},
		apps: map[string]*App{}, runsOnce: map[string]said{}, runsAlways: map[string]bool{}, wanted: map[string]bool{}, asFiles: map[string]bool{}, usedFolders: map[string]bool{},
	}
}

func (c *converter) convert() {
	if !c.read() {
		return
	}
	c.readEnv()
	c.nameProject()
	c.findFiles()
	c.promote()
	for _, name := range c.names {
		c.convertService(name)
	}
	c.checkChoices()
	c.findJobs()
	c.fitJobs()
	order := c.checkDependencies()
	c.choosePorts()
	c.protectCopies()
	c.nameSecrets()
	c.createDocuments()
	c.finish(order)
}

// findingOf is the only way to a Finding, so nothing gets in one that is not said. Compose
// replaces nothing in the name of a service.
func findingOf(service string, key, text said, options ...said) Finding {
	found := Finding{Service: service, Key: string(key), Text: string(text)}
	for _, option := range options {
		found.Options = append(found.Options, string(option))
	}
	return found
}

func (c *converter) stop(service string, key, text said, options ...said) {
	c.plan.Stops = append(c.plan.Stops, findingOf(service, key, text, options...))
}

// stopOnce is stop for an option of nori import that names nothing in the file. The plan does
// not repeat what the person gave it, which can be a password in the wrong place, so two of
// those would be the same text.
func (c *converter) stopOnce(key, text said) {
	wanted := findingOf("", key, text)
	isSaid := func(f Finding) bool { return f.Service == "" && f.Key == wanted.Key && f.Text == wanted.Text }
	if !slices.ContainsFunc(c.plan.Stops, isSaid) {
		c.plan.Stops = append(c.plan.Stops, wanted)
	}
}

func (c *converter) differ(service string, key, text said) {
	c.plan.Differences = append(c.plan.Differences, findingOf(service, key, text))
}

// warn says once what to know before the import, also if two mounts of a service have the
// same folder.
func (c *converter) warn(service string, key, text said) {
	warning := findingOf(service, key, text)
	isSaid := func(f Finding) bool { return f.Service == service && f.Key == warning.Key && f.Text == warning.Text }
	if !slices.ContainsFunc(c.plan.Warnings, isSaid) {
		c.plan.Warnings = append(c.plan.Warnings, warning)
	}
}

func (c *converter) choose(service string, key, text said, options ...said) {
	c.plan.Choices = append(c.plan.Choices, findingOf(service, key, text, options...))
}

// unknownKey is why a key stops the import.
const unknownKey = "Nori does not know this option"

// read finds the services in the text of the Compose file. It reports whether there is
// anything to convert.
func (c *converter) read() bool {
	decoder := yaml.NewDecoder(strings.NewReader(c.source.File))
	if err := decoder.Decode(&c.file); err != nil && !errors.Is(err, io.EOF) {
		c.stop("", "", notYAML(err))
		return false
	}
	if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
		c.stop("", "", "the file has more than one YAML document, and Nori reads only one")
		return false
	}
	if !hasTextKeys(c.file) {
		c.stop("", "", "a key of the file is not text, such as a number. Put it between quotes")
		return false
	}
	for _, key := range slices.Sorted(maps.Keys(c.file)) {
		switch key {
		case "version", "name", "services", "volumes", "configs", "secrets":
		case "networks":
			c.differ("", "networks", "the apps of the project share one private network, which Nori creates, and no other")
		case "include":
			c.stop("", "include", "Nori reads one Compose file, and this one needs others. Put what they have in this one")
		default:
			if !strings.HasPrefix(key, "x-") {
				c.stop("", written(key), unknownKey)
			}
		}
	}
	services, isMapping := c.file["services"].(map[string]any)
	if !isMapping || len(services) == 0 {
		c.stop("", "services", "the file has no services")
		return false
	}
	for _, name := range slices.Sorted(maps.Keys(services)) {
		service, isMapping := services[name].(map[string]any)
		if !isMapping {
			c.stop(name, "", "it is not a service that Compose accepts")
			continue
		}
		c.services[name] = service
	}
	extended := map[string]map[string]any{}
	for name := range c.services {
		extended[name] = c.extend(name, nil)
	}
	c.services = extended
	c.leaveOut()
	c.names = slices.Sorted(maps.Keys(c.services))
	return true
}

// notYAML says what is wrong with a file, without anything that is in it.
func notYAML(err error) said {
	const text = "the file is not valid YAML"
	if where, ok := errors.AsType[*yaml.LoadError](err); ok && where.Mark.Line > 0 {
		return say("%s, in line %s", said(text), amount(where.Mark.Line))
	}
	return text
}

// extend returns a service with what it has from the one that it extends. The ones that
// extend it are its followers.
func (c *converter) extend(name string, followers []string) map[string]any {
	service := maps.Clone(c.services[name])
	extends, found := service["extends"]
	if !found {
		return service
	}
	delete(service, "extends")
	base, isName := extends.(string)
	if options, isMapping := extends.(map[string]any); isMapping {
		if _, found := options["file"]; found {
			if len(followers) == 0 {
				c.stop(name, "extends", "Nori reads one Compose file, and this service is in another one. Put what it has in this one")
			}
			return service
		}
		base, isName = options["service"].(string)
	}
	_, exists := c.services[base]
	switch {
	case !isName || !exists:
		if len(followers) == 0 {
			c.stop(name, "extends", "the file does not have the service that this one extends")
		}
		return service
	case base == name || slices.Contains(followers, base):
		// Each service of the circle says so, and not the ones that only lead to it.
		if first := append(slices.Clone(followers), name)[0]; first == base {
			c.stop(first, "extends", "this service ends up extending itself")
		}
		return service
	}
	// The library changes what it merges.
	merged, err := override.ExtendService(copyOf(c.extend(base, append(slices.Clone(followers), name))), copyOf(service))
	if err != nil {
		if len(followers) == 0 {
			c.stop(name, "extends", "Compose cannot join this service and the one that it extends")
		}
		return service
	}
	return merged
}

// hasTextKeys reports whether every key in a value is text, as Compose needs.
func hasTextKeys(value any) bool {
	switch value := value.(type) {
	case map[string]any:
		for _, inside := range value {
			if !hasTextKeys(inside) {
				return false
			}
		}
	case map[any]any:
		return false
	case []any:
		return !slices.ContainsFunc(value, func(item any) bool { return !hasTextKeys(item) })
	}
	return true
}

func copyOf(tree map[string]any) map[string]any {
	copied := make(map[string]any, len(tree))
	for key, value := range tree {
		copied[key] = copyOfValue(value)
	}
	return copied
}

func copyOfValue(value any) any {
	switch value := value.(type) {
	case map[string]any:
		return copyOf(value)
	case []any:
		items := make([]any, 0, len(value))
		for _, item := range value {
			items = append(items, copyOfValue(item))
		}
		return items
	default:
		return value
	}
}

// leaveOut takes away the services that a person does not want.
func (c *converter) leaveOut() {
	for _, name := range c.choices.Without {
		if _, exists := c.services[name]; !exists && !c.left[name] {
			c.stopOnce("", "--without names a service that the file does not have")
			continue
		}
		c.left[name] = true
		delete(c.services, name)
	}
	if len(c.services) == 0 && len(c.left) != 0 {
		c.stop("", "services", "--without leaves out every service")
	}
}

// nameProject chooses the name of the project, as Compose does.
func (c *converter) nameProject() {
	text, isText := c.file["name"].(string)
	name, why := c.source.Folder, said("the file does not name the project, so it is %s, as its folder")
	if isText && text != "" {
		why = ""
		found, err := c.variables("").expand(text)
		switch {
		case c.choices.Project != "":
		case err != nil:
			c.stop("", "name", reason(errNotExpandable))
		case !found.isOnlyLiteral():
			// The plan could not show a name that it has to hide.
			c.stop("", "name", "the name of the project uses a variable. Choose the name", "--project <name>")
		default:
			name = found.Value()
			if name != loader.NormalizeProjectName(name) {
				why = "no project can have the name that the file gives, so it is %s"
			}
		}
	}
	c.plan.Project = cmp.Or(c.choices.Project, loader.NormalizeProjectName(name))
	switch {
	case c.plan.Project == "":
		c.stop("", "name", "nothing gives the project a name that Nori accepts. Choose one", "--project <name>")
	case c.choices.Project == "" && why != "":
		c.choose("", "name", say(why, written(c.plan.Project)), "--project <name>")
	}
	if _, isGiven := c.given[projectVariable]; !isGiven {
		c.own[projectVariable] = c.plan.Project
	}
}

// projectVariable is the variable that Compose gives to every file.
const projectVariable = "COMPOSE_PROJECT_NAME"

func (t Text) isOnlyLiteral() bool {
	return !slices.ContainsFunc(t.parts, func(p part) bool { return p.kind != literalPart })
}

// note remembers which variables a text of a service uses.
func (c *converter) note(service string, text Text) {
	for _, p := range text.parts {
		if p.name != "" {
			c.used[p.name] = true
		}
		if p.kind != missingPart {
			continue
		}
		if m := c.lacks(p.name); !slices.Contains(m.Services, service) {
			m.Services = append(m.Services, service)
		}
	}
}

// lacks returns what the plan says about a variable without a value, which it would give to
// the supplied ones.
func (c *converter) lacks(name string, supplied ...string) *Missing {
	if c.missing[name] == nil {
		c.missing[name] = &Missing{Name: name, Secret: c.isSecret("", name, ""), MayBePath: isOfFile(name)}
	}
	if slices.ContainsFunc(supplied, isOfFile) {
		c.missing[name].MayBePath = true
	}
	return c.missing[name]
}

// finish puts in the plan what it lists, in an order that is always the same: the one of
// checkDependencies for the apps.
func (c *converter) finish(order []string) {
	for _, name := range order {
		c.plan.Apps = append(c.plan.Apps, *c.apps[name])
	}
	for _, name := range slices.Sorted(maps.Keys(c.missing)) {
		c.plan.Missing = append(c.plan.Missing, *c.missing[name])
	}
	for _, volume := range c.volumes {
		c.plan.Volumes = append(c.plan.Volumes, *volume)
	}
	slices.SortFunc(c.plan.Volumes, func(a, b Volume) int { return cmp.Compare(a.Name, b.Name) })
	if len(c.volumes) != 0 {
		c.warn("", "volumes", "every volume starts without the data that you have in Docker. It can start with files of the image, as there")
	}
	if len(c.apps) != 0 {
		c.warn("", "volumes", "an image can declare more folders with data. Nori finds out when it downloads the image, and creates a volume for each of them")
	}
	for _, findings := range []*[]Finding{&c.plan.Stops, &c.plan.Differences, &c.plan.Warnings, &c.plan.Choices} {
		for i := range *findings {
			(*findings)[i].Text = c.withoutSecrets((*findings)[i].Text)
		}
		slices.SortStableFunc(*findings, func(a, b Finding) int { return cmp.Compare(a.Service, b.Service) })
	}
}
