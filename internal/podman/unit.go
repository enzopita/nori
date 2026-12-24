package podman

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/enzopita/nori/internal/app"
	"github.com/enzopita/nori/internal/private"
	"github.com/enzopita/nori/internal/systemd"
)

// What Nori creates on a machine has the ID of its app or project in its name, so
// that nothing has it by accident, and what is left of the past never gets in the
// way of something new.
func containerName(appID string) string { return containerPrefix + appID }

func networkName(projectID string) string { return "nori-project-" + projectID }

// errorsFile is where Podman writes why it cannot start an app that has a secret in the
// arguments of Podman.
func errorsFile(appID string) string { return containerName(appID) + ".errors" }

const containerPrefix = "nori-app-"

// The labels of what Nori creates.
const (
	appLabel     = "nori.app"      // ID of the app
	projectLabel = "nori.project"  // ID of the project
	rangeLabel   = "nori.id-range" // number of the range of user IDs
	// ID of the operation that created it
	operationLabel = "nori.operation"
	// imageLabel is the ID that Podman gives to the image of an app. Two digests can
	// mean the same image, and two images never have the same ID.
	imageLabel = "nori.image"
	// previousImageLabel is the same of the revision from before, if there is one. Its
	// image stays on the machine too, so that the app can go back without the registry.
	previousImageLabel = "nori.previous-image"
)

// LastIDRange is the number of the last range of user IDs that a project can have
// (ADR 0013).
const LastIDRange = 255

// idsPerRange is how many user IDs a project has.
const idsPerRange = 65536

// firewallFile is the configuration of Podman that every app has, beside the folder of
// the units, and firewallSettings is what it says. Podman reads it last, so it counts
// more than what the machine says.
//
// Podman can also write the rules of the firewall with iptables, and then the end of any
// isolated network removes the rule that keeps the others apart (seen with netavark
// 1.16.1). With nftables, that rule stays.
const (
	firewallFile     = "nori.conf"
	firewallSettings = "# Written by nori, which replaces it.\n[network]\nfirewall_driver = \"nftables\"\n"
)

// unit is a file of Quadlet that is being written. Every value goes through set or
// setText, so that none can add a line or an option.
type unit struct {
	text strings.Builder
	err  error // of the first value that a unit cannot have
}

func (u *unit) section(name string) { fmt.Fprintf(&u.text, "\n[%s]\n", name) }

// set gives an option a value that Nori chose or that has a strict format, exactly as
// it is. An option that takes several values is set once for each.
func (u *unit) set(option, value string) {
	// Quadlet would cut a value at a space or a quote, systemd would replace what
	// follows a percent sign, and a backslash can join two lines.
	unsafe := strings.ContainsFunc(value, func(r rune) bool {
		return unicode.IsSpace(r) || !unicode.IsPrint(r) || strings.ContainsRune(`"'\%$`, r)
	})
	if u.err == nil && (value == "" || unsafe) {
		u.err = fmt.Errorf("a unit cannot have this value of %s", option)
	}
	fmt.Fprintf(&u.text, "%s=%s\n", option, value)
}

// setText gives an option a text that can have anything, exactly as it is, if holds
// says that a unit can have it.
func (u *unit) setText(option, text string) {
	if u.err == nil && !holds(text) {
		u.err = fmt.Errorf("a unit cannot have this text of %s", option)
	}
	fmt.Fprintf(&u.text, "%s=%s\n", option, quote(text))
}

// unwritable gives systemd the two arguments that Quadlet or systemd lose when a command
// has them as they are. The app does not receive these variables.
const unwritable = "Environment=NORI_EMPTY= NORI_SEMICOLON=;\n"

// setArguments makes the container run a program with arguments, instead of what its
// image says, unless there is none.
func (u *unit) setArguments(arguments []app.Hidden) error {
	if len(arguments) == 0 {
		return nil
	}
	// Podman reads the entrypoint as JSON, and puts the command after it.
	program, err := json.Marshal(arguments[:1])
	if err != nil {
		return err
	}
	u.setText("PodmanArgs", "--entrypoint="+string(program))
	if len(arguments) == 1 {
		return nil
	}
	words := make([]string, 0, len(arguments)-1)
	for _, hidden := range arguments[1:] {
		argument := string(hidden)
		switch {
		case argument == "": // Quadlet would lose it, with all the ones after it
			words = append(words, `"${NORI_EMPTY}"`)
		case argument == ";": // it would end the command
			words = append(words, `"${NORI_SEMICOLON}"`)
		case holds(argument):
			words = append(words, quote(argument))
		default:
			return errors.New("a unit cannot have one of the arguments of the app")
		}
	}
	fmt.Fprintf(&u.text, "Exec=%s\n", strings.Join(words, " "))
	return nil
}

