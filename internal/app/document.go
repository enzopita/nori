// Package app is what the server and its agents both say about an app: its
// configuration, what the server asks of the agent in an operation, and what the
// agent answers. It decides nothing, and does not know the data of the server. It never runs
// Podman, but it knows what Podman and systemd take, so that the server can refuse what no
// machine could run.
package app

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/distribution/reference"
	"github.com/opencontainers/go-digest"
)

// Document is the whole configuration of an app: what a person chose, and nothing
// that Nori found out. It has a closed set of options (ADR 0012). The API takes and
// shows it, the server keeps it and the agent receives it, all in this format.
//
// A new option is a field here with its rule in Check, a line in the unit that the
// podman package writes, and a flag of nori app create.
type Document struct {
	// Job never changes for an app.
	Job   bool   `json:"job,omitempty" doc:"Whether the app is a job, which runs once and ends, such as a migration. It runs when it is created and when someone asks for it, for as long as it takes, and never by itself again. It cannot change, and a job takes none of health_check, ready_timeout and stay_after_failure"`
	Image string `json:"image" maxLength:"1024" doc:"Image of the app, written as for Docker, such as nginx:1.29 or ghcr.io/owner/site:2. Without a registry it is of Docker Hub, and without a tag it is latest"`
	// Entrypoint and Command are as a person wrote them, and nil for the ones of the
	// image. Arguments says what the app receives.
	Entrypoint []string `json:"entrypoint,omitzero" maxItems:"1000" doc:"Program that the app runs, and arguments that go before the command. Without it, the app has the one of the image, and an empty list is none. As in Docker, an app with an entrypoint of its own does not run the command of the image. In each argument but the name of the program, ${NAME} becomes the value of the secret NAME of the project, which every user of the machine can then see, and $${ becomes ${. Any other ${ is refused"`
	Command    []string `json:"command,omitzero" maxItems:"1000" doc:"Arguments of the entrypoint, or the program with its arguments if there is no entrypoint. Without it, the app has the one of the image, and an empty list is none. Nothing reads it as a shell does. ${NAME} and $${ mean what they do in the entrypoint. Both have at most 128 KiB together, with the values of their secrets"`
	// Variables are as a person wrote them. Environment says what the app receives.
	Variables map[string]string `json:"variables,omitempty" maxProperties:"1000" doc:"Variables that the app receives, by name. A name has up to 255 letters, digits, _, . and -, and starts with a letter or _. The app receives each value exactly as it is here, except that ${NAME} becomes the value of the secret NAME of the project, and $${ becomes ${. Any other ${ is refused. A variable has at most 128 KiB, with its name and the values of its secrets, and all of them have at most 1 MiB together, with the entrypoint and the command"`
	// SecretFiles are for the programs that read a password or a key from a file.
	SecretFiles       []SecretFile `json:"secret_files,omitempty" maxItems:"100" doc:"Files of the app that have the whole value of a secret, and nothing else. The app can read them, and what it writes there is gone when it starts again. All of them have at most 1 MiB together"`
	Ports             []Port       `json:"ports,omitempty" maxItems:"100" doc:"Ports of the container that are also open on 127.0.0.1 of the machine, and on no other address"`
	User              string       `json:"user,omitempty" minLength:"1" maxLength:"129" doc:"User that the app runs as, by its ID or by its name in the image, such as 1000, 1000:1001 with a group, or postgres. Without it, the one of the image. No user of an app is one of the machine, not even root"`
	WorkingDirectory  string       `json:"working_directory,omitempty" minLength:"1" maxLength:"1024" doc:"Folder where the app starts, which the image has. Without it, the one of the image"`
	Memory            int64        `json:"memory,omitempty" minimum:"1" doc:"How many bytes of memory the app can use, at least 6 MiB, and as much of the swap. Linux ends the app if it needs more. Without it, there is no limit"`
	CPUs              float64      `json:"cpus,omitempty" exclusiveMinimum:"0" doc:"How much of the CPUs of the machine the app can use: 1.5 is all the time of one and half of another. Without it, there is no limit"`
	Processes         int64        `json:"processes,omitempty" minimum:"1" doc:"How many processes and threads the app can have at the same time. Without it, 2048"`
	ShmSize           int64        `json:"shm_size,omitempty" minimum:"1" doc:"How many bytes /dev/shm can have, which is the memory that programs share. Without it, 64 MB"`
	Tmpfs             []Tmpfs      `json:"tmpfs,omitempty" doc:"Folders of the app that are in memory, and empty each time that it starts"`
	Ulimits           []Ulimit     `json:"ulimits,omitempty" doc:"Limits of each process of the app. The others are the ones of the machine"`
	Init              bool         `json:"init,omitempty" doc:"Whether a small program starts the one of the app, passes signals to it, and collects the processes that end. It is for an app that does not do this itself"`
	ReadOnly          bool         `json:"read_only,omitempty" doc:"Whether the app can write only to its volumes and in memory, which are the folders of tmpfs, /tmp, /var/tmp, /run and /dev/shm"`
	ExtraHosts        []ExtraHost  `json:"extra_hosts,omitempty" doc:"Hosts that the app reaches by a name, although no DNS server knows them"`
	StopSignal        string       `json:"stop_signal,omitempty" minLength:"1" maxLength:"64" doc:"Signal that asks the app to stop, such as SIGINT. Without it, the one of the image, or SIGTERM"`
	StopTimeout       string       `json:"stop_timeout,omitempty" minLength:"1" maxLength:"64" doc:"How long the app has to stop before Linux ends it, such as 1m30s, up to 1 hour. Without it, 10 seconds"`
	AddCapabilities   []string     `json:"add_capabilities,omitempty" doc:"Capabilities of Linux that the app has besides the ones that Podman gives to every app, by their names, such as NET_ADMIN, or ALL. One that Podman does not give relaxes a protection, so each change that has it needs admin permission over the whole installation"`
	DropCapabilities  []string     `json:"drop_capabilities,omitempty" doc:"Capabilities of Linux that the app does not have, by their names, such as CHOWN. ALL leaves only the ones that it adds"`
	GainNewPrivileges bool         `json:"gain_new_privileges,omitempty" doc:"Whether a program of the app can gain more privileges than the app started with, as sudo does. It relaxes a protection, no-new-privileges, so each change that has it needs admin permission over the whole installation"`
	Files             []File       `json:"files,omitempty" doc:"Config files of the app, which can read them and not change them. Each one can have 256 KiB, and all of them 1 MiB together, as the app reads them"`
	// Volumes can be more than one in different folders, also the same one twice.
	Volumes []UsedVolume `json:"volumes,omitempty" doc:"Volumes of the project that the app uses, each one in a folder of its own. A volume outlives the app, and other apps of the project on the same machine can use it too"`
	// HealthCheck is nil if nobody chose anything about it.
	HealthCheck *HealthCheck `json:"health_check,omitempty" doc:"How the machine finds out whether the app works. Without it, the app has the health check of its image, if Podman finds one there"`
	// ReadyTimeout is as a person wrote it. ReadyTime reads it.
	ReadyTimeout string `json:"ready_timeout,omitempty" minLength:"1" maxLength:"64" doc:"How long the app has to become ready, such as 5m, from 10 seconds to 1 day. It starts when the first start succeeds, fails or reaches its separate 15-minute limit. All retries and waits count. Without it, 2 minutes"`
	// Dependencies are the apps for which this one waits before it starts.
	Dependencies     []Dependency `json:"dependencies,omitempty" maxItems:"100" doc:"Other apps of the project, on the same machine, for which this one waits each time that Nori starts it. They cannot depend on this one, not even through others. When the machine starts, it starts them first, and does not wait for more than that"`
	StayAfterFailure bool         `json:"stay_after_failure,omitempty" doc:"Whether the app stays at a new revision that does not become ready, and its machine goes on trying it. Otherwise, Nori goes back to the revision from before by itself"`
}

