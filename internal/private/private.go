// Package private keeps files that only the current user can read.
package private

import (
	"errors"
	"os"
	"path/filepath"
)

// File is a file about to be written. Whoever creates it knows that it can be
// written, and either replaces or discards it.
type File struct {
	path      string
	temporary *os.File
}

// Create prepares a file, and its directory if there is none. The file that was
// there stays as it was until Replace.
func Create(path string) (*File, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	// A temporary file is readable only by its owner, and renaming it never
	// leaves half a file behind, once its content is on the disk.
	temporary, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+"-")
	if err != nil {
		return nil, err
	}
	return &File{path: path, temporary: temporary}, nil
}

// Replace writes the content, and replaces the file that was there as a whole.
// If it fails, that file stays as it was.
func (f *File) Replace(content []byte) error {
	_, err := f.temporary.Write(content)
	if err := errors.Join(err, f.temporary.Sync(), f.temporary.Close()); err != nil {
		return errors.Join(err, os.Remove(f.temporary.Name()))
	}
	if err := os.Rename(f.temporary.Name(), f.path); err != nil {
		return errors.Join(err, os.Remove(f.temporary.Name()))
	}
	return nil
}

// Discard leaves the file that was there as it was.
func (f *File) Discard() error {
	return errors.Join(f.temporary.Close(), os.Remove(f.temporary.Name()))
}
