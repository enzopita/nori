package podman

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/enzopita/nori/internal/app"
)

// image is one that the machine has.
type image struct {
	id       string // of Podman
	exact    string // the exact version, as app.ExactImage names it
	program  app.Program
	folders  []string // where it keeps data, in order
	hasCheck bool     // whether the image has a health check of its own
}

// download downloads the image of an order. If the order names an exact version, it
// downloads that one, except to find out whether there is a newer one.
func (a *Apps) download(ctx context.Context, order app.Order, credential *app.RegistryCredential) (image, error) {
	name := cmp.Or(order.Image, order.Document.Image)
	if order.Action == app.UpdateImage {
		name = order.Document.Image
	}
	full, err := app.FullImage(name)
	if err != nil {
		return image{}, err
	}
	from := source{image: full, project: order.App.Project.Name, credential: credential, importing: order.Import != ""}
	return a.downloadFrom(ctx, from)
}

// downloadAll downloads the images of an import, and keeps them on the machine until its
// apps have them. If one of them cannot be downloaded, it says why.
func (o *operation) downloadAll(ctx context.Context) (app.Outcome, error) {
	o.apps.images.getting.RLock()
	defer o.apps.images.getting.RUnlock()
	if err := o.notes.Begin(app.Downloading); err != nil {
		return o.outcomeOf(ctx, false, err)
	}
	exact, ids := map[string]string{}, []string{}
	for _, name := range o.order.Images {
		from := source{image: name, project: o.order.App.Project.Name, importing: true}
		if credential, found := o.confidential.Registries[from.registry()]; found {
			from.credential = &credential
		}
		got, err := o.apps.downloadFrom(ctx, from)
		if err != nil {
			return o.outcomeOf(ctx, false, err)
		}
		exact[name] = got.exact
		ids = append(ids, got.id)
	}
	// Podman downloads also if it cannot list the containers, such as with a damaged database, and
	// then creates none of the apps. If it only does not answer in time, that says nothing, and the
	// images are there.
	if failed, isUnlisted := errors.AsType[ListingError](CheckListing(ctx)); isUnlisted && failed.Cause != TimedOut {
		return o.outcomeOf(ctx, false, failed)
	}
	if err := o.apps.images.hold(o.order.Import, ids); err != nil {
		return o.outcomeOf(ctx, false, err)
	}
	return app.Outcome{Result: app.Succeeded, Applied: true, Images: exact}, nil
}

// downloadFrom downloads an image, and returns once it is on the disk. It fails if an app
// cannot run it here.
//
// It asks the registry even if the machine has the image already, because another
// project can have downloaded it with a credential that this one does not have.
func (a *Apps) downloadFrom(ctx context.Context, from source) (image, error) {
	if err := a.deleteInterrupted(ctx); err != nil {
		return image{}, err
	}
	got, err := a.getImage(ctx, from)
	if damaged, isDamaged := errors.AsType[damagedError](err); isDamaged && ctx.Err() == nil {
		if err := a.deleteDamaged(ctx, damaged); err != nil {
			return image{}, err
		}
		return a.getImage(ctx, from)
	}
	return got, err
}

// downloadAttempts is how many times Nori downloads an image, if each time it cannot tell which
// digest the registry gave. Of downloads of the same image that began together, none needed more
// than two in 82 of them, with Podman 5.4 and 6.2.
const downloadAttempts = 3

// getImage does what downloadFrom does, but fails if what the machine had of the image
// already is damaged, because Podman takes that as it is.
func (a *Apps) getImage(ctx context.Context, from source) (image, error) {
	a.images.pulling.RLock()
	defer a.images.pulling.RUnlock()
	for attempt := 1; ; attempt++ {
		before, err := listImages(ctx)
		if err != nil {
			return image{}, err
		}
		if err := a.downloads.begin(ctx, from.image, before); err != nil {
			return image{}, err
		}
		got, err := a.pullAndName(ctx, from, before)
		err = errors.Join(err, a.downloads.end(ctx, got.id))
		if err == nil {
			return got, nil
		}
		if _, isUnsettled := errors.AsType[unsettledError](err); !isUnsettled || attempt == downloadAttempts {
			return image{}, err
		}
	}
}

