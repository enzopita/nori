package podman

import (
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/enzopita/nori/internal/app"
	"github.com/enzopita/nori/internal/private"
)

// filesOf returns the folder of the machine with the config files of an app, and with what
// Nori keeps of its unit. It is not with the data of the agent, because the app needs the
// files without the agent, and an agent that was restored from an older copy finds them as
// they are.
func filesOf(appID string) (string, error) {
	data := os.Getenv("XDG_DATA_HOME")
	if !filepath.IsAbs(data) {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		data = filepath.Join(home, ".local", "share")
	}
	return filepath.Join(data, "nori-apps", appID), nil
}

// writeFiles puts the config files of an order on the machine, and returns their
// paths in the same order. Nobody uses the ID of the operation again, so the files of a
// new revision never replace the ones of the revision that still runs.
//
// No other user of the machine reaches them, because their folder is private. The users
// of the app do, because the container has each file by itself.
func writeFiles(order app.Order) ([]string, error) {
	folder, err := filesOf(order.App.ID)
	if err != nil {
		return nil, err
	}
	paths := make([]string, 0, len(order.Document.Files))
	for i, file := range order.Document.Files {
		path := filepath.Join(folder, order.Operation, strconv.Itoa(i+1))
		// An agent that something killed in the middle of this operation can have left one.
		if err := private.RemoveUnfinished(path); err != nil {
			return nil, err
		}
		written, err := private.Create(path)
		if err != nil {
			return nil, err
		}
		if err := written.Chmod(modeOf(file)); err != nil {
			return nil, errors.Join(err, written.Discard())
		}
		if err := written.Replace([]byte(file.Content)); err != nil {
			return nil, err
		}
		paths = append(paths, path)
	}
	return paths, nil
}

func modeOf(file app.File) os.FileMode {
	if file.Executable {
		return 0o555
	}
	return 0o444
}

// leftFile is how Nori left a config file of an app on the machine. The unit of the app
// says it in a comment. So the digest of the unit, which the server records, covers the
// files too, and nobody has to keep it anywhere else.
type leftFile struct {
	Path   string      `json:"path"`  // on the machine
	Place  string      `json:"place"` // in the container
	Mode   os.FileMode `json:"mode"`
	Size   int64       `json:"size"`
	Digest string      `json:"digest"`
}

// leftMark is how the comment of a unit about a config file begins. A JSON is after it,
// which never takes two lines.
const leftMark = "# Config file: "

func leftOn(path string, file app.File) leftFile {
	return leftFile{path, file.Path, modeOf(file), int64(len(file.Content)), digestOf(file.Content)}
}

func (f leftFile) comment() (string, error) {
	text, err := json.Marshal(f)
	if err != nil {
		return "", err
	}
	return leftMark + string(text) + "\n", nil
}

// compareFiles returns which config files that a unit of an app names are not as Nori left
// them.
func compareFiles(appID, unit string) ([]app.Drift, error) {
	folder, err := filesOf(appID)
	if err != nil {
		return nil, err
	}
	var found []app.Drift
	for line := range strings.Lines(unit) {
		text, ok := strings.CutPrefix(line, leftMark)
		var left leftFile
		// A comment that Nori did not write is not about a file of the app. The unit is then
		// not as recorded either.
		if !ok || json.Unmarshal([]byte(text), &left) != nil || filepath.Dir(filepath.Dir(left.Path)) != folder {
			continue
		}
		place := app.OptionName(left.Place)
		if place == "" { // as above, and nobody can say that something without a name is different
			continue
		}
		if kind := left.compare(); kind != "" {
			found = append(found, app.Drift{Kind: kind, File: app.Printable(left.Path), Options: []string{place}})
		}
	}
	return found, nil
}

// compare returns how the file is different now, or nothing if it is the same one.
func (f leftFile) compare() app.DriftKind {
	// Someone can have put something there that never ends, such as a named pipe, so this
	// opens only a file that has the size.
	now, err := os.Lstat(f.Path)
	if err != nil {
		return whyUnread(err)
	}
	if now.Mode() != f.Mode || now.Size() != f.Size { // a regular file has only its permissions there
		return app.FileChanged
	}
	content, err := os.ReadFile(f.Path)
	if err != nil {
		return whyUnread(err)
	}
	if digestOf(string(content)) != f.Digest {
		return app.FileChanged
	}
	return ""
}

// whyUnread returns how a config file is different that Nori cannot read with this error. It
// could when it wrote the file, so someone did something there.
func whyUnread(err error) app.DriftKind {
	if errors.Is(err, fs.ErrNotExist) {
		return app.FileMissing
	}
	slog.Warn("cannot read a config file of an app, so someone changed it", "error", err)
	return app.FileChanged
}

// removeFiles removes the config files of an app and what Nori keeps of its unit, if any.
func removeFiles(appID string) error {
	folder, err := filesOf(appID)
	if err != nil {
		return err
	}
	return os.RemoveAll(folder)
}

// removeFilesOf removes the config files that an app got from the operations whose
// secrets are doomed.
func removeFilesOf(appID string, doomed func(name string) bool) error {
	folder, err := filesOf(appID)
	if err != nil {
		return err
	}
	entries, err := os.ReadDir(folder)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	kept := false
	for _, entry := range entries {
		// Each operation has a folder with its ID.
		if !entry.IsDir() || !doomed(secretsOf(appID)+entry.Name()+"-") {
			kept = true
			continue
		}
		err = errors.Join(err, os.RemoveAll(filepath.Join(folder, entry.Name())))
	}
	if kept || err != nil {
		return err
	}
	return os.Remove(folder)
}

// bindFile is how Podman reads that a container has a file of the machine, which it can
// only read. The list has commas, and a field with one goes between quotes.
func bindFile(from, to string) string {
	quoted := func(field string) string { return `"` + strings.ReplaceAll(field, `"`, `""`) + `"` }
	// Where SELinux is on, a container reads only what has the label of the container.
	return "--mount=" + strings.Join([]string{"type=bind", quoted("src=" + from), quoted("dst=" + to), "ro=true", "relabel=private"}, ",")
}
