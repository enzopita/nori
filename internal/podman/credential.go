package podman

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/enzopita/nori/internal/app"
)

// source is where an app gets its image from, and as whom.
type source struct {
	image      string                  // complete name
	project    string                  // name of the project of the app
	credential *app.RegistryCredential // the one of the project for the registry of the image, or nil
}

// registry returns the registry of the image, as the name of the image has it.
func (s source) registry() string {
	registry, _, _ := strings.Cut(s.image, "/")
	return registry
}

// basicAuth is how a registry receives the credential.
func (s source) basicAuth() string {
	return base64.StdEncoding.EncodeToString([]byte(s.credential.User + ":" + string(s.credential.Password)))
}

// authFile returns the file that Podman reads the credential from, as
// containers-auth.json(5) describes it. It has none if the project has none, because
// Podman would otherwise look for one that someone left on the machine, which every
// project could use.
//
// The file is only in memory and in no directory, so nothing of it is left on the
// machine however the download, the agent or the machine ends. Podman opens it more than once,
// which a pipe does not allow. The caller erases it when Podman ended.
func (s source) authFile() (*os.File, error) {
	type entry struct {
		Auth string `json:"auth"`
	}
	auths := map[string]entry{}
	if s.credential != nil {
		auths[s.registry()] = entry{s.basicAuth()}
	}
	content, err := json.Marshal(map[string]any{"auths": auths})
	if err != nil {
		return nil, err
	}
	const name = "nori-registry-credential" // for whoever looks at the open files of a process
	descriptor, err := unix.MemfdCreate(name, unix.MFD_CLOEXEC|unix.MFD_NOEXEC_SEAL)
	if errors.Is(err, unix.EINVAL) { // before Linux 6.3, which knows no such seal
		descriptor, err = unix.MemfdCreate(name, unix.MFD_CLOEXEC)
	}
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(descriptor), name)
	if _, err := file.Write(content); err != nil {
		erase(file)
		return nil, err
	}
	return file, nil
}

// erase empties a file that authFile returned and closes it. Closing it is not enough,
// because a process that Podman left running can still have it.
func erase(file *os.File) {
	if err := errors.Join(file.Truncate(0), file.Close()); err != nil {
		slog.Error("could not erase the credential of a registry from memory", "error", err)
	}
}

// addressQuery takes what follows the path of an address. A registry can send Podman
// to an address where it lets whoever has the whole of it download for a while.
var addressQuery = regexp.MustCompile(`(https?://[^\s"?]*)\?[^\s"]*`)

// conceal returns what Podman said without what nobody may see. The registry has a
// part in it, and can repeat the credential that it received, which Podman then writes
// as it is, between quotes or as a part of an address.
func (s source) conceal(said string) string {
	said = addressQuery.ReplaceAllString(said, "$1")
	if s.credential == nil {
		return said
	}
	password := string(s.credential.Password)
	quoted := strconv.Quote(password)
	const hidden = "[hidden]"
	return strings.NewReplacer(
		quoted[1:len(quoted)-1], hidden, password, hidden,
		url.QueryEscape(password), hidden, url.PathEscape(password), hidden,
		s.basicAuth(), hidden,
	).Replace(said)
}
