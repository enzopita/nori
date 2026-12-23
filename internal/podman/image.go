package podman

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/enzopita/nori/internal/app"
)

// downloaded is an image that the machine has.
type downloaded struct {
	exact    string // the version that the machine got
	program  app.Program
	folders  []string // where it keeps data, in order
	hasCheck bool     // whether the image has a health check of its own
}

// imageOf returns the image of the app of an order, which it downloads. If the app keeps
// the version that it has, it downloads that one. An import downloaded it already.
func imageOf(ctx context.Context, order app.Order, credential *app.RegistryCredential, journal Journal) (downloaded, error) {
	full, err := app.FullImage(cmp.Or(order.Image, order.Document.Image))
	if err != nil {
		return downloaded{}, err
	}
	if order.Import != "" {
		if got, err := inspect(ctx, full, full); err == nil {
			return got, nil
		} // otherwise, someone removed it since
	}
	if err := journal.Begin(app.Downloading); err != nil {
		return downloaded{}, err
	}
	return download(ctx, source{image: full, project: order.App.Project.Name, credential: credential, importing: order.Import != ""})
}

// downloadAll downloads the images of an import. If one of them cannot be downloaded, it
// says why, and the ones before it stay on the machine.
func downloadAll(ctx context.Context, order app.Order, credentials map[string]app.RegistryCredential, journal Journal) (app.Outcome, error) {
	if err := journal.Begin(app.Downloading); err != nil {
		return outcomeOf(ctx, false, err)
	}
	exact := map[string]string{}
	for _, image := range order.Images {
		from := source{image: image, project: order.App.Project.Name, importing: true}
		if credential, found := credentials[from.registry()]; found {
			from.credential = &credential
		}
		got, err := download(ctx, from)
		if err != nil {
			return outcomeOf(ctx, false, err)
		}
		exact[image] = got.exact
	}
	return app.Outcome{Result: app.Succeeded, Applied: true, Images: exact}, nil
}

// download downloads an image, which has to be one that an app can run here.
//
// It asks the registry even if the machine has the image already, because another
// project can have downloaded it with a credential that this one does not have.
func download(ctx context.Context, from source) (downloaded, error) {
	id, err := pull(ctx, from)
	if err != nil {
		return downloaded{}, err
	}
	return inspect(ctx, id, from.image)
}

// inspect describes an image that the machine has, by its ID or its exact version. It
// fails if no app can run it here. The errors have its complete name.
func inspect(ctx context.Context, id, full string) (downloaded, error) {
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
		Healthcheck *healthcheck `json:"Healthcheck"`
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
	var folders []string
	for written := range found[0].Config.Volumes {
		folder, err := app.DataFolder(written)
		if err != nil {
			return downloaded{}, fmt.Errorf("the image %s %w", full, err)
		}
		folders = append(folders, folder)
	}
	slices.Sort(folders)
	// An image for several architectures has a digest, and each of its versions has
	// another. This is one of the two, as the version of Podman prefers. Neither ever
	// means another image, but two digests can mean the same one.
	exact, err := app.ExactImage(full, found[0].Digest)
	if err != nil {
		return downloaded{}, err
	}
	config := found[0].Config
	return downloaded{
		exact: exact, program: app.Program{Entrypoint: config.Entrypoint, Command: config.Command},
		folders: slices.Compact(folders), hasCheck: found[0].Healthcheck.exists(),
	}, nil
}

// pull downloads an image, and returns its ID.
func pull(ctx context.Context, from source) (id string, err error) {
	credential, err := from.authFile()
	if err != nil {
		return "", fmt.Errorf("cannot give the credential of the registry to Podman: %w", err)
	}
	defer erase(credential)
	const inherited = "/proc/self/fd/3" // the first file that runWith gives
	// Without the option about events, Podman writes in the journal why a download
	// failed, with what the registry answered.
	output, err := runWith(ctx, nil, []*os.File{credential}, "--events-backend", "none", "pull", "--quiet", "--authfile", inherited, from.image)
	if err != nil {
		return "", from.whyNotDownloaded(err)
	}
	return strings.TrimSpace(string(output)), nil
}

func noVersion(image string) error {
	return fmt.Errorf("the image %s has no version for %s, which is the architecture of the machine", image, runtime.GOARCH)
}

// answeredStatus finds the status that a registry answered in what Podman says, in
// lower case, of an answer that it did not expect.
var answeredStatus = regexp.MustCompile(`statuscode: (\d{3}), |(?:received unexpected http status:|invalid status code from registry) (\d{3})\b`)

