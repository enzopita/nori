package app

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"
)

// Program is what a container runs: the entrypoint, with the command after it.
type Program struct{ Entrypoint, Command []string }

// maxArguments is far more than any app needs.
const maxArguments = 1000

// ErrCharacter means that an argument has a character that no unit can have. An error that
// wraps it names the character, which is a part of the value.
var ErrCharacter = errors.New("it has a character that systemd does not take in a command")

// ErrSecretProgram is why no app can have a secret in the name of its program. An import
// says it in its own words, with the option that corrects it.
var ErrSecretProgram = errors.New("the name of the program cannot have a secret, because it is in the logs if the program cannot run. The arguments after it can have one")

var (
	errTooManyArguments = fmt.Errorf("the entrypoint and the command can have at most %d arguments each", maxArguments)
	errNoProgram        = errors.New("the first one is the program to run, and it is empty. An empty list is what means no entrypoint")
	errNothingToRun     = errors.New("the app has nothing to run: the image has no command that fits, and the document has none")
	errLargeArgument    = errors.New("it has more than 128 KiB, and Linux starts no program with that. A larger value has to be a file")
	errLargeArguments   = errors.New("the entrypoint and the command have more than 128 KiB together, which is the most that Nori can give to an app. A larger value has to be a file")
	errSecretCharacter  = errors.New("a secret in it has a character that systemd does not take in a command. A variable or a file of the app can have it")
)

// writtenOption is an option with arguments, as a person wrote them. They are nil if the
// app has the ones of the image.
type writtenOption struct {
	name      string
	arguments []template
}

// writtenProgram is what a document says that the app runs.
type writtenProgram struct{ entrypoint, command writtenOption }

// Arguments returns all that the app receives when it runs an image with a program of
// its own, starting with the program, with the values of the secrets. As in Docker, an
// entrypoint of the document also takes the place of the command of the image. It returns
// nothing if the document leaves everything to the image, and an InvalidError if there is
// nothing to run, or if no app can receive an argument. Check measures only what the
// document has, and leaves room for the image.
func (d Document) Arguments(image Program, secrets map[string]Hidden) ([]Hidden, error) {
	_, written, err := d.parseTexts(sizesOf(secrets))
	if err != nil {
		return nil, err
	}
	if err := written.checkName(len(image.Entrypoint) > 0); err != nil {
		return nil, err
	}
	entrypoint, err := written.entrypoint.fill(secrets)
	if err != nil {
		return nil, err
	}
	command, err := written.command.fill(secrets)
	if err != nil {
		return nil, err
	}
	if entrypoint == nil && command == nil {
		return nil, nil
	}
	if command == nil && len(entrypoint) == 0 {
		command = asHidden(image.Command)
	}
	if entrypoint == nil {
		entrypoint = asHidden(image.Entrypoint)
	}
	all := slices.Concat(entrypoint, command)
	if len(all) == 0 || all[0] == "" {
		return nil, InvalidError{"command", errNothingToRun}
	}
	return all, nil
}

func asHidden(texts []string) []Hidden {
	all := make([]Hidden, 0, len(texts))
	for _, text := range texts {
		all = append(all, Hidden(text))
	}
	return all
}

// parseProgram reads the entrypoint and the command of the document. It returns an
// InvalidError that names the first argument that is wrong, whatever the secrets are.
func (d Document) parseProgram() (writtenProgram, error) {
	entrypoint, err := parseArguments("entrypoint", d.Entrypoint)
	if err != nil {
		return writtenProgram{}, err
	}
	if len(d.Entrypoint) > 0 && d.Entrypoint[0] == "" {
		return writtenProgram{}, InvalidError{"entrypoint[0]", errNoProgram}
	}
	command, err := parseArguments("command", d.Command)
	if err != nil {
		return writtenProgram{}, err
	}
	program := writtenProgram{entrypoint, command}
	// Only the machine knows the image, so the server takes it for one with an entrypoint.
	if err := program.checkName(true); err != nil {
		return writtenProgram{}, err
	}
	return program, nil
}

// checkName returns an InvalidError if the name of the program has a secret, for an image
// that has an entrypoint or not. Every user of the machine sees all the arguments while
// the app runs, but only the name stays: if the program cannot run, Podman writes it to
// the journal and to the log of the app.
func (p writtenProgram) checkName(imageHasEntrypoint bool) error {
	first := p.entrypoint
	if first.arguments == nil && imageHasEntrypoint {
		return nil
	}
	if len(first.arguments) == 0 {
		first = p.command
	}
	if len(first.arguments) > 0 && len(first.arguments[0].secrets()) > 0 {
		return InvalidError{first.name + "[0]", ErrSecretProgram}
	}
	return nil
}

func parseArguments(option string, written []string) (writtenOption, error) {
	if len(written) > maxArguments {
		return writtenOption{}, InvalidError{option, errTooManyArguments}
	}
	if written == nil {
		return writtenOption{name: option}, nil
	}
	arguments := make([]template, 0, len(written))
	for i, text := range written {
		place := fmt.Sprintf("%s[%d]", option, i)
		argument, err := parse(text)
		if err != nil {
			return writtenOption{}, InvalidError{place, err}
		}
		if err := checkCharacters(text); err != nil {
			return writtenOption{}, InvalidError{place, err}
		}
		arguments = append(arguments, argument)
	}
	return writtenOption{option, arguments}, nil
}

// fill returns the arguments with the values of the secrets, whose sizes were checked. It
// returns nil if the option has none, and an InvalidError, which says nothing of the
// value, if a secret cannot be in one of them.
func (o writtenOption) fill(secrets map[string]Hidden) ([]Hidden, error) {
	if o.arguments == nil {
		return nil, nil
	}
	filled := make([]Hidden, 0, len(o.arguments))
	for i, argument := range o.arguments {
		text := argument.fill(secrets).Text
		// What the person wrote was checked, so only a secret can have these.
		if strings.ContainsRune(string(text), 0) || checkCharacters(string(text)) != nil {
			return nil, InvalidError{fmt.Sprintf("%s[%d]", o.name, i), errSecretCharacter}
		}
		filled = append(filled, text)
	}
	return filled, nil
}

// secrets returns the names of the secrets that the entrypoint and the command use, as
// often as they do.
func (p writtenProgram) secrets() []string {
	var names []string
	for _, argument := range slices.Concat(p.entrypoint.arguments, p.command.arguments) {
		names = append(names, argument.secrets()...)
	}
	return names
}

// checkCharacters returns an error if an argument has a character that no unit of
// systemd can have. A variable can, because it has another way to the app.
func checkCharacters(argument string) error {
	for _, r := range argument {
		if r == 0x80 || unicode.Is(unicode.Noncharacter_Code_Point, r) {
			return fmt.Errorf("%w: U+%04X", ErrCharacter, r)
		}
	}
	return nil
}
