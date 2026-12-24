// Package compose converts a Compose file into the plan of a project (ADR 0011). It
// receives text and returns a plan: it opens no file and no address that the Compose
// file names, and uses no variable of the environment that it runs in.
package compose

import (
	"fmt"
	"strings"
	"time"

	"github.com/enzopita/nori/internal/app"
)

// Source is what a caller sends: the text of a Compose file, and what is beside it.
type Source struct {
	File   string            // text of the Compose file
	Folder string            // name of the folder of the file, which names the project if nothing else does
	Found  map[string]Found  // what is at each of Paths, with the .env
	Values map[string]Answer // of the variables that the .env does not have

	// Override is the name of the other file that Docker Compose would also read, if
	// there is one.
	Override string
}

// Answer is the value that someone gave to a variable.
type Answer struct {
	Value     string
	Generated bool // whether it is a new password
}

// Found is what a caller found at a path, after following links.
type Found struct {
	Kind       FoundKind
	Content    string // of a FoundFile
	Executable bool   // whether a program can run the file
}

// FoundKind says what is at a path.
type FoundKind string

// The kinds. Only a FoundFile comes with its content. In a FoundFolder that becomes
// files, each file has a path of its own.
const (
	FoundFile        FoundKind = "file"
	FoundNothing     FoundKind = "nothing"
	FoundEmptyFolder FoundKind = "empty-folder"
	FoundFolder      FoundKind = "folder"     // with something in it
	FoundOutside     FoundKind = "outside"    // a link leaves the folder of the Compose file
	FoundNotText     FoundKind = "not-text"   // a file that is not text in UTF-8
	FoundTooLarge    FoundKind = "too-large"  // a file that does not fit in MaxSize with the others
	FoundUnreadable  FoundKind = "unreadable" // whoever collects the files cannot read it
	FoundSpecial     FoundKind = "special"    // neither a file nor a folder
)

// FoundKinds are all the kinds.
var FoundKinds = []FoundKind{
	FoundFile, FoundNothing, FoundEmptyFolder, FoundFolder, FoundOutside, FoundNotText, FoundTooLarge, FoundUnreadable, FoundSpecial,
}

const (
	// MaxSize is how many bytes a Compose file and what is beside it can have together.
	MaxSize = 4 << 20
	// MaxFiles is how many files there can be beside a Compose file.
	MaxFiles = 1000
)

// Choices are what a person corrects in a plan. The plan is then made again from the
// start.
type Choices struct {
	Project             string // empty for the name that the file or its folder gives
	Without             []string
	Secrets, NotSecrets []string // names of variables
	Jobs, NotJobs       []string // names of services
	Folders             []FolderChoice
	Ports               []PortChoice
	// Registries are the names of the users of the credentials that the import has, by the
	// registry. Nothing here has their passwords.
	Registries map[string]string
}

// Wanted is a path beside a Compose file that its plan needs.
type Wanted struct {
	Path string
	// HasFiles is whether a folder there becomes files, so the plan needs each one in it.
	HasFiles bool
}

// PortChoice is the port of the machine that a person wants for one port of a service. The
// file has to open the one of the container already.
type PortChoice struct {
	Service            string
	Machine, Container int
}

// FolderChoice is what a person wants a folder to become. Its path is the one of the file
// or the one that the plan shows, which has names of variables instead of their values.
type FolderChoice struct {
	Path string
	Use  FolderUse
}

// FolderUse is what a folder with something in it becomes.
type FolderUse string

// The uses of a folder.
const (
	FolderAsFiles  FolderUse = "files"
	FolderAsVolume FolderUse = "volume"
)

// Machine is what the plan needs to know of the machine of the project.
type Machine struct {
	// FreePort reports whether nothing there has a port of 127.0.0.1. Without it, every
	// port is free.
	FreePort func(port int) bool
	// Architecture is amd64 or arm64. Without it, the machine runs no platform that a file
	// names.
	Architecture string
}

// Plan is what an import would create. An import creates exactly that, so the plan has
// everything, also what a person cannot see: only Shown of a Text, and what is not in
// Given of a Number, can go to an answer.
type Plan struct {
	Project     string
	Apps        []App // each one after the ones that it needs
	Volumes     []Volume
	Secrets     []Secret
	Registries  []Registry // the ones that the project would have a credential for
	Missing     []Missing
	Stops       []Finding // everything that keeps the file from being imported, besides Missing
	Differences []Finding // everything that is not as in Docker
	Warnings    []Finding
	// Choices made by Nori or requested with an option. Each choice Nori makes lists the
	// options that change it. Only a choice you supplied can omit that list.
	Choices []Finding
}

// Finding says something about a Compose file.
type Finding struct {
	Service string   // empty if it is about the whole file
	Key     string   // of the service or of the file, such as healthcheck.test. It can be empty
	Text    string   // for a person. It never has a value that the plan hides
	Options []string // each one corrects it, once a person fills in what is in <>
}

// Missing is a variable that the file uses, that has no value.
type Missing struct {
	Name      string
	Secret    bool // whether it looks like one
	Services  []string
	MayBePath bool // whether its value can be the path of a file, which no new password is
}

