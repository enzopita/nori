package cli

import (
	"cmp"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"math/big"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/enzopita/nori/internal/api"
	"github.com/enzopita/nori/internal/app"
	"github.com/enzopita/nori/internal/client"
	"github.com/enzopita/nori/internal/compose"
)

var (
	// errImportStopped means that the plan has something that stops the import.
	errImportStopped = errors.New("the Compose file cannot be imported as it is: the plan says why")
	// errMissingValues means that variables have no value, and nobody can be asked.
	errMissingValues = errors.New("these variables have no value")
	errGaveUp        = errors.New("nothing was imported, because a value is missing")
)

// importFlags are what a person chooses in nori import.
type importFlags struct {
	chosen           api.ImportCorrection
	project, machine string
	folders          []string
	ports            []string
	registries       []string
	plan             string
	yes              bool
}

func newImportCommand() *cobra.Command {
	var flags importFlags
	var following followFlags
	command := &cobra.Command{
		Use:   "import [<Compose file>]",
		Short: "Create a project from a Compose file",
		Long: `Create a project from a Compose file, with all of its apps and jobs on one machine.

It first shows the plan: what it would create, what Nori decided, what is different
from Docker, and everything that stops the import, at once. In a terminal it then
asks. Elsewhere it creates nothing without --yes or --plan. An import creates exactly
what its plan showed: if a file, a value or the machine changed since, it exits with 8.

Without a path, it takes the Compose file of this folder. It sends the server that
file, the .env beside it and the files that it names, only from inside its folder,
with at most 4 MiB. It uses no variable of your shell.

The plan never shows a value that comes from the .env, or that looks like a secret.
To change a choice Nori made, run the command again with the option the plan names.
Nori makes the whole plan again. Check "Before you import" for details that depend
on the files you supplied. In a terminal, it asks for the values that are missing. A
tool gives them in the .env.

The machine downloads every image first, and if one fails, nothing is created. For
private images, --registry names a registry and your user there, and nori asks for
the password, or reads it from standard input. The project keeps that credential.
Then each app starts after the ones that it depends on. If one does not become
ready, the others stay, and the ones that need it are created without being started.`,
		Example: "  nori import\n  nori import ~/umami/docker-compose.yml --project umami --without traefik\n" +
			"  nori import --folder conf=files --not-secret KEYBOARD --port web=8080:80\n  nori import --yes --registry ghcr.io=octocat < token.txt",
		Args: cobra.MaximumNArgs(1),
	}
	of := command.Flags()
	of.StringVar(&flags.project, "project", "", "name for the project, instead of the one of the file or of its folder")
	of.StringVar(&flags.machine, "machine", "", "name of the machine for the project (not needed if there is only one)")
	of.StringSliceVar(&flags.chosen.Without, "without", nil, "name of a service to leave out")
	of.StringSliceVar(&flags.chosen.Secrets, "secret", nil, "name of a variable that is a secret, although it does not look like one")
	of.StringSliceVar(&flags.chosen.NotSecrets, "not-secret", nil, "name of a variable that is not a secret, although it looks like one")
	of.StringSliceVar(&flags.chosen.Jobs, "job", nil, "name of a service that runs once")
	of.StringSliceVar(&flags.chosen.NotJobs, "not-job", nil, "name of a service that does not run only once")
	of.StringArrayVar(&flags.folders, "folder", nil, "what a folder with something in it becomes: <path>=files or <path>=volume")
	of.StringArrayVar(&flags.ports, "port", nil, "Choose a machine port for a service, as in --port web=8080:80. Repeat the option for each port. The container port must already appear in the service's ports.")
	of.StringArrayVar(&flags.registries, "registry", nil, "registry with private images, and your user there: <registry>=<user>")
	of.BoolVar(&flags.yes, "yes", false, "create the project without asking")
	of.StringVar(&flags.plan, "plan", "", "mark of a plan that was shown: create the project without asking, only if it is still that plan")
	command.MarkFlagsMutuallyExclusive("yes", "plan")
	following.addTo(command)
	return changesWith(command, flags.read, flags.run, func(command *cobra.Command, c *client.Client, args []string, o imported) error {
		if o.onlyPlan {
			return nil
		}
		return following.follow(command, c, args, o.Operation)
	})
}

// imported is what the command did: it started an operation, or it only showed the plan.
type imported struct {
	api.Operation
	onlyPlan bool
}

