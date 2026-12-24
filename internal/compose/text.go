package compose

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// Text is a text of an app that remembers where each part of it came from, so that
// the plan can show it without what it has to hide. Only Value has all of it.
type Text struct{ parts []part }

type part struct {
	kind  partKind
	name  string  // of the variable. For a literal, of the one whose default it is, if any
	value string  // what the app gets
	use   *secret // for a secretPart
}

type partKind int

const (
	literalPart partKind = iota // written in the Compose file
	givenPart                   // from the .env, from another file or typed. The plan never shows it
	secretPart
	missingPart // a variable without a value
)

// joined is several texts, one after the other.
func joined(texts ...Text) Text {
	var parts []part
	for _, text := range texts {
		parts = append(parts, text.parts...)
	}
	return Text{parts}
}

func literal(text string) Text { return Text{[]part{{kind: literalPart, value: text}}} }

// hidden is a text that the plan replaces with the name of where it came from.
func hidden(name, text string) Text { return Text{[]part{{kind: givenPart, name: name, value: text}}} }

// Value is what the app gets, with the secrets in it. It never goes to an answer, to an
// error or to a log.
func (t Text) Value() string {
	var text strings.Builder
	for _, p := range t.parts {
		text.WriteString(p.value)
	}
	return text.String()
}

// Document is the text as the document of an app has it, with the names of the
// secrets. What the .env gave is in it, so the plan never shows it.
func (t Text) Document() string { return t.write(false) }

// Shown is the text as the plan shows it: as in the document, and with only the name
// of what came from the .env.
func (t Text) Shown() string { return t.write(true) }

// String returns what Shown does, so that no mistake prints the value.
func (t Text) String() string { return t.Shown() }

// GoString returns what Shown does, for the same reason.
func (t Text) GoString() string { return t.Shown() }

// said is something that the plan says to a person, which is never a value that it hides.
// A text of this program is one by itself. Anything else becomes one only with say, of a
// Text, or with written, so that a value which Compose replaced does not get in by mistake.
type said string

// Shown returns what it says, as Text.Shown does.
func (s said) Shown() string { return string(s) }

// say puts in the place of each %s of a format what the plan shows of a text.
func say(format said, texts ...interface{ Shown() string }) said {
	shown := make([]any, 0, len(texts))
	for _, text := range texts {
		shown = append(shown, text.Shown())
	}
	return said(fmt.Sprintf(string(format), shown...))
}

// written is a name that nothing replaced: the one of a service, of a volume or of a
// variable, as the Compose file or a person writes it. What the library of Compose returns
// is not one, and option.text finds where that came from.
func written(name string) said { return said(name) }

// listed is several names that written takes.
func listed(names []string) said { return written(strings.Join(names, ", ")) }

// amount is a number that Nori counted or chose, and not one that the file gives.
func amount(number int) said { return said(strconv.Itoa(number)) }

// reason is why something is refused, by an error of this package or of app. Those never
// have the value that they are about.
func reason(err error) said { return said(err.Error()) }

func (t Text) write(shown bool) string {
	var text, plain strings.Builder
	// A document writes ${ like this when it is not a secret. The two characters can come
	// from two parts.
	flush := func() {
		text.WriteString(strings.ReplaceAll(plain.String(), "${", "$${"))
		plain.Reset()
	}
	for _, p := range t.parts {
		switch {
		case p.kind == secretPart:
			flush()
			text.WriteString("${" + p.use.name + "}")
		case p.kind == missingPart, shown && p.kind == givenPart:
			flush()
			text.WriteString("${" + p.name + "}")
		default:
			plain.WriteString(p.value)
		}
	}
	flush()
	return text.String()
}

// isWritable reports whether a document can have the text. It cannot have a $ right
// before a secret, because $${NAME} is the text ${NAME} there.
func (t Text) isWritable() bool {
	before := ""
	for _, p := range t.parts {
		if p.kind == secretPart && strings.HasSuffix(before, "$") {
			return false
		}
		before = p.value
		if p.kind == secretPart {
			before = ""
		}
	}
	return true
}

// Hidden returns the names of the variables with a value that Shown leaves out, and
// that the document of the app would have as text.
func (t Text) Hidden() []string { return t.names(givenPart) }

// Secrets returns the names of the secrets in the text.
func (t Text) Secrets() []string {
	var names []string
	for _, p := range t.parts {
		if p.kind == secretPart && !slices.Contains(names, p.use.name) {
			names = append(names, p.use.name)
		}
	}
	return names
}

func (t Text) names(kind partKind) []string {
	var names []string
	for _, p := range t.parts {
		if p.kind == kind && !slices.Contains(names, p.name) {
			names = append(names, p.name)
		}
	}
	return names
}

func (t Text) has(kind partKind) bool {
	return slices.ContainsFunc(t.parts, func(p part) bool { return p.kind == kind })
}

// slice returns the text from one byte of its value to another. A part that is not a
// literal and that is only partly inside stays with its name.
func (t Text) slice(from, to int) Text {
	var inside []part
	start := 0
	for _, p := range t.parts {
		end := start + len(p.value)
		if first, last := max(from, start), min(to, end); first < last {
			p.value = p.value[first-start : last-start]
			inside = append(inside, p)
		}
		start = end
	}
	return Text{inside}
}

