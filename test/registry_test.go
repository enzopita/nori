package test

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// appProgram is the only program in the images of the tests, which is this one
// under another name.
const appProgram = "app-of-tests"

// What the app that writes to its log writes: something that controls a terminal,
// something that is not UTF-8, a line that is too long for one entry of the journal,
// and one that never ends.
const (
	appErrors    = "careful\n"
	appLastWords = "goodbye"
)

var appOutput = "hello\n\x1b[31mred\x1b[0m\n\xff\x00\xfe\n" + strings.Repeat("long ", 10_000) + "\n"

// What the program check says, and the file that makes it fail.
const (
	checkSays  = "said-by-the-check"
	brokenFile = "/broken"
)

// runAsApp is what an app of the tests does in its container.
func runAsApp(args []string) int {
	stop, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM)
	defer cancel()
	if len(args) == 0 {
		args = []string{"check"} // for a health check that is only a program
	}
	switch args[0] {
	case "serve": // answers with its first argument, and runs until something stops it
		go http.ListenAndServe(":8080", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { //nolint:errcheck // then nobody can reach it
			io.WriteString(w, args[1]) //nolint:errcheck // the other side hung up
		}))
		<-stop.Done()
		return 0
	case "count": // answers with how many times it started, which it keeps in a folder
		file := filepath.Join(args[1], "starts")
		starts, err := os.ReadFile(file)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		starts = append(starts, '.')
		if err := os.WriteFile(file, starts, 0o600); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		return runAsApp([]string{"serve", strconv.Itoa(len(starts))})
	case "end": // ends with an exit code after a while
		code, codeErr := strconv.Atoi(args[1])
		after, afterErr := time.ParseDuration(args[2])
		if err := errors.Join(codeErr, afterErr); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		select {
		case <-stop.Done():
		case <-time.After(after):
		}
		return code
	case "need": // runs while an address answers, and says when it starts and ends
		fmt.Println("started")
		for answered := time.Now(); time.Since(answered) < time.Second; {
			if stop.Err() != nil {
				return 0
			}
			if fetch(stop, args[1], io.Discard) == nil {
				answered = time.Now()
			}
			time.Sleep(100 * time.Millisecond)
		}
		fmt.Println("ended")
		return 3
	case "signal": // ends some time after any signal, with an exit code that says which one
		after, err := time.ParseDuration(args[1])
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		received := make(chan os.Signal, 1)
		signal.Notify(received, syscall.SIGINT, syscall.SIGTERM, syscall.Signal(37)) // SIGRTMIN+3
		got := <-received
		time.Sleep(after)
		return 100 + int(got.(syscall.Signal)) //nolint:forcetypeassert // Linux has no others
	case "overwrite", "open": // changes the content of a file that exists, or its permissions
		file, err := os.OpenFile(args[1], os.O_WRONLY, 0)
		if args[0] == "open" {
			err = os.Chmod(args[1], 0o666)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		if file == nil {
			return 0
		}
		if _, err := file.WriteString("changed"); err != nil {
			return 1
		}
		return 0
	case "read": // prints a file, such as what Linux says of the first program of the container
		content, err := os.ReadFile(args[1])
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		if _, err := os.Stdout.Write(content); err != nil {
			return 1
		}
		return 0
	case "file": // prints the numbers of the user and the group of a file, its mode, and what it has
		if err := printFile(args[1]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		return 0
	case "write": // writes appOutput and appErrors, and appLastWords once something stops it
		os.Stdout.WriteString(appOutput) //nolint:errcheck // the test finds that it is missing
		os.Stderr.WriteString(appErrors) //nolint:errcheck // as above
		<-stop.Done()
		os.Stdout.WriteString(appLastWords) //nolint:errcheck // as above
		return 0
	case "check": // is a health check: says checkSays, and ends well unless the app is broken
		fmt.Println(checkSays)
		if _, err := os.Stat(brokenFile); err == nil || os.Getenv("BROKEN") != "" {
			return 1
		}
		return 0
	case "break": // makes check fail from now on
		if err := os.WriteFile(brokenFile, nil, 0o600); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		return 0
	case "mend": // undoes break
		if err := os.Remove(brokenFile); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		return 0
	case "same": // ends well if its argument is what the variable EXPECTED says
		if args[1] != os.Getenv("EXPECTED") {
			return 1
		}
		return 0
	case "fail": // says why, and ends
		fmt.Fprintln(os.Stderr, args[1])
		return 1
	case "fetch": // prints what an address answers
		if err := fetch(stop, args[1], os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		return 0
	default:
		fmt.Fprintln(os.Stderr, "the app of the tests does not know", args)
		return 1
	}
}

func printFile(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	owner, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return errors.New("nobody says who owns the file")
	}
	content, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	_, err = fmt.Printf("%d %d %04o\n%s", owner.Uid, owner.Gid, info.Mode().Perm(), content)
	return err
}

