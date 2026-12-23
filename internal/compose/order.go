package compose

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/compose-spec/compose-go/v2/types"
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
		until := UntilStarted
		switch dependency.Condition {
		case types.ServiceConditionHealthy:
			until = UntilHealthy
		case types.ServiceConditionCompletedSuccessfully:
			until = UntilEndedWell
		}
		if dependency.Restart {
			s.differ(s.name, key, fmt.Sprintf("a restart of %s does not restart this one", name))
		}
		s.document.Dependencies = append(s.document.Dependencies, Dependency{name, until})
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
			if dependency.Until == UntilEndedWell {
				because[dependency.App] = name + " waits for it to end well"
			}
		}
	}
	for _, name := range c.choices.NotJobs {
		if because[name] == "" && c.apps[name] != nil {
			c.stop(name, "", "it would not become a job, so there is nothing to correct", "--not-job "+name)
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
		for _, dependency := range c.apps[name].Document.Dependencies {
			other := c.apps[dependency.App].Document
			switch {
			case dependency.Until == UntilEndedWell && !other.Job:
				c.stop(name, key, fmt.Sprintf("it waits for %s to end well, and only a job ends", dependency.App), "--job "+dependency.App)
			case dependency.Until == UntilHealthy && (other.HealthCheck == nil || other.HealthCheck.Disabled) && !c.isIncomplete(dependency.App, "healthcheck"):
				c.stop(name, key, fmt.Sprintf("it waits for %s to be healthy, and that service has no healthcheck", dependency.App))
			}
		}
	}
	if circle := c.circle(); len(circle) != 0 {
		c.stop(circle[0], key, "these services wait for each other: "+strings.Join(append(circle, circle[0]), ", "))
	}
}

// isIncomplete reports whether the plan already says why it does not have an option of a
// service.
func (c *converter) isIncomplete(service, key string) bool {
	return c.services[service][key] != nil && c.apps[service].Document.HealthCheck == nil
}

// circle returns services that wait for each other, if there are any.
func (c *converter) circle() []string {
	done := map[string]bool{}
	var trail, found []string
	var visit func(name string)
	visit = func(name string) {
		if len(found) != 0 || done[name] {
			return
		}
		if at := slices.Index(trail, name); at >= 0 {
			found = slices.Clone(trail[at:])
			return
		}
		trail = append(trail, name)
		for _, dependency := range c.apps[name].Document.Dependencies {
			visit(dependency.App)
		}
		trail = trail[:len(trail)-1]
		done[name] = true
	}
	for _, name := range c.names {
		visit(name)
	}
	return found
}

// inOrder returns the services, each one after the ones that it needs.
func (c *converter) inOrder() []string {
	var order []string
	seen := map[string]bool{}
	var visit func(name string)
	visit = func(name string) {
		if seen[name] {
			return
		}
		seen[name] = true
		for _, dependency := range c.apps[name].Document.Dependencies {
			visit(dependency.App)
		}
		order = append(order, name)
	}
	for _, name := range c.names {
		visit(name)
	}
	return order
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
				c.stop("", "", "no service has or uses the variable of this option", group.option+" "+name)
			}
		}
	}
	for _, group := range []struct {
		option string
		names  []string
	}{{"--job", c.choices.Jobs}, {"--not-job", c.choices.NotJobs}} {
		for _, name := range group.names {
			if c.services[name] == nil {
				c.stop("", "", "the plan has no service with the name that this option has", group.option+" "+name)
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(c.choices.Folders)) {
		if !c.usedFolders[name] {
			c.stop("", "", "no service has the folder of this option, or it has nothing in it", fmt.Sprintf("--folder %s=%s", name, c.choices.Folders[name]))
		}
	}
}
