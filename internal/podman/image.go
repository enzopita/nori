package podman

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"runtime"
	"slices"
	"strings"

	"github.com/enzopita/nori/internal/app"
)

// downloaded is an image that the machine has.
type downloaded struct {
	exact   string // the version that the machine got
	program app.Program
}

// download downloads an image. It fails if an app cannot run it here.
func download(ctx context.Context, image string) (downloaded, error) {
	full, err := app.FullImage(image)
	if err != nil {
		return downloaded{}, err
	}
	id, err := run(ctx, "pull", "--quiet", full)
	if err != nil {
		return downloaded{}, whyNotDownloaded(full, err)
	}
	output, err := run(ctx, "image", "inspect", strings.TrimSpace(string(id)))
	if err != nil {
		return downloaded{}, fmt.Errorf("the image %s was downloaded, and Podman cannot read it: %w", full, err)
	}
	var found []struct {
		Digest       string `json:"Digest"`
		OS           string `json:"Os"`
		Architecture string `json:"Architecture"`
		Config       struct {
			Entrypoint []string            `json:"Entrypoint"`
			Command    []string            `json:"Cmd"`
			Volumes    map[string]struct{} `json:"Volumes"`
		} `json:"Config"`
	}
	if err := json.Unmarshal(output, &found); err != nil {
		return downloaded{}, fmt.Errorf("cannot read what Podman says of the image %s: %w", full, err)
	}
	if len(found) != 1 {
		return downloaded{}, fmt.Errorf("the image %s was downloaded, and Podman does not have it", full)
	}
	// Podman downloads an image that has only one version whatever that one is for.
	if found[0].OS != runtime.GOOS || found[0].Architecture != runtime.GOARCH {
		return downloaded{}, noVersion(full)
	}
	if folders := slices.Sorted(maps.Keys(found[0].Config.Volumes)); len(folders) > 0 {
		return downloaded{}, fmt.Errorf("the image %s keeps data in %s, and Nori has no volumes yet: the app would lose that data each time that it starts",
			full, strings.Join(folders, ", "))
	}
	// An image for several architectures has a digest, and each of its versions has
	// another. This is one of the two, as the version of Podman prefers. Neither ever
	// means another image, but two digests can mean the same one.
	exact, err := app.ExactImage(full, found[0].Digest)
	if err != nil {
		return downloaded{}, err
	}
	config := found[0].Config
	return downloaded{exact: exact, program: app.Program{Entrypoint: config.Entrypoint, Command: config.Command}}, nil
}

func noVersion(image string) error {
	return fmt.Errorf("the image %s has no version for %s, which is the architecture of the machine", image, runtime.GOARCH)
}

// whyNotDownloaded says why Podman could not download an image. Podman tells the
// reasons apart only in its words, which the registry has a part in.
func whyNotDownloaded(image string, err error) error {
	said := strings.ToLower(err.Error())
	says := func(texts ...string) bool {
		return slices.ContainsFunc(texts, func(text string) bool { return strings.Contains(said, text) })
	}
	switch {
	case says("no image found in image index for architecture", "no image found in manifest list for architecture"):
		return noVersion(image)
	case says("manifest unknown", "name unknown", "repository name not known"):
		return fmt.Errorf("the image %s does not exist", image)
	case says("access to the resource is denied", "unauthorized", "authentication required"):
		// Docker Hub says the same of both.
		return fmt.Errorf("the image %s does not exist, or it is private, which Nori cannot use yet", image)
	default:
		return fmt.Errorf("cannot download the image %s: %w", image, err)
	}
}
