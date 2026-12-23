package app

import (
	"errors"
	"fmt"
	"math"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Tmpfs is a folder of an app that is in memory, and that is empty each time that the
// app starts.
type Tmpfs struct {
	Folder string `json:"folder" maxLength:"1024" doc:"Folder of the app, such as /tmp"`
	Size   int64  `json:"size,omitempty" minimum:"1" doc:"How many bytes it can have. Without it, half of the memory of the machine"`
	Mode   string `json:"mode,omitempty" maxLength:"4" doc:"Who can use the folder, as chmod takes it. Without it, the folder has the permissions that it has in the image, or 1777 if the image does not have it"`
}

// Ulimit is a limit that Linux gives to each process of an app.
type Ulimit struct {
	Name string `json:"name" maxLength:"64" doc:"Name of the limit, as in Docker: core, cpu, data, fsize, locks, memlock, msgqueue, nice, nofile, nproc, rss, rtprio, rttime, sigpending or stack"`
	Soft int64  `json:"soft" minimum:"-1" doc:"Limit of a process that does not ask for more. -1 is no limit"`
	Hard int64  `json:"hard" minimum:"-1" doc:"The most that a process can ask for. -1 is no limit. An app cannot have more than its machine allows"`
}

// ExtraHost is a host that an app reaches by a name, although no DNS server knows it.
type ExtraHost struct {
	Name    string `json:"name" maxLength:"253" doc:"Name of the host for the app"`
	Address string `json:"address" maxLength:"45" doc:"IP address of the host, or host-gateway for the machine of the app"`
}

// HostGateway is the address of an extra host that is the machine of the app.
const HostGateway = "host-gateway"

const (
	mebibyte = 1 << 20
	pebibyte = 1 << 50

	// minMemory is the least that a container starts with.
	minMemory = 6 * mebibyte
	// maxBytes is far more than any machine has, and Linux counts more well.
	maxBytes = pebibyte

	minCPUs   = 0.01 // the least that Linux gives
	maxCPUs   = 10000
	cpuDigits = 1000 // a CPU has a thousand parts here, as in Docker

	// maxProcesses is the most that Linux can have.
	maxProcesses = 4194304

	// maxUserName is for a user and for a group.
	maxUserName = 64
	// lastID is the last user ID that an app has. Each project has this many (ADR 0013).
	lastID = 65535

	// maxInList is how many things a list of options can have, which is far more than
	// any app needs.
	maxInList = 100

	maxStopTime = time.Hour
)

var (
	userPattern   = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]*(:[A-Za-z0-9_][A-Za-z0-9_.-]*)?$`)
	hostPattern   = regexp.MustCompile(`^[A-Za-z0-9_]([A-Za-z0-9_-]{0,61}[A-Za-z0-9_])?(\.[A-Za-z0-9_]([A-Za-z0-9_-]{0,61}[A-Za-z0-9_])?)*$`)
	modePattern   = regexp.MustCompile("^[0-7]?[0-7]{3}$")
	signalPattern = regexp.MustCompile(`^SIGRT(MIN(\+([1-9]|1[0-5]))?|MAX(-([1-9]|1[0-4]))?)$`)
)

// signals are the ones that can stop a program, without the ones for real time.
// SIGSTOP only pauses it.
var signals = strings.Fields(`SIGHUP SIGINT SIGQUIT SIGILL SIGTRAP SIGABRT SIGBUS SIGFPE SIGKILL SIGUSR1 SIGSEGV SIGUSR2 SIGPIPE
	SIGALRM SIGTERM SIGSTKFLT SIGCHLD SIGCONT SIGTSTP SIGTTIN SIGTTOU SIGURG SIGXCPU SIGXFSZ SIGVTALRM SIGPROF SIGWINCH SIGIO SIGPWR SIGSYS`)

// ulimits are the limits of a process that Linux has.
var ulimits = strings.Fields("core cpu data fsize locks memlock msgqueue nice nofile nproc rss rtprio rttime sigpending stack")

var (
	errUser = fmt.Errorf("it is not a user of an app, such as 1000, 1000:1000 or postgres. A group can go after the user, and an ID goes from 0 to %d, "+
		"which are all that an app has", lastID)
	errPath        = errors.New(`it needs to start with /, without . or .. in it and without / at the end, and it cannot have spaces, quotes, or any of : \ % $`)
	errKernelPath  = errors.New("nothing can be in /proc, in /sys or in the place of /dev, which belong to Linux")
	errSamePath    = errors.New("the app has something else in the same place")
	errInFile      = errors.New("the app has a file where something else needs a folder, and a file is not a folder")
	errMemory      = errors.New("an app needs at least 6 MiB of memory to start, and it can have at most 1 PiB. The document has the limit in bytes")
	errBytes       = errors.New("it can have at most 1 PiB. The document has the size in bytes")
	errCPUs        = fmt.Errorf("it goes from %g to %d CPUs, with at most three decimals. 0.5 is half of the time of one", minCPUs, maxCPUs)
	errProcesses   = fmt.Errorf("it goes from 1 to %d, which is all that Linux can have", maxProcesses)
	errMode        = errors.New("it is not a mode, such as 1777 or 700, which chmod takes")
	errUlimit      = fmt.Errorf("it is not a limit that Linux has, which are %s", strings.Join(ulimits, ", "))
	errUlimitTwice = errors.New("the app has this limit twice")
	errUlimitSoft  = errors.New("it is more than the hard limit, which is the most that a process can ask for")
	errHost        = errors.New("it is not the name of a host, such as db or db.example.com")
	errAddress     = fmt.Errorf("it is not an IP address, or %s, which is the machine of the app", HostGateway)
	errSignal      = errors.New("it is not a signal that can stop a program, such as SIGINT or SIGRTMIN+3")
	errStopTime    = errors.New("it is not a time, such as 1m30s, in whole seconds, from one second to one hour")
	errLongList    = fmt.Errorf("an app can have at most %d of them", maxInList)
)

// checkOptions returns an InvalidError for the first option about how the app runs that
// does not make sense. An option that nobody set has the zero value.
func (d Document) checkOptions() error {
	for _, rule := range []struct {
		option string
		broken bool
		reason error
	}{
		{"user", d.User != "" && !isUser(d.User), errUser},
		{"working_directory", d.WorkingDirectory != "" && d.WorkingDirectory != "/" && !isFolder(d.WorkingDirectory), errPath},
		{"memory", d.Memory != 0 && (d.Memory < minMemory || d.Memory > maxBytes), errMemory},
		{"cpus", d.CPUs != 0 && !isCPUs(d.CPUs), errCPUs},
		{"processes", d.Processes < 0 || d.Processes > maxProcesses, errProcesses},
		{"shm_size", d.ShmSize < 0 || d.ShmSize > maxBytes, errBytes},
		{"stop_signal", d.StopSignal != "" && !slices.Contains(signals, d.StopSignal) && !signalPattern.MatchString(d.StopSignal), errSignal},
	} {
		if rule.broken {
			return InvalidError{rule.option, rule.reason}
		}
	}
	if _, err := d.StopTime(); err != nil {
		return InvalidError{"stop_timeout", err}
	}
	if err := d.checkUlimits(); err != nil {
		return err
	}
	if err := d.checkCapabilities(); err != nil {
		return err
	}
	if err := d.checkExtraHosts(); err != nil {
		return err
	}
	return d.checkPlaces()
}

func isUser(text string) bool {
	if !userPattern.MatchString(text) {
		return false
	}
	for name := range strings.SplitSeq(text, ":") {
		if len(name) > maxUserName {
			return false
		}
		if strings.Trim(name, "0123456789") != "" {
			continue
		}
		if id, err := strconv.Atoi(name); err != nil || id > lastID {
			return false
		}
	}
	return true
}

func isCPUs(cpus float64) bool {
	parts := cpus * cpuDigits
	return cpus >= minCPUs && cpus <= maxCPUs && math.Abs(parts-math.Round(parts)) < 1e-6
}

// StopTime returns how long the app has to stop, or zero if the document does not say it.
func (d Document) StopTime() (time.Duration, error) {
	if d.StopTimeout == "" {
		return 0, nil
	}
	parsed, err := time.ParseDuration(d.StopTimeout)
	if err != nil || parsed < time.Second || parsed > maxStopTime || parsed%time.Second != 0 {
		return 0, errStopTime // the one of the library has the text
	}
	return parsed, nil
}

func (d Document) checkUlimits() error {
	seen := map[string]bool{}
	for i, limit := range d.Ulimits {
		option := fmt.Sprintf("ulimits[%d]", i)
		switch {
		case !slices.Contains(ulimits, limit.Name):
			return InvalidError{option + ".name", errUlimit}
		case seen[limit.Name]:
			return InvalidError{option + ".name", errUlimitTwice}
		case limit.Hard != Unlimited && (limit.Soft == Unlimited || limit.Soft > limit.Hard):
			return InvalidError{option + ".soft", errUlimitSoft}
		}
		seen[limit.Name] = true
	}
	return nil
}

// Unlimited is a limit of a process that is none.
const Unlimited = -1

func (d Document) checkExtraHosts() error {
	if len(d.ExtraHosts) > maxInList {
		return InvalidError{"extra_hosts", errLongList}
	}
	for i, host := range d.ExtraHosts {
		option := fmt.Sprintf("extra_hosts[%d]", i)
		if !hostPattern.MatchString(host.Name) {
			return InvalidError{option + ".name", errHost}
		}
		if address, err := netip.ParseAddr(host.Address); host.Address != HostGateway && (err != nil || address.Zone() != "") {
			return InvalidError{option + ".address", errAddress}
		}
	}
	return nil
}

// checkPlaces returns an InvalidError if two things of the app are in the same place,
// or if one is where nothing can be.
func (d Document) checkPlaces() error {
	if err := checkVolumes(d.Volumes); err != nil {
		return err
	}
	if len(d.Tmpfs) > maxInList {
		return InvalidError{"tmpfs", errLongList}
	}
	taken := places{}
	for i, volume := range d.Volumes {
		if err := taken.add(volume.Folder, false); err != nil {
			return InvalidError{fmt.Sprintf("volumes[%d].folder", i), err}
		}
	}
	for i, folder := range d.Tmpfs {
		option := fmt.Sprintf("tmpfs[%d]", i)
		if err := taken.add(folder.Folder, false); err != nil {
			return InvalidError{option + ".folder", err}
		}
		if folder.Size < 0 || folder.Size > maxBytes {
			return InvalidError{option + ".size", errBytes}
		}
		if folder.Mode != "" && !modePattern.MatchString(folder.Mode) {
			return InvalidError{option + ".mode", errMode}
		}
	}
	if err := d.checkFiles(taken); err != nil {
		return err
	}
	for i, file := range d.SecretFiles {
		if err := taken.add(file.Path, true); err != nil {
			return InvalidError{fmt.Sprintf("secret_files[%d].path", i), err}
		}
	}
	return nil
}

// Fills reports whether a person chose what is in a folder of the app. If the image
// keeps data there, the app needs no volume for it.
func (d Document) Fills(folder string) bool {
	return slices.ContainsFunc(d.Volumes, func(v UsedVolume) bool { return v.Folder == folder }) ||
		slices.ContainsFunc(d.Tmpfs, func(t Tmpfs) bool { return t.Folder == folder }) ||
		slices.ContainsFunc(d.Files, func(f File) bool { return f.Path == folder }) ||
		slices.ContainsFunc(d.SecretFiles, func(f SecretFile) bool { return f.Path == folder })
}

// places are the paths where an app has something, and whether each one is a file.
type places map[string]bool

// add adds a path, or returns why nothing can be there. A folder can be in another one,
// and a file in any folder.
func (p places) add(place string, isFile bool) error {
	if !isFolder(place) {
		return errPath
	}
	if place == "/dev" || isIn(place, "/proc") || isIn(place, "/sys") {
		return errKernelPath
	}
	for other, otherIsFile := range p {
		switch {
		case other == place:
			return errSamePath
		case isFile && isIn(other, place), otherIsFile && isIn(place, other):
			return errInFile
		}
	}
	p[place] = isFile
	return nil
}

// isIn reports whether a path is a folder or something in it.
func isIn(place, folder string) bool {
	return place == folder || strings.HasPrefix(place, folder+"/")
}