// setOptions writes the options about how an app runs, which were checked. Podman has a
// value of its own for each one that the document does not have.
func (u *unit) setOptions(d app.Document) {
	if !d.GainNewPrivileges {
		u.set("NoNewPrivileges", "true")
	}
	for _, name := range d.DropCapabilities {
		u.set("DropCapability", name)
	}
	for _, name := range d.AddCapabilities {
		u.set("AddCapability", name)
	}
	if d.User != "" {
		u.set("User", d.User)
	}
	if d.WorkingDirectory != "" {
		u.set("WorkingDir", d.WorkingDirectory)
	}
	// Quadlet has an option for the memory only since Podman 5.5, and none for the CPUs.
	if d.Memory != 0 {
		u.set("PodmanArgs", fmt.Sprintf("--memory=%d", d.Memory))
	}
	if d.CPUs != 0 {
		// --cpus would cut a part of a CPU: 0.29 becomes 0.28999.
		const period = 100000
		u.set("PodmanArgs", fmt.Sprintf("--cpu-period=%d", period))
		u.set("PodmanArgs", fmt.Sprintf("--cpu-quota=%.0f", d.CPUs*period))
	}
	if d.Processes != 0 {
		u.set("PidsLimit", strconv.FormatInt(d.Processes, 10))
	}
	if d.ShmSize != 0 {
		u.set("ShmSize", strconv.FormatInt(d.ShmSize, 10))
	}
	for _, folder := range d.Tmpfs {
		options := []string{}
		if folder.Size != 0 {
			options = append(options, fmt.Sprintf("size=%d", folder.Size))
		}
		if folder.Mode != "" {
			options = append(options, "mode="+folder.Mode)
		}
		value := folder.Folder
		if len(options) > 0 {
			value += ":" + strings.Join(options, ",")
		}
		u.set("Tmpfs", value)
	}
	for _, limit := range d.Ulimits {
		u.set("Ulimit", fmt.Sprintf("%s=%d:%d", limit.Name, limit.Soft, limit.Hard))
	}
	if d.Init {
		u.set("RunInit", "true")
	}
	if d.ReadOnly {
		u.set("ReadOnly", "true")
	}
	for _, host := range d.ExtraHosts {
		u.set("AddHost", host.Name+":"+host.Address)
	}
	if d.StopSignal != "" {
		u.set("StopSignal", d.StopSignal)
	}
}

func seconds(d time.Duration) string { return strconv.FormatInt(int64(d/time.Second), 10) }

// holds reports whether a unit can have a text exactly. It cannot have NUL, which
// ends a text for Linux. Quadlet writes U+0080 as a byte that is not UTF-8, and
// systemd ignores a line that has one, or that has a noncharacter of Unicode.
func holds(text string) bool {
	return utf8.ValidString(text) && !strings.ContainsFunc(text, func(r rune) bool {
		return r == 0 || r == 0x80 || unicode.Is(unicode.Noncharacter_Code_Point, r)
	})
}

// quote writes a text as one word of a unit. Quadlet reads the word and writes it
// again for systemd, which then replaces what follows a percent or a dollar sign,
// unless there are two of them.
func quote(text string) string {
	var quoted strings.Builder
	quoted.WriteByte('"')
	for _, r := range text {
		switch {
		case r == '"' || r == '\\':
			quoted.WriteRune('\\')
			quoted.WriteRune(r)
		case r == '%' || r == '$':
			quoted.WriteRune(r)
			quoted.WriteRune(r)
		case unicode.IsPrint(r):
			quoted.WriteRune(r)
		case r < 0x80:
			fmt.Fprintf(&quoted, `\x%02x`, r)
		default:
			fmt.Fprintf(&quoted, `\U%08x`, r)
		}
	}
	quoted.WriteByte('"')
	return quoted.String()
}

