package compose

import (
	"cmp"
	"errors"
	"fmt"
	"math"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/enzopita/nori/internal/app"
)

// anyImage is for a document with only some options, because every document has an image.
const anyImage = "nori"

// documentOption is an option of a service as the document of its app gets it.
type documentOption struct {
	key   said // of the service, or empty if what the document says is wrong with it names the key
	about said // which one it is, for a person, if the key does not say it
	to    func(*app.Document)
}

// createDocuments gives each app the document that it is created with. It stops the
// import for each option that no app can have, by the rules of that document.
func (c *converter) createDocuments() {
	sizes := map[string]int{}
	for _, s := range c.secrets {
		sizes[s.name] = len(s.value)
	}
	check := func(document app.Document) error {
		err := document.Check()
		if err == nil {
			err = document.CheckSecrets(sizes)
		}
		if errors.Is(err, app.ErrSecretProgram) || errors.Is(err, app.ErrSecretCheck) {
			return nil // checkPrograms stopped the import already, with the option that corrects it
		}
		return err
	}
	for _, name := range c.names {
		planned := c.apps[name]
		plan := view{isPlan: true}
		for _, option := range c.optionsOf(name, &plan) {
			option.to(&planned.Shown)
		}
		planned.Hidden = plan.hidden
		whole, areFine := &planned.Created.Document, true
		whole.Image = anyImage
		for _, option := range c.optionsOf(name, &view{}) {
			// One at a time, because the document only says what is wrong with the first one.
			one := app.Document{Image: anyImage}
			option.to(&one)
			if err := check(one); err != nil {
				c.stop(name, cmp.Or(option.key, keyOf(err)), option.about+reasonOf(err))
				areFine = false
			}
			option.to(whole)
		}
		if err := check(*whole); areFine && err != nil { // each one is fine without the others
			c.stop(name, keyOf(err), reasonOf(err))
		}
		c.warnOfRelaxed(name)
	}
}

// warnOfRelaxed says which options of a service take away protections, or can do it if the
// .env decides. Whoever has the project cannot change its app then.
func (c *converter) warnOfRelaxed(name string) {
	const relaxes said = "it relaxes a protection that Nori gives to every app, so each change of the app needs admin permission over the whole installation"
	warn := func(key said, isRelaxed bool, given []string) {
		switch {
		case isRelaxed:
			c.warn(name, key, relaxes)
		case len(given) != 0:
			c.warn(name, key, say("depending on the value of %s, %s", listed(given), relaxes))
		}
	}
	d, shown := &c.apps[name].Document, app.Document{}
	for _, capability := range d.AddCapabilities {
		if !capability.has(givenPart) {
			shown.AddCapabilities = append(shown.AddCapabilities, capability.Value())
		}
	}
	warn("cap_add", shown.Relaxed().Any(), joined(d.AddCapabilities...).Hidden())
	warn("security_opt", d.GainNewPrivileges.Value && len(d.GainNewPrivileges.Given) == 0, d.GainNewPrivileges.Given)
}

// view is how the values of a service go to a document: all of them, or for the plan only
// what it can show.
type view struct {
	isPlan bool
	hidden []Hidden
}

func (v *view) text(text Text) string {
	if v.isPlan {
		return text.Shown()
	}
	return text.Value()
}

// words returns texts that can have secrets. No list is not the same as an empty one.
func (v *view) words(texts []Text) []string {
	if texts == nil {
		return nil
	}
	all := make([]string, 0, len(texts))
	for _, text := range texts {
		all = append(all, text.write(v.isPlan))
	}
	return all
}

// numberIn returns a number, or 0 if the plan has to hide it. The view then has its option.
func numberIn[T any](v *view, option string, number Number[T]) T {
	if !v.isPlan || len(number.Given) == 0 {
		return number.Value
	}
	v.hidden = append(v.hidden, Hidden{option, number.Given})
	var nothing T
	return nothing
}