// InvalidError says what is wrong with an option of a document. It never has the
// value of the option.
type InvalidError struct {
	Option string // as the document names it
	Reason error
}

func (e InvalidError) Error() string { return fmt.Sprintf("%s: %s", e.Option, e.Reason) }

func (e InvalidError) Unwrap() error { return e.Reason }

// Check returns an InvalidError if the document has an option that no app can have,
// whatever the values of its secrets are. The server checks a document before it keeps
// it, and the agent checks it again, because it trusts nothing that the server says.
func (d Document) Check() error {
	if _, err := FullImage(d.Image); err != nil {
		return InvalidError{"image", err}
	}
	if err := d.checkSecretFiles(); err != nil {
		return err
	}
	if err := d.checkOptions(); err != nil {
		return err
	}
	// Without the values of the secrets, only what the person wrote counts.
	if _, _, err := d.parseTexts(func(string) (int, bool) { return 0, true }); err != nil {
		return err
	}
	if d.HealthCheck != nil {
		if err := d.HealthCheck.check(); err != nil {
			return err
		}
	}
	if _, err := ReadyTime(d.ReadyTimeout); err != nil {
		return InvalidError{"ready_timeout", err}
	}
	if err := d.checkJob(); err != nil {
		return err
	}
	if err := d.CheckPorts(); err != nil {
		return err
	}
	return checkDependencies(d.Dependencies)
}

