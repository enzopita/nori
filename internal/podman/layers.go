package podman

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/opencontainers/go-digest"
)

// layer is one of the storage of Podman, as its list has it.
type layer struct {
	ID     string `json:"id"`
	Parent string `json:"parent"`      // none if it is the first one of an image
	Digest string `json:"diff-digest"` // none if it has what a container writes
	Size   int64  `json:"diff-size"`
}

// looseImage is the name of the image that deleteLooseLayers makes.
const looseImage = "localhost/nori-interrupted-download:latest"

// deleteLooseLayers deletes the layers that no image has, as a download leaves them that
// did not end. No other download may run meanwhile, and nothing else uses the folder.
//
// Podman has no command that does only this. "podman system check --repair" also deletes
// the damaged images of everyone, and in Podman 5 it can delete the layer of a container
// that someone creates meanwhile. But to delete an image is to delete its layers, except
// the ones that something else has. So Podman gets an image that has just the loose layers:
// it copies none of them, because it has them all, and then deletes them with the image.
func deleteLooseLayers(ctx context.Context, folder string) error {
	storage, err := storagePath(ctx)
	if err != nil {
		return err
	}
	last := ""
	for {
		loose, err := looseLayers(storage)
		if err != nil || len(loose) == 0 {
			return err
		}
		top := loose[len(loose)-1].ID
		if top == last {
			return fmt.Errorf("podman keeps the layer %s, which no image has", top)
		}
		last = top
		id, err := makeImage(ctx, folder, loose)
		if err != nil {
			return err
		}
		if err := deleteImage(ctx, listedImage{ID: id}); err != nil {
			return err
		}
	}
}

// looseLayers returns layers that no image has, each one after its parent, or nothing if
// there are none. The first ones can be of an image too.
func looseLayers(storage string) ([]layer, error) {
	var layers []layer
	if err := readList(storage+"-layers/layers.json", &layers); err != nil {
		return nil, err
	}
	var images []struct {
		Layer  string   `json:"layer"`
		Mapped []string `json:"mapped-layers"` // its last layer again, for containers with other users
	}
	if err := readList(storage+"-images/images.json", &images); err != nil {
		return nil, err
	}
	needed := map[string]bool{}
	for _, image := range images {
		needed[image.Layer] = true
		for _, id := range image.Mapped {
			needed[id] = true
		}
	}
	byID := map[string]layer{}
	for _, one := range layers {
		needed[one.Parent] = true
		byID[one.ID] = one
	}
	top := slices.IndexFunc(layers, func(one layer) bool { return !needed[one.ID] && one.Digest != "" })
	if top < 0 {
		return nil, nil
	}
	var loose []layer
	for id := layers[top].ID; id != ""; id = byID[id].Parent {
		loose = append(loose, byID[id])
	}
	slices.Reverse(loose)
	return loose, nil
}

// readList reads a list of the storage of Podman, which has no file while it is empty.
func readList(path string, into any) error {
	content, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := json.Unmarshal(content, into); err != nil {
		return fmt.Errorf("cannot read %s: %w", path, err)
	}
	return nil
}

// makeImage gives Podman an image with layers that it has, and returns its ID. The folder
// has the image meanwhile, in the format of OCI, without the layers.
func makeImage(ctx context.Context, folder string, layers []layer) (id string, err error) {
	var digests, entries []string
	for _, one := range layers {
		digests = append(digests, strconv.Quote(one.Digest))
		entries = append(entries, fmt.Sprintf(`{"mediaType":"application/vnd.oci.image.layer.v1.tar","digest":%q,"size":%d}`, one.Digest, one.Size))
	}
	config := fmt.Sprintf(`{"os":%q,"architecture":%q,"rootfs":{"type":"layers","diff_ids":[%s]}}`,
		runtime.GOOS, runtime.GOARCH, strings.Join(digests, ","))
	manifest := fmt.Sprintf(`{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json",`+
		`"config":{"mediaType":"application/vnd.oci.image.config.v1+json","digest":%q,"size":%d},"layers":[%s]}`,
		digest.FromString(config), len(config), strings.Join(entries, ","))
	index := fmt.Sprintf(`{"schemaVersion":2,"manifests":[{"mediaType":"application/vnd.oci.image.manifest.v1+json","digest":%q,"size":%d,`+
		`"annotations":{"org.opencontainers.image.ref.name":%q}}]}`, digest.FromString(manifest), len(manifest), looseImage)

	if err := os.RemoveAll(folder); err != nil { // the one of another time, if the agent stopped
		return "", err
	}
	defer func() {
		if err = errors.Join(err, os.RemoveAll(folder)); err != nil {
			id = ""
		}
	}()
	blobs := filepath.Join(folder, "blobs", "sha256")
	if err := os.MkdirAll(blobs, 0o700); err != nil {
		return "", err
	}
	for path, content := range map[string]string{
		filepath.Join(folder, "oci-layout"):                         `{"imageLayoutVersion":"1.0.0"}`,
		filepath.Join(folder, "index.json"):                         index,
		filepath.Join(blobs, digest.FromString(manifest).Encoded()): manifest,
		filepath.Join(blobs, digest.FromString(config).Encoded()):   config,
	} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			return "", err
		}
	}
	output, err := run(ctx, "pull", "--quiet", "oci:"+folder+":"+looseImage)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(output)), nil
}
