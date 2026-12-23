// Package private keeps files that only the current user can read.
package private

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"syscall"
)

// Exposed returns the ones among these files that other users can read. Nori
// creates none like that, but a backup or another program can leave one, and a
// folder of Windows shows every file as open to everyone in WSL.
func Exposed(paths ...string) []string {
	return slices.DeleteFunc(slices.Clone(paths), func(path string) bool { return !isExposed(path) })
}

// isExposed reports whether other users have the permissions to read a file, and
// to enter every directory on the way to it. The group counts as other users, even
// if nobody else is in it, and one user can enter a directory as its group, and
// read a file there as everyone else. A file that cannot be examined is not
// exposed: what is wrong with it is for whoever uses it to find out.
func isExposed(path string) bool {
	const read, enter = 0o044, 0o011 // for the group, and for everyone else
	path, err := filepath.EvalSymlinks(path)
	if err != nil {
		return false
	}
	if !allows(path, read) {
		return false
	}
	for dir := filepath.Dir(path); allows(dir, enter); dir = filepath.Dir(dir) {
		if dir == filepath.Dir(dir) {
			return true
		}
	}
	return false
}

// allows reports whether a file or directory has any of these permissions.
func allows(path string, permissions os.FileMode) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode()&permissions != 0
}

// OwnedByOther returns the ones among these files whose owner is another user, so
// that the current one cannot change who reads them.
func OwnedByOther(paths ...string) []string {
	return slices.DeleteFunc(slices.Clone(paths), func(path string) bool {
		info, err := os.Stat(path)
		if err != nil {
			return true
		}
		status, ok := info.Sys().(*syscall.Stat_t)
		return !ok || int(status.Uid) == os.Getuid()
	})
}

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
