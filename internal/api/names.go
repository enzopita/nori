package api

import (
	"fmt"
	"regexp"

	"github.com/danielgtaylor/huma/v2"

	"github.com/enzopita/nori/internal/app"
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

const (
	// shortMaxLength is enough for a name that a person chooses, and for what
	// Podman says in a word, such as its version.
	shortMaxLength = 64
	// projectMaxLength is the one of an app. Their names follow the same rule.
	projectMaxLength = app.MaxName
	// intentMaxLength is enough for a hash of 512 bits in hexadecimal.
	intentMaxLength = 128
	// podmanMaxLength is far more than the name or the image of a container takes.
	// Podman itself does not limit the name.
	podmanMaxLength = 1024
	// registryMaxLength is for the longest host name, with a port.
	registryMaxLength = 259
	// userMaxLength is more than the names that registries give to users and robots.
	userMaxLength = 255
)

func (r textRule) schema() *huma.Schema {
	maxLength := r.maxLength
	return &huma.Schema{
		Type:               huma.TypeString,
		MaxLength:          &maxLength,
		Pattern:            r.pattern.String(),
		PatternDescription: r.description,
	}
}

// check returns why the API would refuse the text, if it would, without the text.
func (r textRule) check(text string) error {
	if len(text) > r.maxLength || !r.pattern.MatchString(text) {
		return fmt.Errorf("it cannot be %s: it needs to be %s, with at most %d characters", r.what, r.description, r.maxLength)
	}
	return nil
}

// seenRule is the rule for what stands for something that a person saw, which is a digest
// in hexadecimal.
func seenRule(what, description string) textRule {
	return textRule{what, regexp.MustCompile("^[0-9a-f]{64}$"), description, 64}
}

// The names that a person chooses are also easy to type.
var namePattern = regexp.MustCompile("^[A-Za-z0-9][A-Za-z0-9._-]*$")

const nameDescription = "made of letters, digits, dots, hyphens and underscores, and to start with a letter or a digit"

// Nori creates the IDs, so no person types them.
var idPattern = regexp.MustCompile("^[a-z0-9]+$")

const idDescription = "made of lowercase letters and digits"

var (
	accessTokenNameRule = textRule{"the name of an access token", namePattern, nameDescription, shortMaxLength}
	machineNameRule     = textRule{"the name of a machine", namePattern, nameDescription, shortMaxLength}
	projectNameRule     = textRule{"the name of a project", app.NamePattern, app.NameDescription, projectMaxLength}
	appNameRule         = textRule{"the name of an app", app.NamePattern, app.NameDescription, projectMaxLength}
	volumeNameRule      = textRule{"the name of a volume", app.VolumeNames, nameDescription, app.VolumeNameMaxLength}
	operationIDRule     = textRule{"the ID of an operation", idPattern, idDescription, shortMaxLength}
	appIDRule           = textRule{"the ID of an app", idPattern, idDescription, shortMaxLength}
	secretIDRule        = textRule{"the ID of a secret", idPattern, idDescription, shortMaxLength}
	volumeIDRule        = textRule{"the ID of a volume", idPattern, idDescription, shortMaxLength}
	logPositionRule     = textRule{"a position in a log", app.LogPositionPattern, "one that the answer to a request for a log has", 256}
	registryNameRule    = textRule{
		"a registry",
		regexp.MustCompile(`^[a-z0-9.\[][a-z0-9.:\]-]*$`), // app.CheckRegistry knows the rest
		"a host name in lowercase or an IP address, with a port if it needs one", registryMaxLength,
	}
	secretNameRule = textRule{
		"the name of a secret",
		app.SecretNamePattern, "made of letters, digits and underscores, and to start with a letter or an underscore", app.SecretNameMaxLength,
	}
	registryUserRule = textRule{
		"the user of a registry",
		regexp.MustCompile(`^[\x21-\x39\x3b-\x7e]+$`), "made of ASCII characters that can be printed, without spaces and colons", userMaxLength,
	}
	requestKeyRule    = textRule{"the key of a request", namePattern, nameDescription, shortMaxLength}
	requestIntentRule = textRule{"what stands for what a caller wanted", namePattern, nameDescription, intentMaxLength}
	podmanVersionRule = textRule{
		"a version of Podman",
		regexp.MustCompile("^[0-9][A-Za-z0-9.+~-]*$"),
		"made of letters, digits, dots, hyphens, + and ~, and to start with a digit",
		shortMaxLength,
	}
	containerNameRule  = textRule{"the name of a container", namePattern, nameDescription, podmanMaxLength}
	containerImageRule = textRule{
		"the image of a container",
		regexp.MustCompile("^[[:graph:]]*$"), "made of ASCII characters that can be printed, without spaces", podmanMaxLength,
	}
	containerStateRule = textRule{
		"the state of a container",
		regexp.MustCompile("^[a-z]+$"), "made of lowercase letters", shortMaxLength,
	}
)