// maxUnit is how large a unit can be. Quadlet writes almost all of it in one line, where
// a space takes four characters, and systemd ignores a unit with a line of 1 MiB.
const maxUnit = 1<<20 - 16<<10

// content returns the file, unless a value cannot be in it.
func (u *unit) content() ([]byte, error) {
	if u.err != nil {
		return nil, u.err
	}
	if u.text.Len()+3*strings.Count(u.text.String(), " ") > maxUnit {
		return nil, errors.New("the options of the app are too large together for systemd. A shorter command, or fewer variables and files, solve this")
	}
	return []byte(u.text.String()), nil
}

// configuration is all that the unit of an app says: what the document asks for, once
// the machine has it.
type configuration struct {
	app         app.App
	operation   string // ID of the one that first gave the app this configuration
	document    app.Document
	image       image
	previous    string       // ID of the image that the app had before, or empty if it is new
	arguments   []app.Hidden // of the container, with its program first, or none for the ones of the image
	check       []app.Hidden // what the health check of the document runs, if it has one
	variables   []variable
	files       []string // where the machine has each config file of the document
	secretFiles []secretFile
	volumes     []app.PlacedVolume
	// dataFolders are the ones whose volumes are there only because of the image.
	dataFolders []string
	// dependencies are the apps for which this one waits.
	dependencies []app.Awaited
	// unmet is for the notes, as Made.Unmet says.
	unmet string
}

// keepIn writes down what the operation that gives the app this configuration made.
func (c configuration) keepIn(made *Made) {
	made.Image, made.ImageID, made.ImageHasCheck = c.image.exact, c.image.id, c.image.hasCheck
	made.DataFolders, made.Unmet = c.dataFolders, c.unmet
}