// read returns what a person wants to import, with the files and the password of each
// registry. It checks the rest before it asks for a password.
func (f *importFlags) read(command *cobra.Command, args []string) (api.ImportSource, error) {
	if err := checkImportFlags(command, f.project, f.machine); err != nil {
		return api.ImportSource{}, err
	}
	f.chosen.Project = api.ProjectName(f.project)
	for _, folder := range f.folders {
		choice, err := folderChoice(folder)
		if err != nil {
			return api.ImportSource{}, err
		}
		f.chosen.Folders = append(f.chosen.Folders, choice)
	}
	for _, port := range f.ports {
		choice, err := portChoice(port)
		if err != nil {
			return api.ImportSource{}, err
		}
		f.chosen.Ports = append(f.chosen.Ports, choice)
	}
	credentials, err := f.credentials(command)
	if err != nil {
		return api.ImportSource{}, err
	}
	source, err := collectSource(args, api.ImportSource{Machine: api.MachineName(f.machine), Choices: f.chosen, Registries: credentials})
	if err != nil {
		return api.ImportSource{}, err
	}
	for i := range credentials {
		credentials[i].Password, err = readRegistryPassword(command, string(credentials[i].User), credentials[i].Registry)
		if err != nil {
			return api.ImportSource{}, err
		}
	}
	return source, nil
}

// credentials returns the ones that a person named, without their passwords.
func (f *importFlags) credentials(command *cobra.Command) ([]api.NewRegistryCredential, error) {
	credentials := make([]api.NewRegistryCredential, 0, len(f.registries))
	for _, text := range f.registries {
		registry, user, _ := strings.Cut(text, "=")
		credential := api.NewRegistryCredential{Registry: api.RegistryName(registry), User: api.RegistryUser(user)}
		if credential.Registry.Check() != nil || credential.User.Check() != nil {
			return nil, usageError{errors.New("--registry needs a registry and your user there, as in ghcr.io=octocat")}
		}
		if slices.ContainsFunc(credentials, func(other api.NewRegistryCredential) bool { return other.Registry == credential.Registry }) {
			return nil, usageError{fmt.Errorf("--registry names %s twice, and a project has only one credential for each registry", registry)}
		}
		credentials = append(credentials, credential)
	}
	if _, canAsk := terminalOf(command); len(credentials) > 1 && !canAsk {
		return nil, usageError{errors.New("standard input has only one password, so run the command in a terminal to give the credentials of several registries")}
	}
	return credentials, nil
}

// terminalOf returns the terminal of the command, if a person can answer there.
func terminalOf(command *cobra.Command) (*os.File, bool) {
	file, ok := command.InOrStdin().(*os.File)
	return file, ok && term.IsTerminal(int(file.Fd()))
}

// run shows the plan, and starts the import of exactly that plan if the person says so.
func (f *importFlags) run(command *cobra.Command, c *client.Client, with *client.Change, args []string, source api.ImportSource) (imported, error) {
	if f.plan != "" {
		return startImport(command, with, args, source, f.plan)
	}
	_, canAsk := terminalOf(command)
	asks := canAsk && !f.yes && !answersInJSON(command)
	for {
		plan, complete, err := planImport(command, c, args, source)
		if err != nil {
			return imported{}, err
		}
		source = complete
		if !plan.Importable || !asks && !f.yes {
			if err := showOnlyPlan(command, plan); err != nil {
				return imported{}, err
			}
			return imported{onlyPlan: true}, nil
		}
		if f.yes {
			report(command, shownPlan(plan))
			return startImport(command, with, args, source, plan.Mark)
		}
		confirmed, err := confirm(command, shownPlan(plan)+"\nCreate this project?")
		if err != nil {
			return imported{}, err
		}
		if !confirmed {
			return imported{}, errNotConfirmed
		}
		// The person can have taken long to answer, so the files count as they are now.
		if source, err = collectSource(args, source); err != nil {
			return imported{}, err
		}
		started, err := startImport(command, with, args, source, plan.Mark)
		if refused, ok := errors.AsType[*api.Error](err); !ok || refused.Code != "plan-changed" {
			return started, err
		}
		fmt.Fprintln(command.ErrOrStderr(), "Nothing was created: something changed since that plan. This is the new one.") //nolint:errcheck // the question that follows fails too
	}
}

