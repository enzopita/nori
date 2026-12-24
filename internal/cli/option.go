package cli

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/enzopita/nori/internal/api"
	"github.com/enzopita/nori/internal/app"
)

// optionFlags are the flags for how an app runs. Each one gives an option of its
// document, and has the name of that option, in the singular if it can be repeated.
type optionFlags struct {
	entrypoint, tmpfs, ulimits, extraHosts, files []string
	user, workingDirectory                        string
	memory, cpus, processes, shmSize              string
	init, readOnly                                bool
	addCapabilities, dropCapabilities             []string
	gainNewPrivileges                             bool
	stopSignal, stopTimeout                       string
}

func (o *optionFlags) addTo(command *cobra.Command) {
	flags := command.Flags()
	flags.StringArrayVar(&o.entrypoint, "entrypoint", nil, `program to run instead of the entrypoint of the image (repeat it for each of its arguments, or give "" for none)`)
	flags.StringVarP(&o.user, "user", "u", "", "user that the app runs as, with a group if needed, such as 1000:1000 or postgres")
	flags.StringVarP(&o.workingDirectory, "working-directory", "w", "", "folder where the app starts")
	flags.StringVarP(&o.memory, "memory", "m", "", "most memory that the app can use, such as 512m or 2g")
	flags.StringVar(&o.cpus, "cpus", "", "most CPUs that the app can use, such as 1.5")
	flags.StringVar(&o.processes, "processes", "", "most processes and threads that the app can have (2048 without this)")
	flags.StringVar(&o.shmSize, "shm-size", "", "size of /dev/shm, such as 256m (64m without this)")
	flags.StringArrayVar(&o.tmpfs, "tmpfs", nil, "folder that is in memory, such as /tmp or /tmp:size=64m,mode=1777 (repeat it for each one)")
	flags.StringArrayVar(&o.files, "file", nil, "config file of this computer that the app can read, as ./nginx.conf:/etc/nginx/nginx.conf (repeat it for each one)")
	flags.StringArrayVar(&o.ulimits, "ulimit", nil, "limit of each process, as name=soft:hard, such as nofile=1024:2048 or core=0, where -1 is no limit (repeat it for each one)")
	flags.BoolVar(&o.init, "init", false, "run a small program first, which passes signals to the app and collects the processes that end")
	flags.BoolVar(&o.readOnly, "read-only", false, "let the app write only to its volumes and in memory")
	flags.StringArrayVar(&o.addCapabilities, "add-capability", nil, "capability of Linux that the app has besides the ones of every app, such as NET_ADMIN, or ALL (repeat it for each one)")
	flags.StringArrayVar(&o.dropCapabilities, "drop-capability", nil, "capability of Linux that the app does not have, such as CHOWN, or ALL (repeat it for each one)")
	flags.BoolVar(&o.gainNewPrivileges, "gain-new-privileges", false, "let the programs of the app gain privileges, as sudo does")
	flags.StringArrayVar(&o.extraHosts, "extra-host", nil, "host that the app reaches by a name, as name:address, where the address "+app.HostGateway+" is the machine (repeat it for each one)")
	flags.StringVar(&o.stopSignal, "stop-signal", "", "signal that asks the app to stop, such as SIGINT")
	flags.StringVar(&o.stopTimeout, "stop-timeout", "", "how long the app has to stop, such as 1m30s (10s without this)")
}

// apply changes the options of a document whose flags a person gave, and its command if
// there is a --, with the words after it as its arguments. The config files were read
// already. It fails as the API does.
func (o *optionFlags) apply(flags *pflag.FlagSet, document *app.Document, words []string, files []app.File) error {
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
		{"user", func() error { return readInto(&document.User, "user", o.user, asWritten) }},
		{"working-directory", func() error {
			return readInto(&document.WorkingDirectory, "working_directory", o.workingDirectory, asWritten)
		}},
		{"memory", func() error { return readInto(&document.Memory, "memory", o.memory, app.ParseSize) }},
		{"cpus", func() error { return readInto(&document.CPUs, "cpus", o.cpus, readCPUs) }},
		{"processes", func() error { return readInto(&document.Processes, "processes", o.processes, readProcesses) }},
		{"shm-size", func() error { return readInto(&document.ShmSize, "shm_size", o.shmSize, app.ParseSize) }},
		{"tmpfs", func() error { return readAllInto(&document.Tmpfs, "tmpfs", o.tmpfs, readTmpfs, folderOf) }},
		{"file", func() error { document.Files = withAll(document.Files, files, pathOf); return nil }},
		{"ulimit", func() error { return readAllInto(&document.Ulimits, "ulimits", o.ulimits, readUlimit, limitOf) }},
		{"init", func() error { document.Init = o.init; return nil }},
		{"read-only", func() error { document.ReadOnly = o.readOnly; return nil }},
		{"add-capability", func() error {
			return readAllInto(&document.AddCapabilities, "add_capabilities", o.addCapabilities, readCapability, itself)
		}},
		{"drop-capability", func() error {
			return readAllInto(&document.DropCapabilities, "drop_capabilities", o.dropCapabilities, readCapability, itself)
		}},
		{"gain-new-privileges", func() error { document.GainNewPrivileges = o.gainNewPrivileges; return nil }},
		{"extra-host", func() error {
			return readAllInto(&document.ExtraHosts, "extra_hosts", o.extraHosts, readExtraHost, hostOf)
		}},
		{"stop-signal", func() error { return readInto(&document.StopSignal, "stop_signal", o.stopSignal, asWritten) }},
		{"stop-timeout", func() error { return readInto(&document.StopTimeout, "stop_timeout", o.stopTimeout, asWritten) }},
	} {
		if !flags.Changed(flag.name) {
			continue
		}
		if err := flag.read(); err != nil {
			return api.InvalidDocument(err)
		}
	}
	if flags.ArgsLenAtDash() >= 0 {
		document.Command = append([]string{}, words...)
	}
	return nil
}