var (
	errJobIsNeverReady = errors.New("a job never becomes ready: it runs until it ends, however long that takes")
	errJobIsNotUndone  = errors.New("a job that does not end well is never undone, so there is nothing to choose")
)

// checkJob returns an InvalidError if the document is of a job and has an option that
// means nothing for one.
func (d Document) checkJob() error {
	switch {
	case !d.Job:
		return nil
	case d.HealthCheck != nil:
		return InvalidError{"health_check", errJobIsNeverReady}
	case d.ReadyTimeout != "":
		return InvalidError{"ready_timeout", errJobIsNeverReady}
	case d.StayAfterFailure:
		return InvalidError{"stay_after_failure", errJobIsNotUndone}
	default:
		return nil
	}
}

// Is reports whether two documents say the same, however they were written.
func (d Document) Is(other Document) bool {
	one, err := json.Marshal(d)
	if err != nil {
		return false
	}
	another, err := json.Marshal(other)
	return err == nil && bytes.Equal(one, another)
}

var errNotImage = errors.New("it is not the name of an image, such as nginx:1.29 or ghcr.io/owner/site:2, in lowercase except for the tag")

// FullImage completes the name of an image as Docker does: nginx is
// docker.io/library/nginx:latest. A name with a digest loses its tag, which the
// digest makes useless.
func FullImage(name string) (string, error) {
	named, err := parseImage(name)
	if err != nil {
		return "", err
	}
	return named.String(), nil
}

// parseImage reads the name of an image as Docker does, with its registry in lowercase, as
// every host name. The rest of the server and the agent find the credential of a registry
// by that name.
func parseImage(name string) (reference.Named, error) {
	named, err := reference.ParseDockerRef(name)
	if err != nil {
		return nil, errNotImage // the one of the library can have the name
	}
	registry := reference.Domain(named)
	lower := strings.ToLower(registry)
	if lower == registry || !strings.ContainsAny(lower, ".:") && lower != "localhost" {
		return named, nil // in lowercase, a name such as REGISTRY would be a user of docker.io
	}
	named, err = reference.ParseDockerRef(lower + strings.TrimPrefix(named.String(), registry))
	if err != nil {
		return nil, errNotImage
	}
	return named, nil
}

// IsSameImage reports whether two names mean the same image, such as nginx and
// docker.io/library/nginx:latest. A tag can move, so they can still mean two versions
// at two moments.
func IsSameImage(a, b string) bool {
	first, err := FullImage(a)
	if err != nil {
		return false
	}
	second, err := FullImage(b)
	return err == nil && first == second
}

// IsExact reports whether a name is one that ExactImage returns.
func IsExact(name string) bool {
	named, err := parseImage(name)
	if err != nil || named.String() != name {
		return false
	}
	_, hasDigest := named.(reference.Canonical)
	return hasDigest
}

// ExactImage names the version of an image that has a digest. Its tag can move to
// another version, and the digest never does.
func ExactImage(name, versionDigest string) (string, error) {
	named, err := parseImage(name)
	if err != nil {
		return "", err
	}
	version, err := digest.Parse(versionDigest)
	if err != nil {
		return "", errors.New("the image has no valid digest")
	}
	exact, err := reference.WithDigest(reference.TrimNamed(named), version)
	if err != nil {
		return "", err
	}
	return exact.String(), nil
}
