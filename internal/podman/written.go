package podman

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/enzopita/nori/internal/app"
	"github.com/enzopita/nori/internal/private"
)

// written is what the machine keeps of the unit that Nori last gave to an app. It is
// enough to name what someone changed later. The unit can have a secret, so there is no
// other copy of its values: only a digest of each line.
type written struct {
	Unit  app.Unit `json:"unit"`
	Lines []option `json:"lines"`
	// Images are the ones that the unit names, of the current and of the previous revision.
	// The app needs them also while someone deleted its unit.
	Images unitImages `json:"images"`
	// Accepted are the ones of the revision that the app has for the server, which is another
	// one while a change goes on, and after one that could not go back. It is nil until the app
	// has a revision.
	Accepted *unitImages `json:"accepted,omitempty"`
	// Container is the one that the app got with the unit, or nil if nobody saw it run.
	Container *madeContainer `json:"container,omitempty"`
	// Before is the container that the app had with another unit before this one. If a change
	// gives the app that unit again, its container has to be like this one.
	Before *containerBefore `json:"before,omitempty"`
}

// unitImages are the IDs that Podman gives to the images of an app. Each one is empty if the
// unit does not say it.
type unitImages struct {
	Current  string `json:"current,omitempty"`
	Previous string `json:"previous,omitempty"`
}

// imagesOf returns the images that a unit names. Someone can have written anything there,
// so only an ID counts.
func imagesOf(unit string) unitImages {
	labels := labelsIn(unit)
	named := func(label string) string {
		if id := labels[label]; imageID.MatchString(id) {
			return id
		}
		return ""
	}
	return unitImages{Current: named(imageLabel), Previous: named(previousImageLabel)}
}

var imageID = regexp.MustCompile("^[0-9a-f]{64}$")

// containerBefore is a container that an app got with the unit that has a digest.
type containerBefore struct {
	Unit      string        `json:"unit"`
	Container madeContainer `json:"container"`
}

const writtenName = "written.json"

// option is something of a unit or of a container, whose value is only a digest.
type option struct {
	Name   string `json:"name"` // what a person can read, or empty
	Digest string `json:"digest"`
}

func digestOf(text string) string {
	digest := sha256.Sum256([]byte(text))
	return hex.EncodeToString(digest[:])
}

// unitOf describes a unit with this content.
func unitOf(content string) app.Unit {
	rest, starts := strings.CutSuffix(content, installSection)
	return app.Unit{Digest: digestOf(rest), Starts: starts}
}

// readWritten returns what the machine keeps of the unit that Nori last gave to an app.
// It is empty if Nori gave it none, or if nobody can read it anymore. Without it, nobody can
// name what someone changes in the app, but Nori can still say everything else of the app,
// and change it.
func readWritten(appID string) (written, error) {
	folder, err := filesOf(appID)
	if err != nil {
		return written{}, err
	}
	kept, err := writtenAt(filepath.Join(folder, writtenName))
	if err != nil {
		slog.Warn("cannot read what the machine keeps of the unit of an app, so what someone changes in it has no name", "app", appID, "error", err)
		return written{}, nil
	}
	return kept, nil
}

// writtenAt does what readWritten does with a file, but fails if nobody can read it.
func writtenAt(path string) (written, error) {
	content, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return written{}, nil
	}
	if err != nil {
		return written{}, err
	}
	var kept written
	if err := json.Unmarshal(content, &kept); err != nil {
		return written{}, fmt.Errorf("the file %s is damaged: %w", path, err)
	}
	return kept, nil
}

// imagesOfApps returns the images that the machine keeps of the unit of each app, and of its
// revision. It fails if nobody can read that of an app, which can need an image that nothing
// else names.
func imagesOfApps() ([]unitImages, error) {
	folder, err := filesOf("")
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(folder)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	images := make([]unitImages, 0, len(entries))
	for _, entry := range entries {
		if !app.IsID(entry.Name()) {
			continue
		}
		kept, err := writtenAt(filepath.Join(folder, entry.Name(), writtenName))
		if err != nil {
			return nil, err
		}
		images = append(images, kept.Images)
		if kept.Accepted != nil {
			images = append(images, *kept.Accepted)
		}
	}
	return images, nil
}

