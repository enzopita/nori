package cli

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/spf13/cobra"

	"github.com/enzopita/nori/internal/api"
	"github.com/enzopita/nori/internal/app"
)

// optionFlags are the flags for how an app runs. Each one gives an option of its
// document, and has the name of that option, in the singular if it can be repeated.
type optionFlags struct {
	entrypoint, tmpfs, ulimits, extraHosts, files []string
	user, workingDirectory                        string
	memory, cpus, shmSize                         string
	processes                                     int64
	init, readOnly                                bool
	stopSignal, stopTimeout                       string
}

func (o *optionFlags) addTo(command *cobra.Command) {
	flags := command.Flags()
	flags.StringArrayVar(&o.entrypoint, "entrypoint", nil, `program to run instead of the entrypoint of the image (repeat it for each of its arguments, or give "" for none)`)
	flags.StringVarP(&o.user, "user", "u", "", "user that the app runs as, with a group if needed, such as 1000:1000 or postgres")
	flags.StringVarP(&o.workingDirectory, "working-directory", "w", "", "folder where the app starts")
	flags.StringVarP(&o.memory, "memory", "m", "", "most memory that the app can use, such as 512m or 2g")
	flags.StringVar(&o.cpus, "cpus", "", "most CPUs that the app can use, such as 1.5")
	flags.Int64Var(&o.processes, "processes", 0, "most processes and threads that the app can have (2048 without this)")
	flags.StringVar(&o.shmSize, "shm-size", "", "size of /dev/shm, such as 256m (64m without this)")
	flags.StringArrayVar(&o.tmpfs, "tmpfs", nil, "folder that is in memory, such as /tmp or /tmp:size=64m,mode=1777 (repeat it for each one)")
	flags.StringArrayVar(&o.files, "file", nil, "config file of this computer that the app can read, as ./nginx.conf:/etc/nginx/nginx.conf (repeat it for each one)")
	flags.StringArrayVar(&o.ulimits, "ulimit", nil, "limit of each process, as name=soft:hard, such as nofile=1024:2048 or core=0, where -1 is no limit (repeat it for each one)")
	flags.BoolVar(&o.init, "init", false, "run a small program first, which passes signals to the app and collects the processes that end")
	flags.BoolVar(&o.readOnly, "read-only", false, "let the app write only to its volumes and in memory")
	flags.StringArrayVar(&o.extraHosts, "extra-host", nil, "host that the app reaches by a name, as name:address, where the address "+app.HostGateway+" is the machine (repeat it for each one)")
	flags.StringVar(&o.stopSignal, "stop-signal", "", "signal that asks the app to stop, such as SIGINT")
	flags.StringVar(&o.stopTimeout, "stop-timeout", "", "how long the app has to stop, such as 1m30s (10s without this)")
}

// apply changes the options of a document whose flags a person gave, and its command if
// there is a -- with words after it, which are the arguments of the command. It fails as
// the API does.
func (o *optionFlags) apply(command *cobra.Command, words []string, document *app.Document) error {
	for _, flag := range []struct {
		name string
		read func() error
	}{
		{"entrypoint", func() error {
			document.Entrypoint = o.entrypoint
			if slices.Equal(o.entrypoint, []string{""}) { // as in Docker
				document.Entrypoint = []string{}
			}
			return nil
		}},
		{"user", func() error { return readInto(&document.User, "user", o.user, readFilled) }},
		{"working-directory", func() error {
			return readInto(&document.WorkingDirectory, "working_directory", o.workingDirectory, readFilled)
		}},
		{"memory", func() error { return readInto(&document.Memory, "memory", o.memory, readSize) }},
		{"cpus", func() error { return readInto(&document.CPUs, "cpus", o.cpus, readCPUs) }},
		{"processes", func() error {
			document.Processes = o.processes
			if o.processes == 0 { // in the document, it would be no limit
				return app.InvalidError{Option: "processes", Reason: errors.New("an app needs at least 1 process")}
			}
			return nil
		}},
		{"shm-size", func() error { return readInto(&document.ShmSize, "shm_size", o.shmSize, readSize) }},
		{"tmpfs", func() error { return readAllInto(&document.Tmpfs, "tmpfs", o.tmpfs, readTmpfs) }},
		{"file", func() error { return readAllInto(&document.Files, "files", o.files, readFile) }},
		{"ulimit", func() error { return readAllInto(&document.Ulimits, "ulimits", o.ulimits, readUlimit) }},
		{"init", func() error { document.Init = o.init; return nil }},
		{"read-only", func() error { document.ReadOnly = o.readOnly; return nil }},
		{"extra-host", func() error { return readAllInto(&document.ExtraHosts, "extra_hosts", o.extraHosts, readExtraHost) }},
		{"stop-signal", func() error { return readInto(&document.StopSignal, "stop_signal", o.stopSignal, readFilled) }},
		{"stop-timeout", func() error { return readInto(&document.StopTimeout, "stop_timeout", o.stopTimeout, readFilled) }},
	} {
		if !command.Flags().Changed(flag.name) {
			continue
		}
		if err := flag.read(); err != nil {
			return api.InvalidDocument(err)
		}
	}
	if command.ArgsLenAtDash() >= 0 {
		document.Command = append([]string{}, words...)
	}
	return nil
}

