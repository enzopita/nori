package compose

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/compose-spec/compose-go/v2/loader"
	"github.com/compose-spec/compose-go/v2/types"

	"github.com/enzopita/nori/internal/app"
)

// service converts one service of the Compose file.
type service struct {
	*converter
	name       string
	document   *Document
	targets    map[string]said // what is at each path of the app, by the key that puts it there
	hasToBuild bool            // whether its policy says that Docker builds the image each time

	limitsProcesses bool // whether the file says how many processes it can have, or that it has no limit
}

// keyRule says what Nori does with a key of a service.
type keyRule struct {
	convert      func(s *service, key said, value any)
	takesSecrets bool // a secret in it stays one in the app
	differs      said // why Nori ignores it
	stops        said // why it stops the import
}

const (
	noDevices   = "an app has no device of the machine"
	noNamespace = "an app does not share this with the machine"
	oneOfEach   = "Nori runs one container of each app"
	refusesIt   = "Nori accepts no secret here"
	notCompose  = "it is not something that Compose accepts here"
	whenItRuns  = "Nori decides when an app starts again: always, unless someone stops it"
	noLabels    = "Nori reads no labels, such as the ones of Traefik. The ports of an app open only on 127.0.0.1"
)

// serviceKeys has every key that Nori knows. Any other one stops the import.
var serviceKeys = map[string]keyRule{
	"image":             {convert: (*service).image},
	"command":           {convert: (*service).command, takesSecrets: true},
	"entrypoint":        {convert: (*service).command, takesSecrets: true},
	"environment":       {convert: (*service).environment, takesSecrets: true},
	"env_file":          {convert: (*service).envFiles},
	"healthcheck":       {convert: (*service).healthCheck, takesSecrets: true},
	"depends_on":        {convert: (*service).dependsOn},
	"ports":             {convert: (*service).portsOf},
	"volumes":           {convert: (*service).mounts},
	"configs":           {convert: (*service).configs},
	"secrets":           {convert: (*service).secretFilesOf},
	"tmpfs":             {convert: (*service).tmpfs},
	"user":              {convert: (*service).options},
	"working_dir":       {convert: (*service).options},
	"stop_signal":       {convert: (*service).options},
	"stop_grace_period": {convert: (*service).options},
	"init":              {convert: (*service).options},
	"read_only":         {convert: (*service).options},
	"mem_limit":         {convert: (*service).options},
	"cpus":              {convert: (*service).options},
	"pids_limit":        {convert: (*service).options},
	"shm_size":          {convert: (*service).options},
	"ulimits":           {convert: (*service).options},
	"extra_hosts":       {convert: (*service).options},
	"cap_add":           {convert: (*service).options},
	"cap_drop":          {convert: (*service).options},
	"security_opt":      {convert: (*service).options},
	"privileged":        {convert: (*service).options},
	"scale":             {convert: (*service).options},
	"deploy":            {convert: (*service).options},
	"restart":           {convert: (*service).options},
	"network_mode":      {convert: (*service).options},
	"networks":          {convert: (*service).networks},
	"build":             {convert: (*service).build},
	"pull_policy":       {convert: (*service).options},
	"platform":          {convert: (*service).options},
	"container_name":    {differs: "Nori names the containers. The other apps of the project reach this one by the name of the service"},
	"labels":            {differs: noLabels},
	"label_file":        {differs: noLabels},
	"logging":           {differs: "the logs of an app go to the journal of the machine"},
	"expose":            {differs: "the apps of a project reach every port of each other"},
	"devices":           {stops: noDevices},
	"gpus":              {stops: noDevices},
	"pid":               {stops: noNamespace},
	"ipc":               {stops: noNamespace},
	"uts":               {stops: noNamespace},
	"userns_mode":       {stops: noNamespace},
	"hostname":          {stops: "Nori cannot set the host name inside the container. Remove hostname if the app works without it."},
}

// firstKeys are the keys that change what another one means, in the order to read them: the
// environment goes over what the files of env_file say, and with a policy that builds the
// image, build is not only a difference.
var firstKeys = []string{"env_file", "pull_policy"}