// optionsOf returns the options of a service, each one for the document of its app. No
// other function turns a service into what the plan shows and what an import creates.
func (c *converter) optionsOf(name string, v *view) []documentOption {
	d := &c.apps[name].Document
	var all []documentOption
	add := func(key said, to func(*app.Document)) { all = append(all, documentOption{key: key, to: to}) }

	add("", func(document *app.Document) { document.Job = d.Job })
	if d.Image.Value() != "" { // or the plan says already why it has none
		add("image", func(document *app.Document) { document.Image = v.text(d.Image) })
	}
	for _, variable := range d.Variables {
		add(say("environment.%s", written(variable.Name)), func(document *app.Document) {
			if document.Variables == nil {
				document.Variables = map[string]string{}
			}
			document.Variables[variable.Name] = variable.Value.write(v.isPlan)
		})
	}
	add("entrypoint", func(document *app.Document) { document.Entrypoint = v.words(d.Entrypoint) })
	add("command", func(document *app.Document) { document.Command = v.words(d.Command) })
	for i, file := range d.SecretFiles {
		at := fmt.Sprintf("secret_files.%d.", i)
		all = append(all, documentOption{key: "secrets", about: say("%s: ", file.Path), to: func(document *app.Document) {
			made := app.SecretFile{
				Secret: file.Secret, Path: v.text(file.Path), User: numberIn(v, at+"user", idOf(file.User)), Group: numberIn(v, at+"group", idOf(file.Group)),
			}
			mode := numberIn(v, at+"mode", file.Mode)
			if !v.isPlan || len(file.Mode.Given) == 0 { // otherwise, the plan hides it
				made.Mode = fmt.Sprintf("%04o", mode)
			}
			document.SecretFiles = append(document.SecretFiles, made)
		}})
	}
	add("ports", func(document *app.Document) {
		for i, port := range d.Ports {
			at := fmt.Sprintf("ports.%d.", i)
			document.Ports = append(document.Ports, app.Port{Container: numberIn(v, at+"container", port.Container), Machine: numberIn(v, at+"machine", port.Machine)})
		}
	})
	add("user", func(document *app.Document) { document.User = v.text(d.User) })
	add("working_dir", func(document *app.Document) { document.WorkingDirectory = v.text(d.WorkingDirectory) })
	add(c.limitKey(name, "mem_limit", "memory"), func(document *app.Document) { document.Memory = numberIn(v, "memory", d.Memory) })
	add(c.limitKey(name, "cpus", "cpus"), func(document *app.Document) { document.CPUs = numberIn(v, "cpus", d.CPUs) })
	add(c.limitKey(name, "pids_limit", "pids"), func(document *app.Document) { document.Processes = numberIn(v, "processes", d.Processes) })
	add("shm_size", func(document *app.Document) { document.ShmSize = numberIn(v, "shm_size", d.ShmSize) })
	for i, folder := range d.Tmpfs {
		add("tmpfs", func(document *app.Document) {
			size := numberIn(v, fmt.Sprintf("tmpfs.%d.size", i), folder.Size)
			document.Tmpfs = append(document.Tmpfs, app.Tmpfs{Folder: v.text(folder.Folder), Size: size, Mode: v.text(folder.Mode)})
		})
	}
	for i, limit := range d.Ulimits {
		at := fmt.Sprintf("ulimits.%d.", i)
		add(say("ulimits.%s", written(limit.Name)), func(document *app.Document) {
			soft, hard := numberIn(v, at+"soft", limit.Soft), numberIn(v, at+"hard", limit.Hard)
			document.Ulimits = append(document.Ulimits, app.Ulimit{Name: limit.Name, Soft: int64(soft), Hard: int64(hard)})
		})
	}
	add("init", func(document *app.Document) { document.Init = numberIn(v, "init", d.Init) })
	add("read_only", func(document *app.Document) { document.ReadOnly = numberIn(v, "read_only", d.ReadOnly) })
	for _, capability := range d.AddCapabilities {
		add("cap_add", func(document *app.Document) {
			document.AddCapabilities = append(document.AddCapabilities, v.text(capability))
		})
	}
	for _, capability := range d.DropCapabilities {
		add("cap_drop", func(document *app.Document) {
			document.DropCapabilities = append(document.DropCapabilities, v.text(capability))
		})
	}
	add("security_opt", func(document *app.Document) {
		document.GainNewPrivileges = numberIn(v, "gain_new_privileges", d.GainNewPrivileges)
	})
	for _, host := range d.ExtraHosts {
		add("extra_hosts", func(document *app.Document) {
			document.ExtraHosts = append(document.ExtraHosts, app.ExtraHost{Name: v.text(host.Name), Address: v.text(host.Address)})
		})
	}
	add("stop_signal", func(document *app.Document) { document.StopSignal = v.text(d.StopSignal) })
	add("stop_grace_period", func(document *app.Document) {
		document.StopTimeout = timeText(numberIn(v, "stop_timeout", d.StopTimeout))
	})
	for i, file := range d.Files {
		all = append(all, documentOption{about: say("%s: ", file.Path), to: func(document *app.Document) {
			made := app.File{Path: v.text(file.Path), Executable: numberIn(v, fmt.Sprintf("files.%d.executable", i), file.Executable)}
			if !v.isPlan {
				made.Content = file.Content
			}
			document.Files = append(document.Files, made)
		}})
	}
	for _, volume := range d.Volumes {
		all = append(all, documentOption{key: "volumes", about: say("%s: ", volume.Folder), to: func(document *app.Document) {
			document.Volumes = append(document.Volumes, app.UsedVolume{Name: volume.Volume, Folder: path.Clean(v.text(volume.Folder))})
		}})
	}
	check := d.HealthCheck
	if !v.isPlan {
		check = check.created()
	}
	if check != nil {
		add("", func(document *app.Document) {
			const at = "health_check."
			document.HealthCheck = &app.HealthCheck{
				Disabled: numberIn(v, at+"disabled", check.Disabled), Test: v.words(check.Test),
				Interval: timeText(numberIn(v, at+"interval", check.Interval)), Timeout: timeText(numberIn(v, at+"timeout", check.Timeout)),
				StartPeriod: timeText(numberIn(v, at+"start_period", check.StartPeriod)),
				Retries:     int(min(numberIn(v, at+"retries", check.Retries), math.MaxInt32)),
			}
		})
	}
	add("depends_on", func(document *app.Document) { document.Dependencies = d.Dependencies })
	return all
}

