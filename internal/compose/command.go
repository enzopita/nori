package compose

import (
	"errors"
	"fmt"
	"maps"
	"math"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/compose-spec/compose-go/v2/types"

	"github.com/enzopita/nori/internal/app"
)

// assignment is a variable of a service as the file has it. If it has no value, its
// value is the variable of the same name.
type assignment struct{ name, value string }

// environmentOf returns the variables of an environment, and whether Compose accepts it. A
// list has texts such as NAME=value, where Compose also replaces variables in the name.
func environmentOf(value any) ([]assignment, bool) {
	var found []assignment
	switch value := value.(type) {
	case map[string]any:
		for _, name := range slices.Sorted(maps.Keys(value)) {
			content, isOne := contentOf(name, value[name])
			if !isOne {
				return nil, false
			}
			found = append(found, assignment{name, content})
		}
	case []any:
		for _, item := range value {
			text, isText := item.(string)
			if !isText {
				return nil, false
			}
			name, content, hasValue := strings.Cut(text, "=")
			if !hasValue {
				content = "${" + name + "}"
			}
			found = append(found, assignment{name, content})
		}
	default:
		return nil, false
	}
	return found, true
}

// contentOf returns the text of a variable in a mapping, as the library of Compose writes
// it, and whether it is a single value.
func contentOf(name string, value any) (string, bool) {
	switch value := value.(type) {
	case nil:
		return "${" + name + "}", true
	case string:
		return value, true
	case float64:
		return fmt.Sprint(value), !math.IsInf(value, 0) && !math.IsNaN(value)
	case []any, map[string]any:
		return "", false
	default:
		return fmt.Sprint(value), true
	}
}

func (s *service) environment(key said, value any) {
	variables, isValid := environmentOf(value)
	if !isValid {
		s.stopAt(key, notCompose)
		return
	}
	for _, variable := range variables {
		s.used[variable.name] = true
		if variable.name == "" || strings.Contains(variable.name, "$") {
			s.stopAt(key, "a variable has no name, or a name that another variable gives")
			continue
		}
		text, isWhole := s.expand(say("%s.%s", key, written(variable.name)), variable.value)
		if isWhole {
			s.setVariable(variable.name, text)
		}
		for _, name := range text.names(missingPart) {
			s.lacks(name, variable.name)
		}
	}
}

func (s *service) setVariable(name string, text Text) {
	if why := s.whySecret(s.name, name, text.Value()); why != "" && text.Value() != "" {
		text = s.asSecret(name, text, why)
	}
	for i := range s.document.Variables {
		if s.document.Variables[i].Name == name {
			s.document.Variables[i].Value = text
			return
		}
	}
	s.document.Variables = append(s.document.Variables, Variable{name, text})
}

// envFiles gives the service the variables of the files that it names, which the caller
// sent. The library would open them.
func (s *service) envFiles(key said, value any) {
	items, isList := value.([]any)
	if !isList {
		items = []any{value}
	}
	for _, item := range items {
		loaded, ok := s.load(key, []any{item})
		if !ok {
			continue
		}
		for _, file := range loaded.EnvFiles {
			s.envFile(key, loaded.text(file.Path), bool(file.Required))
		}
	}
}

func (s *service) envFile(key said, from Text, isRequired bool) {
	found, ok := s.beside(key, from)
	if !ok {
		return
	}
	switch found.Kind {
	case FoundFile:
	case FoundNothing:
		if isRequired {
			s.stopAt(key, say("there is no file %s", from))
		}
		return
	default:
		s.stopAt(key, notUsable(from, found.Kind))
		return
	}
	values, missing, err := envFile(found.Content, func(name string) (string, bool) {
		if value, isGiven := s.given[name]; isGiven {
			return value, true
		}
		value, isOwn := s.own[name]
		return value, isOwn
	})
	if err != nil {
		s.stopAt(key, say("%s: %s", from, reason(err)))
		return
	}
	for name, supplied := range missing {
		s.note(s.name, Text{[]part{{kind: missingPart, name: name}}})
		s.lacks(name, supplied...)
	}
	for _, name := range slices.Sorted(maps.Keys(values)) {
		s.used[name] = true
		var text Text
		if values[name] != "" {
			text = hidden(name, values[name])
		}
		s.setVariable(name, text)
	}
}