// nestedKeys has the keys that Nori knows inside of the ones of a service. A list does
// not count as a level, and * is any name.
var nestedKeys = map[said][]string{
	"healthcheck":             {"test", "interval", "timeout", "retries", "start_period", "disable"},
	"depends_on.*":            {"condition", "restart", "required"},
	"ports":                   {"target", "published", "protocol", "host_ip", "mode", "name", "app_protocol"},
	"volumes":                 {"type", "source", "target", "read_only", "consistency", "bind", "tmpfs", "volume"},
	"volumes.bind":            {"create_host_path", "selinux"},
	"volumes.volume":          {"nocopy", "subpath"},
	"volumes.tmpfs":           {"size", "mode"},
	"configs":                 {"source", "target", "uid", "gid", "mode"},
	"secrets":                 {"source", "target", "uid", "gid", "mode"},
	"env_file":                {"path", "required"},
	"ulimits.*":               {"soft", "hard"},
	"deploy":                  {"mode", "replicas", "labels", "restart_policy", "resources"},
	"deploy.restart_policy":   {"condition", "delay", "max_attempts", "window"},
	"deploy.resources":        {"limits"},
	"deploy.resources.limits": {"cpus", "memory", "pids"},
}

// anyName are the keys of a service whose values have names that a person chose.
var anyName = []said{"depends_on", "ulimits"}

// unknownIn returns the keys inside a value that Nori does not know.
func unknownIn(key said, value any) []said {
	switch value := value.(type) {
	case []any:
		var unknown []said
		for _, item := range value {
			unknown = append(unknown, unknownIn(key, item)...)
		}
		return unknown
	case map[string]any:
		var unknown []said
		for _, name := range slices.Sorted(maps.Keys(value)) {
			inside := say("%s.%s", key, written(name))
			known, isClosed := nestedKeys[key]
			switch {
			case strings.HasPrefix(name, "x-"):
				continue
			case slices.Contains(anyName, key):
				inside = key + ".*"
			case isClosed && !slices.Contains(known, name):
				unknown = append(unknown, inside)
				continue
			}
			unknown = append(unknown, unknownIn(inside, value[name])...)
		}
		return unknown
	default:
		return nil
	}
}

// convertService puts an app in the plan with what a service has.
func (c *converter) convertService(name string) {
	c.apps[name] = &App{Name: name}
	s := &service{converter: c, name: name, document: &c.apps[name].Document, targets: map[string]said{}}
	if err := app.CheckName(name); err != nil {
		c.stop(name, "", say("%s. Give the service another name in the file", reason(err)))
	}
	configuration := c.services[name]
	if configuration["image"] == nil && configuration["build"] == nil {
		c.stop(name, "image", "the service has no image")
	}
	keys := slices.Sorted(maps.Keys(configuration))
	isFirst := func(key string) bool { return slices.Contains(firstKeys, key) }
	for _, key := range append(slices.Clone(firstKeys), slices.DeleteFunc(keys, isFirst)...) {
		value := configuration[key]
		if _, isThere := configuration[key]; !isThere || strings.HasPrefix(key, "x-") {
			continue
		}
		rule, isKnown := serviceKeys[key]
		switch key := written(key); {
		case !isKnown:
			c.stop(name, key, unknownKey)
		case rule.stops != "":
			c.stop(name, key, rule.stops)
		case value == nil: // the service has nothing there
		case rule.differs != "":
			c.differ(name, key, rule.differs)
		default:
			unknown := unknownIn(key, value)
			for _, inside := range slices.Compact(unknown) {
				var reason said = unknownKey
				if inside == "deploy.resources.reservations" && strings.Contains(fmt.Sprint(value), "devices:") {
					reason = noDevices
				}
				c.stop(name, inside, reason)
			}
			if len(unknown) == 0 {
				rule.convert(s, key, value)
			}
		}
	}
	s.checkProcesses()
	slices.SortFunc(s.document.Variables, func(a, b Variable) int { return strings.Compare(a.Name, b.Name) })
}

// stopAt stops the import because of a key of the service.
func (s *service) stopAt(key, text said, options ...said) { s.stop(s.name, key, text, options...) }

// expand replaces the variables of a text of the service. It reports whether the text
// is whole: Compose understands it, and every variable has a value.
func (s *service) expand(key said, text string) (Text, bool) {
	found, err := s.variables(s.name).expand(text)
	if err != nil {
		s.stopAt(key, reason(err))
		return Text{}, false
	}
	s.note(s.name, found)
	return found, !found.has(missingPart)
}

// expandPlain is expand for an option where Nori accepts no secret.
func (s *service) expandPlain(key said, text string) (Text, bool) {
	found, isWhole := s.expand(key, text)
	if !isWhole {
		return Text{}, false
	}
	for _, p := range found.parts {
		if p.kind == secretPart {
			s.stopAt(key, say(refusesIt+", and %s is one", written(p.use.variable)), s.notSecret(p.use.variable)...)
			return Text{}, false
		}
	}
	return found, true
}