// startImport starts the import of a source. The request key becomes the one of that
// source, because the files can be others than the command began with. Whoever repeats the
// command with them finds what it did, also before typing the values again.
func startImport(command *cobra.Command, with *client.Change, args []string, source api.ImportSource, plan string) (imported, error) {
	repeated := source
	if len(source.Values) != 0 {
		repeated.Values = nil
		var err error
		// The values can be in the paths of the other files.
		if repeated, err = collectSource(args, repeated); err != nil {
			return imported{}, err
		}
	}
	intent, err := intentOf(command, args, repeated)
	if err != nil {
		return imported{}, err
	}
	started, err := with.For(intent).Import(command.Context(), api.NewImport{ImportSource: source, Plan: plan})
	if err != nil {
		return imported{}, err
	}
	return imported{Operation: started}, nil
}

// collectSource returns a source with the files as they are now.
func collectSource(args []string, source api.ImportSource) (api.ImportSource, error) {
	name := ""
	if len(args) == 1 {
		name = args[0]
	}
	read, folder, err := readComposeFile(name)
	if err != nil {
		return api.ImportSource{}, err
	}
	source.File, source.Folder, source.Override = read.File, read.Folder, read.Override
	if source.Beside, err = besideOf(source, folder); err != nil {
		return api.ImportSource{}, err
	}
	return source, nil
}

// showOnlyPlan answers with a plan that nothing is created from, and returns why that is
// not possible, if it is not.
func showOnlyPlan(command *cobra.Command, plan api.ImportPlan) error {
	text := shownPlan(plan) + "\nNothing was created.\n"
	if plan.Importable {
		text += "To create this project, repeat the command with --plan " + plan.Mark + "\n"
	}
	if err := answer(command, plan, text); err != nil {
		return err
	}
	switch {
	case len(plan.Stops) != 0:
		return errImportStopped
	case len(plan.Missing) != 0:
		return missingValues(plan.Missing)
	default:
		return nil
	}
}

// checkImportFlags refuses a name that is empty, or that the API would refuse.
func checkImportFlags(command *cobra.Command, project, machine string) error {
	if command.Flags().Changed("project") {
		if err := api.InvalidField("body.choices.project", api.ProjectName(project).Check()); err != nil {
			return err
		}
	}
	if command.Flags().Changed("machine") {
		return api.InvalidField("body.machine", api.MachineName(machine).Check())
	}
	return nil
}

func folderChoice(text string) (api.FolderChoice, error) {
	at := strings.LastIndex(text, "=")
	if at > 0 {
		use := compose.FolderUse(text[at+1:])
		if use == compose.FolderAsFiles || use == compose.FolderAsVolume {
			return api.FolderChoice{Path: text[:at], Use: api.FolderUse(use)}, nil
		}
	}
	return api.FolderChoice{}, usageError{errors.New("--folder needs a path and what it becomes, as in conf=files or conf=volume")}
}

var errPortChoice = usageError{fmt.Errorf(
	"--port needs a service and two ports, as in web=8080:80. The machine port must be %d to %d and the container port 1 to %[2]d", app.FirstPort, app.LastPort)}

func portChoice(text string) (api.PortChoice, error) {
	at := strings.LastIndex(text, "=")
	if at <= 0 {
		return api.PortChoice{}, errPortChoice
	}
	ofMachine, ofContainer, _ := strings.Cut(text[at+1:], ":")
	machine, isPort := portIn(ofMachine)
	if !isPort || machine < app.FirstPort {
		return api.PortChoice{}, errPortChoice
	}
	container, isPort := portIn(ofContainer)
	if !isPort {
		return api.PortChoice{}, errPortChoice
	}
	return api.PortChoice{Service: text[:at], Machine: machine, Container: container}, nil
}

// portIn returns the port that a text is, and reports whether it is one.
func portIn(text string) (int, bool) {
	port, err := strconv.ParseUint(text, 10, 16) // which takes no sign
	return int(port), err == nil && port != 0
}

// planImport asks the server for the plan of a source. In a terminal, it asks the person
// for the values that are missing, and then for the plan again, of the files as they are
// then. It also returns the source with those values.
func planImport(command *cobra.Command, c *client.Client, args []string, source api.ImportSource) (api.ImportPlan, api.ImportSource, error) {
	for {
		plan, err := c.PlanImport(command.Context(), source)
		if err != nil {
			return api.ImportPlan{}, api.ImportSource{}, err
		}
		terminal, canAsk := terminalOf(command)
		// Whoever has to change the file first would type the values for nothing.
		if len(plan.Missing) == 0 || len(plan.Stops) != 0 || !canAsk || answersInJSON(command) {
			return plan, source, nil
		}
		for _, missing := range plan.Missing {
			value, err := askValue(command, terminal, missing)
			if err != nil {
				return api.ImportPlan{}, api.ImportSource{}, err
			}
			source.Values = withValue(source.Values, value)
		}
		// The values can be in the paths of the other files.
		if source, err = collectSource(args, source); err != nil {
			return api.ImportPlan{}, api.ImportSource{}, err
		}
	}
}

