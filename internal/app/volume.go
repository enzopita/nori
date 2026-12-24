package app

import (
	"crypto/sha256"
	"encoding/base32"
	"errors"
	"fmt"
	"path"
	"regexp"
	"strings"
	"unicode"
)

// UsedVolume puts a volume of the project in a folder of an app, as a person chose it.
type UsedVolume struct {
	Name   string `json:"name" maxLength:"64" doc:"Name of the volume, which is unique in the project. Nori creates it if the project does not have it yet"`
	Folder string `json:"folder" maxLength:"1024" doc:"Folder of the app where the volume is, such as /var/lib/data"`
}

// PlacedVolume says which volume is in a folder of an app, for the agent.
type PlacedVolume struct {
	Volume string `json:"volume"` // its ID
	Folder string `json:"folder"`
	// New says that the operation creates the volume. The machine has to have the
	// others already: an empty one in their place would look as if the data was lost.
	New bool `json:"new,omitempty"`
	// Shared says that several apps of an import have the new volume. The first one that
	// gets there creates it, and it stays if another one is not created.
	Shared bool `json:"shared,omitempty"`
}

const (
	// VolumeNameMaxLength is how many characters the name of a volume can have.
	VolumeNameMaxLength = 64
	// maxFolder is how many bytes the path of a folder can have.
	maxFolder = 1024
	// maxVolumes is far more than any app has.
	maxVolumes = 100
)

// VolumeNames are the names that a volume can have, which are the ones of Docker.
var VolumeNames = regexp.MustCompile("^[A-Za-z0-9][A-Za-z0-9._-]*$")

var (
	errNotVolume = fmt.Errorf("it is not the name of a volume, which has letters, digits, dots, hyphens and underscores, starts with a letter or a digit, "+
		"and has at most %d characters. An app cannot use a folder of the machine", VolumeNameMaxLength)
	errNotFolder = errors.New(`it is not a folder where a volume can be: it needs to start with /, without . or .. in it and without / at the end, ` +
		`and it cannot have spaces, quotes, or any of : \ % $`)
	errSameFolder     = errors.New("the app has another volume in the same folder")
	errTooManyVolumes = fmt.Errorf("an app can have at most %d volumes", maxVolumes)
	// errNoDataFolder goes on after the name of an image.
	errNoDataFolder = errors.New("keeps data in a folder where Nori cannot put a volume")
)

// checkVolumes returns an InvalidError if no app can have these volumes together,
// whatever else it has.
func checkVolumes(volumes []UsedVolume) error {
	if len(volumes) > maxVolumes {
		return InvalidError{"volumes", errTooManyVolumes}
	}
	taken := map[string]bool{}
	for i, volume := range volumes {
		option := fmt.Sprintf("volumes[%d]", i)
		if len(volume.Name) > VolumeNameMaxLength || !VolumeNames.MatchString(volume.Name) {
			return InvalidError{option + ".name", errNotVolume}
		}
		if !isFolder(volume.Folder) {
			return InvalidError{option + ".folder", errNotFolder}
		}
		if taken[volume.Folder] {
			return InvalidError{option + ".folder", errSameFolder}
		}
		taken[volume.Folder] = true
	}
	return nil
}

// isFolder reports whether a text is the path of a folder where a volume can be. Two
// different ones are never the same folder, and a unit can have each as it is.
func isFolder(text string) bool {
	unsafe := strings.ContainsFunc(text, func(r rune) bool {
		return unicode.IsSpace(r) || !unicode.IsPrint(r) || strings.ContainsRune(`"'\%$:`, r)
	})
	return !unsafe && len(text) <= maxFolder && path.IsAbs(text) && path.Clean(text) == text && text != "/"
}

// DataFolder returns a folder where an image keeps data, as the image writes it, in
// the form of the folder of a volume. It fails if no volume can be there, without the
// name of the folder in the error, because a registry wrote it.
func DataFolder(written string) (string, error) {
	folder := path.Clean(written)
	if !isFolder(folder) {
		return "", errNoDataFolder
	}
	return folder, nil
}

// DataVolume returns the ID of the volume that an operation creates for a folder where
// the image keeps data. Only the agent learns which folders those are, and only the
// server decides which volumes exist. So both of them make the same ID, from one that
// the server chose, and an operation that begins again finds the volume that it made.
func DataVolume(operation, folder string) string {
	sum := sha256.Sum256([]byte(operation + ":" + folder))
	return strings.ToLower(base32.StdEncoding.EncodeToString(sum[:]))[:idLength]
}

// CheckDataFolders returns why Nori cannot create a volume for each one of the folders
// where an image keeps data, if it cannot. It goes on after the name of the image. The
// agent asks before it creates them, and the server before it records them.
func CheckDataFolders(folders []string) error {
	if len(folders) > maxVolumes {
		return fmt.Errorf("keeps data in %d folders where the app has nothing, and Nori creates volumes for at most %d of them", len(folders), maxVolumes)
	}
	taken := map[string]bool{}
	for _, folder := range folders {
		if !isFolder(folder) || taken[folder] {
			return errNoDataFolder
		}
		taken[folder] = true
	}
	return nil
}

// CheckVolumes returns why the volumes of an order are not the ones that its document
// has, in valid folders, if they are not. The document was checked.
func (o Order) CheckVolumes() error {
	taken := map[string]bool{}
	for _, volume := range o.Volumes {
		if !IsID(volume.Volume) || !isFolder(volume.Folder) || taken[volume.Folder] {
			return errors.New("the server sent an order with a volume that no app can have")
		}
		taken[volume.Folder] = true
	}
	for _, volume := range o.Document.Volumes {
		if !taken[volume.Folder] {
			return errors.New("the server sent an order without a volume that its document has")
		}
	}
	return nil
}
