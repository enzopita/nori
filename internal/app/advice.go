package app

import (
	"regexp"
	"strings"
)

// advice is a sentence of a reason in which a machine says what a person can do with a
// command of nori, as in: To start it: nori app start blog/db. It has the name of the app, if
// the command is about one, and otherwise the command is about the project. A period in it,
// as in the name of a registry, has no space after it. A sentence that begins with This says
// what the command does. A command that begins with an option, as in nori import --registry,
// is about neither.
var advice = regexp.MustCompile("\\. To [^.]*\\bnori [a-z]+ [a-z][a-z-]* `?" + anyName + "(?:/(" + anyName + "))?(?:[^.]|\\.[^ ])*(?:\\. This (?:[^.]|\\.[^ ])*)?")

// anyName is NamePattern inside another pattern. The name of a project is written like that
// too.
var anyName = strings.Trim(NamePattern.String(), "^$")

// WithoutAdvice returns a reason that a machine gave without the advice about each app that
// is not there anymore, by its name in the project. An empty name asks for the project.
func WithoutAdvice(reason string, isThere func(app string) bool) string {
	return advice.ReplaceAllStringFunc(reason, func(sentence string) string {
		if isThere(advice.FindStringSubmatch(sentence)[1]) {
			return sentence
		}
		return ""
	})
}
