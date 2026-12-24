package compose

import (
	"errors"
	"maps"
	"slices"

	"github.com/compose-spec/compose-go/v2/types"

	"github.com/enzopita/nori/internal/app"
)

func (s *service) dependsOn(key said, value any) {
	loaded, ok := s.load(key, value)
	// What an app waits for is also in the order of the plan and in what becomes a job.
	if !ok || !s.canShow(key, loaded.given()) {
		return
	}
	for _, name := range slices.Sorted(maps.Keys(loaded.DependsOn)) {
		dependency, other := loaded.DependsOn[name], written(name)
		_, exists := s.services[name]
		switch {
		case s.left[name] && !dependency.Required:
			continue
		case s.left[name]:
			s.stopAt(key, say("it needs %s, which --without leaves out. Leave both out, or take %s from depends_on", other, other),
				say("--without %s", written(s.name)))
			continue
		case !exists:
			s.stopAt(key, say("it needs %s, and the file has no such service", other))
			continue
		}
		until := app.UntilStarted
		switch dependency.Condition {
		case types.ServiceConditionHealthy:
			until = app.UntilHealthy
		case types.ServiceConditionCompletedSuccessfully:
			until = app.UntilEndedWell
		}
		if dependency.Restart {
			s.differ(s.name, key, say("a restart of %s does not restart this one", other))
		}
		s.document.Dependencies = append(s.document.Dependencies, app.Dependency{App: name, Until: until})
	}
}

// findJobs says which services become jobs.
func (c *converter) findJobs() {
	because := map[string]said{}
	for _, name := range c.names {
		if key := c.runsOnce[name]; key != "" {
			because[name] = say("%s says that it does not start again", key)
		}
	}
	for _, name := range c.names {
		for _, dependency := range c.apps[name].Document.Dependencies {
			if dependency.Until == app.UntilEndedWell {
				because[dependency.App] = say("%s waits for it to end well", written(name))
			}
		}
	}
	for _, name := range c.choices.NotJobs {
		if because[name] == "" && c.apps[name] != nil {
			c.stop(name, "", "--not-job changes nothing, because it would not become a job")
		}
		delete(because, name)
	}
	for _, name := range c.choices.Jobs {
		if c.apps[name] != nil {
			because[name] = "--job says so"
		}
	}
	for _, name := range slices.Sorted(maps.Keys(because)) {
		c.apps[name].Document.Job = true
		c.choose(name, "", say("it becomes a job, which runs once, because %s", because[name]), c.notJob(name)...)
	}
	c.nameOtherJobs()
}

// notJob returns the option that makes a service be no job, if one does. While a person
// says --job, none does.
func (c *converter) notJob(name string) []said {
	if slices.Contains(c.choices.Jobs, name) {
		return nil
	}
	return []said{say("--not-job %s", written(name))}
}

// nameOtherJobs says which services become apps although they could be jobs, for all that
// the file says.
func (c *converter) nameOtherJobs() {
	var names []string
	var options []said
	for _, name := range c.names {
		if !c.apps[name].Document.Job && !c.runsAlways[name] && !slices.Contains(c.choices.NotJobs, name) {
			names = append(names, name)
			options = append(options, say("--job %s", written(name)))
		}
	}
	if len(names) != 0 {
		c.choose("", "restart", say(
			"the file does not say whether these end by themselves, so each becomes an app, which runs all the time: %s. If one ends, make it a job",
			listed(names)), options...)
	}
}

// fitJobs takes from the plan what no job has, and makes the apps that need a job wait
// until it ends well, which is the only thing that an app can wait for in a job.
func (c *converter) fitJobs() {
	for _, name := range c.names {
		document := &c.apps[name].Document
		if check := document.HealthCheck; document.Job && check != nil {
			document.HealthCheck = nil
			if len(check.Test) != 0 {
				c.differ(name, "healthcheck", "it is left out, because a job runs until it ends, and nothing checks it before that")
			}
		}
		for i := range document.Dependencies {
			dependency := &document.Dependencies[i]
			if dependency.Until == app.UntilStarted && c.apps[dependency.App].Document.Job {
				dependency.Until = app.UntilEndedWell
				c.differ(name, "depends_on", say("it waits until the job %s ends well, and not only until that one starts", written(dependency.App)))
			}
		}
	}
}

