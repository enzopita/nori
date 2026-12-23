package app

import (
	"errors"
	"regexp"
	"strings"
)

// MaxSecret is how many bytes the value of a secret can have, which is more than the
// keys and the certificates that apps use have. What is larger belongs in a volume.
const MaxSecret = 256 << 10

// SecretNamePattern is what the name of a secret has to match. Every character of it
// can be between ${ and }.
var SecretNamePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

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