// invalidID is a number that no user and no group of a document can have.
const invalidID = -1

// idOf returns the number of a user or of a group, or invalidID if the text is none.
func idOf(text Text) Number[int] {
	id, err := strconv.Atoi(cmp.Or(text.Value(), "0"))
	if err != nil {
		id = invalidID
	}
	return Number[int]{id, text.Hidden()}
}

// timeText is a time as a document has it, or empty if the file gives none.
func timeText(value time.Duration) string {
	if value == 0 {
		return ""
	}
	return value.String()
}

// limitKey returns which of the two keys gave a service one of its limits.
func (c *converter) limitKey(name string, own, ofDeploy said) said {
	if c.services[name][string(own)] != nil {
		return own
	}
	return say("deploy.resources.limits.%s", ofDeploy)
}

// reasonOf returns why no app can have an option. It never has the value of the option.
func reasonOf(err error) said {
	if errors.Is(err, app.ErrCharacter) {
		return reason(app.ErrCharacter)
	}
	if invalid, ok := errors.AsType[app.InvalidError](err); ok {
		return reason(invalid.Reason)
	}
	return reason(err)
}

// keyOf returns the key of a service for the option of a document that an error is about,
// or nothing for the files, which several keys give.
func keyOf(err error) said {
	invalid, _ := errors.AsType[app.InvalidError](err)
	option, inside, _ := strings.Cut(invalid.Option, ".")
	option, _, _ = strings.Cut(option, "[")
	switch option {
	case "variables":
		return "environment"
	case "add_capabilities":
		return "cap_add"
	case "drop_capabilities":
		return "cap_drop"
	case "files":
		return ""
	case "secret_files":
		return "secrets"
	case "health_check":
		return written(strings.TrimSuffix("healthcheck."+inside, "."))
	case "dependencies":
		return "depends_on"
	default:
		return written(option)
	}
}

// cleaned returns the path of something in an app without a / at the end, or anything
// else that Docker takes away.
func (o option) cleaned(target string) Text {
	clean := path.Clean(target)
	if strings.HasPrefix(target, clean) {
		return o.text(target).slice(0, len(clean))
	}
	return o.changed(clean)
}

// capabilities returns capabilities by the names that a document has.
func (o option) capabilities(names []string) []Text {
	var all []Text
	for _, given := range names {
		if name := app.CapabilityName(given); name != given {
			all = append(all, o.changed(name))
			continue
		}
		all = append(all, o.text(given))
	}
	return all
}