// removalFlags are the flags for what a change takes out of the options of an app that
// optionFlags cannot: an empty value is a value there, or there can be more than one.
type removalFlags struct {
	entrypoint, command               bool
	tmpfs, files, ulimits, extraHosts []string
	capabilities                      []string
	ports, secretFiles                []string
	volumes, dependencies             []string
}

func (r *removalFlags) addTo(command *cobra.Command) {
	flags := command.Flags()
	flags.BoolVar(&r.entrypoint, "remove-entrypoint", false, "run the entrypoint of the image again")
	flags.BoolVar(&r.command, "remove-command", false, "run the command of the image again")
	flags.StringArrayVar(&r.tmpfs, "remove-tmpfs", nil, "folder that is not in memory anymore (repeat it for each one)")
	flags.StringArrayVar(&r.files, "remove-file", nil, "place in the app of a config file that it does not have anymore, such as /etc/nginx/nginx.conf (repeat it for each one)")
	flags.StringArrayVar(&r.ulimits, "remove-ulimit", nil, "name of a limit that is the one of the machine again, such as nofile (repeat it for each one)")
	flags.StringArrayVar(&r.capabilities, "remove-capability", nil, "capability that the app does not add or drop anymore, such as NET_ADMIN (repeat it for each one)")
	flags.StringArrayVar(&r.extraHosts, "remove-extra-host", nil, "name of a host that the app does not reach by it anymore (repeat it for each one)")
	flags.StringArrayVar(&r.ports, "remove-port", nil, "port of the app that does not open on its machine anymore, such as 80 (repeat it for each one)")
	flags.StringArrayVar(&r.secretFiles, "remove-secret-file", nil, "path of a file with a secret that the app does not have anymore (repeat it for each one)")
	flags.StringArrayVar(&r.volumes, "remove-volume", nil, "folder of the app that is not in a volume anymore. The volume stays, with its data (repeat it for each one)")
	flags.StringArrayVar(&r.dependencies, "remove-dependency", nil, "other app that does not have to be ready before this one anymore (repeat it for each one)")
}

// apply takes options out of a document. It fails if one of them is not there, because
// the person can have written another name than they meant.
func (r *removalFlags) apply(document *app.Document) error {
	for _, whole := range []struct {
		name    string
		removed bool
		option  *[]string
	}{
		{"entrypoint", r.entrypoint, &document.Entrypoint},
		{"command", r.command, &document.Command},
	} {
		if whole.removed && *whole.option == nil {
			return usageError{fmt.Errorf("the app has no %s of its own", whole.name)}
		}
		if whole.removed {
			*whole.option = nil
		}
	}
	return cmp.Or(
		removeCapabilities(document, r.capabilities),
		removeFrom(&document.Tmpfs, each(r.tmpfs, cleanFolder), doesNotHave("remove-tmpfs", "a tmpfs"), folderOf),
		removeFrom(&document.Files, r.files, doesNotHave("remove-file", "a config file"), pathOf),
		removeFrom(&document.Ulimits, r.ulimits, doesNotHave("remove-ulimit", "a ulimit"), limitOf),
		removeFrom(&document.ExtraHosts, r.extraHosts, doesNotHave("remove-extra-host", "an extra host"), hostOf),
		removeFrom(&document.Ports, each(r.ports, asPort), usageError{errors.New("--remove-port names a port that the app does not have. It is the one of the app, such as 80, and not the one of its machine")}, portOf),
		removeFrom(&document.SecretFiles, r.secretFiles, doesNotHave("remove-secret-file", "a file with a secret"), pathOfSecret),
		// The ones that Nori gave the app because of its image are not in its document.
		removeFrom(&document.Volumes, each(r.volumes, cleanFolder), usageError{errors.New("--remove-volume names a folder where the document of the app has no volume")}, folderOfVolume),
		removeFrom(&document.Dependencies, r.dependencies, doesNotHave("remove-dependency", "a dependency"), awaitedApp),
	)
}

