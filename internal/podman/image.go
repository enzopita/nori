package podman

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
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

// download downloads the image of an order. It fails if an app cannot run it here.
//
// It asks the registry even if the machine has the image already, because another
// project can have downloaded it with a credential that this one does not have.
func download(ctx context.Context, order app.Order, credential *app.RegistryCredential) (downloaded, error) {
	full, err := app.FullImage(order.Document.Image)
	if err != nil {
		return downloaded{}, err
	}
	id, err := pull(ctx, source{image: full, project: order.App.Project.Name, credential: credential})
	if err != nil {
		return downloaded{}, err
	}
	output, err := run(ctx, "image", "inspect", id)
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

// pull downloads an image, and returns its ID.
func pull(ctx context.Context, from source) (id string, err error) {
	credential, err := from.authFile()
	if err != nil {
		return "", fmt.Errorf("cannot give the credential of the registry to Podman: %w", err)
	}
	defer erase(credential)
	const inherited = "/proc/self/fd/3" // the first file that runWith gives
	output, err := runWith(ctx, nil, []*os.File{credential}, "pull", "--quiet", "--authfile", inherited, from.image)
	if err != nil {
		return "", from.whyNotDownloaded(err)
	}
	return strings.TrimSpace(string(output)), nil
}

func noVersion(image string) error {
	return fmt.Errorf("the image %s has no version for %s, which is the architecture of the machine", image, runtime.GOARCH)
}

// whyNotDownloaded says why Podman could not download an image, and what a person can
// do. Podman tells the reasons apart only in its words, which the registry has a part
// in.
func (s source) whyNotDownloaded(err error) error {
	said := lastError(s.conceal(err.Error()))
	lower := strings.ToLower(said)
	says := func(texts ...string) bool {
		return slices.ContainsFunc(texts, func(text string) bool { return strings.Contains(lower, text) })
	}
	switch {
	case says("no image found in image index for architecture", "no image found in manifest list for architecture"):
		return noVersion(s.image)
	case says("manifest unknown", "name unknown", "repository name not known"):
		return fmt.Errorf("the image %s does not exist", s.image)
	case says("unauthorized", "authentication required", "invalid username/password", "access to the resource is denied", ": denied: ", "403 (forbidden)", "403 forbidden"):
		// Many registries say the same of an image that does not exist.
		if s.credential == nil {
			return fmt.Errorf("the image %s does not exist, or it is private, and the project %s has no credential for %s. To add one: nori registry add %s %s --user <user>",
				s.image, s.project, s.registry(), s.project, s.registry())
		}
		return fmt.Errorf("the registry %s refused the credential of the project %s for the image %s: the password is wrong or no longer valid, or its user cannot see this image, or the image does not exist. To give another credential: nori registry replace %s %s",
			s.registry(), s.project, s.image, s.project, s.registry())
	case says("connection refused", "connection reset by peer", "no such host", "server misbehaving", "no route to host", "network is unreachable", "i/o timeout", "tls handshake timeout", "context deadline exceeded"):
		return fmt.Errorf("the registry %s does not answer, so the image %s was not downloaded: %s", s.registry(), s.image, said)
	default:
		return fmt.Errorf("cannot download the image %s: %s", s.image, said)
	}
}

// lastError returns the error that ended Podman, from all that it said. Before it,
// Podman warns of each attempt that failed.
func lastError(said string) string {
	const mark = "Error: "
	start := strings.LastIndex(said, "\n"+mark)
	if start < 0 {
		start = strings.Index(said, mark)
	}
	if start < 0 {
		return said
	}
	_, last, _ := strings.Cut(said[start:], mark)
	return last
}
