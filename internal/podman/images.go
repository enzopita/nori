package podman

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
)

// images are the ones that Nori downloaded to this machine. Podman does not know who
// downloaded an image, so a file says it.
type images struct {
	path string

	// getting is held for reading from before an operation gets an image until its
	// notes say which one. No image is deleted meanwhile, because nothing would say
	// yet that it is needed.
	getting sync.RWMutex
	// deleting is held by the only one that deletes images.
	deleting sync.Mutex
	// writing is held from when the file is read until it is written again.
	writing sync.Mutex
	// pulling is held for reading while Podman downloads an image, and for writing while
	// Nori deletes what can be damaged, which has layers that the download could be using.
	pulling sync.RWMutex
}

// downloaded is what Nori did to an image.
type downloaded struct {
	// New says that the machine did not have the image before.
	New bool `json:"new"`
	// Names are the ones that Nori gave to the image. It can have lost some since,
	// because a name is of one image at a time.
	Names []string `json:"names"`
	// Indexes has the exact name of each manifest of the image that came with a tag, with the
	// one of the index that came with it, or nothing if none did. The newest index stays.
	Indexes map[string]string `json:"indexes,omitempty"`
	// Held has when each import downloaded the image for an app that it did not create
	// yet, by the ID of the import.
	Held map[string]time.Time `json:"held,omitempty"`
}

// heldFor is how long an import keeps an image that no operation of its apps needs yet.
// They come right after the downloads, unless the machine loses the server. It does not
// hear of an import that ends between both. An app that comes later downloads its image
// again.
const heldFor = 7 * 24 * time.Hour

// isHeld reports whether an import still needs the image for an app.
func (d downloaded) isHeld() bool {
	for _, since := range d.Held {
		if time.Since(since) < heldFor {
			return true
		}
	}
	return false
}

// whyKept says what someone else did with an image, as it is now, that keeps Nori from
// deleting it. It is empty if there is nothing.
func (d downloaded) whyKept(now listedImage) string {
	switch i := slices.IndexFunc(now.Names, func(name string) bool { return !slices.Contains(d.Names, name) }); {
	case !d.New:
		return "Nori did not download it"
	case now.Containers > 0:
		return "a container uses it"
	case i >= 0:
		return "someone also named it " + now.Names[i]
	default:
		return ""
	}
}

// kept returns what Nori did to the images of the machine, by their IDs. The caller
// holds the lock for writing.
func (i *images) kept() (map[string]downloaded, error) {
	content, err := os.ReadFile(i.path)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]downloaded{}, nil
	}
	if err != nil {
		return nil, err
	}
	var kept map[string]downloaded
	if err := json.Unmarshal(content, &kept); err != nil {
		return nil, fmt.Errorf("the list of the images that Nori downloaded is damaged: %w. Delete %s, and Nori leaves on the machine the images that it had", err, i.path)
	}
	return kept, nil
}

func (i *images) keep(kept map[string]downloaded) error {
	content, err := json.Marshal(kept)
	if err != nil {
		return err
	}
	return replace(i.path, content)
}

// add writes down that Nori gave a name to an image, and whether the image is new. Two
// operations can download the same one at once, and only the first of them may see that
// it is new.
func (i *images) add(id, name string, isNew bool) error {
	i.writing.Lock()
	defer i.writing.Unlock()
	kept, err := i.kept()
	if err != nil {
		return err
	}
	image := kept[id]
	image.New = image.New || isNew
	if !slices.Contains(image.Names, name) {
		image.Names = append(image.Names, name)
	}
	kept[id] = image
	return i.keep(kept)
}

// addIndex writes down that a manifest of an image came with a tag, and which index came with
// it, by their exact names. Without an index, the one from before stays. It returns
// downloaded.Indexes as it is then.
func (i *images) addIndex(id, manifest, index string) (map[string]string, error) {
	i.writing.Lock()
	defer i.writing.Unlock()
	kept, err := i.kept()
	if err != nil {
		return nil, err
	}
	image := kept[id]
	if before, isKnown := image.Indexes[manifest]; isKnown && (index == "" || index == before) {
		return image.Indexes, nil
	}
	if image.Indexes == nil {
		image.Indexes = map[string]string{}
	}
	image.Indexes[manifest] = index
	kept[id] = image
	return image.Indexes, i.keep(kept)
}

// hold keeps images that an import downloaded until its apps have them.
func (i *images) hold(importing string, ids []string) error {
	i.writing.Lock()
	defer i.writing.Unlock()
	kept, err := i.kept()
	if err != nil {
		return err
	}
	for _, id := range ids {
		image := kept[id]
		if image.Held == nil {
			image.Held = map[string]time.Time{}
		}
		image.Held[importing] = time.Now()
		kept[id] = image
	}
	return i.keep(kept)
}

