package app

import (
	"errors"
	"fmt"
	"unicode/utf8"
)

// File is a config file of an app: a text that the app can read and not change.
type File struct {
	Path string `json:"path" maxLength:"1024" doc:"Where the app has the file, such as /etc/nginx/nginx.conf"`
	// Content is what the app reads. Nothing is replaced in it, not even $${.
	Content    string `json:"content" doc:"Text of the file. The app reads it exactly as it is here: nothing is replaced in it"`
	Executable bool   `json:"executable,omitempty" doc:"Whether the app can run the file, such as a script"`
}

const (
	// MaxFile is how many bytes a config file can have.
	MaxFile = 256 << 10
	// maxFiles is how many bytes all the ones of an app can have together.
	maxFiles = 1 << 20
)

var (
	errLargeFile  = errors.New("a config file can have at most 256 KiB. More than that is data, and goes in a volume")
	errLargeFiles = errors.New("the config files of an app can have at most 1 MiB together. More than that is data, and goes in a volume")
)

// checkFiles returns an InvalidError for the first file that the app cannot have, beside
// what it has in other places.
func (d Document) checkFiles(taken places) error {
	if len(d.Files) > maxInList {
		return InvalidError{"files", errLongList}
	}
	all := 0
	for i, file := range d.Files {
		option := fmt.Sprintf("files[%d]", i)
		if err := taken.add(file.Path, true); err != nil {
			return InvalidError{option + ".path", err}
		}
		if len(file.Content) > MaxFile {
			return InvalidError{option + ".content", errLargeFile}
		}
		if !utf8.ValidString(file.Content) {
			return InvalidError{option + ".content", ErrNotUnicode}
		}
		all += len(file.Content)
	}
	if all > maxFiles {
		return InvalidError{"files", errLargeFiles}
	}
	return nil
}