// command converts the command or the entrypoint of a service. An empty one is there on
// purpose, and takes away the one of the image.
func (s *service) command(key said, value any) {
	words := []Text{}
	switch value := value.(type) {
	case string:
		text, isWhole := s.expand(key, value)
		if !isWhole {
			return
		}
		split, err := text.words()
		if err != nil {
			s.stopAt(key, reason(err))
			return
		}
		for _, p := range text.parts {
			if p.kind == secretPart && strings.ContainsAny(p.value, splitters) {
				s.differ(s.name, key, say("Docker would split the value of %s, because of its spaces, quotes or symbols. Nori keeps it whole", written(p.name)))
			}
		}
		words = append(words, split...)
	case []any:
		for _, item := range value {
			content, isText := item.(string)
			if !isText {
				s.stopAt(key, notCompose)
				return
			}
			text, isWhole := s.expand(key, content)
			if !isWhole {
				return
			}
			words = append(words, text)
		}
	default:
		s.stopAt(key, notCompose)
		return
	}
	if key == "entrypoint" {
		s.document.Entrypoint = words
		return
	}
	s.document.Command = words
}

// splitters are the characters that Compose does not take for part of a word.
const splitters = " \t\r\n\\\"'`();&|<>"

var errNotWords = errors.New("it is not a command that Compose can split into words")

// letter is a character of a text, or a whole secret, which nothing splits.
type letter struct {
	r        rune // unless it is a secret
	isSecret bool
	index    int // of its part
}

// words splits a command into words as Compose does. The library does not say where
// each word came from, so it is done here, and a test compares both.
func (t Text) words() ([]Text, error) {
	var letters []letter
	for i, p := range t.parts {
		if p.kind == secretPart {
			letters = append(letters, letter{isSecret: true, index: i})
			continue
		}
		for _, r := range p.value {
			letters = append(letters, letter{r: r, index: i})
		}
	}
	var (
		words                                             []Text
		word                                              []letter
		started                                           bool // whether there is a word, which can be empty
		escaped, inSingle, inDouble, inBacktick, inDollar bool
	)
scan:
	for _, l := range letters {
		isQuoted := inSingle || inDouble || inBacktick || inDollar
		switch {
		case escaped:
			escaped = false
		case l.r == '\\' && !inSingle:
			escaped = true
			continue
		case l.r == ' ', l.r == '\t', l.r == '\r', l.r == '\n':
			if isQuoted {
				word = append(word, l)
			} else if started {
				words = append(words, t.textOf(word))
				word, started = nil, false
			}
			continue
		case l.r == '`' && !inSingle && !inDouble && !inDollar:
			inBacktick = !inBacktick
		case l.r == ')' && !inSingle && !inDouble && !inBacktick:
			inDollar = !inDollar
		case l.r == '(' && !inSingle && !inDouble && !inBacktick:
			if inDollar || len(word) == 0 || word[len(word)-1].r != '$' {
				return nil, errNotWords
			}
			inDollar = true
		case l.r == '"' && !inSingle && !inDollar:
			started = started || inDouble
			inDouble = !inDouble
			continue
		case l.r == '\'' && !inDouble && !inDollar:
			started = started || inSingle
			inSingle = !inSingle
			continue
		case (l.r == ';' || l.r == '&' || l.r == '|' || l.r == '<' || l.r == '>') && !isQuoted:
			if l.r == '>' && len(word) > 0 && isDigit(word[0].r) {
				started = false // 2> is where errors go, and not a word
			}
			break scan // Compose ignores the rest
		}
		word, started = append(word, l), true
	}
	if escaped || inSingle || inDouble || inBacktick || inDollar {
		return nil, errNotWords
	}
	if started {
		words = append(words, t.textOf(word))
	}
	return words, nil
}

// textOf returns the text that some letters of t make.
func (t Text) textOf(letters []letter) Text {
	var parts []part
	for i, l := range letters {
		if l.isSecret {
			parts = append(parts, t.parts[l.index])
			continue
		}
		if i == 0 || letters[i-1].index != l.index {
			from := t.parts[l.index]
			from.value = ""
			parts = append(parts, from)
		}
		parts[len(parts)-1].value += string(l.r)
	}
	return Text{parts}
}

