package app

import (
	"crypto/rand"
	"errors"
	"math/big"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

const (
	// MaxSecret is how many bytes the value of a secret can have, which is more than
	// the keys and the certificates that apps use have. What is larger belongs in a
	// volume.
	MaxSecret = 256 << 10
	// SecretNameMaxLength is as long as the name of a variable can be.
	SecretNameMaxLength = 255
)

// SecretNamePattern is what the name of a secret has to match. Every character of it
// can be between ${ and }.
var SecretNamePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// ErrUnknownSecret means that a document uses a secret that the project does not have.
var ErrUnknownSecret = errors.New("the project has no secret with this name")

var (
	errNUL       = errors.New("it has the character NUL, which no program can receive")
	errReference = errors.New("it has ${ without the name of a secret and } after it. Write $${ where the app has to receive ${")
)

func isSecretName(text string) bool {
	return len(text) <= SecretNameMaxLength && SecretNamePattern.MatchString(text)
}

// CheckSecret returns why a value cannot be a secret, if it cannot.
func CheckSecret(value Hidden) error {
	switch {
	case value == "":
		return errors.New("a secret needs a value")
	case len(value) > MaxSecret:
		return errors.New("it has more than 256 KiB, which is all that a secret can have")
	case strings.ContainsRune(string(value), 0):
		return errors.New("it has the character NUL, which no text has")
	}
	return nil
}

// Secrets returns the names of the secrets that the document uses, in order. It
// returns an InvalidError as Check does.
func (d Document) Secrets() ([]string, error) {
	variables, err := d.parseVariables()
	if err != nil {
		return nil, err
	}
	if _, err := d.parseProgram(); err != nil {
		return nil, err
	}
	if err := d.checkSecretFiles(); err != nil {
		return nil, err
	}
	names := d.ExposedSecrets()
	for _, file := range d.SecretFiles {
		names = append(names, file.Secret)
	}
	for _, written := range variables {
		names = append(names, written.secrets()...)
	}
	slices.Sort(names)
	return slices.Compact(names), nil
}

// ExposedSecrets returns the names of the secrets that every user of the machine can
// see, in order, because the entrypoint, the command or the health check of the document
// has them: Podman receives all three as arguments. A document that Check refuses can
// have others.
func (d Document) ExposedSecrets() []string {
	var names []string
	if program, err := d.parseProgram(); err == nil {
		names = program.secrets()
	}
	if d.HealthCheck != nil {
		if texts, err := d.HealthCheck.parseTest(); err == nil {
			for _, text := range texts {
				names = append(names, text.secrets()...)
			}
		}
	}
	slices.Sort(names)
	return slices.Compact(names)
}

// CheckSecrets returns an InvalidError if the document uses a secret that is not one of
// these, or if the values are too large for where they go. It takes how many bytes the
// value of each one has, by its name, because only an agent needs the values.
func (d Document) CheckSecrets(sizes map[string]int) error {
	sizeOf := func(name string) (int, bool) { size, found := sizes[name]; return size, found }
	if _, _, err := d.parseTexts(sizeOf); err != nil {
		return err
	}
	if d.HealthCheck != nil {
		texts, err := d.HealthCheck.parseTest()
		if err != nil {
			return err
		}
		if err := checkTest(texts, sizeOf); err != nil {
			return err
		}
	}
	return d.checkSizeOfFiles(sizeOf)
}

// sizesOf returns how many bytes each secret has, and which ones there are.
func sizesOf(secrets map[string]Hidden) func(name string) (int, bool) {
	return func(name string) (int, bool) { value, found := secrets[name]; return len(value), found }
}

// template is a text that a person wrote in a document for a program, in its parts.
type template []part

// part is a text that stays as it is, or the name of the secret whose value goes there.
type part struct{ literal, secret string }

// parse reads a text that a person wrote: ${NAME} is where the value of a secret goes,
// and $${ is how they write ${.
func parse(written string) (template, error) {
	switch {
	case !utf8.ValidString(written):
		return nil, ErrNotUnicode
	case strings.ContainsRune(written, 0):
		return nil, errNUL
	}
	var parts template
	var literal strings.Builder
	for {
		before, after, found := strings.Cut(written, "${")
		if !found {
			literal.WriteString(written)
			return append(parts, part{literal: literal.String()}), nil
		}
		if before, escaped := strings.CutSuffix(before, "$"); escaped {
			literal.WriteString(before + "${")
			written = after
			continue
		}
		name, rest, closed := strings.Cut(after, "}")
		if !closed || !isSecretName(name) {
			return nil, errReference
		}
		literal.WriteString(before)
		parts = append(parts, part{literal: literal.String()}, part{secret: name})
		literal.Reset()
		written = rest
	}
}

// secrets returns the names of the secrets that the text uses, as often as it does.
func (t template) secrets() []string {
	var names []string
	for _, p := range t {
		if p.secret != "" {
			names = append(names, p.secret)
		}
	}
	return names
}

// size returns how many bytes the text has with the values of the secrets. It returns
// ErrUnknownSecret if sizeOf does not know one.
func (t template) size(sizeOf func(secret string) (int, bool)) (int, error) {
	all := 0
	for _, p := range t {
		if p.secret == "" {
			all += len(p.literal)
			continue
		}
		size, found := sizeOf(p.secret)
		if !found {
			return 0, errUnknownBetween
		}
		all += size
	}
	return all, nil
}

// Value is what an app receives in a variable.
type Value struct {
	Text Hidden
	// HasSecret says that nobody may see the text, because it has a secret.
	HasSecret bool
}

// fill returns the text with the values of the secrets. It replaces each one once: what
// a value has stays as it is.
func (t template) fill(secrets map[string]Hidden) Value {
	var text strings.Builder
	hasSecret := false
	for _, p := range t {
		if p.secret == "" {
			text.WriteString(p.literal)
			continue
		}
		text.WriteString(string(secrets[p.secret]))
		hasSecret = true
	}
	return Value{Text: Hidden(text.String()), HasSecret: hasSecret}
}

// NewSecretValue returns a value that nobody can guess, of 32 letters and digits. Every
// program and every address takes these characters as they are.
func NewSecretValue() Hidden {
	const characters = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
	value := make([]byte, 32)
	for i := range value {
		chosen, _ := rand.Int(rand.Reader, big.NewInt(int64(len(characters)))) //nolint:errcheck // reading from rand.Reader never fails
		value[i] = characters[chosen.Int64()]
	}
	return Hidden(value)
}
