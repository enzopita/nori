package app

import (
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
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

// maxVariables is far more than any app needs. Each one can take a call of Podman.
const maxVariables = 1000

var (
	variablePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.-]{0,254}$`)
	errVariableName = errors.New("the name of a variable has up to 255 letters, digits, _, . and -, and starts with a letter or _")
	errTooMany      = errors.New("an app can have at most 1000 variables")
	errNUL          = errors.New("it has the character NUL, which no program can receive")
	errKept         = errors.New("it has ${, which is kept for secrets, and Nori has none yet. Write $${ where the app has to receive ${")
	errTooLarge     = errors.New("it has more than 128 KiB with its name, and Linux starts no program with that. A larger value has to be a file")
	errTooLargeAll  = errors.New("the variables have more than 1 MiB together, with the entrypoint and the command, and Linux may start no program with that. Larger values have to be files")
)

// ErrNotUnicode means that a text has bytes that JSON cannot say. Whoever puts a text
// in a document has to find them, because writing the JSON would change them.
var ErrNotUnicode = errors.New("it has bytes that are not text in UTF-8, which is all that a document can have")

// Environment returns the variables that the app receives, by name. It returns an
// InvalidError that names the first one that no app can receive, if there is one.
func (d Document) Environment() (map[string]string, error) {
	if len(d.Variables) > maxVariables {
		return nil, InvalidError{"variables", errTooMany}
	}
	received := make(map[string]string, len(d.Variables))
	for _, name := range slices.Sorted(maps.Keys(d.Variables)) {
		option := "variables." + shortened(name)
		if !variablePattern.MatchString(name) {
			return nil, InvalidError{option, errVariableName}
		}
		value, err := unescape(d.Variables[name])
		if err != nil {
			return nil, InvalidError{option, err}
		}
		received[name] = value
	}
	return received, nil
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

// checkSizes returns an InvalidError if Linux could refuse to start a program with
// these variables and arguments, as the program receives them.
func (d Document) checkSizes(variables map[string]string, program Program) error {
	arguments, all := 0, 0
	blamed := "entrypoint"
	for _, part := range []struct {
		option string
		texts  []string
	}{{"entrypoint", program.Entrypoint}, {"command", program.Command}} {
		for i, text := range part.texts {
			size := len(text) + 1
			if size > maxText {
				return InvalidError{fmt.Sprintf("%s[%d]", part.option, i), errLargeArgument}
			}
			arguments += size
			all += size + pointer
			blamed = part.option
		}
	}
	// The unit has them in one line, where a character can take four times as much, and
	// systemd reads no line of 1 MiB.
	if arguments > maxText {
		return InvalidError{blamed, errLargeArguments}
	}
	for _, name := range slices.Sorted(maps.Keys(variables)) {
		size := len(name) + len("=") + len(variables[name]) + 1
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

// unescape returns the text that a person wrote in a document for a program: $${ is
// how they write ${, which otherwise is where a secret goes.
func unescape(written string) (string, error) {
	switch {
	case !utf8.ValidString(written):
		return "", ErrNotUnicode
	case strings.ContainsRune(written, 0):
		return "", errNUL
	}
	var text strings.Builder
	for {
		before, after, found := strings.Cut(written, "${")
		if !found {
			text.WriteString(written)
			return text.String(), nil
		}
		if !strings.HasSuffix(before, "$") {
			return "", errKept
		}
		text.WriteString(strings.TrimSuffix(before, "$") + "${")
		written = after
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