// fetch copies what an address answers, unless that takes more than 3 seconds.
func fetch(ctx context.Context, address string, into io.Writer) error {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address, http.NoBody)
	if err != nil {
		return err
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	_, err = io.Copy(into, response.Body)
	return err
}

// appLayer is the layer that every image of the tests has.
var appLayer = sync.OnceValues(func() ([]byte, error) {
	self, err := os.Executable()
	if err != nil {
		return nil, err
	}
	program, err := os.ReadFile(self)
	if err != nil {
		return nil, err
	}
	var layer bytes.Buffer
	w := tar.NewWriter(&layer)
	if err := w.WriteHeader(&tar.Header{Name: appProgram, Mode: 0o755, Size: int64(len(program))}); err != nil {
		return nil, err
	}
	if _, err := w.Write(program); err != nil {
		return nil, err
	}
	return layer.Bytes(), w.Close()
})

// registry is a registry of images, which answers for docker.io to a machine that
// asks it for the images whose names begin with the one of the machine.
type registry struct {
	m      *podmanMachine
	server *httptest.Server
	login  *login // what it asks for, or nil if everything is public

	mu        sync.Mutex
	manifests map[string][]byte // by tag, and by digest
	types     map[string]string // of each manifest
	blobs     map[string][]byte // by digest
	held      chan struct{}     // while it is open, nobody receives a blob, or not the one of heldBlob
	heldBlob  string            // a digest, or empty for all of them
	waiting   bool              // whether somebody waited for one
}

// login is how a private registry knows who may have its images.
type login struct {
	password string // of the user octocat
	token    string // what the registry gives for the password and then asks for, or empty if it asks for the password
	repeats  int    // the status of an answer with what the registry received, to any request with a credential, or 0
}

// host is how the name of an image says that it is in the registry.
func (r *registry) host() string { return r.server.Listener.Addr().String() }

// allows reports whether a request can have an image, and otherwise answers it as
// registries do.
func (r *registry) allows(w http.ResponseWriter, request *http.Request) bool {
	if r.login == nil {
		return true
	}
	user, password, given := request.BasicAuth()
	knows := user == "octocat" && password == r.login.password
	refuse := func(challenge, code, message string) bool {
		w.Header().Set("WWW-Authenticate", challenge)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		fmt.Fprintf(w, `{"errors":[{"code":%q,"message":%q}]}`, code, message)
		return false
	}
	if given && r.login.repeats != 0 {
		http.Error(w, password+" "+request.Header.Get("Authorization"), r.login.repeats)
		return false
	}
	if r.login.token == "" {
		return knows || refuse(`Basic realm="tests"`, "UNAUTHORIZED", "authentication required")
	}
	challenge := `Bearer realm="` + r.server.URL + `/token",service="tests"`
	switch authorization := request.Header.Get("Authorization"); {
	case request.URL.Path == "/token" && given && !knows:
		http.Error(w, `{"details":"incorrect username or password"}`, http.StatusUnauthorized)
		return false
	case request.URL.Path == "/token": // anyone gets a token, which can be good for nothing
		token := "anonymous"
		if knows {
			token = r.login.token
		}
		fmt.Fprintf(w, `{"token":%q}`, token)
		return false
	case authorization == "Bearer "+r.login.token:
		return true
	case authorization == "":
		return refuse(challenge, "UNAUTHORIZED", "authentication required")
	default:
		return refuse(challenge+`,error="insufficient_scope"`, "DENIED", "requested access to the resource is denied")
	}
}

// appImage is what the config of an image says.
type appImage struct {
	architecture string // the one of this computer, if it is empty
	command      []string
	entrypoint   string   // appProgram, if it is empty
	arguments    []string // of the entrypoint, before the command
	noEntrypoint bool     // whether the command begins with the program
	volume       string
	variables    []string // each one as name=value
	inIndex      bool     // whether an index lists the image, with its architecture
	healthCheck  []string // as CMD and a program, which runs each second. 2 failures are enough
	ofDocker     bool     // whether the image has the format of Docker, and not the one of OCI
	copied       bool     // whether it is a copy of the same image without this, which has another digest
	ownLayers    int      // how many more layers the image has, which only images of the same test have
}

const (
	manifestType = "application/vnd.oci.image.manifest.v1+json"
	indexType    = "application/vnd.oci.image.index.v1+json"
	dockerType   = "application/vnd.docker.distribution.manifest.v2+json"
)

