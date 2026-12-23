package cli

import (
	"errors"
	"fmt"
	"slices"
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

// placeSecretFiles gives an app some files with secrets besides the ones that it had. One
// takes the place of the file that the app had with its path.
func placeSecretFiles(had, given []app.SecretFile) []app.SecretFile {
	placed := slices.Clone(had)
	for i, file := range given {
		hasPath := func(other app.SecretFile) bool { return other.Path == file.Path }
		at := slices.IndexFunc(had, hasPath)
		if at < 0 || slices.ContainsFunc(given[:i], hasPath) { // the server refuses two that were given with one path
			placed = append(placed, file)
			continue
		}
		placed[at] = file
	}
	return placed
}

// removeSecretFiles takes the files with some paths out of a document.
func removeSecretFiles(document *app.Document, paths []string) error {
	for _, path := range paths {
		at := slices.IndexFunc(document.SecretFiles, func(file app.SecretFile) bool { return file.Path == path })
		if at < 0 {
			return usageError{fmt.Errorf("the app has no file with a secret at %q", path)}
		}
		document.SecretFiles = slices.Delete(document.SecretFiles, at, at+1)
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