// readInto reads the value of a flag into an option of a document. It returns an
// app.InvalidError if the value cannot be one.
func readInto[T any](into *T, option, text string, read func(string) (T, error)) error {
	value, err := read(text)
	if err != nil {
		return app.InvalidError{Option: option, Reason: err}
	}
	*into = value
	return nil
}

// readAllInto is readInto for a flag that can be repeated.
func readAllInto[T any](into *[]T, option string, texts []string, read func(string) (T, error)) error {
	values := make([]T, len(texts))
	for i, text := range texts {
		if err := readInto(&values[i], fmt.Sprintf("%s[%d]", option, i), text, read); err != nil {
			return err
		}
	}
	*into = values
	return nil
}

// readFilled reads a text that the document has as it is. An empty one would be as if
// nobody gave it.
func readFilled(text string) (string, error) {
	if text == "" {
		return "", errors.New("it is empty")
	}
	return text, nil
}

func readCPUs(text string) (float64, error) {
	cpus, err := strconv.ParseFloat(text, 64)
	if err != nil || cpus == 0 { // in the document, 0 would be no limit
		return 0, errors.New("it is not a number of CPUs, such as 1.5, from 0.01")
	}
	return cpus, nil
}

// sizeUnits are how a person writes a size, as in Docker: each one is 1024 of the one
// before.
const sizeUnits = "bkmgt"

var errSize = errors.New("it is not a size, such as 512m or 2g, where the units are b, k, m, g and t")

// readSize reads a size, such as 512m or 1.5GiB.
func readSize(text string) (int64, error) {
	number, unit := strings.ToLower(text), 0
	if digits := strings.TrimRight(number, "abcdefghijklmnopqrstuvwxyz"); digits != number {
		suffix := number[len(digits):]
		unit = strings.IndexByte(sizeUnits, suffix[0])
		if rest := suffix[1:]; unit < 0 || rest != "" && (unit == 0 || rest != "b" && rest != "ib") {
			return 0, errSize
		}
		number = digits
	}
	size, err := strconv.ParseFloat(number, 64)
	size *= math.Pow(1024, float64(unit))
	if err != nil || size < 1 || size >= math.MaxInt64 || size != math.Trunc(size) {
		return 0, errSize
	}
	return int64(size), nil
}

// shownSize writes a size as readSize reads it.
func shownSize(size int64) string {
	unit := 0
	for size%1024 == 0 && unit < len(sizeUnits)-1 {
		size /= 1024
		unit++
	}
	return strconv.FormatInt(size, 10) + strings.TrimPrefix(sizeUnits[unit:unit+1], "b")
}

func readTmpfs(text string) (app.Tmpfs, error) {
	errTmpfs := errors.New("it is not a folder with its options, as in /tmp:size=64m,mode=1777")
	folder, options, found := strings.Cut(text, ":")
	tmpfs := app.Tmpfs{Folder: folder}
	if !found {
		return tmpfs, nil
	}
	for option := range strings.SplitSeq(options, ",") {
		name, value, _ := strings.Cut(option, "=")
		switch {
		case name == "size":
			size, err := readSize(value)
			if err != nil {
				return app.Tmpfs{}, errTmpfs
			}
			tmpfs.Size = size
		case name == "mode" && value != "":
			tmpfs.Mode = value
		default:
			return app.Tmpfs{}, errTmpfs
		}
	}
	return tmpfs, nil
}

// shownTmpfs writes a folder as readTmpfs reads it.
func shownTmpfs(t app.Tmpfs) string {
	var options []string
	if t.Size != 0 {
		options = append(options, "size="+shownSize(t.Size))
	}
	if t.Mode != "" {
		options = append(options, "mode="+t.Mode)
	}
	if len(options) == 0 {
		return t.Folder
	}
	return t.Folder + ":" + strings.Join(options, ",")
}