// startRegistry starts a registry for the images of one test.
func (m *podmanMachine) startRegistry() *registry {
	m.t.Helper()
	r := m.newRegistry(nil)
	m.useRegistry(fmt.Sprintf("[[registry]]\nprefix = \"docker.io/%s\"\nlocation = \"%s/%[1]s\"\ninsecure = true\n", m.name, r.host()))
	return r
}

// startPrivateRegistry starts a registry that gives its images only to who logs in.
// It does not answer for docker.io, because Podman looks for the credential of the
// registry that it really asks.
func (m *podmanMachine) startPrivateRegistry(asks login) *registry {
	m.t.Helper()
	r := m.newRegistry(&asks)
	m.useRegistry(fmt.Sprintf("[[registry]]\nlocation = %q\ninsecure = true\n", r.host()))
	return r
}

func (m *podmanMachine) newRegistry(asks *login) *registry {
	m.t.Helper()
	r := &registry{m: m, login: asks, manifests: map[string][]byte{}, types: map[string]string{}, blobs: map[string][]byte{}}
	r.server = httptest.NewServer(r)
	m.t.Cleanup(r.server.Close)
	return r
}

// useRegistry gives Podman the settings of one more registry of the test.
func (m *podmanMachine) useRegistry(settings string) {
	m.t.Helper()
	others, err := os.ReadFile(m.registrySettings())
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		m.t.Fatal(err)
	}
	m.write(m.registrySettings(), string(others)+settings, 0o600)
}

// registrySettings is the file that sends Podman to the registries of the test.
func (m *podmanMachine) registrySettings() string {
	m.t.Helper()
	config, err := os.UserConfigDir()
	if err != nil {
		m.t.Fatal(err)
	}
	return filepath.Join(config, "containers", "registries.conf.d", m.name+".conf")
}

// hold makes the registry give no blob until the test calls release.
func (r *registry) hold() (release func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	held := make(chan struct{})
	r.held = held
	return sync.OnceFunc(func() { close(held) })
}

// holdLayer does what hold does, for only one layer.
func (r *registry) holdLayer(layer []byte) (release func()) {
	release = r.hold()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.heldBlob = digestOf(layer)
	return release
}

// withdraw makes the registry answer that it has no image. A download that began can
// end.
func (r *registry) withdraw() {
	r.mu.Lock()
	defer r.mu.Unlock()
	clear(r.manifests)
}

// waitForDownload waits until hold makes a download wait, however busy the machine is.
func (r *registry) waitForDownload() {
	r.m.t.Helper()
	waitAtMost(r.m.t, operationPatience, "Podman waits for the image", func() bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		return r.waiting
	})
}

// published reports whether the registry has a version of an image with a digest.
func (r *registry) published(digest string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return strings.HasPrefix(digest, "sha256:") && r.manifests[digest] != nil
}

// digestOf returns the digest of the version of an image that a tag has, also if the tag has an
// index with that version.
func (r *registry) digestOf(tag string) string {
	r.m.t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.types[tag] != indexType {
		return digestOf(r.manifests[tag])
	}
	var index struct {
		Manifests []struct {
			Digest string `json:"digest"`
		} `json:"manifests"`
	}
	if err := json.Unmarshal(r.manifests[tag], &index); err != nil {
		r.m.t.Fatal(err)
	}
	return index.Manifests[0].Digest
}