// option is what the library of Compose makes of an option of a service.
type option struct {
	*types.ServiceConfig
	texts []Text // every text of the option, with its variables replaced
}

// load gives an option to the library of Compose. It reports whether the option can be
// converted: if not, the plan says why.
func (s *service) load(key said, value any) (option, bool) {
	var loaded option
	isWhole := true
	var replace func(value any) any
	replace = func(value any) any {
		switch value := value.(type) {
		case string:
			text, ok := s.expandPlain(key, value)
			if !ok {
				isWhole = false
				return ""
			}
			loaded.texts = append(loaded.texts, text)
			// The library replaces variables again, and gives the text the type of the option.
			return strings.ReplaceAll(text.Value(), "$", "$$")
		case map[string]any:
			replaced := make(map[string]any, len(value))
			for _, name := range slices.Sorted(maps.Keys(value)) {
				replaced[name] = replace(value[name])
			}
			return replaced
		case []any:
			replaced := make([]any, 0, len(value))
			for _, item := range value {
				replaced = append(replaced, replace(item))
			}
			return replaced
		default:
			return value
		}
	}
	replaced := replace(value)
	if !isWhole {
		return option{}, false
	}
	const only = "service"
	project, err := loader.LoadWithContext(context.Background(), types.ConfigDetails{
		// Without a Config, the library would read a file with this name.
		ConfigFiles: []types.ConfigFile{{Filename: "compose.yaml", Config: map[string]any{
			"services": map[string]any{only: map[string]any{string(key): replaced}},
		}}},
		// Without a mapping, it would use the environment of the server.
		Environment: types.Mapping{},
	}, func(o *loader.Options) {
		o.SetProjectName("nori", true)
		// Each of these opens files that the Compose file names.
		o.SkipInclude, o.SkipExtends, o.SkipResolveEnvironment, o.SkipResolveLabels = true, true, true, true
		o.ResolvePaths = false // it uses the HOME of the server
		o.SkipNormalization, o.SkipConsistencyCheck = true, true
	})
	if err != nil {
		s.stopAt(key, notCompose) // the error can have the value
		return option{}, false
	}
	service := project.Services[only]
	loaded.ServiceConfig = &service
	return loaded, true
}

// canShow reports whether the plan can show a text that it has to show, such as the name
// of what an app gets. If variables of the .env give it, the import stops.
func (s *service) canShow(key said, given []string) bool {
	if len(given) == 0 {
		return true
	}
	s.stopAt(key, say("the plan has to show this, and it never shows the value of %s. Write it in the Compose file", listed(given)))
	return false
}

// givenIn returns the names of the variables of the .env that give one key of an item, which
// load took already.
func (s *service) givenIn(key said, item any, name string) []string {
	configuration, _ := item.(map[string]any)
	text, _ := configuration[name].(string)
	found, _ := s.expandPlain(key, text)
	return found.Hidden()
}

// given returns the names of the variables of the .env that an option has.
func (o option) given() []string {
	var names []string
	for _, text := range o.texts {
		names = withNames(names, text.Hidden())
	}
	return names
}

