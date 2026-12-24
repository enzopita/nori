package cli

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/enzopita/nori/internal/app"
)

// readDependencies reads the apps for which another one waits, each one as NAME or as
// NAME=condition. The server says which conditions there are.
func readDependencies(texts []string) ([]app.Dependency, error) {
	dependencies := make([]app.Dependency, 0, len(texts))
	for _, text := range texts {
		name, until, chosen := strings.Cut(text, "=")
		if !chosen {
			until = string(app.UntilStarted)
		}
		if name == "" {
			return nil, usageError{errors.New("a dependency needs the name of an app, as in --depends-on db or --depends-on db=healthy")}
		}
		if slices.ContainsFunc(dependencies, func(d app.Dependency) bool { return d.App == name }) {
			return nil, usageError{errors.New("--depends-on names the same app twice, and another one can wait only for one thing of it")}
		}
		dependencies = append(dependencies, app.Dependency{App: name, Until: app.Condition(until)})
	}
	return dependencies, nil
}

// shownDependencies is how a person reads for which apps another one waits.
func shownDependencies(dependencies []app.Dependency) string {
	if len(dependencies) == 0 {
		return ""
	}
	return "Depends on: " + dependencyList(dependencies) + "\n"
}

func dependencyList(dependencies []app.Dependency) string {
	texts := make([]string, len(dependencies))
	for i, d := range dependencies {
		texts[i] = fmt.Sprintf("%s (%s)", printable(d.App), d.Until)
	}
	return strings.Join(texts, ", ")
}