// unit returns the unit of the app, which does not start with the machine.
func (c configuration) unit() ([]byte, error) {
	startTime, err := time.ParseDuration(startLimit)
	if err != nil {
		return nil, err
	}
	of := c.app
	name, ids := containerName(of.ID), strconv.Itoa(of.Project.IDRange)
	var u unit
	u.text.WriteString("# Written by nori, which replaces it.\n")
	u.section("Unit")
	fmt.Fprintf(&u.text, "Description=Nori app %s\n", of.FullName()) // the names were checked
	u.set("StartLimitIntervalSec", "0")                              // systemd would give up on an app that keeps failing
	u.set("Wants", sharedNetworkUnit)
	u.set("After", sharedNetworkUnit)
	// When the machine starts, systemd starts the apps in this order. It does not wait
	// until one is healthy, starts none because of another, and starts this one whatever
	// happened to the others. It never starts a job.
	for _, d := range c.dependencies {
		if d.Until != app.UntilEndedWell {
			u.set("After", service(d.ID))
		}
	}

	u.section("Container")
	u.set("ContainerName", name)
	u.set("Image", c.image.exact)
	u.set("Label", appLabel+"="+of.ID)
	u.set("Label", projectLabel+"="+of.Project.ID)
	u.set("Label", rangeLabel+"="+ids)
	u.set("Label", imageLabel+"="+c.image.id)
	if c.previous != "" {
		u.set("Label", previousImageLabel+"="+c.previous)
	}
	u.set("Network", networkName(of.Project.ID))
	u.set("NetworkAlias", of.Name) // the host name that the other apps of the project use
	// The IDs of the project count from the second one that the user has. The first
	// one is the user itself, which owns every app.
	mapping := fmt.Sprintf("0:%d:%d", 1+of.Project.IDRange*idsPerRange, idsPerRange)
	u.set("UIDMap", mapping)
	u.set("GIDMap", mapping)
	for _, volume := range c.volumes {
		u.set("Volume", volumeName(volume.Volume)+":"+volume.Folder)
	}
	for _, v := range c.variables {
		if v.secret != "" {
			u.set("Secret", v.secret+",type=env,target="+v.name)
			continue
		}
		u.setText("Environment", v.name+"="+v.value)
	}
	for _, file := range c.secretFiles {
		u.set("Secret", fmt.Sprintf("%s,type=mount,target=%s,uid=%d,gid=%d,mode=%s", file.secret, file.Path, file.User, file.Group, file.ModeOrDefault()))
	}
	for _, port := range c.document.Ports {
		u.set("PublishPort", fmt.Sprintf("%s:%d", port.Address(), port.Container))
	}
	if err := u.setArguments(c.arguments); err != nil {
		return nil, err
	}
	u.setOptions(c.document)
	for i, file := range c.document.Files {
		left, err := leftOn(c.files[i], file).comment()
		if err != nil {
			return nil, err
		}
		u.text.WriteString(left)
		u.setText("PodmanArgs", bindFile(c.files[i], file.Path))
	}
	stopTime, err := c.document.StopTime()
	if err != nil {
		return nil, err
	}
	if stopTime != 0 {
		u.set("StopTimeout", seconds(stopTime))
	}
	if err := c.writeHealthCheck(&u); err != nil {
		return nil, err
	}
	// The journal keeps the arguments of every program that writes to it, for longer
	// than the app has the secret. So Podman writes nothing there about an app with a
	// secret in its arguments. Another program copies there what Podman says.
	exposes := len(c.document.ExposedSecrets()) > 0
	if exposes {
		u.set("GlobalArgs", "--events-backend=none")
	}
	// What the app writes goes to the journal of the machine, with the name of the
	// container and this mark in each line. Podman may have another default.
	u.set("LogDriver", "journald")
	u.set(logMark, c.operation)
	if c.document.Job {
		// Quadlet asks Podman to remove the container once it ends, and the last word counts.
		// Nori removes the one of a job after it read there how the job ended.
		u.set("PodmanArgs", "--rm=false")
	}

	u.section("Service")
	if exposes {
		u.text.WriteString(copiedErrors(errorsFile(of.ID)))
	}
	// %E is the folder of the configuration of the user.
	u.text.WriteString("Environment=CONTAINERS_CONF_OVERRIDE=%E/containers/" + firewallFile + "\n")
	if len(c.arguments) > 0 {
		u.text.WriteString(unwritable)
	}
	u.set("TimeoutStartSec", seconds(startTime))
	if stopTime != 0 {
		// systemd would end the container after a time of its own, which can be shorter.
		// Podman needs a while after the app ended.
		u.set("TimeoutStopSec", seconds(stopTime+time.Minute))
	}
	if c.document.Job {
		// Nothing starts a job again, and it can run for as long as it wants. With the
		// second line, systemd remembers that the job ended well until Nori knows it.
		u.set("Restart", "no")
		u.set("RemainAfterExit", "yes")
		return u.content()
	}
	// An app that ends by itself starts again after 1 second, and then after about
	// twice as long each time: 2, 4, 8, 15, 30 and 60 seconds, which is the longest.
	// This needs systemd 254, which nori doctor checks.
	u.set("Restart", "always")
	u.set("RestartSec", "1")
	u.set("RestartSteps", "6")
	u.set("RestartMaxDelaySec", "60")
	return u.content()
}

// logMark is how the line of a unit begins that says which mark the log has.
const logMark = "LogOpt=tag"

// marked returns the unit of an app with another mark for its log, and all the rest as it
// is.
func marked(unit, operation string) ([]byte, error) {
	lines, found := strings.SplitAfter(unit, "\n"), 0
	for i, line := range lines {
		// No text that a person wrote begins a line, because a unit has it between quotes.
		if strings.HasPrefix(line, logMark+"=") {
			lines[i], found = logMark+"="+operation+"\n", found+1
		}
	}
	if found != 1 {
		return nil, answerError{errors.New("someone changed how its log is marked in the unit of the app, which Nori does not replace")}
	}
	return []byte(strings.Join(lines, "")), nil
}

// copiedErrors makes the service of an app send what Podman says to a file, except for
// the ID of the container, and copy it to the journal when the app stops. systemd does
// that also when the app does not start. %t is the folder for files of the user until the
// machine turns off.
func copiedErrors(file string) string {
	return "StandardOutput=null\n" +
		"StandardError=append:%t/" + file + "\n" +
		"ExecStopPost=-systemd-cat --identifier=podman cat %t/" + file + "\n" +
		"ExecStopPost=-truncate --size=0 %t/" + file + "\n"
}

