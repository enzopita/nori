// Package private keeps files that only the current user can read.
package private

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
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
	if err := makeDirectory(filepath.Dir(path)); err != nil {
		return nil, err
	}
	// A temporary file is readable only by its owner, and renaming it never
	// leaves half a file behind, once its content is on the disk.
	temporary, err := os.CreateTemp(filepath.Dir(path), temporaryPrefix(path))
	if err != nil {
		return nil, err
	}
	return &File{path: path, temporary: temporary}, nil
}

// makeDirectory creates a directory, and the ones on the way to it, unless it is
// there. Once it returns, not even a loss of power removes it.
func makeDirectory(path string) error {
	if info, err := os.Stat(path); err == nil && info.IsDir() {
		return nil
	}
	parent := filepath.Dir(path)
	if parent != path {
		if err := makeDirectory(parent); err != nil {
			return err
		}
	}
	if err := os.Mkdir(path, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	return syncDirectory(parent)
}

// Chmod changes the permissions of the file, for a file that others use in a way that
// does not go through its directory.
func (f *File) Chmod(mode os.FileMode) error { return f.temporary.Chmod(mode) }

// Replace writes the content, and replaces the file that was there as a whole.
// Once it returns, not even a loss of power brings that file back. If it fails,
// the file is either the one that was there or the new one.
func (f *File) Replace(content []byte) error {
	_, err := f.temporary.Write(content)
	if err := errors.Join(err, f.temporary.Sync(), f.temporary.Close()); err != nil {
		return errors.Join(err, os.Remove(f.temporary.Name()))
	}
	if err := os.Rename(f.temporary.Name(), f.path); err != nil {
		return errors.Join(err, os.Remove(f.temporary.Name()))
	}
	return syncDirectory(filepath.Dir(f.path))
}

// Remove removes a file, if it is there. Once it returns, not even a loss of power
// brings the file back.
func Remove(path string) error {
	err := os.Remove(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return syncDirectory(filepath.Dir(path))
}

// RemoveUnfinished removes what a program left that was killed between Create and
// Replace for a path. Nobody can be replacing the file meanwhile.
func RemoveUnfinished(path string) error {
	files, err := os.ReadDir(filepath.Dir(path))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, file := range files {
		if strings.HasPrefix(file.Name(), temporaryPrefix(path)) {
			err = errors.Join(err, Remove(filepath.Join(filepath.Dir(path), file.Name())))
		}
	}
	return err
}

// temporaryPrefix is how the name begins that a file has until it is in its place.
func temporaryPrefix(path string) string { return filepath.Base(path) + "-" }

// syncDirectory puts on the disk which files a directory has. A folder of Windows
// in WSL cannot do that, and keeps what it can.
func syncDirectory(path string) error {
	directory, err := os.Open(path)
	if err != nil {
		return err
	}
	err = directory.Sync()
	if errors.Is(err, syscall.EINVAL) || errors.Is(err, errors.ErrUnsupported) {
		err = nil
	}
	return errors.Join(err, directory.Close())
}

// Discard leaves the file that was there as it was.
func (f *File) Discard() error {
	return errors.Join(f.temporary.Close(), os.Remove(f.temporary.Name()))
}