// doesNotHave says that an app does not have what a flag takes out of it. It names only the
// flag, because a person can write a password there by mistake.
func doesNotHave(flag, what string) error {
	return usageError{fmt.Errorf("--%s names %s that the app does not have", flag, what)}
}

// removeFrom takes out of an option all that has one of these names. It fails with notThere
// if nothing has one of them.
func removeFrom[T any](option *[]T, names []string, notThere error, nameOf func(T) string) error {
	for _, name := range names {
		kept := slices.DeleteFunc(slices.Clone(*option), func(value T) bool { return nameOf(value) == name })
		if len(kept) == len(*option) {
			return notThere
		}
		*option = kept
	}
	return nil
}

// removeCapabilities takes capabilities out of the ones that an app adds, or out of the
// ones that it drops. None is in both.
func removeCapabilities(document *app.Document, names []string) error {
	for _, text := range names {
		name := app.CapabilityName(text)
		option := &document.AddCapabilities
		if slices.Contains(document.DropCapabilities, name) {
			option = &document.DropCapabilities
		}
		if err := removeFrom(option, []string{name}, doesNotHave("remove-capability", "a capability"), itself); err != nil {
			return err
		}
	}
	return nil
}

// readInto reads the value of a flag into an option of a document. An empty one takes
// out what the option has. It returns an app.InvalidError if the value cannot be one.
func readInto[T comparable](into *T, option, text string, read func(string) (T, error)) error {
	var none T
	if text == "" && *into != none {
		*into = none
		return nil
	}
	if text == "" { // a person can mean something else, such as a variable of the shell without a value
		return app.InvalidError{Option: option, Reason: errors.New("it is empty, and the app has none to take out")}
	}
	value, err := read(text)
	if err != nil {
		return app.InvalidError{Option: option, Reason: err}
	}
	*into = value
	return nil
}

// readAllInto reads the values of a flag that can be repeated into an option of a
// document, as withAll puts them there.
func readAllInto[T any](into *[]T, option string, texts []string, read func(string) (T, error), nameOf func(T) string) error {
	values, err := readAll(option, texts, read)
	if err != nil {
		return err
	}
	*into = withAll(*into, values, nameOf)
	return nil
}

// readAll reads the values of a flag that can be repeated. It returns an
// app.InvalidError that names the first one that cannot be one of the option.
func readAll[T any](option string, texts []string, read func(string) (T, error)) ([]T, error) {
	values := make([]T, 0, len(texts))
	for i, text := range texts {
		value, err := read(text)
		if err != nil {
			return nil, app.InvalidError{Option: fmt.Sprintf("%s[%d]", option, i), Reason: err}
		}
		values = append(values, value)
	}
	return values, nil
}

// withAll returns the values of an option with these ones, which take the place of the
// ones with the same name. The others stay. Two of an option can have one name, as the
// addresses of a host do.
func withAll[T any](option, values []T, nameOf func(T) string) []T {
	given := make(map[string][]T)
	for _, value := range values {
		given[nameOf(value)] = append(given[nameOf(value)], value)
	}
	// Each one stays in its place in the list, because another order is another document.
	var all []T
	replaced := make(map[string]bool)
	for _, value := range option {
		name := nameOf(value)
		if len(given[name]) == 0 {
			all = append(all, value)
		} else if !replaced[name] {
			all = append(all, given[name]...)
			replaced[name] = true
		}
	}
	for _, value := range values {
		if !replaced[nameOf(value)] {
			all = append(all, value)
		}
	}
	return all
}

// These are the names of what an option has more than one of.
func folderOf(t app.Tmpfs) string   { return t.Folder }
func pathOf(f app.File) string      { return f.Path }
func limitOf(u app.Ulimit) string   { return u.Name }
func hostOf(h app.ExtraHost) string { return h.Name }
func itself(name string) string     { return name }

// asPort writes the number of a port as portOf does, such as 80 for 080. No app has a port
// that is no number.
func asPort(text string) string {
	port, err := strconv.Atoi(text)
	if err != nil {
		return text
	}
	return strconv.Itoa(port)
}

