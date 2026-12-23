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
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/enzopita/nori/internal/api"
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

func newImportCommand() *cobra.Command {
	var chosen api.ImportCorrection
	var project, machine string
	var folders []string
	command := &cobra.Command{
		Use:   "import [<Compose file>]",
		Short: "Show the project that a Compose file would create",
		Long: `Show the project that a Compose file would create: its apps and jobs, what Nori
decided, what is different from Docker, and everything that stops it, at once.
It creates nothing.

Without a path, it takes the Compose file of this folder. It sends the server that
file, the .env beside it and the files that it names, only from inside its folder,
with at most 4 MiB. It uses no variable of your shell.

The plan never shows a value that comes from the .env, or that looks like a secret.
To change something, run the command again with the option that the plan names.

In a terminal, it asks for the values that are missing. A tool gives them in the
.env. If something stops the import, the command exits with 1.`,
		Example: "  nori import\n  nori import ~/umami/docker-compose.yml --project umami --without traefik\n  nori import --folder conf=files --not-secret KEYBOARD",
		Args:    cobra.MaximumNArgs(1),
		RunE: signedIn(func(command *cobra.Command, c *client.Client, args []string) error {
			if err := checkImportFlags(command, project, machine); err != nil {
				return err
			}
			chosen.Project = api.ProjectName(project)
			for _, folder := range folders {
				choice, err := folderChoice(folder)
				if err != nil {
					return err
				}
				chosen.Folders = append(chosen.Folders, choice)
			}
			name := ""
			if len(args) == 1 {
				name = args[0]
			}
			source, folder, err := readComposeFile(name)
			if err != nil {
				return err
			}
			source.Machine, source.Choices = api.MachineName(machine), chosen
			plan, err := planImport(command, c, source, folder)
			if err != nil {
				return err
			}
			if err := answer(command, plan, shownPlan(plan)); err != nil {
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
		}),
	}
	flags := command.Flags()
	flags.StringVar(&project, "project", "", "name for the project, instead of the one of the file or of its folder")
	flags.StringVar(&machine, "machine", "", "name of the machine for the project (not needed if there is only one)")
	flags.StringSliceVar(&chosen.Without, "without", nil, "name of a service to leave out")
	flags.StringSliceVar(&chosen.Secrets, "secret", nil, "name of a variable that is a secret, although it does not look like one")
	flags.StringSliceVar(&chosen.NotSecrets, "not-secret", nil, "name of a variable that is not a secret, although it looks like one")
	flags.StringSliceVar(&chosen.Jobs, "job", nil, "name of a service that runs once")
	flags.StringSliceVar(&chosen.NotJobs, "not-job", nil, "name of a service that does not run only once")
	flags.StringArrayVar(&folders, "folder", nil, "what a folder with something in it becomes: <path>=files or <path>=volume")
	return command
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

// planImport asks the server for the plan. In a terminal, it asks the person for the
// values that are missing, and then for the plan again, from the start.
func planImport(command *cobra.Command, c *client.Client, source api.ImportSource, folder string) (api.ImportPlan, error) {
	for {
		beside, err := besideOf(source, folder)
		if err != nil {
			return api.ImportPlan{}, err
		}
		source.Beside = beside
		plan, err := c.PlanImport(command.Context(), source)
		if err != nil {
			return api.ImportPlan{}, err
		}
		terminal, ok := command.InOrStdin().(*os.File)
		canAsk := ok && term.IsTerminal(int(terminal.Fd())) && !answersInJSON(command)
		// Whoever has to change the file first would type the values for nothing.
		if len(plan.Missing) == 0 || len(plan.Stops) != 0 || !canAsk {
			return plan, nil
		}
		for _, missing := range plan.Missing {
			value, err := askValue(command, terminal, missing)
			if err != nil {
				return api.ImportPlan{}, err
			}
			source.Values = withValue(source.Values, value)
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

// typedLimit is about how many characters a terminal takes in a line. It drops the ones
// after them without a word.
const typedLimit = 4095

// askValue asks the person at a terminal for the value of a variable.
func askValue(command *cobra.Command, terminal *os.File, missing api.MissingValue) (api.GivenValue, error) {
	given := api.GivenValue{Name: missing.Name}
	question := printable(missing.Name)
	if len(missing.Services) != 0 {
		question += " (" + printable(strings.Join(missing.Services, ", ")) + ")"
	}
	var err error
	if missing.Secret {
		var typed []byte
		typed, err = readHiddenLine(command, terminal, question+", hidden, or Enter for a new password: ")
		given.Value = string(typed)
	} else {
		given.Value, err = readLine(command, terminal, question+": ")
	}
	switch {
	case errors.Is(err, io.EOF):
		return api.GivenValue{}, errGaveUp
	case err != nil:
		return api.GivenValue{}, err
	case utf8.RuneCountInString(given.Value) >= typedLimit:
		return api.GivenValue{}, fmt.Errorf("the value of %s is too long to type: put it in the .env beside the Compose file", printable(missing.Name))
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
	text.WriteString("\nNothing was created.\n")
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
		lines = append(lines, m.Volume+" in "+m.Folder+readOnlyText(m.ReadOnly))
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
		line := fmt.Sprintf("127.0.0.1:%s to %s of the app", number(at+".machine", strconv.Itoa(p.Machine)), number(at+".app", strconv.Itoa(p.App)))
		if p.Protocol != "tcp" {
			line += ", " + p.Protocol
		}
		lines = append(lines, line)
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
	for _, t := range app.Tmpfs {
		lines = append(lines, strings.TrimSuffix(t.Folder+" "+strings.Join(t.Options, ","), " "))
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

func readOnlyText(isReadOnly bool) string {
	if isReadOnly {
		return ", read-only"
	}
	return ""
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
	if hidden["health_check.retries"] != "" || h.Retries != 0 {
		parts = append(parts, cmp.Or(hidden["health_check.retries"], strconv.FormatUint(h.Retries, 10))+" times")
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
	units := []string{"bytes", "KiB", "MiB", "GiB", "TiB"}
	unit := 0
	for value%1024 == 0 && unit < len(units)-1 {
		value, unit = value/1024, unit+1
	}
	return fmt.Sprintf("%d %s", value, units[unit])
}