// letGo ends what hold began for the image of an app, which either has it now or will
// never exist. Another app of the import with the same image keeps it by having it.
func (i *images) letGo(importing, name string) error {
	i.writing.Lock()
	defer i.writing.Unlock()
	kept, err := i.kept()
	if err != nil {
		return err
	}
	for _, image := range kept {
		if slices.Contains(image.Names, name) {
			delete(image.Held, importing)
		}
	}
	return i.keep(kept)
}

// listedImage is what Podman says of an image when it lists them.
type listedImage struct {
	ID          string   `json:"Id"`
	Names       []string `json:"Names"`       // none if another image has all of its names now
	RepoDigests []string `json:"RepoDigests"` // as of inspected, so none without a name either
	Containers  int      `json:"Containers"`
}

// mayHaveDigest reports whether the machine can have the image with a digest already.
func (i listedImage) mayHaveDigest(digest string) bool {
	if i.ID != "" && len(i.RepoDigests) == 0 {
		return true // Podman does not say it
	}
	return slices.ContainsFunc(i.RepoDigests, func(name string) bool { return strings.HasSuffix(name, "@"+digest) })
}

// listImages returns every image that the machine has, by ID.
func listImages(ctx context.Context) (map[string]listedImage, error) {
	var listed []listedImage // an image with two names is there twice
	if err := list(ctx, &listed, "image", "ls", "--all", "--format", "json"); err != nil {
		return nil, fmt.Errorf("cannot list the images: %w", err)
	}
	found := make(map[string]listedImage, len(listed))
	for _, image := range listed {
		image.Names = slices.Concat(found[image.ID].Names, image.Names)
		slices.Sort(image.Names)
		image.Names = slices.Compact(image.Names)
		found[image.ID] = image
	}
	return found, nil
}

// DeleteUnusedImages deletes the images that Nori downloaded, that no app has in its
// current or in its previous revision, that no operation uses, and that no import holds.
// The function returns what each operation that did not end made until now.
//
// Whatever someone else did with an image keeps it: a name that Nori did not give, a
// container, or the image itself if it was there before. Podman is never forced.
//
// It does nothing while an operation gets an image. That one calls this when it ends.
func (a *Apps) DeleteUnusedImages(ctx context.Context, unfinished func() ([]Made, error)) error {
	a.images.deleting.Lock()
	defer a.images.deleting.Unlock()
	if !a.images.getting.TryLock() {
		return nil
	}
	defer a.images.getting.Unlock()
	a.images.writing.Lock()
	defer a.images.writing.Unlock()

	kept, err := a.images.kept()
	if err != nil || len(kept) == 0 {
		return err
	}
	// An operation puts its image in the unit of the app before it ends, so the units
	// have to be read after the operations.
	operations, err := unfinished()
	if err != nil {
		return err
	}
	needed, err := neededImages(operations)
	if err != nil {
		return err
	}
	listed, err := listImages(ctx)
	if err != nil {
		return err
	}
	var failures []error
	for id, image := range kept {
		now, exists := listed[id]
		if !exists {
			delete(kept, id)
			continue
		}
		if needed[id] || image.isHeld() || image.whyKept(now) != "" {
			continue
		}
		if err := deleteImage(ctx, now); err != nil {
			failures = append(failures, err)
			continue
		}
		delete(kept, id)
	}
	return errors.Join(append(failures, a.images.keep(kept))...)
}

// neededImages returns the IDs of the images that an app has in its current or in its
// previous revision, or that an operation gives to one. An app needs them also while its
// unit is gone. It fails if a unit does not say which one it has.
func neededImages(operations []Made) (map[string]bool, error) {
	needed := map[string]bool{}
	add := func(labels map[string]string) {
		needed[labels[imageLabel]] = true
		needed[labels[previousImageLabel]] = true
	}
	for i := range operations {
		needed[operations[i].ImageID] = true
		add(labelsIn(operations[i].Unit)) // which comes back if the operation is undone
	}
	onDisk, err := units()
	if err != nil {
		return nil, err
	}
	for _, unit := range onDisk {
		if unit.labels[imageLabel] == "" {
			return nil, fmt.Errorf("the unit %s does not say which image it has", unit.name)
		}
		add(unit.labels)
	}
	kept, err := imagesOfApps()
	if err != nil {
		return nil, err
	}
	for _, images := range kept {
		needed[images.Current], needed[images.Previous] = true, true
	}
	return needed, nil
}

// deleteImage deletes an image with its names. Podman would also delete the images that
// it was made from, if they have no name, although an app can have one of them.
func deleteImage(ctx context.Context, image listedImage) error {
	command := []string{"rmi", "--no-prune"}
	if len(image.Names) > 1 { // Podman does not delete it by its ID then
		command = append(command, image.Names...)
	} else {
		command = append(command, image.ID)
	}
	if err := act(ctx, nil, command...); err != nil {
		return fmt.Errorf("cannot delete the image %s: %w", image.ID, err)
	}
	return nil
}