// withValue returns the values with a new one, which takes the place of the one that
// the same variable has. An empty value can still be missing for the Compose file.
func withValue(values []api.GivenValue, value api.GivenValue) []api.GivenValue {
	for i := range values {
		if values[i].Name == value.Name {
			values[i] = value
			return values
		}
	}
	return append(values, value)
}

// besideOf collects what the Compose file names in its folder. The module that converts
// the file says what that is, so both sides agree.
func besideOf(sent api.ImportSource, folder string) ([]api.BesideFile, error) {
	source := compose.Source{File: sent.File, Folder: sent.Folder, Values: map[string]compose.Answer{}}
	for _, value := range sent.Values {
		source.Values[value.Name] = compose.Answer{Value: value.Value, Generated: value.Generated}
	}
	uses := map[string]compose.FolderUse{}
	for _, choice := range sent.Choices.Folders {
		uses[path.Clean(choice.Path)] = compose.FolderUse(choice.Use)
	}
	choices := compose.Choices{Project: string(sent.Choices.Project), Without: sent.Choices.Without, Folders: uses}
	// Its values can be in the paths of the other files.
	env, err := collect(folder, len(sent.File), []string{compose.EnvName}, nil)
	if err != nil {
		return nil, err
	}
	source.Found = map[string]compose.Found{compose.EnvName: {Kind: compose.FoundKind(env[0].Kind), Content: env[0].Content}}
	return collect(folder, len(sent.File), compose.Paths(source, choices), uses)
}

// askValue asks the person at a terminal for the value of a variable.
func askValue(command *cobra.Command, terminal *os.File, missing api.MissingValue) (api.GivenValue, error) {
	given := api.GivenValue{Name: missing.Name}
	question := printable(missing.Name)
	if len(missing.Services) != 0 {
		question += " (" + printable(strings.Join(missing.Services, ", ")) + ")"
	}
	var err error
	if missing.Secret {
		given.Value, err = readHiddenLine(command, terminal, question+", hidden, or Enter for a new password: ")
	} else {
		given.Value, err = readLine(command, terminal, question+": ")
	}
	switch {
	case errors.Is(err, io.EOF):
		return api.GivenValue{}, errGaveUp
	case errors.Is(err, errTooLong):
		return api.GivenValue{}, fmt.Errorf("%s: %w: put it in the .env beside the Compose file", printable(missing.Name), err)
	case err != nil:
		return api.GivenValue{}, err
	case !utf8.ValidString(given.Value):
		return api.GivenValue{}, fmt.Errorf("the value of %s is not text in UTF-8", printable(missing.Name))
	case missing.Secret && given.Value == "":
		password, err := newPassword()
		if err != nil {
			return api.GivenValue{}, err
		}
		return api.GivenValue{Name: missing.Name, Value: password, Generated: true}, nil
	default:
		return given, nil
	}
}

// newPassword returns 32 letters and digits, which is about 190 bits.
func newPassword() (string, error) {
	const characters = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
	password := make([]byte, 32)
	for i := range password {
		chosen, err := rand.Int(rand.Reader, big.NewInt(int64(len(characters))))
		if err != nil {
			return "", err
		}
		password[i] = characters[chosen.Int64()]
	}
	return string(password), nil
}

func missingValues(missing []api.MissingValue) error {
	names := make([]string, 0, len(missing))
	for _, one := range missing {
		names = append(names, printable(one.Name))
	}
	return fmt.Errorf("%w: %s. Give them one in the .env beside the Compose file, or run the command in a terminal", errMissingValues, strings.Join(names, ", "))
}

// printable makes a text of a Compose file safe for a terminal, which some characters
// control.
func printable(text string) string {
	if strings.ContainsFunc(text, func(r rune) bool { return !strconv.IsPrint(r) }) {
		return strconv.Quote(text)
	}
	return text
}