// withNames returns names with the ones of more that are not there yet.
func withNames(names, more []string) []string {
	for _, name := range more {
		if !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	return names
}

// text finds where a text of an option came from. If that is not clear, the plan hides
// the text when anything in the option has to be hidden.
func (o option) text(value string) Text {
	if value == "" {
		return Text{}
	}
	var found Text
	isFound := false
	for _, text := range o.texts {
		whole := text.Value()
		for at := 0; ; at++ {
			next := strings.Index(whole[at:], value)
			if next < 0 {
				break
			}
			at += next
			if part := text.slice(at, at+len(value)); !isFound || part.has(givenPart) {
				found, isFound = part, true
			}
		}
	}
	if !isFound {
		return o.changed(value)
	}
	return found
}

// changed is a text that the library wrote in its own way, so what it has cannot be
// found in the option.
func (o option) changed(value string) Text {
	if names := o.given(); len(names) != 0 {
		return hidden(names[0], value)
	}
	return literal(value)
}

func number[T any](o option, value T) Number[T] { return Number[T]{value, o.given()} }

func (s *service) image(key said, value any) {
	text, isText := value.(string)
	if !isText {
		s.stopAt(key, notCompose)
		return
	}
	image, isWhole := s.expandPlain(key, text)
	if !isWhole {
		return
	}
	if _, err := app.FullImage(image.Value()); err != nil {
		s.stopAt(key, reason(err))
		return
	}
	s.document.Image = image
}

func (s *service) build(key said, _ any) {
	if s.services[s.name]["image"] == nil {
		s.stopAt(key, "Nori does not build images. Publish the image and give its name in image, or leave the service out", say("--without %s", written(s.name)))
		return
	}
	if !s.hasToBuild { // or the policy stops the import
		s.differ(s.name, key, "Nori builds nothing, and uses the image that the service names")
	}
}

func (s *service) networks(key said, value any) {
	var text said = "the apps of the project share one private network, and the service joins no other"
	var aliases []string
	if networks, isMapping := value.(map[string]any); isMapping {
		for _, name := range slices.Sorted(maps.Keys(networks)) {
			network, _ := networks[name].(map[string]any)
			aliases = append(aliases, textsIn(network["aliases"])...)
		}
	}
	aliases = slices.DeleteFunc(aliases, func(alias string) bool { return alias == s.name })
	if len(aliases) != 0 {
		text = say("%s. The other apps reach it only as %s, and not as %s", text, written(s.name), listed(aliases))
	}
	s.differ(s.name, key, text)
}

// options converts the options that the library reads whole.
func (s *service) options(key said, value any) {
	loaded, ok := s.load(key, value)
	if !ok {
		return
	}
	d := s.document
	switch key {
	case "user":
		d.User = loaded.text(loaded.User)
	case "working_dir":
		d.WorkingDirectory = loaded.cleaned(loaded.WorkingDir)
	case "stop_signal":
		d.StopSignal = loaded.text(loaded.StopSignal)
	case "stop_grace_period":
		if loaded.StopGracePeriod != nil {
			d.StopTimeout = number(loaded, time.Duration(*loaded.StopGracePeriod))
		}
	case "init":
		d.Init = number(loaded, loaded.Init != nil && *loaded.Init)
	case "read_only":
		d.ReadOnly = number(loaded, loaded.ReadOnly)
	case "mem_limit":
		setLimit(s, key, &d.Memory, number(loaded, int64(loaded.MemLimit)))
	case "cpus":
		setLimit(s, key, &d.CPUs, number(loaded, decimal(loaded.CPUS)))
	case "pids_limit":
		setLimit(s, key, &d.Processes, number(loaded, loaded.PidsLimit))
		s.limitsProcesses = true
	case "shm_size":
		d.ShmSize = number(loaded, int64(loaded.ShmSize))
	case "ulimits":
		s.ulimits(loaded)
	case "extra_hosts":
		s.extraHosts(loaded)
	case "cap_add", "cap_drop", "security_opt", "privileged":
		s.protections(key, loaded)
	case "scale":
		if loaded.Scale != nil && *loaded.Scale != 1 {
			s.stopAt(key, oneOfEach)
		}
	case "deploy":
		s.deploy(loaded, value)
	case "restart":
		if !s.restartsAsInDeploy() {
			s.restart(key, loaded.Restart, loaded.given())
		}
	case "network_mode":
		s.networkMode(key, loaded.NetworkMode)
	case "pull_policy":
		s.pullPolicy(key, loaded)
	case "platform":
		s.platform(key, loaded.Platform)
	}
}

// decimal keeps the digits of a number that the library reads with less precision:
// 0.1 stays 0.1.
func decimal(value float32) float64 {
	var exact float64
	if _, err := fmt.Sscan(fmt.Sprint(value), &exact); err != nil {
		return float64(value)
	}
	return exact
}

func (s *service) ulimits(loaded option) {
	for _, name := range slices.Sorted(maps.Keys(loaded.Ulimits)) {
		limit := loaded.Ulimits[name]
		if limit.Single != 0 {
			limit.Soft, limit.Hard = limit.Single, limit.Single
		}
		s.document.Ulimits = append(s.document.Ulimits, Ulimit{
			Name: name, Soft: number(loaded, limit.Soft), Hard: number(loaded, limit.Hard),
		})
	}
}

func (s *service) extraHosts(loaded option) {
	for _, name := range slices.Sorted(maps.Keys(loaded.ExtraHosts)) {
		for _, address := range loaded.ExtraHosts[name] {
			s.document.ExtraHosts = append(s.document.ExtraHosts, ExtraHost{loaded.text(name), loaded.text(address)})
		}
	}
}

// protections converts what gives a service more, or less, than others have.
func (s *service) protections(key said, loaded option) {
	switch key {
	case "cap_add":
		s.document.AddCapabilities = loaded.capabilities(loaded.CapAdd)
	case "cap_drop":
		s.document.DropCapabilities = loaded.capabilities(loaded.CapDrop)
	case "privileged":
		if loaded.Privileged {
			s.stopAt(key, "no app of Nori has control of the machine")
		}
	case "security_opt":
		gains := false
		for _, setting := range loaded.SecurityOpt {
			switch strings.Replace(setting, "=", ":", 1) {
			case "no-new-privileges", "no-new-privileges:true": // as every app of Nori
			case "no-new-privileges:false":
				gains = true
			default:
				s.stopAt(key, "Nori only knows no-new-privileges here")
			}
		}
		s.document.GainNewPrivileges = number(loaded, gains)
	}
}

// deploy converts what is in deploy. The library does not tell a limit of 0 from none, so
// the value of the file says which ones are there.
func (s *service) deploy(loaded option, value any) {
	deploy := loaded.Deploy
	if deploy == nil {
		return
	}
	if len(deploy.Labels) != 0 {
		s.differ(s.name, "deploy.labels", noLabels)
	}
	if deploy.Replicas != nil && *deploy.Replicas != 1 {
		s.stopAt("deploy.replicas", oneOfEach)
	}
	if deploy.Mode != "" && deploy.Mode != "replicated" {
		s.stopAt("deploy.mode", oneOfEach)
	}
	if policy := deploy.RestartPolicy; policy != nil {
		condition := policy.Condition
		if condition == "none" {
			condition = restartNo
		}
		ofFile, _ := value.(map[string]any)
		s.restart("deploy.restart_policy", condition, s.givenIn("deploy", ofFile["restart_policy"], "condition"))
	}
	limits, inFile := deploy.Resources.Limits, limitsOfDeploy(value)
	if limits == nil {
		return
	}
	if inFile["cpus"] != nil {
		setLimit(s, "cpus", &s.document.CPUs, number(loaded, decimal(limits.NanoCPUs.Value())))
	}
	if inFile["memory"] != nil {
		setLimit(s, "mem_limit", &s.document.Memory, number(loaded, int64(limits.MemoryBytes)))
	}
	if inFile["pids"] != nil {
		setLimit(s, "pids_limit", &s.document.Processes, number(loaded, limits.Pids))
		s.limitsProcesses = true
	}
}

// limitsOfDeploy returns the limits in the deploy of a service, as the file has them.
func limitsOfDeploy(deploy any) map[string]any {
	options, _ := deploy.(map[string]any)
	resources, _ := options["resources"].(map[string]any)
	limits, _ := resources["limits"].(map[string]any)
	return limits
}

// setLimit gives an app a limit that the file can say in two places: its own key and
// deploy. As in Compose, 0 is no limit, and two that are not the same are a mistake.
func setLimit[T int64 | float64](s *service, key said, limit *Number[T], wanted Number[T]) {
	if limit.Value != 0 && wanted.Value != 0 && limit.Value != wanted.Value {
		s.stopAt(key, "it is not the same as deploy.resources.limits, and Compose accepts only one limit")
	}
	if wanted.Value != 0 {
		limit.Value = wanted.Value
	}
	limit.Given = withNames(limit.Given, wanted.Given)
}

// checkProcesses says that an app has a limit of processes also if the file wants none. It
// says so too if the .env decides, or whoever reads the plan could tell.
func (s *service) checkProcesses() {
	limit := &s.document.Processes
	if s.limitsProcesses && (limit.Value <= 0 || len(limit.Given) != 0) {
		s.differ(s.name, s.limitKey(s.name, "pids_limit", "pids"), "an app always has a limit of processes and threads, which is 2048 without another one")
	}
	limit.Value = max(limit.Value, 0)
}

// restartsAsInDeploy reports whether deploy says when the service starts again. Compose then
// does not look at restart.
func (s *service) restartsAsInDeploy() bool {
	deploy, _ := s.services[s.name]["deploy"].(map[string]any)
	return deploy["restart_policy"] != nil
}

// restartNo is the restart of a service that Docker never starts again.
const restartNo = "no"

// restart says when Docker starts the service again, and which variables of the .env give it.
func (s *service) restart(key said, restart string, given []string) {
	if restart == restartNo {
		s.runsOnce[s.name] = key
		return
	}
	// With on-failure, nothing says what happens after the service ends well. What the .env
	// gives counts as that too, or the plan would tell which one it is.
	if len(given) == 0 && !strings.HasPrefix(restart, "on-failure") {
		s.runsAlways[s.name] = true
	}
	s.differ(s.name, key, whenItRuns)
}

func (s *service) networkMode(key said, mode string) {
	switch mode {
	case "host":
		s.stopAt(key, "no app of Nori is in the network of the machine")
	case "bridge", "default":
		s.differ(s.name, key, "the apps of the project share one private network")
	default:
		s.stopAt(key, "Nori gives every app the private network of its project")
	}
}