func portOf(p app.Port) string               { return strconv.Itoa(p.Container) }
func pathOfSecret(f app.SecretFile) string   { return f.Path }
func folderOfVolume(v app.UsedVolume) string { return v.Folder }
func awaitedApp(d app.Dependency) string     { return d.App }

// asWritten reads a text that the document has as it is.
func asWritten(text string) (string, error) { return text, nil }

func readProcesses(text string) (int64, error) {
	processes, err := strconv.ParseInt(text, 10, 64)
	if err != nil || processes == 0 { // in the document, 0 would be as if nobody gave it
		return 0, errors.New("it is not a number of processes, such as 100. An app needs at least 1")
	}
	return processes, nil
}

func readCPUs(text string) (float64, error) {
	cpus, err := strconv.ParseFloat(text, 64)
	if err != nil || cpus == 0 { // in the document, 0 would be no limit
		return 0, errors.New("it is not a number of CPUs, such as 1.5, from 0.01")
	}
	return cpus, nil
}

// readCapability reads a capability by the name that a document has.
func readCapability(text string) (string, error) { return app.CapabilityName(text), nil }

func readTmpfs(text string) (app.Tmpfs, error) {
	errTmpfs := errors.New("it is not a folder with its options, as in /tmp:size=64m,mode=1777")
	folder, options, found := strings.Cut(text, ":")
	tmpfs := app.Tmpfs{Folder: cleanFolder(folder)}
	if !found {
		return tmpfs, nil
	}
	for option := range strings.SplitSeq(options, ",") {
		name, value, _ := strings.Cut(option, "=")
		switch {
		case name == "size":
			size, err := app.ParseSize(value)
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
		options = append(options, "size="+app.FormatSize(t.Size))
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

var errUlimit = errors.New("it is not a limit with its values, as in nofile=1024:2048 or core=0")

func readUlimit(text string) (app.Ulimit, error) {
	name, value, _ := strings.Cut(text, "=") // without a =, the value is no number
	softText, hardText, both := strings.Cut(value, ":")
	if !both {
		hardText = softText
	}
	soft, err := strconv.ParseInt(softText, 10, 64)
	if err != nil {
		return app.Ulimit{}, errUlimit
	}
	hard, err := strconv.ParseInt(hardText, 10, 64)
	if err != nil {
		return app.Ulimit{}, errUlimit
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
		return errors.New("only the name of the app goes there. The command of the app goes after --, at the end, as in -- nginx -g 'daemon off;'")
	}
	return cobra.ExactArgs(1)(command, args[:names])
}

// shownOptions is how a person reads the options of an app that have flags here, one in
// each line, as its document names them.
func shownOptions(d app.Document) string {
	var text strings.Builder
	show := func(option, value string, isSet bool) {
		if isSet {
			fmt.Fprintf(&text, "  %s: %s\n", option, printable(value))
		}
	}
	show("entrypoint", shownWords(d.Entrypoint), d.Entrypoint != nil)
	show("command", shownWords(d.Command), d.Command != nil)
	show("user", d.User, d.User != "")
	show("working_directory", d.WorkingDirectory, d.WorkingDirectory != "")
	show("memory", app.FormatSize(d.Memory), d.Memory != 0)
	show("cpus", fmt.Sprint(d.CPUs), d.CPUs != 0)
	show("processes", fmt.Sprint(d.Processes), d.Processes != 0)
	show("shm_size", app.FormatSize(d.ShmSize), d.ShmSize != 0)
	for _, folder := range d.Tmpfs {
		show("tmpfs", shownTmpfs(folder), true)
	}
	for _, limit := range d.Ulimits {
		show("ulimits", fmt.Sprintf("%s=%d:%d", limit.Name, limit.Soft, limit.Hard), true)
	}
	show("init", "true", d.Init)
	show("read_only", "true", d.ReadOnly)
	for _, name := range d.AddCapabilities {
		show("add_capabilities", name, true)
	}
	for _, name := range d.DropCapabilities {
		show("drop_capabilities", name, true)
	}
	show("gain_new_privileges", "true", d.GainNewPrivileges)
	for _, host := range d.ExtraHosts {
		show("extra_hosts", host.Name+":"+host.Address, true)
	}
	show("stop_signal", d.StopSignal, d.StopSignal != "")
	show("stop_timeout", d.StopTimeout, d.StopTimeout != "")
	for _, file := range d.Files {
		show("files", shownFile(file), true)
	}
	if text.Len() == 0 {
		return ""
	}
	return "Options:\n" + text.String()
}

// shownFile is how a person reads a config file, whose content can be long.
func shownFile(file app.File) string {
	size := amountOf(len(file.Content), "byte")
	if file.Executable {
		size += ", executable"
	}
	return fmt.Sprintf("%s (%s)", file.Path, size)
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
