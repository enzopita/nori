package app

import (
	"errors"
	"fmt"
	"slices"
	"unicode"
)

// Program is what a container runs: the entrypoint, with the command after it.
type Program struct{ Entrypoint, Command []string }

// maxArguments is far more than any app needs.
const maxArguments = 1000

var (
	errTooManyArguments = fmt.Errorf("the entrypoint and the command can have at most %d arguments each", maxArguments)
	errNoProgram        = errors.New("the first one is the program to run, and it is empty. An empty list is what means no entrypoint")
	errNothingToRun     = errors.New("the app has nothing to run: the image has no command that fits, and the document has none")
	errLargeArgument    = errors.New("it has more than 128 KiB, and Linux starts no program with that. A larger value has to be a file")
	errLargeArguments   = errors.New("the entrypoint and the command have more than 128 KiB together, which is the most that Nori can give to an app. A larger value has to be a file")
)

// Arguments returns all that the app receives when it runs an image with a program of
// its own, starting with the program. As in Docker, an entrypoint of the document also
// takes the place of the command of the image. It returns nothing if the document leaves
// everything to the image, and an InvalidError if there is nothing to run. Check measures
// only what the document has, and leaves room for the image.
func (d Document) Arguments(image Program) ([]string, error) {
	wanted, err := d.program()
	if err != nil {
		return nil, err
	}
	if wanted.Entrypoint == nil && wanted.Command == nil {
		return nil, nil
	}
	if wanted.Command == nil && len(wanted.Entrypoint) == 0 {
		wanted.Command = image.Command
	}
	if wanted.Entrypoint == nil {
		wanted.Entrypoint = image.Entrypoint
	}
	all := slices.Concat(wanted.Entrypoint, wanted.Command)
	if len(all) == 0 || all[0] == "" {
		return nil, InvalidError{"command", errNothingToRun}
	}
	return all, nil
}

// program returns the entrypoint and the command of the document as the app receives
// them. Each one is nil if it is the one of the image.
func (d Document) program() (Program, error) {
	entrypoint, err := received("entrypoint", d.Entrypoint)
	if err != nil {
		return Program{}, err
	}
	if len(entrypoint) > 0 && entrypoint[0] == "" {
		return Program{}, InvalidError{"entrypoint[0]", errNoProgram}
	}
	command, err := received("command", d.Command)
	if err != nil {
		return Program{}, err
	}
	return Program{Entrypoint: entrypoint, Command: command}, nil
}

// received returns the arguments that a person wrote in an option as an app receives
// them.
func received(option string, written []string) ([]string, error) {
	if len(written) > maxArguments {
		return nil, InvalidError{option, errTooManyArguments}
	}
	arguments := slices.Clone(written) // nil stays nil
	for i, text := range written {
		argument, err := unescape(text)
		if err == nil {
			err = checkCharacters(argument)
		}
		if err != nil {
			return nil, InvalidError{fmt.Sprintf("%s[%d]", option, i), err}
		}
		arguments[i] = argument
	}
	return arguments, nil
}

// checkCharacters returns an error if an argument has a character that no unit of
// systemd can have. A variable can, because it has another way to the app.
func checkCharacters(argument string) error {
	for _, r := range argument {
		if r == 0x80 || unicode.Is(unicode.Noncharacter_Code_Point, r) {
			return fmt.Errorf("it has the character U+%04X, which systemd does not take in a command", r)
		}
	}
	return nil
}