// push adds an image with a tag, and returns the name that a person writes.
func (r *registry) push(tag string, image appImage) string {
	r.m.t.Helper()
	layer, err := appLayer()
	if err != nil {
		r.m.t.Fatal(err)
	}
	if image.architecture == "" {
		image.architecture = runtime.GOARCH
	}
	if image.entrypoint == "" {
		image.entrypoint = appProgram
	}
	entrypoint := append([]string{"/" + image.entrypoint}, image.arguments...)
	if image.noEntrypoint {
		entrypoint = nil
	}
	config := map[string]any{
		// The label gives each test an image of its own, which it can remove.
		"Entrypoint": entrypoint, "Cmd": image.command, "Labels": map[string]string{"test": r.m.name},
	}
	if image.variables != nil {
		config["Env"] = image.variables
	}
	if image.volume != "" {
		config["Volumes"] = map[string]any{image.volume: map[string]any{}}
	}
	if image.healthCheck != nil {
		config["Healthcheck"] = map[string]any{"Test": image.healthCheck, "Interval": time.Second, "Retries": 2}
	}
	kinds := struct{ manifest, config, layer string }{manifestType, "application/vnd.oci.image.config.v1+json", "application/vnd.oci.image.layer.v1.tar"}
	if image.ofDocker {
		kinds.manifest, kinds.config, kinds.layer = dockerType, "application/vnd.docker.container.image.v1+json", "application/vnd.docker.image.rootfs.diff.tar"
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	keep := func(kind string, content []byte) map[string]any {
		digest := fmt.Sprintf("sha256:%x", sha256.Sum256(content))
		r.blobs[digest] = content
		return map[string]any{"mediaType": kind, "digest": digest, "size": len(content)}
	}
	encode := func(value any) []byte {
		content, err := json.Marshal(value)
		if err != nil {
			r.m.t.Fatal(err)
		}
		return content
	}
	layers := []any{keep(kinds.layer, layer)}
	digests := []any{digestOf(layer)}
	for number := range image.ownLayers {
		own := r.ownLayer(number)
		layers = append(layers, keep(kinds.layer, own))
		digests = append(digests, digestOf(own))
	}
	configEntry := keep(kinds.config, encode(map[string]any{
		"architecture": image.architecture, "os": "linux", "config": config,
		"rootfs": map[string]any{"type": "layers", "diff_ids": digests},
	}))
	publish := func(kind string, content []byte, names ...string) string {
		digest := fmt.Sprintf("sha256:%x", sha256.Sum256(content))
		for _, name := range append(names, digest) {
			r.manifests[name], r.types[name] = content, kind
		}
		return digest
	}
	entries := map[string]any{"schemaVersion": 2, "mediaType": kinds.manifest, "config": configEntry, "layers": layers}
	if image.copied { // the ID of an image is the digest of its config, so it stays
		entries["annotations"] = map[string]string{"copied": "true"}
	}
	manifest := encode(entries)
	name := r.m.name + "/app:" + tag
	if r.login != nil {
		name = r.host() + "/" + name
	}
	if !image.inIndex {
		publish(kinds.manifest, manifest, tag)
		return name
	}
	digest := publish(kinds.manifest, manifest)
	publish(indexType, encode(map[string]any{"schemaVersion": 2, "mediaType": indexType, "manifests": []any{map[string]any{
		"mediaType": kinds.manifest, "digest": digest, "size": len(manifest),
		"platform": map[string]string{"architecture": image.architecture, "os": "linux"},
	}}}), tag)
	return name
}

// ownLayer returns the layer with a number that only the images of this test can have.
func (r *registry) ownLayer(number int) []byte {
	r.m.t.Helper()
	var layer bytes.Buffer
	files := tar.NewWriter(&layer)
	if err := files.WriteHeader(&tar.Header{Name: fmt.Sprintf("%s-%d", r.m.name, number), Mode: 0o644}); err != nil {
		r.m.t.Fatal(err)
	}
	if err := files.Close(); err != nil {
		r.m.t.Fatal(err)
	}
	return layer.Bytes()
}

func digestOf(content []byte) string { return fmt.Sprintf("sha256:%x", sha256.Sum256(content)) }

func (r *registry) ServeHTTP(w http.ResponseWriter, request *http.Request) {
	if !r.allows(w, request) {
		return
	}
	parts := strings.Split(strings.TrimPrefix(request.URL.Path, "/v2/"), "/")
	kind, name := "", parts[len(parts)-1]
	if len(parts) > 2 {
		kind = parts[len(parts)-2]
	}
	r.mu.Lock()
	content := r.blobs[name]
	if kind == "manifests" {
		content = r.manifests[name]
		w.Header().Set("Content-Type", r.types[name])
	}
	held := r.held
	if kind != "blobs" || r.heldBlob != "" && r.heldBlob != name {
		held = nil
	}
	r.waiting = r.waiting || held != nil
	r.mu.Unlock()
	switch {
	case request.URL.Path == "/v2/":
		return // it only says that this is a registry
	case content == nil:
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		io.WriteString(w, `{"errors":[{"code":"MANIFEST_UNKNOWN","message":"manifest unknown"}]}`) //nolint:errcheck // Podman hung up
		return
	case held != nil:
		select {
		case <-held:
		case <-request.Context().Done():
			return
		}
	}
	w.Header().Set("Docker-Content-Digest", fmt.Sprintf("sha256:%x", sha256.Sum256(content)))
	http.ServeContent(w, request, "", time.Time{}, bytes.NewReader(content))
}

// images lists the ones that the machine has from the registry of the test.
func (m *podmanMachine) images() []string {
	m.t.Helper()
	listed := strings.Fields(m.run("podman", "images", "--no-trunc", "--filter", "label=test="+m.name, "--format", "{{.Id}}"))
	slices.Sort(listed)
	return slices.Compact(listed)
}