// variables replaces the variables of a Compose file.
type variables struct {
	given  map[string]string             // values that the plan hides, by name
	own    map[string]string             // values that it shows, of variables that Compose sets
	secret func(name, value string) bool // whether the value of a variable becomes a secret
	keep   func(name, value string) *secret
}

var errNotExpandable = errors.New("it has a $ that Compose does not understand. For a $ that is only text, write $$")

// expand replaces the variables in a text as Compose does, and remembers where each
// part came from. The library of Compose does not say that, so it is done here, and a
// test compares both.
func (v variables) expand(text string) (Text, error) {
	var found Text
	add := func(p ...part) { found.parts = append(found.parts, p...) }
	for text != "" {
		before, after, isVariable := strings.Cut(text, "$")
		if before != "" {
			add(part{value: before})
		}
		if !isVariable {
			break
		}
		if rest, isEscaped := strings.CutPrefix(after, "$"); isEscaped {
			add(part{value: "$"})
			text = rest
			continue
		}
		if name := leadingName(after); name != "" {
			add(v.valueOf(name)...)
			text = after[len(name):]
			continue
		}
		if !strings.HasPrefix(after, "{") {
			add(part{value: "$"})
			text = after
			continue
		}
		inside, rest, isClosed := untilClosed(after)
		if !isClosed {
			return Text{}, errNotExpandable
		}
		parts, err := v.expression(inside)
		if err != nil {
			return Text{}, err
		}
		add(parts...)
		text = rest
	}
	return found, nil
}

// expression returns the value of what is inside ${ and }.
func (v variables) expression(inside string) ([]part, error) {
	name := leadingName(inside)
	if name == "" || strings.Contains(inside, "\n") {
		return nil, errNotExpandable
	}
	operator, argument := inside[len(name):], ""
	for _, known := range []string{":-", "-", ":+", "+", ":?", "?"} {
		if rest, found := strings.CutPrefix(operator, known); found {
			operator, argument = known, rest
			break
		}
	}
	value, isSet := v.given[name]
	if !isSet {
		value, isSet = v.own[name]
	}
	if strings.HasPrefix(operator, ":") {
		isSet = isSet && value != ""
	}
	switch strings.TrimPrefix(operator, ":") {
	case "":
		return v.valueOf(name), nil
	case "-":
		if isSet {
			return v.valueOf(name), nil
		}
		return v.defaultOf(name, argument)
	case "+":
		if !isSet {
			return nil, nil
		}
		alternative, err := v.expand(argument)
		return alternative.parts, err
	case "?":
		if !isSet {
			return []part{{kind: missingPart, name: name}}, nil
		}
		return v.valueOf(name), nil
	default:
		return nil, errNotExpandable
	}
}

func (v variables) valueOf(name string) []part {
	value, isSet := v.given[name]
	own, isOwn := v.own[name]
	switch {
	case !isSet && isOwn:
		return []part{{value: own}}
	case !isSet:
		return []part{{kind: missingPart, name: name}}
	case value == "":
		return nil // there is nothing to hide, and no secret is empty
	case v.secret(name, value):
		return []part{{kind: secretPart, name: name, value: value, use: v.keep(name, value)}}
	default:
		return []part{{kind: givenPart, name: name, value: value}}
	}
}

// defaultOf returns the value that the file gives to a variable without one.
func (v variables) defaultOf(name, text string) ([]part, error) {
	expanded, err := v.expand(text)
	if err != nil {
		return nil, err
	}
	value := expanded.Value()
	if v.secret(name, value) && value != "" && !expanded.has(missingPart) && !expanded.isOneSecret() {
		return []part{{kind: secretPart, name: name, value: value, use: v.keep(name, value)}}, nil
	}
	for i := range expanded.parts {
		if expanded.parts[i].kind == literalPart {
			expanded.parts[i].name = name
		}
	}
	return expanded.parts, nil
}

func (t Text) isOneSecret() bool { return len(t.parts) == 1 && t.parts[0].kind == secretPart }

// leadingName returns the name of a variable at the start of a text, if there is one.
func leadingName(text string) string {
	end := strings.IndexFunc(text, func(r rune) bool { return r != '_' && !isLetter(r) && !isDigit(r) })
	if end < 0 {
		end = len(text)
	}
	if end == 0 || isDigit(rune(text[0])) {
		return ""
	}
	return text[:end]
}

func isLetter(r rune) bool { return 'a' <= r && r <= 'z' || 'A' <= r && r <= 'Z' }
func isDigit(r rune) bool  { return '0' <= r && r <= '9' }

// untilClosed splits a text that starts with { at the } that closes it.
func untilClosed(text string) (inside, rest string, isClosed bool) {
	open := 0
	for i := 0; i < len(text); i++ {
		switch text[i] {
		case '{':
			open++
			i++ // what follows is part of a name, also a }, as in the library
		case '}':
			if open--; open == 0 {
				return text[1:i], text[i+1:], true
			}
		}
	}
	return "", "", false
}
