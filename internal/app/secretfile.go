package app

import (
	"errors"
	"fmt"
	"path"
	"regexp"
	"strings"
	"unicode"
)

// SecretFile is a file of the app that has the whole value of a secret, and nothing
// else.
type SecretFile struct {
	Secret string `json:"secret" doc:"Name of the secret of the project"`
	Path   string `json:"path" doc:"Path of the file for the app, such as /run/secrets/tls.key"`
	User   int    `json:"user,omitempty" minimum:"0" maximum:"65535" doc:"Number of the user of the image that owns the file. It is 0, which is root, if it is missing"`
	Group  int    `json:"group,omitempty" minimum:"0" maximum:"65535" doc:"Number of the group of the image that the file has. It is 0, which is root, if it is missing"`
	Mode   string `json:"mode,omitempty" doc:"Who can read the file, as chmod writes it in digits, such as 0400 for only its owner. It is 0444, which is every user of the app, if it is missing"`
}

const (
	defaultMode = "0444"
	// lastUserID is the number of the last user that an app can have (ADR 0013).
	lastUserID = 65535
	// maxPath is how many bytes the path of a file can have.
	maxPath = 1024
	// maxSecretFiles is far more than any app needs. Each one takes a call of Podman.
	maxSecretFiles = 100
	// maxInSecretFiles is how many bytes they can have together, so that the server can
	// send all the secrets of an app at once.
	maxInSecretFiles = 1 << 20
)

var (
	modePattern = regexp.MustCompile("^0?[0-7]{3}$")

	errNotSecretName = errors.New("it is not the name of a secret, which has up to 255 letters, digits and underscores, and starts with a letter or an underscore")
	errNotFile       = errors.New(`it is not the path of a file where a secret can be: it needs to start with /, without . or .. in it and without / at the end, ` +
		`and it cannot have spaces, quotes, or any of : , \ % $`)
	errSameFile       = errors.New("another file of a secret is in the same place, or in a folder with this name")
	errFileOfVolume   = errors.New("a volume is in the same place, or in a folder with this name")
	errNotUserID      = fmt.Errorf("it is not the number of a user or a group, from 0 to %d", lastUserID)
	errNotMode        = errors.New("it is not a mode, such as 0400 for a file that only its owner can read")
	errTooManyFiles   = fmt.Errorf("an app can have at most %d files with secrets", maxSecretFiles)
	errFilesTooLarge  = errors.New("the files with secrets have more than 1 MiB together")
	errUnknownBetween = fmt.Errorf("%w: the one that this has between ${ and }", ErrUnknownSecret)
)

// ModeOrDefault returns the mode of the file, also if nobody chose one.
func (f SecretFile) ModeOrDefault() string {
	if f.Mode == "" {
		return defaultMode
	}
	return f.Mode
}

// File is a file of an app with its content.
type File struct {
	SecretFile
	Content Hidden
}

// Files returns the files of the app that have secrets, with their values. It returns an
// InvalidError that names the first one that no app can have, if there is one.
func (d Document) Files(secrets map[string]Hidden) ([]File, error) {
	if err := d.checkSecretFiles(); err != nil {
		return nil, err
	}
	if err := d.checkSizeOfFiles(sizesOf(secrets)); err != nil {
		return nil, err
	}
	files := make([]File, 0, len(d.SecretFiles))
	for _, file := range d.SecretFiles {
		files = append(files, File{file, secrets[file.Secret]})
	}
	return files, nil
}

// checkSecretFiles returns an InvalidError that names the first file that is wrong,
// whatever the secrets are.
func (d Document) checkSecretFiles() error {
	if len(d.SecretFiles) > maxSecretFiles {
		return InvalidError{"secret_files", errTooManyFiles}
	}
	files, folders := map[string]bool{}, map[string]bool{}
	for i, file := range d.SecretFiles {
		option := fmt.Sprintf("secret_files[%d]", i)
		switch {
		case !isSecretName(file.Secret):
			return InvalidError{option + ".secret", errNotSecretName}
		case !isFile(file.Path):
			return InvalidError{option + ".path", errNotFile}
		case file.User < 0 || file.User > lastUserID:
			return InvalidError{option + ".user", errNotUserID}
		case file.Group < 0 || file.Group > lastUserID:
			return InvalidError{option + ".group", errNotUserID}
		case file.Mode != "" && !modePattern.MatchString(file.Mode):
			return InvalidError{option + ".mode", errNotMode}
		}
		taken := files[file.Path] || folders[file.Path]
		files[file.Path] = true
		for folder := path.Dir(file.Path); folder != "/"; folder = path.Dir(folder) {
			taken = taken || files[folder]
			folders[folder] = true
		}
		if taken {
			return InvalidError{option + ".path", errSameFile}
		}
	}
	return nil
}

// checkFilesBesideVolumes returns an InvalidError that names the first file with a secret
// that is where a volume needs a folder. A file can be inside a volume. The files and the
// volumes were checked.
func (d Document) checkFilesBesideVolumes() error {
	for i, file := range d.SecretFiles {
		for _, volume := range d.Volumes {
			if strings.HasPrefix(volume.Folder+"/", file.Path+"/") {
				return InvalidError{fmt.Sprintf("secret_files[%d].path", i), errFileOfVolume}
			}
		}
	}
	return nil
}

// checkSizeOfFiles returns an InvalidError if a file has a secret that sizeOf does not
// know, or if the files have too much together.
func (d Document) checkSizeOfFiles(sizeOf func(secret string) (int, bool)) error {
	all := 0
	for i, file := range d.SecretFiles {
		size, found := sizeOf(file.Secret)
		if !found {
			return InvalidError{fmt.Sprintf("secret_files[%d].secret", i), ErrUnknownSecret}
		}
		all += size
	}
	if all > maxInSecretFiles {
		return InvalidError{"secret_files", errFilesTooLarge}
	}
	return nil
}

// isFile reports whether a text is the path of a file where a secret can be. Two
// different ones are never the same file, and a unit can have each as it is.
func isFile(text string) bool {
	unsafe := strings.ContainsFunc(text, func(r rune) bool {
		return unicode.IsSpace(r) || !unicode.IsPrint(r) || strings.ContainsRune(`"'\%$:,`, r)
	})
	return !unsafe && len(text) <= maxPath && path.IsAbs(text) && path.Clean(text) == text && text != "/"
}
