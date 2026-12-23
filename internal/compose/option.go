package compose

import (
	"errors"
	"path"
	"strings"

	"github.com/enzopita/nori/internal/app"
)

// anyImage is for a document with only some options, because every document has an image.
const anyImage = "nori"

// settled is an option that the document of an app has already.
type settled struct {
	key   string // of the service
	about string // which one it is, for a person, if the key does not say it
	to    func(*app.Document)
}

// checkOptions stops the import for each option that no app can have. The rules are the
// ones of the document of an app, about what the app receives, so a secret has them too.
func (c *converter) checkOptions() {
	for _, name := range c.names {
		whole, areFine := app.Document{Image: anyImage}, true
		for _, option := range c.settled(name) {
			// One at a time, because the document only says what is wrong with the first one.
			one := app.Document{Image: anyImage}
			option.to(&one)
			if err := one.Check(); err != nil {
				c.stop(name, option.key, option.about+reasonOf(err).Error())
				areFine = false
			}
			option.to(&whole)
		}
		if err := whole.Check(); areFine && err != nil { // each one is fine without the others
			c.stop(name, keyOf(err), reasonOf(err).Error())
		}
		c.warnOfRelaxed(name, whole.Relaxed())
	}
}

// warnOfRelaxed says which options of a service take away protections. Whoever has the
// project cannot change its app then.
func (c *converter) warnOfRelaxed(name string, relaxed app.Relaxed) {
	const relaxes = "it relaxes a protection that Nori gives to every app, so each change of the app needs admin permission over the whole installation"
	if len(relaxed.AddCapabilities) != 0 {
		c.warn(name, "cap_add", relaxes)
	}
	if relaxed.GainNewPrivileges {
		c.warn(name, "security_opt", relaxes)
	}
}

// settled returns the options of a service that the document of an app has already.
func (c *converter) settled(name string) []settled {
	d := &c.apps[name].Document
	var all []settled
	add := func(key string, to func(*app.Document)) { all = append(all, settled{key: key, to: to}) }
	addText := func(key string, text Text, to func(*app.Document) *string) {
		add(key, func(document *app.Document) { *to(document) = text.Value() })
	}

	for _, v := range d.Variables {
		add("environment."+v.Name, func(document *app.Document) {
			if document.Variables == nil {
				document.Variables = map[string]string{}
			}
			document.Variables[v.Name] = received(v.Value)
		})
	}
	// What is missing stops the import already, and would look empty here.
	if areWhole(d.Entrypoint) {
		add("entrypoint", func(document *app.Document) { document.Entrypoint = receivedOf(d.Entrypoint) })
	}
	if areWhole(d.Command) {
		add("command", func(document *app.Document) { document.Command = receivedOf(d.Command) })
	}
	addText("user", d.User, func(document *app.Document) *string { return &document.User })
	addText("working_dir", d.WorkingDirectory, func(document *app.Document) *string { return &document.WorkingDirectory })
	add(c.limitKey(name, "mem_limit", "memory"), func(document *app.Document) { document.Memory = d.Memory.Value })
	add(c.limitKey(name, "cpus", "cpus"), func(document *app.Document) { document.CPUs = d.CPUs.Value })
	add(c.limitKey(name, "pids_limit", "pids"), func(document *app.Document) { document.Processes = d.Processes.Value })
	add("shm_size", func(document *app.Document) { document.ShmSize = d.ShmSize.Value })
	for _, volume := range d.Volumes {
		all = append(all, settled{key: "volumes", about: volume.Folder.Shown() + ": ", to: func(document *app.Document) {
			document.Volumes = append(document.Volumes, app.UsedVolume{Name: volume.Volume, Folder: path.Clean(volume.Folder.Value())})
		}})
	}
	for _, folder := range d.Tmpfs {
		add("tmpfs", func(document *app.Document) {
			document.Tmpfs = append(document.Tmpfs, app.Tmpfs{Folder: folder.Folder.Value(), Size: folder.Size.Value, Mode: folder.Mode.Value()})
		})
	}
	for _, limit := range d.Ulimits {
		add("ulimits."+limit.Name, func(document *app.Document) {
			document.Ulimits = append(document.Ulimits, app.Ulimit{Name: limit.Name, Soft: int64(limit.Soft.Value), Hard: int64(limit.Hard.Value)})
		})
	}
	for _, capability := range d.AddCapabilities {
		add("cap_add", func(document *app.Document) {
			document.AddCapabilities = append(document.AddCapabilities, capability.Value())
		})
	}
	for _, capability := range d.DropCapabilities {
		add("cap_drop", func(document *app.Document) {
			document.DropCapabilities = append(document.DropCapabilities, capability.Value())
		})
	}
	add("security_opt", func(document *app.Document) { document.GainNewPrivileges = d.GainNewPrivileges })
	for _, host := range d.ExtraHosts {
		add("extra_hosts", func(document *app.Document) {
			document.ExtraHosts = append(document.ExtraHosts, app.ExtraHost{Name: host.Name.Value(), Address: host.Address.Value()})
		})
	}
	addText("stop_signal", d.StopSignal, func(document *app.Document) *string { return &document.StopSignal })
	if timeout := d.StopTimeout.Value; timeout != 0 {
		add("stop_grace_period", func(document *app.Document) { document.StopTimeout = timeout.String() })
	}
	for _, file := range d.Files {
		all = append(all, settled{about: file.Path.Shown() + ": ", to: func(document *app.Document) {
			document.Files = append(document.Files, app.File{Path: file.Path.Value(), Content: file.Content, Executable: file.Executable})
		}})
	}
	return all
}

// limitKey returns which of the two keys gave a service one of its limits.
func (c *converter) limitKey(name, own, ofDeploy string) string {
	if c.services[name][own] != nil {
		return own
	}
	return "deploy.resources.limits." + ofDeploy
}

// received is a text as a document has to write it, for the app to receive its value.
func received(text Text) string { return strings.ReplaceAll(text.Value(), "${", "$${") }

func receivedOf(texts []Text) []string {
	if texts == nil {
		return nil
	}
	all := make([]string, 0, len(texts))
	for _, text := range texts {
		all = append(all, received(text))
	}
	return all
}

func areWhole(texts []Text) bool {
	for _, text := range texts {
		if text.has(missingPart) {
			return false
		}
	}
	return true
}

// reasonOf returns why no app can have an option. It never has the value of the option.
func reasonOf(err error) error {
	if invalid, ok := errors.AsType[app.InvalidError](err); ok {
		return invalid.Reason
	}
	return err
}

// keyOf returns the key of a service for the option of a document that an error is about,
// or nothing for the files, which several keys give.
func keyOf(err error) string {
	invalid, _ := errors.AsType[app.InvalidError](err)
	option := invalid.Option
	if end := strings.IndexAny(option, "[."); end >= 0 {
		option = option[:end]
	}
	switch option {
	case "variables":
		return "environment"
	case "add_capabilities":
		return "cap_add"
	case "drop_capabilities":
		return "cap_drop"
	case "files":
		return ""
	default:
		return option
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
