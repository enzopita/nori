// Package private keeps files that only the current user can read.
package private

import (
	"errors"
	"os"
	"path/filepath"
)

// WriteFile writes a file, and its directory if there is none. It replaces the
// file that was there as a whole: if it fails, that file stays as it was.
func WriteFile(path string, content []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	// A temporary file is readable only by its owner, and renaming it never
	// leaves half a file behind, once its content is on the disk.
	file, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+"-")
	if err != nil {
		return err
	}
	_, err = file.Write(content)
	if err := errors.Join(err, file.Sync(), file.Close()); err != nil {
		return errors.Join(err, os.Remove(file.Name()))
	}
	if err := os.Rename(file.Name(), path); err != nil {
		return errors.Join(err, os.Remove(file.Name()))
	}
	return nil
}
