package app

import (
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
)

// MaxDocument is how many bytes a document can have in JSON, which is more than its
// texts have: JSON writes some characters in six bytes.
const MaxDocument = 8 << 20

// Linux refuses to start a program whose variables and arguments are too large. It
// counts each one as name=value, or as the argument is, with a byte that ends it.
const (
	// maxText is what Linux takes for one of them where memory has pages of 4 KiB.
	// Some ARM64 machines have larger ones and take more, but an app has the same
	// limit everywhere.
	maxText = 128 << 10
	// maxTexts is what Nori takes for all of them together, each one with the pointer
	// that Linux also counts, unless the app has a smaller stack. Linux takes 2 MiB with
	// the stack that systems give, and the other half is for what the image has.
	maxTexts = 1 << 20
	// pointer is how many bytes one has on every architecture that Nori runs on.
	pointer = 8
)

const (
	// maxVariables is far more than any app needs. Each one can take a call of Podman.
	maxVariables = 1000
	// maxVariableName is not in the pattern, and neither are the other lengths that a long
	// text can have. A pattern that counts keeps a copy of itself for each character: this
	// one took 100 KB in every server and agent.
	maxVariableName = 255
)

var (
	variablePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.-]*$`)
	errVariableName = errors.New("the name of a variable has up to 255 letters, digits, _, . and -, and starts with a letter or _")
	errTooMany      = errors.New("an app can have at most 1000 variables")
	errTooLarge     = errors.New("it has more than 128 KiB with its name, and Linux starts no program with that. A larger value has to be a file")
	errTooLargeAll  = errors.New("the variables have more than 1 MiB together, with the entrypoint and the command, and Linux may start no program with that. Larger values have to be files")
)

// ErrNotUnicode means that a text has bytes that JSON cannot say. Whoever puts a text
// in a document has to find them, because writing the JSON would change them.
var ErrNotUnicode = errors.New("it has bytes that are not text in UTF-8, which is all that a document can have")

// Environment returns the variables that the app receives, by name, with the values of
// the secrets. It returns an InvalidError that names the first one that no app can
// receive, if there is one.
func (d Document) Environment(secrets map[string]Hidden) (map[string]Value, error) {
	variables, _, err := d.parseTexts(sizesOf(secrets))
	if err != nil {
		return nil, err
	}
	received := make(map[string]Value, len(variables))
	for _, name := range slices.Sorted(maps.Keys(variables)) {
		value := variables[name].fill(secrets)
		if strings.ContainsRune(string(value.Text), 0) {
			return nil, InvalidError{"variables." + name, errNUL}
		}
		received[name] = value
	}
	return received, nil
}

// parseVariables reads what a person wrote in each variable. It returns an InvalidError
// that names the first one that is wrong, whatever the secrets are.
func (d Document) parseVariables() (map[string]template, error) {
	if len(d.Variables) > maxVariables {
		return nil, InvalidError{"variables", errTooMany}
	}
	variables := make(map[string]template, len(d.Variables))
	for _, name := range slices.Sorted(maps.Keys(d.Variables)) {
		option := "variables." + shortened(name)
		if len(name) > maxVariableName || !variablePattern.MatchString(name) {
			return nil, InvalidError{option, errVariableName}
		}
		written, err := parse(d.Variables[name])
		if err != nil {
			return nil, InvalidError{option, err}
		}
		variables[name] = written
	}
	return variables, nil
}

// parseTexts reads the variables, the entrypoint and the command of the document. It
// returns an InvalidError if one of them is wrong, if it uses a secret that sizeOf does
// not know, or if they are too large with the values. So whoever puts the values in does
// it only after this: a short text can ask for the same secret many times.
func (d Document) parseTexts(sizeOf func(secret string) (int, bool)) (map[string]template, writtenProgram, error) {
	variables, err := d.parseVariables()
	if err != nil {
		return nil, writtenProgram{}, err
	}
	program, err := d.parseProgram()
	if err != nil {
		return nil, writtenProgram{}, err
	}
	if err := d.checkSizes(variables, program, sizeOf); err != nil {
		return nil, writtenProgram{}, err
	}
	return variables, program, nil
}

// roomForTexts returns how many bytes the variables and the arguments can have together.
// Linux gives them a quarter of the limit of the stack, or 128 KiB if that is more, and
// half of it is for what the image has.
func (d Document) roomForTexts() int64 {
	const least = 128 << 10
	for _, limit := range d.Ulimits {
		if limit.Name == "stack" && limit.Soft != Unlimited {
			return min(maxTexts, max(limit.Soft/4, least)/2)
		}
	}
	return maxTexts
}

// checkSizes returns an InvalidError if one of these variables and arguments uses a
// secret that sizeOf does not know, or if Linux could refuse to start a program with
// them, as the program receives them.
func (d Document) checkSizes(variables map[string]template, program writtenProgram, sizeOf func(secret string) (int, bool)) error {
	arguments, all := 0, 0
	blamed := program.entrypoint.name
	for _, option := range []writtenOption{program.entrypoint, program.command} {
		for i, argument := range option.arguments {
			value, err := argument.size(sizeOf)
			if err != nil {
				return InvalidError{fmt.Sprintf("%s[%d]", option.name, i), err}
			}
			size := value + 1
			if size > maxText {
				return InvalidError{fmt.Sprintf("%s[%d]", option.name, i), errLargeArgument}
			}
			arguments += size
			all += size + pointer
			blamed = option.name
		}
	}
	// The unit has them in one line, where a character can take four times as much, and
	// systemd reads no line of 1 MiB.
	if arguments > maxText {
		return InvalidError{blamed, errLargeArguments}
	}
	for _, name := range slices.Sorted(maps.Keys(variables)) {
		value, err := variables[name].size(sizeOf)
		if err != nil {
			return InvalidError{"variables." + name, err}
		}
		size := len(name) + len("=") + value + 1
		if size > maxText {
			return InvalidError{"variables." + name, errTooLarge}
		}
		all += size + pointer
	}
	switch room := d.roomForTexts(); {
	case int64(all) <= room:
		return nil
	case room < maxTexts:
		return InvalidError{"variables", fmt.Errorf("the variables have more than %d KiB together, with the entrypoint and the command, "+
			"which is what the limit of the stack in ulimits leaves for them. Larger values have to be files", room>>10)}
	default:
		return InvalidError{"variables", errTooLargeAll}
	}
}

// shortened is a name that a caller chose, no longer than a valid one.
func shortened(name string) string {
	const longest = 255
	if characters := []rune(name); len(characters) > longest {
		return string(characters[:longest]) + "…"
	}
	return name
}
