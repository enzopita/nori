package cli

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/enzopita/nori/internal/app"
)

// readSecretFiles reads the files with secrets of a command, each one as NAME:/path, with
// its owner and its mode after another colon if they are not the usual ones.
func readSecretFiles(texts []string) ([]app.SecretFile, error) {
	files := make([]app.SecretFile, 0, len(texts))
	for _, text := range texts {
		secret, rest, found := strings.Cut(text, ":")
		if !found {
			return nil, usageError{errors.New("a file with a secret needs the name of the secret and its path, as in --secret-file TLS_KEY:/run/secrets/tls.key")}
		}
		path, options, given := strings.Cut(rest, ":")
		file := app.SecretFile{Secret: secret, Path: path}
		if given {
			if err := readFileOptions(options, &file); err != nil {
				return nil, err
			}
		}
		files = append(files, file)
	}
	return files, nil
}

// readFileOptions reads the owner and the mode of a file, such as
// user=999,group=999,mode=0400.
func readFileOptions(text string, into *app.SecretFile) error {
	unknown := usageError{errors.New("after its path, a file with a secret can have user, group and mode, as in user=999,group=999,mode=0400")}
	for option := range strings.SplitSeq(text, ",") {
		name, value, _ := strings.Cut(option, "=")
		var err error
		switch name {
		case "user":
			into.User, err = strconv.Atoi(value)
		case "group":
			into.Group, err = strconv.Atoi(value)
		case "mode":
			into.Mode = value
			if value == "" {
				return unknown // it would become the usual one
			}
		default:
			return unknown
		}
		if err != nil {
			return usageError{fmt.Errorf("the %s of a file with a secret is a number, such as 999", name)}
		}
	}
	return nil
}

// shownSecretFiles is how a person reads the files with secrets of an app, one in each
// line. The server checked that their paths are safe to show.
func shownSecretFiles(files []app.SecretFile) string {
	if len(files) == 0 {
		return ""
	}
	var text strings.Builder
	text.WriteString("Files with secrets:\n")
	for _, file := range files {
		fmt.Fprintf(&text, "  %s has %s (user %d, group %d, mode %s)\n", file.Path, file.Secret, file.User, file.Group, file.ModeOrDefault())
	}
	return text.String()
}