// keepWritten keeps what Nori gives to an app as its unit. If only whether the app starts
// with the machine changes, its container is still the same. If the app gets its unit from
// before again, the container that it had with that one counts again.
func keepWritten(appID, content string) error {
	kept, err := readWritten(appID)
	if err != nil {
		return err
	}
	now := written{
		Unit: unitOf(content), Lines: linesOf(content), Images: imagesOf(content), Accepted: kept.Accepted,
		Container: kept.Container, Before: kept.Before,
	}
	if kept.Unit.Digest != now.Unit.Digest {
		now.Container, now.Before = nil, nil
		if kept.Before != nil && kept.Before.Unit == now.Unit.Digest {
			now.Container = &kept.Before.Container
		}
		if kept.Container != nil {
			now.Before = &containerBefore{kept.Unit.Digest, *kept.Container}
		}
	}
	return keep(appID, now)
}

// acceptImages keeps that the unit that Nori last gave to an app is the one of its revision,
// and so are the images that it names.
func acceptImages(appID string) error {
	kept, err := readWritten(appID)
	if err != nil || kept.hasAccepted(kept.Images) {
		return err
	}
	kept.Accepted = &kept.Images
	return keep(appID, kept)
}

// hasAccepted reports whether some images are the ones of the revision of the app.
func (w written) hasAccepted(images unitImages) bool {
	return w.Accepted != nil && *w.Accepted == images
}

func keep(appID string, w written) error {
	folder, err := filesOf(appID)
	if err != nil {
		return err
	}
	content, err := json.Marshal(w)
	if err != nil {
		return err
	}
	path := filepath.Join(folder, writtenName)
	if err := private.RemoveUnfinished(path); err != nil {
		return err
	}
	return replace(path, content)
}

const (
	maxOption = 64
	// maxReceived is how long the name of a variable or the path of a file can be here.
	maxReceived = 128
)

var (
	// optionPattern takes the options of systemd and Quadlet. Another text can be a part
	// of a value, so nobody sees it.
	optionPattern   = regexp.MustCompile("^[A-Z][A-Za-z0-9-]*$")
	variablePattern = regexp.MustCompile(`^"?([A-Za-z_][A-Za-z0-9_]*)=`)
	// targetPattern takes the name of a variable or the path of a file.
	targetPattern = regexp.MustCompile("(?:^|,)target=([A-Za-z_][A-Za-z0-9_]*|/[A-Za-z0-9_./-]+)(?:,|$)")
)

// linesOf returns the options that a unit sets, in order.
func linesOf(content string) []option {
	var lines []option
	for line := range strings.Lines(strings.ReplaceAll(content, "\\\n", " ")) { // a backslash joins two lines
		line = strings.TrimSpace(line)
		if line == "" || strings.ContainsAny(line[:1], "#;[") {
			continue
		}
		name, value, _ := strings.Cut(line, "=")
		lines = append(lines, option{nameOf(strings.TrimSpace(name), strings.TrimSpace(value)), digestOf(line)})
	}
	return lines
}

// nameOf returns what a person can read of an option of a unit: its name and, for what
// the app receives as a variable or as a file with a secret, where it receives it.
func nameOf(name, value string) string {
	if len(name) > maxOption || !optionPattern.MatchString(name) {
		return ""
	}
	pattern := map[string]*regexp.Regexp{"Environment": variablePattern, "Secret": targetPattern}[name]
	if pattern == nil {
		return name
	}
	if found := pattern.FindStringSubmatch(value); len(found) == 2 && len(found[1]) <= maxReceived {
		return name + " " + found[1]
	}
	return name
}

// changedOptions returns the names of what only one of two lists has, for a person.
func changedOptions(before, after []option) []string {
	left := map[option]int{}
	for _, o := range before {
		left[o]++
	}
	for _, o := range after {
		left[o]--
	}
	var names []string
	for o, count := range left {
		if count != 0 && o.Name != "" {
			names = append(names, o.Name)
		}
	}
	slices.Sort(names)
	return app.ShortOptions(slices.Compact(names))
}
