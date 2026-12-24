package cli

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/enzopita/nori/internal/api"
	"github.com/enzopita/nori/internal/compose"
)

// composeNames are the files that Docker Compose looks for, in order, and
// overrideNames the ones that it also reads if they are there.
var (
	composeNames  = []string{"compose.yaml", "compose.yml", "docker-compose.yml", "docker-compose.yaml"}
	overrideNames = []string{"compose.override.yml", "compose.override.yaml", "docker-compose.override.yml", "docker-compose.override.yaml"}
)

// collected is a source with its files, which nori read only once.
type collected struct {
	sent api.ImportSource // to the server
	// repeated is the source without the values that the person typed, as whoever repeats
	// the command has it before typing them again.
	repeated api.ImportSource
}

// collectSource returns a source with the files as they are now.
func collectSource(args []string, source api.ImportSource) (collected, error) {
	name := ""
	if len(args) == 1 {
		name = args[0]
	}
	read, folder, err := readComposeFile(name)
	if err != nil {
		return collected{}, err
	}
	resolved, err := filepath.EvalSymlinks(folder)
	if err != nil {
		return collected{}, err
	}
	c := &collector{folder: resolved, seen: map[string]api.BesideFile{}, inside: map[string][]string{}}
	source.File, source.Folder, source.Override = read.File, read.Folder, read.Override
	repeated := source
	source.Beside = c.besideOf(source)
	repeated.Values, repeated.Beside = nil, source.Beside
	if len(source.Values) != 0 { // which can be in the paths of the other files
		repeated.Beside = c.besideOf(repeated)
	}
	return collected{source, repeated}, nil
}

// besideOf collects what the Compose file names in its folder. The module that converts
// the file says what that is, so both sides agree.
func (c *collector) besideOf(sent api.ImportSource) []api.BesideFile {
	// The values of the .env can be in the paths of the other files.
	sent.Beside = c.collect(len(sent.File), []compose.Wanted{{Path: compose.EnvName}})
	return c.collect(len(sent.File), compose.Paths(sent.ForConverter()))
}

// readComposeFile returns a Compose file, and what a plan needs to know of its folder.
// Without a name, it looks for the file where Docker Compose does.
func readComposeFile(name string) (source api.ImportSource, folder string, err error) {
	if name == "" {
		for _, known := range composeNames {
			if _, err := os.Stat(known); err == nil {
				name = known
				break
			}
		}
		if name == "" {
			return api.ImportSource{}, "", usageError{fmt.Errorf("this folder has no Compose file, such as %s. Give its path", composeNames[0])}
		}
		for _, other := range overrideNames {
			if _, err := os.Stat(other); err == nil {
				source.Override = other
				break
			}
		}
	}
	text, kind, err := readText(name, compose.MaxSize)
	switch {
	case err != nil:
		return api.ImportSource{}, "", fmt.Errorf("cannot read the Compose file: %w", err)
	case kind == compose.FoundTooLarge:
		return api.ImportSource{}, "", fmt.Errorf("the Compose file has more than %d MiB", compose.MaxSize>>20)
	case kind != compose.FoundFile:
		return api.ImportSource{}, "", errors.New("the Compose file is not a file with text")
	}
	folder, err = filepath.Abs(filepath.Dir(name))
	if err != nil {
		return api.ImportSource{}, "", err
	}
	source.File, source.Folder = text, filepath.Base(folder)
	return source, folder, nil
}

// readText returns what a file has, if it is text of at most limit bytes. If not, it
// returns what is there instead.
func readText(name string, limit int) (string, compose.FoundKind, error) {
	// Opening something else, such as a pipe, could wait forever.
	info, err := os.Stat(name)
	if err != nil {
		return "", "", err
	}
	if !info.Mode().IsRegular() {
		return "", compose.FoundSpecial, nil
	}
	file, err := os.Open(name)
	if err != nil {
		return "", "", err
	}
	defer file.Close()
	content, err := io.ReadAll(io.LimitReader(file, int64(limit)+1))
	if err != nil {
		return "", "", err
	}
	if len(content) > limit {
		return "", compose.FoundTooLarge, nil
	}
	if text := string(content); utf8.ValidString(text) && !strings.Contains(text, "\x00") {
		return text, compose.FoundFile, nil
	}
	return "", compose.FoundNotText, nil
}

// collector finds what is beside a Compose file. It takes nothing outside of its
// folder: a template from the internet could name any file of the person who imports it.
type collector struct {
	folder string // without links
	left   int    // bytes that still fit
	found  []api.BesideFile

	// What it read already. It does not read that again, because a file can change meanwhile.
	seen   map[string]api.BesideFile // by path
	inside map[string][]string       // paths of the files in a folder
}