// shownPlan is a plan for a person.
func shownPlan(plan api.ImportPlan) string {
	var text strings.Builder
	fmt.Fprintf(&text, "Project: %s\nMachine: %s\n", printable(cmp.Or(plan.Project, "-")), plan.Machine)
	for i := range plan.Apps {
		showApp(&text, &plan.Apps[i])
	}
	if len(plan.Volumes) != 0 {
		text.WriteString("\nVolumes\n")
		for _, volume := range plan.Volumes {
			line := printable(volume.Name) + ", of " + printable(strings.Join(volume.Apps, ", "))
			if volume.Folder != "" {
				line += ", instead of the folder " + printable(volume.Folder)
			}
			fmt.Fprintf(&text, "  %s\n", line)
		}
	}
	if len(plan.Secrets) != 0 {
		text.WriteString("\nSecrets\n")
		for _, secret := range plan.Secrets {
			fmt.Fprintf(&text, "  %s, of %s, %s\n", printable(secret.Name), printable(strings.Join(secret.Apps, ", ")), originText(secret.From))
		}
	}
	if len(plan.Registries) != 0 {
		text.WriteString("\nRegistry credentials\n")
		for _, credential := range plan.Registries {
			fmt.Fprintf(&text, "  %s, with the user %s, of %s\n", credential.Registry, printable(string(credential.User)), printable(strings.Join(credential.Apps, ", ")))
		}
	}
	showFindings(&text, "Nori decided", plan.Choices)
	showFindings(&text, "Different from Docker", plan.Differences)
	showFindings(&text, "Before you import", plan.Warnings)
	showFindings(&text, "This stops the import", plan.Stops)
	if len(plan.Missing) != 0 {
		text.WriteString("\nThese variables have no value\n")
		for _, missing := range plan.Missing {
			fmt.Fprintf(&text, "  %s, of %s\n", printable(missing.Name), printable(cmp.Or(strings.Join(missing.Services, ", "), "the .env")))
		}
	}
	return text.String()
}

func originText(from api.ValueOrigin) string {
	switch compose.Origin(from) {
	case compose.FromComposeFile:
		return "from the Compose file"
	case compose.FromEnvFile:
		return "from the .env or a file of env_file"
	case compose.FromFile:
		return "from a file"
	case compose.FromPerson:
		return "which you typed"
	case compose.FromNori:
		return "a new password"
	default:
		return printable(string(from))
	}
}

// showFindings writes what the plan says, with the options that change it.
func showFindings(text *strings.Builder, title string, findings []api.Finding) {
	if len(findings) == 0 {
		return
	}
	fmt.Fprintf(text, "\n%s\n", title)
	for _, finding := range findings {
		where := strings.TrimSpace(printable(finding.Service) + " " + printable(finding.Option))
		if where != "" {
			where += ": "
		}
		fmt.Fprintf(text, "  %s%s\n", where, printable(finding.Text))
		for _, fix := range finding.Fixes {
			fmt.Fprintf(text, "      %s\n", printable(fix))
		}
	}
}

