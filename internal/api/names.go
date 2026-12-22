package api

import (
	"fmt"
	"regexp"

	"github.com/danielgtaylor/huma/v2"
)

// textRule is what a text needs to be for the API to accept it. The text ends up
// in the audit log and in lists, so every rule takes only characters that are
// safe to show in a terminal.
type textRule struct {
	what        string
	pattern     *regexp.Regexp
	description string
	maxLength   int
}

// chosenMaxLength is enough for a text that a person chooses.
const chosenMaxLength = 64

func (r textRule) schema() *huma.Schema {
	maxLength := r.maxLength
	return &huma.Schema{
		Type:               huma.TypeString,
		MaxLength:          &maxLength,
		Pattern:            r.pattern.String(),
		PatternDescription: r.description,
	}
}

// check returns why the API would refuse the text, if it would.
func (r textRule) check(text string) error {
	if len(text) > r.maxLength || !r.pattern.MatchString(text) {
		return fmt.Errorf("%q cannot be %s: it needs to be %s, with at most %d characters",
			text, r.what, r.description, r.maxLength)
	}
	return nil
}

// The names that a person chooses are also easy to type.
var namePattern = regexp.MustCompile("^[A-Za-z0-9][A-Za-z0-9._-]*$")

const nameDescription = "made of letters, digits, dots, hyphens and underscores, and to start with a letter or a digit"

var (
	accessTokenNameRule = textRule{"the name of an access token", namePattern, nameDescription, chosenMaxLength}
	machineNameRule     = textRule{"the name of a machine", namePattern, nameDescription, chosenMaxLength}
	podmanVersionRule   = textRule{
		"a version of Podman",
		regexp.MustCompile("^[0-9][A-Za-z0-9.+~-]*$"),
		"made of letters, digits, dots, hyphens, + and ~, and to start with a digit",
		chosenMaxLength,
	}
)