// whyNotDownloaded says why Podman could not download an image, and what a person can
// do.
//
// Podman repeats what the registry answered, which can have the credential that it
// received, or only a part of it, in any encoding. So what Podman said chooses the
// reason, and is never in it.
func (s source) whyNotDownloaded(err error) error {
	exit, ok := errors.AsType[*exec.ExitError](err)
	if !ok { // Podman did not run to its end, so the registry has no part in this
		return fmt.Errorf("cannot download the image %s: %w", s.image, err)
	}
	said := strings.ToLower(lastError(string(exit.Stderr)))
	if found := answeredStatus.FindStringSubmatch(said); found != nil {
		status, err := strconv.Atoi(found[1] + found[2]) // one of the two is empty
		if err == nil && http.StatusText(status) != "" {
			return s.refusedWith(status)
		}
	}
	says := func(phrases ...string) (phrase string) {
		if i := slices.IndexFunc(phrases, func(phrase string) bool { return strings.Contains(said, phrase) }); i >= 0 {
			return phrases[i]
		}
		return ""
	}
	notDownloaded := func(why string) error {
		return fmt.Errorf("%s, so the image %s was not downloaded", why, s.image)
	}
	silent := says("connection refused", "connection reset by peer", "no such host", "server misbehaving", "no route to host",
		"network is unreachable", "i/o timeout", "tls handshake timeout", "context deadline exceeded")
	switch {
	case says("no image found in image index for architecture", "no image found in manifest list for architecture") != "":
		return noVersion(s.image)
	case says("manifest unknown", "name unknown", "repository name not known") != "":
		return fmt.Errorf("the image %s does not exist", s.image)
	case says("toomanyrequests", "too many requests") != "":
		return s.refusedWith(http.StatusTooManyRequests)
	case says("unauthorized", "authentication required", "invalid username/password", "access to the resource is denied", ": denied: ") != "":
		return s.refusedWith(http.StatusUnauthorized)
	case says("x509: ", "failed to verify certificate") != "":
		return notDownloaded("the machine does not trust the certificate of the registry " + s.registry())
	case says("server gave http response to https client") != "":
		return notDownloaded("the registry " + s.registry() + " does not encrypt the connection")
	case says("no space left on device") != "":
		return notDownloaded("the disk of the machine is full")
	case silent != "":
		return notDownloaded("the registry " + s.registry() + " does not answer (" + silent + ")")
	default:
		return fmt.Errorf("the image %s was not downloaded, and Nori does not know why (%w). %s", s.image, exit, s.howToSeeWhy())
	}
}

// refusedWith says why there is no image when the registry answers a status, and what
// a person can do.
func (s source) refusedWith(status int) error {
	switch {
	case status == http.StatusUnauthorized, status == http.StatusForbidden:
		// Many registries say the same of an image that does not exist.
		if s.credential == nil {
			who := "the project " + s.project + " has"
			if s.importing {
				who = "the import has"
			}
			return fmt.Errorf("the image %s does not exist, or it is private, and %s no credential for %s. To add one: %s",
				s.image, who, s.registry(), s.howToAddCredential())
		}
		if s.importing {
			return fmt.Errorf("the registry %s refused the credential that the import has for the image %s: the password is wrong or no longer valid, or its user cannot see this image, or the image does not exist. To give another credential: %s",
				s.registry(), s.image, s.howToAddCredential())
		}
		return fmt.Errorf("the registry %s refused the credential of the project %s for the image %s: the password is wrong or no longer valid, or its user cannot see this image, or the image does not exist. To give another credential: nori registry replace %s %s",
			s.registry(), s.project, s.image, s.project, s.registry())
	case status == http.StatusTooManyRequests:
		advice := "try again later"
		if s.credential == nil {
			advice += ", or add a credential, because many registries allow more to who has one: " + s.howToAddCredential()
		}
		return fmt.Errorf("the registry %s allows no more downloads for now, so the image %s was not downloaded: %s", s.registry(), s.image, advice)
	case status >= http.StatusInternalServerError:
		return fmt.Errorf("the registry %s answered %d %s, so the image %s was not downloaded: try again later",
			s.registry(), status, http.StatusText(status), s.image)
	default:
		return fmt.Errorf("the registry %s answered %d %s, so the image %s was not downloaded. %s",
			s.registry(), status, http.StatusText(status), s.image, s.howToSeeWhy())
	}
}

func (s source) howToAddCredential() string {
	if s.importing {
		return "nori import --registry " + s.registry() + "=<user>"
	}
	return "nori registry add " + s.project + " " + s.registry() + " --user <user>"
}

// howToSeeWhy says how a person can read what Podman says of the image.
func (s source) howToSeeWhy() string {
	command := "podman pull "
	if s.credential != nil {
		command += "--creds <user> " // Podman asks for the password
	}
	return "To see why, run this on the machine, as the user nori: " + command + s.image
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