// Secret is a secret that the project would have.
type Secret struct {
	Name  string
	Value Text // which shows only its name
	From  Origin
	Apps  []string
}

// Registry is a registry that the project would have a credential for.
type Registry struct {
	Name string // such as ghcr.io
	User string
	Apps []string // the ones whose image is there
}

// Origin says where a value came from.
type Origin string

// The origins.
const (
	FromComposeFile Origin = "compose-file"
	FromEnvFile     Origin = "env-file" // the .env, or another one of env_file
	FromFile        Origin = "file"     // the whole content of a file
	FromPerson      Origin = "answer"
	FromNori        Origin = "generated"
)

// Volume is a volume that the project would have. It starts without the data that the
// person has in Docker.
type Volume struct {
	Name   string
	Folder Text // path beside the Compose file that it takes the place of, if any
	Apps   []string
}

// App is an app that the project would have.
type App struct {
	Name     string
	Document Document // where each value came from
	// Shown is the document as the plan shows it, without what the files have.
	Shown  app.Document
	Hidden []Hidden // what Shown has as 0 or false, because the .env gives it
	// Created is the same as the app is created with, if nothing stops the import.
	Created Created
}

// Hidden is an option that is not text, with the variables of the .env that give it.
type Hidden struct {
	Option    string // such as memory or ports.0.machine
	Variables []string
}

// Created is the document that an app is created with. It has what the plan hides, so it
// never goes to an answer, and is never printed.
type Created struct{ app.Document }

// String returns nothing of the document, so that no mistake prints a value.
func (c Created) String() string { return "(hidden)" }

// GoString returns what String does, for the same reason.
func (c Created) GoString() string { return c.String() }

// Document is the configuration that an app would have, with the names that the
// options have in Nori. It remembers where each value came from.
type Document struct {
	Job              bool
	Image            Text
	Entrypoint       []Text // nil for the one of the image, and empty for none
	Command          []Text // as Entrypoint
	Variables        []Variable
	Volumes          []Mount
	Files            []File
	SecretFiles      []SecretFile
	Ports            []Port
	HealthCheck      *HealthCheck
	Dependencies     []app.Dependency
	User             Text
	WorkingDirectory Text
	Memory           Number[int64]   // bytes, or 0 for no limit
	CPUs             Number[float64] // or 0 for no limit
	Processes        Number[int64]   // or 0 for no limit
	ShmSize          Number[int64]   // bytes, or 0 for the size that Podman gives
	Tmpfs            []Tmpfs
	Ulimits          []Ulimit
	Init             Number[bool]
	ReadOnly         Number[bool]
	ExtraHosts       []ExtraHost
	StopSignal       Text
	StopTimeout      Number[time.Duration] // or 0 for the one of Podman

	AddCapabilities   []Text
	DropCapabilities  []Text
	GainNewPrivileges Number[bool] // turns off no-new-privileges
}

// Number is a number of an app, or anything else that is not text, that remembers which
// variables of the .env gave it. If there is any, the plan does not show it, also when it
// is 0 or false: a plan without it would say so.
type Number[T any] struct {
	Value T
	Given []string
}

// String returns what the plan shows, so that no mistake prints the value.
func (n Number[T]) String() string {
	if len(n.Given) != 0 {
		return "${" + strings.Join(n.Given, "}, ${") + "}"
	}
	return fmt.Sprint(n.Value)
}

// GoString returns what String does, for the same reason.
func (n Number[T]) GoString() string { return n.String() }

// Variable is a variable of an app.
type Variable struct {
	Name  string
	Value Text
}

// Mount puts a volume in a folder of an app.
type Mount struct {
	Volume string
	Folder Text
}

// File is a configuration file of an app.
type File struct {
	Path       Text
	Content    string // which the plan never shows
	From       Text   // path beside the Compose file, or empty if the content is in the Compose file
	Executable Number[bool]
}

// SecretFile is a whole secret as a file of an app.
type SecretFile struct {
	Secret      string
	Path        Text
	User, Group Text // IDs, or empty for root
	Mode        Number[int64]
}

// Port is a port of an app that opens on 127.0.0.1 of its machine.
type Port struct {
	Container Number[int]
	Machine   Number[int]
}

// HealthCheck says how to find out whether an app works. A time or a number that is 0
// is the one that Podman gives. If the .env decides whether it is disabled, the rest is here
// also if it is.
type HealthCheck struct {
	Disabled                       Number[bool] // also the one that the image has
	Test                           []Text       // starts with CMD or CMD-SHELL, as in Compose
	Interval, Timeout, StartPeriod Number[time.Duration]
	Retries                        Number[uint64]
}

// Tmpfs is a folder of an app in memory.
type Tmpfs struct {
	Folder Text
	Size   Number[int64] // bytes, or 0 for the size that Linux gives
	Mode   Text          // as chmod takes it, or empty for the one that Podman gives
}

// Ulimit is a limit of the kernel for the processes of an app.
type Ulimit struct {
	Name       string
	Soft, Hard Number[int]
}

// ExtraHost is a name that an app finds at an address.
type ExtraHost struct{ Name, Address Text }