// checkDependencies stops the import if an app would wait for what never comes. It returns
// the services, each one after the ones that it needs, or by name if no order has that.
func (c *converter) checkDependencies() []string {
	const key = "depends_on"
	for _, name := range c.names {
		for _, dependency := range c.apps[name].Document.Dependencies {
			other, needed := c.apps[dependency.App].Document, written(dependency.App)
			check := other.HealthCheck.created()
			switch {
			case dependency.Until == app.UntilEndedWell && !other.Job:
				c.stop(name, key, say("it waits for %s to end well, and only a job ends", needed), say("--job %s", needed))
			case dependency.Until == app.UntilHealthy && other.Job:
				c.stop(name, key, say("it waits for %s to be healthy, and %s becomes a job, which never is", needed, needed), c.notJob(dependency.App)...)
			case dependency.Until == app.UntilHealthy && (check == nil || check.Disabled.Value) && !c.hasUnreadCheck(dependency.App):
				c.stop(name, key, say("it waits for %s to be healthy, and that service has no healthcheck", needed))
			}
		}
	}
	order, err := c.inOrder()
	if circle, ok := errors.AsType[app.CircleError](err); ok {
		c.stop(circle.Apps[0], key, say("these services wait for each other: %s", listed(circle.Apps)))
	}
	if err != nil {
		return c.names // the import is stopped, and the plan still shows the apps
	}
	return order
}

// hasUnreadCheck reports whether a service has a healthcheck that Nori could not convert,
// so the plan already says what is wrong with it or which value is missing.
func (c *converter) hasUnreadCheck(service string) bool {
	return c.services[service]["healthcheck"] != nil && !c.readChecks[service]
}

// inOrder returns the services, each one after the ones that it needs, or an
// app.CircleError.
func (c *converter) inOrder() ([]string, error) {
	needs := map[string][]string{}
	for _, name := range c.names {
		needs[name] = nil
		for _, dependency := range c.apps[name].Document.Dependencies {
			needs[name] = append(needs[name], dependency.App)
		}
	}
	return app.InOrder(needs)
}

// checkChoices stops the import if an option of a person changes nothing, because it is
// most likely a typing mistake.
func (c *converter) checkChoices() {
	for _, group := range []struct {
		option said
		names  []string
	}{{"--secret", c.choices.Secrets}, {"--not-secret", c.choices.NotSecrets}} {
		for _, name := range group.names {
			if !c.used[name] {
				c.stopOnce("", group.option+" names a variable that no service has or uses")
			}
		}
	}
	for _, group := range []struct {
		option said
		names  []string
	}{{"--job", c.choices.Jobs}, {"--not-job", c.choices.NotJobs}} {
		for _, name := range group.names {
			if c.services[name] == nil {
				c.stopOnce("", group.option+" names a service that the plan does not have")
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(c.choices.Registries)) {
		registry := Registry{Name: name, User: c.choices.Registries[name]}
		for _, service := range c.names {
			if of, err := app.RegistryOf(c.apps[service].Document.Image.Value()); err == nil && of == name {
				registry.Apps = append(registry.Apps, service)
			}
		}
		if len(registry.Apps) == 0 {
			c.stopOnce("", "--registry names a registry that no image is from")
			continue
		}
		c.plan.Registries = append(c.plan.Registries, registry)
	}
	for _, choice := range c.choices.Folders {
		if !c.usedFolders[choice.Path] {
			c.stopOnce("", "--folder names a folder that no service has")
		}
	}
}