// pullAndName does what getImage does, on a machine that had the images of a list, and
// returns before the image is on the disk. It fails with an unsettledError if it cannot
// tell which digest the registry gave.
func (a *Apps) pullAndName(ctx context.Context, from source, before map[string]listedImage) (image, error) {
	id, err := pull(ctx, from)
	if err != nil {
		return image{}, err
	}
	had, exists := before[id]
	if err := a.images.add(id, from.image, !exists); err != nil {
		return image{}, err
	}
	damaged, err := a.downloads.isDamaged(id)
	if err != nil {
		return image{}, err
	}
	if damaged {
		return image{}, damagedError{id, from.image, "the machine started again while Podman downloaded it"}
	}
	got, err := usable(ctx, id, from.image)
	if err != nil {
		return image{}, err
	}
	if app.IsExact(from.image) { // and the registry has just given it by that digest
		got.exact = from.image
		return got, nil
	}
	got.exact, err = a.exactName(ctx, id, from.image, had)
	if err != nil {
		return image{}, err
	}
	if slices.Contains(had.Names, got.exact) {
		return got, nil
	}
	// Podman finds an image by its digest only while the image has a name, and the next
	// download with the same tag takes that one. The app would then need the registry to
	// start. With the digest in its name, which no other image can take, it does not. Podman
	// cannot give that name without the registry, but it downloads no layer again.
	if err := a.images.add(id, got.exact, false); err != nil {
		return image{}, err
	}
	tagged := from.image
	from.image = got.exact
	_, err = pull(ctx, from)
	if _, isMissing := errors.AsType[missingError](err); isMissing {
		return image{}, unsettledError{tagged, got.exact, from.registry()}
	}
	if err != nil {
		return image{}, err
	}
	return got, nil
}

// exactName returns the exact name of an image that Podman has just downloaded with a tag. The
// machine had the image before as had says, or did not have it.
//
// Two registries can have the same image with different digests, and Podman does not say which
// one gave which digest. By the ID of the image, it says the first digest that the image ever
// had. By a name, it says the one of the manifest that came last, even if that came with another
// name. And it says that each repository of the image has all of its digests. So this is right
// unless another download of the same image ended meanwhile, and then the registry does not
// have the digest.
//
// An image for several architectures has an index, and a manifest for each of them. An app keeps
// the digest of the index, which is the one that its tag has, if it is sure that the registry has
// it: it came with this download, or with an earlier one that brought the same manifest. Two
// indexes can have the same manifest, and Podman does not say which one came. So once the image
// has another digest that can be of an index, the app keeps the manifest, which came for sure.
func (a *Apps) exactName(ctx context.Context, id, tagged string, had listedImage) (string, error) {
	now, err := inspect(ctx, tagged)
	if err != nil {
		return "", err
	}
	manifest, err := app.ExactImage(tagged, now.Digest)
	if err != nil {
		return "", err
	}
	if now.ID != id { // the tag moved, and another download took it
		return "", unsettledError{tagged, manifest, source{image: tagged}.registry()}
	}
	indexes, err := a.images.addIndex(id, manifest, "")
	if err != nil {
		return "", err
	}
	repository, _, _ := strings.Cut(manifest, "@")
	possible := slices.DeleteFunc(now.RepoDigests, func(name string) bool {
		of, _, _ := strings.Cut(name, "@")
		return of != repository || isManifest(indexes, name)
	})
	if len(possible) != 1 {
		return manifest, nil
	}
	index := possible[0]
	if _, digest, _ := strings.Cut(index, "@"); !had.mayHaveDigest(digest) {
		_, err := a.images.addIndex(id, manifest, index)
		return index, err
	}
	if indexes[manifest] == index && slices.Contains(had.Names, index) {
		return index, nil
	}
	return manifest, nil
}