// writeHealthCheck gives the unit the health check that a person chose, if they did.
// Podman never does more than say what it found, because nobody asks it to do
// something if the check fails.
func (c configuration) writeHealthCheck(u *unit) error {
	if c.document.Job {
		u.set("HealthCmd", "none") // the one of the image is for an app that goes on
		return nil
	}
	check := c.document.HealthCheck
	if check == nil {
		return nil
	}
	if check.Disabled {
		u.set("HealthCmd", "none")
		return nil
	}
	// Podman reads a list in JSON as a program with its arguments. It gives a list with
	// only a program to a shell, as any other text that does not start with CMD.
	list, err := json.Marshal(c.check)
	if err != nil {
		return err
	}
	test := escapeForUnit(list)
	if len(c.check) == 1 {
		test = "CMD " + string(c.check[0])
	}
	// Quadlet does not take a text with quotes in HealthCmd.
	u.setText("PodmanArgs", "--health-cmd="+test)
	times, err := check.Times()
	if err != nil {
		return err
	}
	for _, chosen := range []struct {
		option string
		time   time.Duration
	}{{"HealthInterval", times.Interval}, {"HealthTimeout", times.Timeout}, {"HealthStartPeriod", times.StartPeriod}} {
		if chosen.time != 0 {
			u.set(chosen.option, chosen.time.String())
		}
	}
	if check.Retries != 0 {
		u.set("HealthRetries", strconv.Itoa(check.Retries))
	}
	return nil
}

// escapeForUnit writes the characters of a JSON that a unit cannot have with their
// numbers, as only JSON can.
func escapeForUnit(content []byte) string {
	var text strings.Builder
	for _, r := range string(content) {
		if holds(string(r)) {
			text.WriteRune(r)
			continue
		}
		for _, half := range utf16.Encode([]rune{r}) {
			fmt.Fprintf(&text, `\u%04x`, half)
		}
	}
	return text.String()
}

// installSection is the end of the unit of an app that starts with the machine.
// systemd then starts it without the help of Nori (ADR 0003).
const installSection = "\n[Install]\nWantedBy=default.target\n"

// sharedNetworkUnit is the service that holds the network that all the containers of
// the user share, from before the first app starts until none runs.
//
// Podman creates that network for the first container, and removes it when it counts
// none that uses it. After a container with user IDs of its own ends, Podman cleans up
// with the mounts that there were when it started. The first container started before
// the network was mounted, so Podman does not find it, creates another one in its place,
// and every other container loses the network. An app that finds the network there when
// it starts does not do that.
const sharedNetworkUnit = "nori-shared-network.service"

// systemd stops the service with a signal that ends sleep and that Podman ignores, so
// Podman gives the network back. It then says that it failed on Ubuntu, where AppArmor
// does not let it stop the program that connects the network, which ends by itself.
const sharedNetwork = `# Written by nori, which replaces it.

[Unit]
Description=Network of the Nori apps
Wants=podman-user-wait-network-online.service
After=podman-user-wait-network-online.service
StopWhenUnneeded=true

[Service]
Type=notify
NotifyAccess=all
ExecStart=-podman unshare --rootless-netns sh -c "systemd-notify --ready; exec sleep infinity"
KillSignal=SIGUSR1
Restart=always
`

// setStartWithMachine makes an app start with the machine or not, and reports whether
// that changed something. The rest of its unit stays as it is.
func setStartWithMachine(ctx context.Context, appID string, starts bool) (changed bool, err error) {
	content, err := readUnit(appID)
	if err != nil {
		return false, err
	}
	rest, did := strings.CutSuffix(content, installSection)
	if did == starts {
		return false, nil
	}
	if strings.Contains(rest, "\n[Install]") {
		return false, answerError{fmt.Errorf("someone changed when the app starts in its unit %s.container, which Nori does not replace", containerName(appID))}
	}
	if starts {
		rest += installSection
	}
	return true, writeUnit(ctx, appID, []byte(rest))
}

// readUnit returns the unit that an app has.
func readUnit(appID string) (string, error) {
	path, err := unitPath(appID)
	if err != nil {
		return "", err
	}
	content, err := os.ReadFile(path)
	if err != nil {
		err = fmt.Errorf("cannot read the unit of the app: %w", err)
		if errors.Is(err, os.ErrNotExist) { // someone deleted it
			err = answerError{err}
		}
		return "", err
	}
	return string(content), nil
}

