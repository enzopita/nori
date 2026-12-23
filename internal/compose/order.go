package compose

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/compose-spec/compose-go/v2/types"

	"github.com/enzopita/nori/internal/app"
)

func (s *service) dependsOn(key string, value any) {
	loaded, ok := s.load(key, value)
	if !ok {
		return
	}
	for _, name := range slices.Sorted(maps.Keys(loaded.DependsOn)) {
		dependency := loaded.DependsOn[name]
		_, exists := s.services[name]
		switch {
		case s.left[name] && !dependency.Required:
			continue
		case s.left[name]:
			s.stopAt(key, fmt.Sprintf("it needs %s, which --without leaves out. Leave both out, or take %s from depends_on", name, name), "--without "+s.name)
			continue
		case !exists:
			s.stopAt(key, fmt.Sprintf("it needs %s, and the file has no such service", name))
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
			s.differ(s.name, key, fmt.Sprintf("a restart of %s does not restart this one", name))
		}
		s.document.Dependencies = append(s.document.Dependencies, app.Dependency{App: name, Until: until})
	}
}

// findJobs says which services become jobs.
func (c *converter) findJobs() {
	because := map[string]string{}
	for _, name := range c.names {
		if key := c.runsOnce[name]; key != "" {
			because[name] = key + " says that it does not start again"
		}
	}
	for _, name := range c.names {
		for _, dependency := range c.apps[name].Document.Dependencies {
			if dependency.Until == app.UntilEndedWell {
				because[dependency.App] = name + " waits for it to end well"
			}
		}
	}
	for _, name := range c.choices.NotJobs {
		if because[name] == "" && c.apps[name] != nil {
			c.stop("", "", "--not-job "+name+": it would not become a job, so there is nothing to correct")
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
		var options []string
		if !slices.Contains(c.choices.Jobs, name) { // or it stays one while the person says --job
			options = append(options, "--not-job "+name)
		}
		c.choose(name, "", fmt.Sprintf("it becomes a job, which runs once, because %s", because[name]), options...)
	}
	c.nameOtherJobs()
}

// nameOtherJobs says which services become apps although they could be jobs, for all that
// the file says.
func (c *converter) nameOtherJobs() {
	var names, options []string
	for _, name := range c.names {
		if !c.apps[name].Document.Job && !c.runsAlways[name] && !slices.Contains(c.choices.NotJobs, name) {
			names = append(names, name)
			options = append(options, "--job "+name)
		}
	}
	if len(names) != 0 {
		c.choose("", "restart", fmt.Sprintf(
			"the file does not say whether these end by themselves, so each becomes an app, which runs all the time: %s. If one ends, make it a job",
			strings.Join(names, ", ")), options...)
	}
}

// checkDependencies stops the import if an app would wait for what never comes.
func (c *converter) checkDependencies() {
	const key = "depends_on"
	for _, name := range c.names {
		if len(c.apps[name].Document.Dependencies) > app.MaxDependencies {
			c.stop(name, key, fmt.Sprintf("it needs too many other services: an app can depend on at most %d others", app.MaxDependencies))
		}
		for _, dependency := range c.apps[name].Document.Dependencies {
			other := c.apps[dependency.App].Document
			switch {
			case dependency.Until == app.UntilEndedWell && !other.Job:
				c.stop(name, key, fmt.Sprintf("it waits for %s to end well, and only a job ends", dependency.App), "--job "+dependency.App)
			case dependency.Until == app.UntilHealthy && (other.HealthCheck == nil || other.HealthCheck.Disabled) && !c.isIncomplete(dependency.App, "healthcheck"):
				c.stop(name, key, fmt.Sprintf("it waits for %s to be healthy, and that service has no healthcheck", dependency.App))
			}
		}
	}
	_, err := c.inOrder()
	if circle, ok := errors.AsType[app.CircleError](err); ok {
		c.stop(circle.Apps[0], key, "these services wait for each other: "+strings.Join(circle.Apps, ", "))
	}
}

// isIncomplete reports whether the plan already says why it does not have an option of a
// service.
func (c *converter) isIncomplete(service, key string) bool {
	return c.services[service][key] != nil && c.apps[service].Document.HealthCheck == nil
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
		option string
		names  []string
	}{{"--secret", c.choices.Secrets}, {"--not-secret", c.choices.NotSecrets}} {
		for _, name := range group.names {
			if !c.used[name] {
				c.stop("", "", fmt.Sprintf("%s %s: no service has or uses this variable", group.option, name))
			}
		}
	}
	for _, group := range []struct {
		option string
		names  []string
	}{{"--job", c.choices.Jobs}, {"--not-job", c.choices.NotJobs}} {
		for _, name := range group.names {
			if c.services[name] == nil {
				c.stop("", "", fmt.Sprintf("%s %s: the plan has no service with this name", group.option, name))
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(c.choices.Folders)) {
		if !c.usedFolders[name] {
			c.stop("", "", fmt.Sprintf("--folder %s=%s: no service has this folder, or it has nothing in it", name, c.choices.Folders[name]))
		}
	}
}
