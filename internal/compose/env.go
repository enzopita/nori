package compose

import (
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/compose-spec/compose-go/v2/dotenv"
	"github.com/compose-spec/compose-go/v2/template"
)

// EnvName is the file beside the Compose file with the values of its variables.
const EnvName = ".env"

// readEnv reads the .env, and the values that a person gave.
func (c *converter) readEnv() {
	for name, answer := range c.source.Values {
		c.given[name], c.origins[name] = answer.Value, FromPerson
		if answer.Generated {
			c.origins[name] = FromNori
		}
	}
	if c.source.Override != "" {
		c.differ("", "", say("Docker Compose also reads %s, and Nori does not. Put what it has in the Compose file", written(c.source.Override)))
	}
	c.wanted[EnvName] = true
	file := c.source.Found[EnvName]
	switch file.Kind {
	case FoundFile, FoundNothing, "":
	default:
		c.stop("", EnvName, notUsable(literal(EnvName), file.Kind))
		return
	}
	values, missing, err := envFile(file.Content, func(name string) (string, bool) {
		value, found := c.given[name]
		return value, found
	})
	if err != nil {
		c.stop("", EnvName, reason(err))
		return
	}
	for name, value := range values {
		if _, isAnswered := c.given[name]; !isAnswered {
			c.given[name], c.origins[name] = value, FromEnvFile
		}
	}
	for _, name := range missing {
		c.missing[name] = &Missing{Name: name, Secret: c.isSecret("", name, "")}
		c.used[name] = true
	}
	for _, name := range []string{"COMPOSE_FILE", "COMPOSE_PROFILES", projectVariable} {
		if c.given[name] != "" {
			c.differ("", EnvName, say("Docker Compose changes what it does because of %s, and Nori does not", written(name)))
		}
	}
}

var envLine = regexp.MustCompile(`line ([0-9]+):`)

// envFile returns the variables of an env file, as Compose reads it, and the names of
// the variables without a value that it uses. Its error has nothing of the file.
func envFile(text string, lookup func(string) (string, bool)) (values map[string]string, missing []string, err error) {
	unset := map[string]bool{}
	read := func(replaced string) (map[string]string, error) {
		return dotenv.UnmarshalWithLookup(strings.TrimPrefix(text, "\ufeff"), func(name string) (string, bool) {
			if value, found := lookup(name); found {
				return value, true
			}
			if name == replaced {
				return standIn, true
			}
			unset[name] = true
			return "", false
		})
	}
	values, err = read("")
	if required, ok := errors.AsType[*template.MissingRequiredError](err); ok {
		return nil, []string{required.Variable}, nil
	}
	if err != nil {
		if line := envLine.FindStringSubmatch(err.Error()); line != nil {
			return nil, nil, fmt.Errorf("it is not a valid env file, in line %s", line[1])
		}
		return nil, nil, errors.New("it is not a valid env file")
	}
	// The library replaces a variable without a value with nothing, and does not say so.
	// If giving it a value changes only where that value is, there was nothing there. If
	// more changes, the file had a default for it.
	for _, name := range slices.Sorted(maps.Keys(unset)) {
		if _, isDefined := values[name]; isDefined {
			continue
		}
		with, err := read(name)
		if err != nil {
			continue
		}
		for key, value := range with {
			if strings.Contains(value, standIn) && strings.ReplaceAll(value, standIn, "") == values[key] {
				missing = append(missing, name)
				break
			}
		}
	}
	return values, missing, nil
}

// standIn is a value that no file has, because env files are text.
const standIn = "\x00value\x00"