// readFile reads a config file of this computer, written with its place in the app
// after it. The document says what is wrong with a file that was read.
func readFile(text string) (app.File, error) {
	colon := strings.LastIndex(text, ":/") // the place in the app cannot have another one
	if colon <= 0 || strings.Contains(text[colon+1:], ":") {
		return app.File{}, errors.New("it is not a file with its place in the app, as in ./nginx.conf:/etc/nginx/nginx.conf. " +
			"Nothing goes after them, because no app can change its config files")
	}
	file, err := os.Open(text[:colon])
	if err != nil {
		return app.File{}, withoutPath(err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return app.File{}, withoutPath(err)
	}
	content, err := io.ReadAll(io.LimitReader(file, app.MaxFile+1)) // enough to see that it is too large
	if err != nil {
		return app.File{}, withoutPath(err)
	}
	return app.File{Path: text[colon+1:], Content: string(content), Executable: info.Mode()&0o111 != 0}, nil
}

// withoutPath is why a file could not be read, without the path that a person wrote.
func withoutPath(err error) error {
	if failed, ok := errors.AsType[*fs.PathError](err); ok {
		err = failed.Err
	}
	return fmt.Errorf("cannot read the file: %w", err)
}

func readUlimit(text string) (app.Ulimit, error) {
	name, value, found := strings.Cut(text, "=")
	softText, hardText, both := strings.Cut(value, ":")
	if !both {
		hardText = softText
	}
	soft, softErr := strconv.ParseInt(softText, 10, 64)
	hard, hardErr := strconv.ParseInt(hardText, 10, 64)
	if !found || softErr != nil || hardErr != nil {
		return app.Ulimit{}, errors.New("it is not a limit with its values, as in nofile=1024:2048 or core=0")
	}
	return app.Ulimit{Name: name, Soft: soft, Hard: hard}, nil
}

func readExtraHost(text string) (app.ExtraHost, error) {
	name, address, found := strings.Cut(text, ":") // an address can have more of them
	if !found {
		return app.ExtraHost{}, errors.New("it is not a host with its address, as in name:address")
	}
	return app.ExtraHost{Name: name, Address: address}, nil
}

// nameAndCommand takes the name of an app, and the command of the app after --.
func nameAndCommand(command *cobra.Command, args []string) error {
	names := len(args)
	if dash := command.ArgsLenAtDash(); dash >= 0 {
		names = dash
	}
	if names > 1 {
		return errors.New("only the name of the app goes there. The command of the app goes after --, as in: nori app create blog/web --image nginx -- nginx -g 'daemon off;'")
	}
	return cobra.ExactArgs(1)(command, args[:names])
}

// shownOptions is how a person reads the options of an app that have flags here, one in
// each line, as its document names them.
func shownOptions(d app.Document) string {
	var text strings.Builder
	show := func(option, value string, isSet bool) {
		if isSet {
			fmt.Fprintf(&text, "  %s: %s\n", option, value)
		}
	}
	show("entrypoint", shownWords(d.Entrypoint), d.Entrypoint != nil)
	show("command", shownWords(d.Command), d.Command != nil)
	show("user", d.User, d.User != "")
	show("working_directory", d.WorkingDirectory, d.WorkingDirectory != "")
	show("memory", shownSize(d.Memory), d.Memory != 0)
	show("cpus", fmt.Sprint(d.CPUs), d.CPUs != 0)
	show("processes", fmt.Sprint(d.Processes), d.Processes != 0)
	show("shm_size", shownSize(d.ShmSize), d.ShmSize != 0)
	for _, folder := range d.Tmpfs {
		show("tmpfs", shownTmpfs(folder), true)
	}
	for _, limit := range d.Ulimits {
		show("ulimits", fmt.Sprintf("%s=%d:%d", limit.Name, limit.Soft, limit.Hard), true)
	}
	show("init", "true", d.Init)
	show("read_only", "true", d.ReadOnly)
	for _, host := range d.ExtraHosts {
		show("extra_hosts", host.Name+":"+host.Address, true)
	}
	show("stop_signal", d.StopSignal, d.StopSignal != "")
	show("stop_timeout", d.StopTimeout, d.StopTimeout != "")
	for _, file := range d.Files {
		size := fmt.Sprintf("%d bytes", len(file.Content))
		if file.Executable {
			size += ", executable"
		}
		show("files", fmt.Sprintf("%s (%s)", file.Path, size), true)
	}
	if text.Len() == 0 {
		return ""
	}
	return "Options:\n" + text.String()
}

// shownWords is how a person reads the arguments of a program, and where each one ends.
func shownWords(arguments []string) string {
	if len(arguments) == 0 {
		return "none"
	}
	words := make([]string, 0, len(arguments))
	for _, argument := range arguments {
		word := shownText(argument)
		if word == "" || word == argument && strings.ContainsFunc(argument, unicode.IsSpace) {
			word = strconv.Quote(argument)
		}
		words = append(words, word)
	}
	return strings.Join(words, " ")
}