// showApp writes the options that an app has.
func showApp(text *strings.Builder, app *api.PlannedApp) {
	kind := "App"
	if app.Job {
		kind = "Job"
	}
	fmt.Fprintf(text, "\n%s %s\n", kind, printable(app.Name))
	hidden := map[string]string{}
	for _, option := range app.Hidden {
		hidden[option.Option] = "${" + strings.Join(option.Variables, "}, ${") + "}"
	}
	show := func(name string, values ...string) {
		for i, value := range values {
			if i > 0 {
				name = ""
			} else {
				name += ":"
			}
			fmt.Fprintf(text, "  %-14s %s\n", name, printable(value))
		}
	}
	// number is a value that can be hidden, or not be there.
	number := func(option, value string) string { return cmp.Or(hidden[option], value) }
	whole := func(value int64) string {
		if value == 0 {
			return ""
		}
		return strconv.FormatInt(value, 10)
	}
	showOne := func(name, value string) {
		if value != "" {
			show(name, value)
		}
	}

	showOne("Image", app.Image)
	if app.Entrypoint != nil {
		show("Entrypoint", words(*app.Entrypoint))
	}
	if app.Command != nil {
		show("Command", words(*app.Command))
	}
	var lines []string
	for _, v := range app.Variables {
		lines = append(lines, v.Name+"="+v.Value)
	}
	show("Variables", lines...)
	lines = nil
	for _, m := range app.Volumes {
		lines = append(lines, m.Volume+" in "+m.Folder)
	}
	show("Volumes", lines...)
	lines = nil
	for _, f := range app.Files {
		lines = append(lines, f.Path+", from "+cmp.Or(f.From, "the Compose file"))
	}
	show("Files", lines...)
	lines = nil
	for _, f := range app.SecretFiles {
		lines = append(lines, f.Path+", with the secret "+f.Secret)
	}
	show("Secret files", lines...)
	lines = nil
	for i, p := range app.Ports {
		at := "ports." + strconv.Itoa(i)
		ofMachine, ofApp := number(at+".machine", whole(int64(p.Machine))), number(at+".container", strconv.Itoa(p.Container))
		if ofMachine == "" { // the plan says why
			lines = append(lines, ofApp+" of the app, without a port of the machine")
			continue
		}
		lines = append(lines, fmt.Sprintf("127.0.0.1:%s to %s of the app", ofMachine, ofApp))
	}
	show("Ports", lines...)
	if h := app.HealthCheck; h != nil {
		showOne("Health check", healthText(h, hidden))
	}
	lines = nil
	for _, d := range app.Dependencies {
		lines = append(lines, d.App+", until it is "+strings.ReplaceAll(string(d.Until), "-", " "))
	}
	show("Waits for", lines...)
	showOne("User", app.User)
	showOne("Folder", app.WorkingDirectory)
	showOne("Memory", number("memory", bytesText(app.Memory)))
	if app.CPUs != 0 || hidden["cpus"] != "" {
		show("CPUs", number("cpus", strconv.FormatFloat(app.CPUs, 'f', -1, 64)))
	}
	showOne("Processes", number("processes", whole(app.Processes)))
	showOne("/dev/shm", number("shm_size", bytesText(app.ShmSize)))
	lines = nil
	for i, t := range app.Tmpfs {
		line := t.Folder
		if size := number("tmpfs."+strconv.Itoa(i)+".size", bytesText(t.Size)); size != "" {
			line += ", up to " + size
		}
		if t.Mode != "" {
			line += ", with the mode " + t.Mode
		}
		lines = append(lines, line)
	}
	show("In memory", lines...)
	lines = nil
	for i, u := range app.Ulimits {
		at := "ulimits." + strconv.Itoa(i)
		lines = append(lines, fmt.Sprintf("%s %s, up to %s", u.Name, number(at+".soft", strconv.Itoa(u.Soft)), number(at+".hard", strconv.Itoa(u.Hard))))
	}
	show("Limits", lines...)
	lines = nil
	for _, h := range app.ExtraHosts {
		lines = append(lines, h.Name+" at "+h.Address)
	}
	show("Extra hosts", lines...)
	showOne("Stop signal", app.StopSignal)
	showOne("Time to stop", number("stop_timeout", app.StopTimeout))
	if app.Init {
		show("Init", "yes")
	}
	if app.ReadOnly {
		show("Read-only", "yes")
	}
	showOne("Adds", strings.Join(app.AddCapabilities, ", "))
	showOne("Drops", strings.Join(app.DropCapabilities, ", "))
	if app.GainNewPrivileges {
		show("Privileges", "a program can gain new ones")
	}
}

func healthText(h *api.PlannedHealthCheck, hidden map[string]string) string {
	if h.Disabled {
		return "none, not even the one of the image"
	}
	parts := []string{words(h.Test)}
	for _, time := range []struct{ option, before, value string }{
		{"interval", "every ", h.Interval}, {"timeout", "for at most ", h.Timeout}, {"start_period", "after ", h.StartPeriod},
	} {
		if value := cmp.Or(hidden["health_check."+time.option], time.value); value != "" {
			parts = append(parts, time.before+value)
		}
	}
	if retries := hidden["health_check.retries"]; retries != "" {
		parts = append(parts, retries+" times")
	} else if h.Retries != 0 {
		parts = append(parts, amountOf(h.Retries, "time"))
	}
	return strings.Join(parts, ", ")
}

// words shows a command so that it is clear where each word ends.
func words(all []string) string {
	if len(all) == 0 {
		return "none"
	}
	shown := make([]string, 0, len(all))
	for _, word := range all {
		if word == "" || strings.ContainsAny(word, " \t\"'") {
			word = strconv.Quote(word)
		}
		shown = append(shown, word)
	}
	return strings.Join(shown, " ")
}

// bytesText is a number of bytes in the largest unit that is exact.
func bytesText(value int64) string {
	if value == 0 {
		return ""
	}
	units := []string{"", "KiB", "MiB", "GiB", "TiB"}
	unit := 0
	for value%1024 == 0 && unit < len(units)-1 {
		value, unit = value/1024, unit+1
	}
	if unit == 0 {
		return amountOf(value, "byte")
	}
	return fmt.Sprintf("%d %s", value, units[unit])
}