// isManifest reports whether the digest in an exact name is of a manifest that came with a tag,
// from any registry, as downloaded.Indexes says.
func isManifest(indexes map[string]string, name string) bool {
	_, digest, _ := strings.Cut(name, "@")
	for manifest := range indexes {
		if strings.HasSuffix(manifest, "@"+digest) {
			return true
		}
	}
	return false
}

// unsettledError means that a registry does not have the digest that Podman says of an image
// that it has just downloaded from there.
type unsettledError struct{ tagged, exact, registry string }

func (e unsettledError) Error() string {
	return fmt.Sprintf("the registry %s gives the image %s, but not by its digest, as %s, so an app could not keep that version", e.registry, e.tagged, e.exact)
}

// keptImage returns the image of an order, if it is on the machine and the project had it
// for sure, so that nobody has to ask the registry again. Going back, that is one that the
// app itself keeps, because it is the one of its current or of its previous revision.
// Applying an app again, it is the one that the app has, whatever its unit says now. In an
// import, it is the one that the import downloaded.
func keptImage(ctx context.Context, order app.Order) (kept image, found bool, err error) {
	if order.Image == "" {
		return image{}, false, nil
	}
	on, err := inspect(ctx, order.Image)
	if err != nil {
		return image{}, false, nil //nolint:nilerr // the machine does not have it, or the download says what is wrong
	}
	if order.Action == app.GoBack {
		unit, err := readUnit(order.App.ID)
		if err != nil {
			return image{}, false, err
		}
		labels := labelsIn(unit)
		if on.ID != labels[imageLabel] && on.ID != labels[previousImageLabel] {
			return image{}, false, nil
		}
	}
	folders, err := on.dataFolders()
	if err != nil {
		return image{}, false, err
	}
	return image{on.ID, order.Image, on.program(), folders, on.Healthcheck.exists()}, true, nil
}

// unreadableImageError means that an app cannot have another container, because Podman cannot
// read its image or does not have it. Nori does not download it without being asked, because
// that takes the credential of the project and gives the app its recorded unit again.
type unreadableImageError struct{ fullName string }

func (e unreadableImageError) Error() string {
	return fmt.Sprintf("Podman could not read the image of %s. To try downloading the same version again, run nori app apply %[1]s. "+
		"This replaces the app's configuration on the machine with the one Nori recorded.", e.fullName)
}

// uncheckedImageError means that nobody knows whether Podman can read an image.
type uncheckedImageError struct{}

func (uncheckedImageError) Error() string {
	return "Podman could not check the image. Run nori doctor as nori on the machine that runs the app."
}

// checkImage returns why Podman cannot give an app that has its unit another container,
// if it cannot read the image. It asks no registry, and it cannot tell whether every file
// of the image is as it was.
func checkImage(ctx context.Context, of app.App) error {
	unit, err := readUnit(of.ID)
	if err != nil {
		return err
	}
	limit, err := time.ParseDuration(checkLimit)
	if err != nil {
		return err
	}
	limited, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	_, err = inspect(limited, imageIn(unit))
	if err != nil && ctx.Err() == nil {
		slog.Error("could not check the image of an app", "app", of.ID, "error", err)
	}
	_, hasRun := errors.AsType[*exec.ExitError](err)
	switch {
	case err == nil:
		return nil
	case ctx.Err() != nil:
		return ctx.Err()
	case limited.Err() != nil:
		return uncheckedImageError{}
	case causeIn(err) == Damaged: // the database, which has no image
		return err
	case !hasRun && !errors.Is(err, errNoImage):
		return uncheckedImageError{}
	}
	// What Podman said does not tell whether it is about the image, or nothing works.
	if err := CheckListing(ctx); err != nil {
		if failed, ok := errors.AsType[ListingError](err); ok && failed.Cause == Damaged {
			return err
		}
		return uncheckedImageError{}
	}
	return unreadableImageError{of.FullName()}
}