// hasUnit reports whether an app has a unit, whether it starts with the machine or not.
func hasUnit(appID, content string) bool {
	now, err := readUnit(appID)
	return err == nil && unitOf(now).Digest == unitOf(content).Digest
}

// imageIn returns the image that a unit gives to its container.
func imageIn(unit string) string {
	for line := range strings.Lines(unit) {
		if image, isImage := strings.CutPrefix(strings.TrimSpace(line), "Image="); isImage {
			return image
		}
	}
	return ""
}

// isOfOperation reports whether an operation gave an app the configuration in its unit.
func isOfOperation(unit, operation string) bool {
	return strings.Contains(unit, "\n"+logMark+"="+operation+"\n")
}

// unitPath returns where Quadlet looks for the unit of an app.
func unitPath(appID string) (string, error) {
	directory, err := unitDirectory()
	if err != nil {
		return "", err
	}
	return filepath.Join(directory, containerName(appID)+".container"), nil
}

func unitDirectory() (string, error) {
	config, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(config, "containers", "systemd"), nil
}

// writeUnit replaces the unit of an app as a whole, with the settings and the service
// that it needs, and makes systemd read them. A container that runs goes on as it is.
//
// It refuses a unit without a container, with which the app would be gone the next time
// that it stops. Whatever led to one, the unit that the app has is better.
func writeUnit(ctx context.Context, appID string, content []byte) error {
	if !strings.Contains("\n"+string(content), "\n[Container]\n") {
		return answerError{errors.New("the unit that Nori would write has no container, so the app keeps the one that it has")}
	}
	config, err := os.UserConfigDir()
	if err != nil {
		return err
	}
	if err := replace(filepath.Join(config, "systemd", "user", sharedNetworkUnit), []byte(sharedNetwork)); err != nil {
		return err
	}
	path, err := unitPath(appID)
	if err != nil {
		return err
	}
	settings := filepath.Join(filepath.Dir(filepath.Dir(path)), firewallFile)
	if err := replace(settings, []byte(firewallSettings)); err != nil {
		return err
	}
	if err := keepWritten(appID, string(content)); err != nil {
		return err
	}
	if err := removeUnfinishedUnit(appID); err != nil {
		return err
	}
	if err := replace(path, content); err != nil {
		return err
	}
	_, err = systemd.Control(ctx, "daemon-reload")
	return err
}

// replace writes a file as a whole.
func replace(path string, content []byte) error {
	file, err := private.Create(path)
	if err != nil {
		return err
	}
	return file.Replace(content)
}

// dropAdditions removes the files that change how systemd runs an app and that Nori did
// not write, which are the ones that make drift besides its unit. systemd has to read
// the units after that.
func dropAdditions(ctx context.Context, appID string) error {
	path, err := unitPath(appID)
	if err != nil {
		return err
	}
	if err := os.RemoveAll(path + ".d"); err != nil {
		return err
	}
	_, err = systemd.Control(ctx, "revert", service(appID)) // it does nothing if there are none
	return err
}

// removeUnit undoes writeUnit, whether it worked or not, and what someone else added to
// the unit. The container has to be stopped already. The settings and the service stay,
// because the other apps need them.
func removeUnit(ctx context.Context, appID string) error {
	path, err := unitPath(appID)
	if err != nil {
		return err
	}
	said := filepath.Join(systemd.RuntimeFolder(), errorsFile(appID))
	if err := errors.Join(removeUnfinishedUnit(appID), private.Remove(path), private.Remove(said)); err != nil {
		return err
	}
	if err := dropAdditions(ctx, appID); err != nil {
		return err
	}
	if err := removeFiles(appID); err != nil {
		return err
	}
	_, err = systemd.Control(ctx, "daemon-reload")
	return err
}

// removeUnfinishedUnit removes what is left if something killed the agent while it wrote
// the unit of an app. An app has one operation at a time, so nobody writes it now.
func removeUnfinishedUnit(appID string) error {
	path, err := unitPath(appID)
	if err != nil {
		return err
	}
	return private.RemoveUnfinished(path)
}