// collect returns what is at each path beside a Compose file. The files of a folder
// come with it if they become configuration files.
func (c *collector) collect(taken int, paths []compose.Wanted) []api.BesideFile {
	c.left, c.found = compose.MaxSize-taken, nil
	for _, wanted := range paths {
		if kind := c.add(wanted.Path); kind == compose.FoundFolder && wanted.HasFiles {
			c.addFilesOf(wanted.Path)
		}
	}
	return c.found
}

// add finds what is at a path, and returns its kind.
func (c *collector) add(name string) compose.FoundKind {
	file := c.look(name)
	file.Path = name
	c.found = append(c.found, file)
	return compose.FoundKind(file.Kind)
}

func (c *collector) look(name string) api.BesideFile {
	tooLarge := api.BesideFile{Kind: api.FoundKind(compose.FoundTooLarge)}
	if len(c.found) >= compose.MaxFiles {
		return tooLarge
	}
	file, isSeen := c.seen[name]
	if !isSeen {
		file = c.read(name)
	}
	if len(file.Content) > c.left {
		return tooLarge
	}
	if file.Kind != tooLarge.Kind { // which could fit if more is left
		c.seen[name] = file
	}
	c.left -= len(file.Content)
	return file
}

func (c *collector) read(name string) api.BesideFile {
	kind := func(kind compose.FoundKind) api.BesideFile { return api.BesideFile{Kind: api.FoundKind(kind)} }
	resolved, err := filepath.EvalSymlinks(filepath.Join(c.folder, filepath.FromSlash(name)))
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return kind(c.missing(name))
	case err != nil:
		return kind(compose.FoundUnreadable)
	case !c.isInside(resolved):
		return kind(compose.FoundOutside)
	}
	info, err := os.Lstat(resolved)
	if err != nil {
		return kind(compose.FoundUnreadable)
	}
	if info.IsDir() {
		entries, err := os.ReadDir(resolved)
		switch {
		case err != nil:
			return kind(compose.FoundUnreadable)
		case len(entries) == 0:
			return kind(compose.FoundEmptyFolder)
		default:
			return kind(compose.FoundFolder)
		}
	}
	text, what, err := readText(resolved, c.left)
	if err != nil {
		return kind(compose.FoundUnreadable)
	}
	return api.BesideFile{Kind: api.FoundKind(what), Content: text, Executable: what == compose.FoundFile && info.Mode()&0o111 != 0}
}

// missing tells a path where there is nothing from a link that leads to nothing.
func (c *collector) missing(name string) compose.FoundKind {
	for at := name; at != "."; at = path.Dir(at) {
		link := filepath.Join(c.folder, filepath.FromSlash(at))
		target, err := os.Readlink(link)
		if err != nil {
			continue // it is not a link
		}
		if !filepath.IsAbs(target) {
			target = filepath.Join(filepath.Dir(link), target)
		}
		if !c.isInside(target) {
			return compose.FoundOutside
		}
		if _, err := os.Stat(link); err != nil {
			return compose.FoundUnreadable
		}
	}
	return compose.FoundNothing
}

func (c *collector) isInside(resolved string) bool {
	inside, err := filepath.Rel(c.folder, resolved)
	return err == nil && filepath.IsLocal(inside)
}

// addFilesOf finds every file in a folder.
func (c *collector) addFilesOf(folder string) {
	names, isSeen := c.inside[folder]
	if !isSeen {
		names = c.filesOf(folder)
		c.inside[folder] = names
	}
	for _, name := range names {
		if len(c.found) > compose.MaxFiles {
			return // the last one says that they are too many
		}
		c.add(name)
	}
}

// filesOf returns the paths of the files in a folder, with one more than there can be if
// they are too many. What has no path that JSON can have is in seen already.
func (c *collector) filesOf(folder string) []string {
	var names []string
	root := filepath.Join(c.folder, filepath.FromSlash(folder))
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		root = resolved // WalkDir does not follow a link
	}
	err := filepath.WalkDir(root, func(at string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		inside, err := filepath.Rel(root, at)
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		name := path.Join(folder, filepath.ToSlash(inside))
		if !utf8.ValidString(name) { // JSON would give it another name
			name = strings.ToValidUTF8(name, "\ufffd")
			c.seen[name] = api.BesideFile{Kind: api.FoundKind(compose.FoundNotText)}
		}
		names = append(names, name)
		if len(names) > compose.MaxFiles {
			return fs.SkipAll
		}
		return nil
	})
	if err != nil {
		names = append(names, folder+"/")
		c.seen[folder+"/"] = api.BesideFile{Kind: api.FoundKind(compose.FoundUnreadable)}
	}
	return names
}
