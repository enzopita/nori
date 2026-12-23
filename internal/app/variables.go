package app

import (
	"errors"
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
	// that Linux also counts. Linux takes a quarter of the limit of the stack, which is
	// 2 MiB by default. The other half is for what the image has.
	maxTexts = 1 << 20
	// pointer is how many bytes one has on every architecture that Nori runs on.
	pointer = 8
)

// maxVariables is far more than any app needs. Each one can take a call of Podman.
const maxVariables = 1000

var (
	variablePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.-]{0,254}$`)
	errVariableName = errors.New("the name of a variable has up to 255 letters, digits, _, . and -, and starts with a letter or _")
	errTooMany      = errors.New("an app can have at most 1000 variables")
	errTooLarge     = errors.New("it has more than 128 KiB with its name, and Linux starts no program with that. A larger value has to be a file")
	errTooLargeAll  = errors.New("the variables have more than 1 MiB together, and Linux may start no program with that. Larger values have to be files")
)

// ErrNotUnicode means that a text has bytes that JSON cannot say. Whoever puts a text
// in a document has to find them, because writing the JSON would change them.
var ErrNotUnicode = errors.New("it has bytes that are not text in UTF-8, which is all that a document can have")

// Environment returns the variables that the app receives, by name, with the values of
// the secrets. It returns an InvalidError that names the first one that no app can
// receive, if there is one.
func (d Document) Environment(secrets map[string]Hidden) (map[string]Value, error) {
	variables, err := d.parseVariables()
	if err != nil {
		return nil, err
	}
	// The sizes come first, because a short text can ask for the same secret many times.
	err = checkVariables(variables, func(name string) (int, bool) {
		value, found := secrets[name]
		return len(value), found
	})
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
		if !variablePattern.MatchString(name) {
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

// checkVariables returns an InvalidError if a variable uses a secret that sizeOf does
// not know, or if Linux could refuse to start a program with these variables, as the
// program receives them.
func checkVariables(variables map[string]template, sizeOf func(secret string) (int, bool)) error {
	all := 0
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
	if all > maxTexts {
		return InvalidError{"variables", errTooLargeAll}
	}
	return nil
}

// shortened is a name that a caller chose, no longer than a valid one.
func shortened(name string) string {
	const longest = 255
	if characters := []rune(name); len(characters) > longest {
		return string(characters[:longest]) + "…"
	}
	return name
}
