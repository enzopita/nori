package podman

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"golang.org/x/sys/unix"
)

// downloads are the ones of the images that are not on the disk yet, as far as Nori knows.
//
// Podman waits until the list of its layers is on the disk, but not until their files are,
// which Linux writes some time later. If the machine loses power before that, layers of
// the list have files that are empty or missing. Podman does not notice it, and takes them
// as they are for each image that has them, however many times it downloads that image. So
// a file says that downloads began, until all that they brought is on the disk.
type downloads struct {
	path string
	// changing is held from when the file is read until it is written again, and while
	// running changes.
	changing sync.Mutex
	// running is how many downloads there are now.
	running int
	// storage is what storagePath returned, or empty until Podman answered once. asking is held
	// while it is read or found out.
	storage string
	asking  sync.Mutex
}

// unfinished is what the file says.
type unfinished struct {
	// Names are the ones of the images. There are none if all is on the disk.
	Names []string `json:"names"`
	// Boot is the ID that Linux gave to the start of the machine in which they began.
	Boot string `json:"boot"`
	// Whole has the IDs of the images that the downloads cannot leave halfway: the machine
	// had them before, or they are on the disk since.
	Whole []string `json:"whole"`
	// Damaged has the IDs of the images that came shortly before the machine started again,
	// and that Nori did not delete because of what someone else did with them.
	Damaged []string `json:"damaged"`
}

// read returns what the file says. The caller holds the lock.
func (d *downloads) read() (unfinished, error) {
	content, err := os.ReadFile(d.path)
	if errors.Is(err, os.ErrNotExist) {
		return unfinished{}, nil
	}
	if err != nil {
		return unfinished{}, err
	}
	var now unfinished
	if err := json.Unmarshal(content, &now); err != nil {
		return unfinished{}, fmt.Errorf("the list of the downloads that did not end is damaged: %w. Delete %s to go on without it", err, d.path)
	}
	return now, nil
}

// change changes what the file says. The caller holds the lock.
func (d *downloads) change(how func(now *unfinished)) error {
	now, err := d.read()
	if err != nil {
		return err
	}
	how(&now)
	content, err := json.Marshal(now)
	if err != nil {
		return err
	}
	return replace(d.path, content)
}

// begin writes down that the download of an image begins, on a machine that has the images
// of a list. Each begin that works needs an end.
//
// It finds out where Podman keeps the images, so that no answer of Podman can be missing once
// the download worked.
func (d *downloads) begin(ctx context.Context, name string, listed map[string]listedImage) error {
	if _, err := d.storedIn(ctx); err != nil {
		return err
	}
	boot, err := bootID()
	if err != nil {
		return err
	}
	d.changing.Lock()
	defer d.changing.Unlock()
	if err := d.change(func(now *unfinished) {
		if len(now.Names) == 0 {
			now.Boot = boot
			now.Whole = slices.Sorted(maps.Keys(listed))
		}
		if !slices.Contains(now.Names, name) {
			now.Names = append(now.Names, name)
		}
		now.Damaged = slices.DeleteFunc(now.Damaged, func(id string) bool {
			_, exists := listed[id]
			return !exists // because a person deleted it, as Nori said
		})
	}); err != nil {
		return err
	}
	d.running++
	return nil
}

// end waits until all that Podman wrote is on the disk, and writes it down. The ID is the
// one of the image, or nothing if the download did not work. It goes on by itself if ctx
// ends before.
func (d *downloads) end(ctx context.Context, id string) error {
	ended := make(chan error, 1)
	go func() { ended <- d.flushed(context.WithoutCancel(ctx), id) }()
	select {
	case err := <-ended:
		return err
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}

func (d *downloads) flushed(ctx context.Context, id string) error {
	flushErr := d.flush(ctx)
	d.changing.Lock()
	defer d.changing.Unlock()
	d.running--
	if flushErr != nil {
		return fmt.Errorf("cannot write the images of Podman to the disk: %w", flushErr)
	}
	return d.change(func(now *unfinished) {
		switch {
		case d.running == 0:
			now.Names, now.Whole = nil, nil
		case id != "" && !slices.Contains(now.Whole, id):
			now.Whole = append(now.Whole, id)
		}
	})
}

// interrupted returns the downloads that did not end when the machine started again. They
// have no names if there are none.
func (d *downloads) interrupted() (unfinished, error) {
	d.changing.Lock()
	defer d.changing.Unlock()
	now, err := d.read()
	if err != nil {
		return unfinished{}, err
	}
	boot, err := bootID()
	if err != nil || now.Boot == boot {
		return unfinished{}, err
	}
	return now, nil
}

// cleared writes down that nothing is left of the downloads that were interrupted, except
// for some images.
func (d *downloads) cleared(damaged []string) error {
	d.changing.Lock()
	defer d.changing.Unlock()
	return d.change(func(now *unfinished) {
		*now = unfinished{Damaged: append(now.Damaged, damaged...)}
	})
}

// isDamaged reports whether an image is one of those that stayed.
func (d *downloads) isDamaged(id string) (bool, error) {
	d.changing.Lock()
	defer d.changing.Unlock()
	now, err := d.read()
	return slices.Contains(now.Damaged, id), err
}

// flush returns once all that Podman wrote until now is on the disk, however long the disk
// takes.
func (d *downloads) flush(ctx context.Context) error {
	storage, err := d.storedIn(ctx)
	if err != nil {
		return err
	}
	folder, err := os.Open(filepath.Dir(storage))
	if err != nil {
		return err
	}
	return errors.Join(unix.Syncfs(int(folder.Fd())), folder.Close())
}

// storedIn returns what storagePath does, and asks Podman only until it answered once.
func (d *downloads) storedIn(ctx context.Context) (string, error) {
	d.asking.Lock()
	defer d.asking.Unlock()
	if d.storage != "" {
		return d.storage, nil
	}
	storage, err := storagePath(ctx)
	if err != nil {
		return "", fmt.Errorf("cannot find out where Podman keeps its images: %w", err)
	}
	d.storage = storage
	return storage, nil
}

// storagePath returns how the names of the folders begin in which Podman keeps its images,
// such as /home/nori/.local/share/containers/storage/overlay.
func storagePath(ctx context.Context) (string, error) {
	var output []byte
	err := answeredSoon(ctx, func(ctx context.Context) (err error) {
		output, err = run(ctx, "info", "--format", "{{.Store.GraphRoot}}/{{.Store.GraphDriverName}}")
		return err
	})
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(output)), nil
}