// isSame reports whether an image of the machine is an exact version, which can have
// another digest there. If the machine does not have that version, it is another one.
func isSame(ctx context.Context, got image, exact string) bool {
	if got.exact == exact {
		return true
	}
	other, err := inspect(ctx, exact)
	return err == nil && other.ID == got.id
}

// inspected is what Podman says of an image.
type inspected struct {
	ID           string   `json:"Id"`
	Digest       string   `json:"Digest"`      // depends on how Podman was asked: see exactName
	RepoDigests  []string `json:"RepoDigests"` // each repository of the image with each of its digests
	OS           string   `json:"Os"`
	Architecture string   `json:"Architecture"`
	Config       struct {
		Entrypoint []string            `json:"Entrypoint"`
		Command    []string            `json:"Cmd"`
		Volumes    map[string]struct{} `json:"Volumes"`
	} `json:"Config"`
	Healthcheck *healthcheck `json:"Healthcheck"`
}

var errNoImage = errors.New("podman does not have the image")

// inspect returns what Podman says of an image that the machine has. It takes a name or
// an ID.
func inspect(ctx context.Context, name string) (inspected, error) {
	var found []inspected
	if err := list(ctx, &found, "image", "inspect", name); err != nil {
		return inspected{}, err
	}
	if len(found) != 1 {
		return inspected{}, fmt.Errorf("%w %s", errNoImage, name)
	}
	return found[0], nil
}

// program returns what a container runs if nobody chose something else.
func (i inspected) program() app.Program {
	return app.Program{Entrypoint: i.Config.Entrypoint, Command: i.Config.Command}
}

// dataFolders returns where the image keeps data, in order. The error, which goes on after
// the name of the image, does not repeat a folder, because the registry wrote it.
func (i inspected) dataFolders() ([]string, error) {
	var folders []string
	for written := range i.Config.Volumes {
		folder, err := app.DataFolder(written)
		if err != nil {
			return nil, err
		}
		folders = append(folders, folder)
	}
	slices.Sort(folders)
	return slices.Compact(folders), nil
}

// usable returns an image that was downloaded with a name, without its exact one. It fails if
// an app cannot run it here.
func usable(ctx context.Context, id, full string) (image, error) {
	found, err := inspect(ctx, id)
	if causeIn(err) == Damaged || errors.Is(err, errNoAnswer) { // which says nothing of the image
		return image{}, err
	}
	if err != nil {
		if err := CheckListing(ctx); err != nil { // Podman itself fails, and not only with the image
			return image{}, err
		}
		return image{}, damagedError{id, full, "Podman cannot read it: " + err.Error()}
	}
	// Podman downloads an image that has only one version whatever that one is for.
	if found.OS != runtime.GOOS || found.Architecture != runtime.GOARCH {
		return image{}, noVersion(full)
	}
	folders, err := found.dataFolders()
	if err != nil {
		return image{}, fmt.Errorf("the image %s %w", full, err)
	}
	return image{id: id, program: found.program(), folders: folders, hasCheck: found.Healthcheck.exists()}, nil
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
	output, err := runWith(ctx, outputTime, nil, []*os.File{credential}, "--events-backend", "none", "pull", "--quiet", "--authfile", inherited, from.image)
	if err != nil {
		why := from.whyNotDownloaded(err)
		// What Podman said can be the words of the registry, so only another question tells
		// whether Podman itself is what failed.
		if _, isUnexplained := errors.AsType[unexplainedError](why); isUnexplained {
			if err := CheckListing(ctx); err != nil {
				return "", err
			}
		}
		return "", why
	}
	return strings.TrimSpace(string(output)), nil
}

// unexplainedError is why Podman did not download an image, if Nori does not know what it said.
type unexplainedError struct{ error }

func (e unexplainedError) Unwrap() error { return e.error }

// missingError means that a registry does not have an image.
type missingError struct{ image string }

func (e missingError) Error() string { return "the image " + e.image + " does not exist" }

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
		return missingError{s.image}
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
		return unexplainedError{fmt.Errorf("the image %s was not downloaded, and Nori does not know why (%w). %s", s.image, exit, s.howToSeeWhy())}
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