func (s *service) healthCheck(key said, value any) {
	configuration, isMapping := value.(map[string]any)
	if !isMapping {
		s.stopAt(key, notCompose)
		return
	}
	times := maps.Clone(configuration)
	delete(times, "test")
	loaded := option{ServiceConfig: &types.ServiceConfig{}}
	if len(times) != 0 {
		var ok bool
		if loaded, ok = s.load(key, times); !ok {
			return
		}
	}
	check, found := &HealthCheck{}, loaded.HealthCheck
	if found == nil {
		found = &types.HealthCheckConfig{}
	}
	test, isWhole := s.healthTest(configuration["test"])
	switch {
	case !isWhole:
		return
	case found.Disable || len(test) == 1 && test[0].Value() == "NONE":
		s.document.HealthCheck = &HealthCheck{Disabled: Number[bool]{Value: true, Given: append(loaded.given(), joined(test...).Hidden()...)}}
		s.readChecks[s.name] = true
		return
	case len(times) == 1 && times["disable"] != nil && len(test) == 0:
		s.readChecks[s.name] = true // it is not disabled, and says nothing else
		return
	case len(test) == 0:
		s.stopAt("healthcheck.test", "it is missing, and Nori does not know the one of the image")
		return
	}
	check.Test = test
	check.Interval, check.Timeout, check.StartPeriod = timeOf(loaded, found.Interval), timeOf(loaded, found.Timeout), timeOf(loaded, found.StartPeriod)
	if found.Retries != nil {
		check.Retries = number(loaded, *found.Retries)
	}
	s.document.HealthCheck = check
	s.readChecks[s.name] = true
}

func timeOf(o option, value *types.Duration) Number[time.Duration] {
	if value == nil {
		return Number[time.Duration]{}
	}
	return number(o, time.Duration(*value))
}

func (s *service) healthTest(value any) ([]Text, bool) {
	const key = "healthcheck.test"
	switch value := value.(type) {
	case nil:
		return nil, true
	case string:
		text, isWhole := s.expand(key, value)
		return []Text{literal("CMD-SHELL"), text}, isWhole
	case []any:
		var test []Text
		for _, item := range value {
			content, isText := item.(string)
			if !isText {
				s.stopAt(key, notCompose)
				return nil, false
			}
			text, isWhole := s.expand(key, content)
			if !isWhole {
				return nil, false
			}
			test = append(test, text)
		}
		if len(test) == 0 || !slices.Contains([]string{"NONE", "CMD", "CMD-SHELL"}, test[0].Value()) {
			s.stopAt(key, "it has to start with CMD, CMD-SHELL or NONE")
			return nil, false
		}
		if test[0].Value() == "CMD-SHELL" && len(test) > 2 { // the document of an app has only one text for the shell
			test = append([]Text{literal("CMD"), literal("/bin/sh"), literal("-c")}, test[1:]...)
		}
		return test, true
	default:
		s.stopAt(key, notCompose)
		return nil, false
	}
}

// tmpfs gives the app folders in memory.
func (s *service) tmpfs(key said, value any) {
	items, isList := value.([]any)
	if !isList {
		items = []any{value}
	}
	for _, item := range items { // one at a time, so that what one has to hide hides nothing of the others
		if loaded, ok := s.load(key, item); ok {
			for _, folder := range loaded.Tmpfs {
				s.folderInMemory(key, loaded, folder)
			}
		}
	}
}

// folderInMemory converts a folder with its options after it, such as /run:size=64m.
func (s *service) folderInMemory(key said, loaded option, text string) {
	folder, options, _ := strings.Cut(text, ":")
	if !s.claim(key, folder) {
		return
	}
	made := Tmpfs{Folder: loaded.cleaned(folder)}
	for option := range strings.SplitSeq(options, ",") {
		name, value, _ := strings.Cut(option, "=")
		switch name {
		case "size":
			size, err := app.ParseSize(value)
			if err != nil {
				s.stopAt(key, reason(err))
			}
			made.Size = number(loaded, size)
		case "mode":
			if len(value) > len("1777") {
				value = strings.TrimPrefix(value, "0")
			}
			made.Mode = loaded.text(value)
		case "", "rw", "noexec", "nosuid", "nodev": // as Podman makes all of them
		default:
			s.stopAt(key, "of the options of a folder in memory, Nori has only size and mode")
		}
	}
	s.document.Tmpfs = append(s.document.Tmpfs, made)
}

// claim reports whether nothing else is at a path of the app yet.
func (s *service) claim(key said, target string) bool {
	if !path.IsAbs(target) {
		s.stopAt(key, "the path in the container is not one from its root, such as /data")
		return false
	}
	target = path.Clean(target)
	if other, isTaken := s.targets[target]; isTaken {
		var text said = "two of them are at the same path of the container"
		if other != key {
			text = say("it is at the same path of the container as something of %s", other)
		}
		s.stopAt(key, text)
		return false
	}
	s.targets[target] = key
	return true
}
