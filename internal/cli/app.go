package cli

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/enzopita/nori/internal/api"
	"github.com/enzopita/nori/internal/app"
	"github.com/enzopita/nori/internal/client"
)

func newAppCommand() *cobra.Command {
	return newGroupCommand("app", "Manage apps", newAppCreateCommand(), newAppListCommand(), newAppShowCommand(), newAppLogsCommand(),
		newAppChangeCommand(), newAppRevisionCommand(), newAppGoBackCommand(), newAppUpdateImageCommand(), newAppStartCommand(), newAppStopCommand(), newAppRestartCommand(),
		newAppRunCommand(), newAppApplyCommand(), newAppRemoveCommand())
}

func newAppCreateCommand() *cobra.Command {
	var machine string
	var job bool
	var options documentFlags
	var following followFlags
	command := &cobra.Command{
		Use:   "create <project>/<app> [-- <command>...]",
		Short: "Create an app from an image, and wait until it is ready",
		Long: `Create an app from an image, and wait until it is ready, which is when its health
check passes. An app without a health check is ready once it ran for 10 seconds in a
row.

What follows -- is the command of the app, with one argument in each word, and
no shell reads it. With nothing after it, the app does not even have the command
of the image.

The name of the app is also the host name that the other apps of the project use
to reach it on the same machine.

With --depends-on, it first waits for other apps of the project on the same machine,
each one for as long as that one has to become ready, and a job that runs for as long as
it takes. It never starts them. If one of them does not get there, the app is not
created.

A port of the app opens only on 127.0.0.1 of its machine, and the answer has the
command that opens it on another computer.

A capability that other apps do not have, or --gain-new-privileges, relaxes a
protection. That needs admin permission over the whole installation, now and each
time that the app changes.

If the app does not become ready within 2 minutes, or within its --ready-timeout, it
stays stopped, and the command exits with 7.

With --job, the app runs once and ends, such as a migration. The command waits until it
ends, however long that takes, and exits with 7 if it ends with an error. Nori never
runs it again by itself.
Ctrl+C stops only the watching: the operation goes on.`,
		Example: "  nori app create blog/web --image nginx:1.29 --port 80\n  nori app create blog/db --image ghcr.io/owner/db:2 --machine web",
		Args:    nameAndCommand,
	}
	options.addTo(command)
	_ = command.MarkFlagRequired("image") //nolint:errcheck // it fails only if there is no such flag
	command.Flags().StringVar(&machine, "machine", "", "name of the machine for the app (not needed if there is only one)")
	command.Flags().BoolVar(&job, "job", false, "run the app once, until it ends, and never again by itself. This cannot change later")
	following.addTo(command)
	return changesWith(command, options.readFiles, func(command *cobra.Command, _ *client.Client, with *client.Change, args []string, files []app.File) (api.Operation, error) {
		project, name, err := splitFullName(args[0])
		if err != nil {
			return api.Operation{}, err
		}
		if command.Flags().Changed("machine") {
			// An empty name would otherwise ask the server to choose.
			if err := api.InvalidField("body.machine", api.MachineName(machine).Check()); err != nil {
				return api.Operation{}, err
			}
		}
		document := app.Document{Job: job}
		if err := options.change(&document, args[1:], files); err != nil {
			return api.Operation{}, err
		}
		warn(command, exposedSecretsWarning(document))
		return with.CreateApp(command.Context(), project, api.NewApp{
			Name: api.AppName(name), Machine: api.MachineName(machine), Document: document,
		})
	}, following.follow)
}

// documentFlags are the options of an app that a person can write in a command. Each
// one that is there changes a document.
type documentFlags struct {
	flags     *pflag.FlagSet
	image     string
	variables []string
	ports     []string
	files     []string
	volumes   []string
	run       optionFlags
	health    healthFlags
	needs     []string
	timeout   string
	stays     bool
}

func (f *documentFlags) addTo(command *cobra.Command) {
	f.flags = command.Flags()
	f.flags.StringVar(&f.image, "image", "", "image of the app, such as nginx:1.29")
	f.flags.StringArrayVarP(&f.variables, "variable", "e", nil, "variable that the app receives, as NAME=value (repeat it for each one)")
	f.flags.StringArrayVarP(&f.ports, "port", "p", nil, "port of the app to open on its machine, such as 80, or 8080:80 to choose the one of the machine (repeat it for each one)")
	f.flags.StringArrayVar(&f.files, "secret-file", nil, "file of the app with the value of a secret, as NAME:/path or NAME:/path:user=999,group=999,mode=0400 (repeat it for each one)")
	f.flags.StringArrayVar(&f.volumes, "volume", nil, "keep a folder of the app in a volume of the project, as in data:/var/lib/data (repeat it for each one)")
	f.run.addTo(command)
	f.health.addTo(command)
	f.flags.StringArrayVar(&f.needs, "depends-on", nil, "other app of the project that has to start before this one, as db, or to be healthy, as db=healthy, or job that has to end well, as migrate=ended-well (repeat it for each one)")
	f.flags.StringVar(&f.timeout, "ready-timeout", "", "how long the app has to become ready, such as 5m (2m without this)")
	f.flags.BoolVar(&f.stays, "stay-after-failure", false, "do not go back by itself after a change that does not become ready")
}

// readFiles reads the config files that the flags name. They are part of what the person
// wants, and the same flags can name other ones later.
func (f *documentFlags) readFiles(*cobra.Command, []string) ([]app.File, error) {
	files, err := readAll("files", f.run.files, readFile)
	return files, api.InvalidDocument(err)
}

// change makes in a document what the flags and the words after -- say, with the config
// files that readFiles read. It fails as the
// API does, with the first thing that is wrong in the document that comes out. The
// server would say the same, but only after it received everything, in JSON, which cannot
// say a text that is not Unicode.
func (f *documentFlags) change(document *app.Document, words []string, configFiles []app.File) error {
	if f.flags.Changed("image") {
		document.Image = f.image
	}
	variables, err := readVariables(f.variables)
	if err != nil {
		return err
	}
	if document.Variables == nil {
		document.Variables = map[string]string{}
	}
	maps.Copy(document.Variables, variables)
	ports, err := readPorts(f.ports)
	if err != nil {
		return err
	}
	document.Ports = withPorts(document.Ports, ports)
	files, err := readSecretFiles(f.files)
	if err != nil {
		return err
	}
	document.SecretFiles = placeSecretFiles(document.SecretFiles, files)
	volumes, err := readVolumes(f.volumes)
	if err != nil {
		return err
	}
	document.Volumes = withVolumes(document.Volumes, volumes)
	dependencies, err := readDependencies(f.needs)
	if err != nil {
		return err
	}
	addDependencies(document, dependencies)
	if f.flags.Changed("ready-timeout") {
		document.ReadyTimeout = f.timeout
	}
	if f.flags.Changed("stay-after-failure") {
		document.StayAfterFailure = f.stays
	}
	if err := f.run.apply(f.flags, document, words, configFiles); err != nil {
		return err
	}
	if err := f.health.apply(f.flags, document); err != nil {
		return err
	}
	return api.InvalidDocument(document.Check())
}

func newAppChangeCommand() *cobra.Command {
	var options documentFlags
	var removed, removedFiles, closed, emptied, unneeded []string
	var removals removalFlags
	var run bool
	var seen seenFlag
	var following followFlags
	command := &cobra.Command{
		Use:   "change <project>/<app> [-- <command>...]",
		Short: "Change an app, and go back if it does not become ready",
		Long: `Change the options of an app that you name, all at once, and wait until the app is
ready. The others stay as they are.

An empty value takes an option out, as in --memory "", and --init=false turns one off.
An option that you can repeat, such as --file or --tmpfs, changes only what has the same
name in the app, and --remove-file, --remove-tmpfs and so on take one out. What follows
-- is the new command of the app. The app has its config files as they were when you
gave them, until you give them again.

If the app has a capability that others do not have, or --gain-new-privileges, each
change needs admin permission over the whole installation. With admin permission over
only its project, take that out in the same change.

The machine downloads the image, and waits for the apps that this one depends on,
before it stops anything. If one of the two fails, the app goes on as it was. If the
app does not become ready, Nori goes back to the revision that it had, and the command
exits with 7. Going back restores the configuration and image using current secret
values. It never restores data. With --stay-after-failure, the app stays at the new
revision, and the machine goes on starting it.

The app keeps each port that it has on its machine. With --port 8080:80, the port 80
of the app moves to the 8080 of the machine. A port that something else has is
refused before anything changes.

A job does not run because of a change, unless there is --run. The command then waits
until the job ends, and nothing goes back if the job fails.

If someone else changes the app at the same time, nothing changes, and the command
exits with 8.
Ctrl+C stops only the watching: the operation goes on.`,
		Example: "  nori app change blog/web --image nginx:1.30 --variable LEVEL=debug",
		Args:    nameAndCommand,
	}
	options.addTo(command)
	command.Flags().StringArrayVar(&removed, "remove-variable", nil, "name of a variable that the app does not receive anymore (repeat it for each one)")
	command.Flags().BoolVar(&run, "run", false, "also run the job once with the change")
	command.Flags().StringArrayVar(&closed, "remove-port", nil, "port of the app that does not open on its machine anymore, such as 80 (repeat it for each one)")
	command.Flags().StringArrayVar(&removedFiles, "remove-secret-file", nil, "path of a file with a secret that the app does not have anymore (repeat it for each one)")
	command.Flags().StringArrayVar(&emptied, "remove-volume", nil, "folder of the app that is not in a volume anymore. The volume stays, with its data (repeat it for each one)")
	command.Flags().StringArrayVar(&unneeded, "remove-dependency", nil, "other app that does not have to be ready before this one anymore (repeat it for each one)")
	removals.addTo(command)
	seen.addTo(command)
	following.addTo(command)
	return changesWith(command, options.readFiles, func(command *cobra.Command, c *client.Client, with *client.Change, args []string, files []app.File) (api.Operation, error) {
		project, name, err := splitFullName(args[0])
		if err != nil {
			return api.Operation{}, err
		}
		found, err := c.App(command.Context(), project, name)
		if err != nil {
			return api.Operation{}, err
		}
		if err := seen.check(found.Seen()); err != nil {
			return api.Operation{}, err
		}
		change := api.ChangedApp{SeenApp: found.Seen(), Document: found.Document, Run: run}
		for _, variable := range removed {
			if _, exists := change.Document.Variables[variable]; !exists {
				return api.Operation{}, usageError{fmt.Errorf("the app has no variable %q", variable)}
			}
			delete(change.Document.Variables, variable)
		}
		if err := removeSecretFiles(&change.Document, removedFiles); err != nil {
			return api.Operation{}, err
		}
		if change.Document.Ports, err = withoutPorts(change.Document.Ports, closed); err != nil {
			return api.Operation{}, err
		}
		if change.Document.Volumes, err = withoutVolumes(change.Document.Volumes, emptied); err != nil {
			return api.Operation{}, err
		}
		if err := removeDependencies(&change.Document, unneeded); err != nil {
			return api.Operation{}, err
		}
		if err := removals.apply(&change.Document); err != nil {
			return api.Operation{}, err
		}
		if err := options.change(&change.Document, args[1:], files); err != nil {
			return api.Operation{}, err
		}
		warn(command, exposedSecretsWarning(change.Document))
		return with.ChangeApp(command.Context(), project, name, change)
	}, following.follow)
}

func newAppListCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List the apps of every machine that you can see, with their state",
		Long: `List the apps of every machine that you can see, with their state.

The state comes from each machine at this moment. It is unknown if the machine does
not answer. An app with a health check is healthy or unhealthy, and one without it is
running. The machine does not restart an app because it is unhealthy.

If the agent answers but Podman cannot list containers, Nori shows why beside each
affected state. An app whose current state cannot be checked is unknown.

An app that ended by itself is restarting: the machine starts it again after 1 second,
then after about twice as long each time, up to 1 minute. The number of times that it
failed is forgotten once it ran for 10 minutes in a row.

A job that does not run is finished if it ended well the last time that it ran, and
failed if it did not.

An app with drift is not as Nori recorded it, usually because something other than Nori
changed it on its machine. To see how: nori app show <project>/<app>`,
		Args: cobra.NoArgs,
		RunE: signedIn(func(command *cobra.Command, c *client.Client, _ []string) error {
			list, err := c.Apps(command.Context())
			if err != nil {
				return err
			}
			rows := [][]string{{"NAME", "MACHINE", "STATE", "IMAGE", "PORTS"}}
			for i := range list.Apps {
				a := &list.Apps[i]
				rows = append(rows, []string{fullName(a.Project, a.Name), string(a.Machine), stateText(a) + reasonText(a), a.Document.Image, shownPorts(a.Ports)})
			}
			return answer(command, list, table(rows))
		}),
	}
}

func newAppShowCommand() *cobra.Command {
	return &cobra.Command{
		Use:     "show <project>/<app>",
		Short:   "Show an app, with its state and the exact version of its image",
		Example: "  nori app show blog/web",
		Args:    cobra.ExactArgs(1),
		RunE: signedIn(func(command *cobra.Command, c *client.Client, args []string) error {
			project, name, err := splitFullName(args[0])
			if err != nil {
				return err
			}
			found, err := c.App(command.Context(), project, name)
			if err != nil {
				return err
			}
			revision := "-"
			if found.Revision != nil {
				revision = fmt.Sprint(found.Revision.Number)
				switch {
				case !found.Revision.Tried:
					revision += " (not tried yet)"
				case !found.Revision.Ready:
					revision += " (not ready)"
				}
			}
			text := fmt.Sprintf("Name:     %s\nID:       %s\nMachine:  %s\nState:    %s\nImage:    %s\nVersion:  %s\nRevision: %s\n",
				fullName(found.Project, found.Name), found.ID, found.Machine, stateText(&found)+reasonText(&found), found.Document.Image, cmp.Or(found.Image, "-"), revision)
			text += shownRun(&found) + shownDrift(found.Drift, fullName(found.Project, found.Name)) + shownOutdated(found.Outdated, fullName(found.Project, found.Name))
			return answer(command, found, text+portLines(found)+shownOptions(found.Document)+shownReadiness(found.Document)+
				shownDependencies(found.Document.Dependencies)+shownVariables(found.Document.Variables)+shownSecretFiles(found.Document.SecretFiles))
		}),
	}
}

// shownRun is how a person reads how a job ended the last time that it ran, and where to
// see what it wrote.
func shownRun(a *api.App) string {
	run := a.LastRun
	if run == nil {
		return ""
	}
	ended := ""
	if run.EndedAt != nil {
		ended = " at " + run.EndedAt.UTC().Format(time.RFC3339)
	}
	return fmt.Sprintf("Last run: %s%s\nLog:      %s\n", run.Result, ended, logOfOperation(fullName(a.Project, a.Name), run.Operation))
}

func newAppUpdateImageCommand() *cobra.Command {
	var seen seenFlag
	command := newAppActionCommand("update-image", "Give an app the newest version of its image", `Ask the registry which version the name of the image has now, such as nginx:1.29, and
give it to the app if the app has another one. Everything else stays as it is.

An app keeps the exact version of its image until you use this command, or name
another image with nori app change. If there is no newer one, nothing changes, and the
command says so.

If the app has a capability that others do not have, or --gain-new-privileges, this
needs admin permission over the whole installation, as any new revision of it does.

If the app does not become ready, it ends as nori app change does. If someone else
changes the app at the same time, nothing changes, and the command exits with 8.
Ctrl+C stops only the watching: the operation goes on.`,
		func(command *cobra.Command, c *client.Client, with *client.Change, project, name string) (api.Operation, error) {
			found, err := c.App(command.Context(), project, name)
			if err != nil {
				return api.Operation{}, err
			}
			if err := seen.check(found.Seen()); err != nil {
				return api.Operation{}, err
			}
			warn(command, exposedSecretsWarning(found.Document))
			return with.UpdateImage(command.Context(), project, name, found.Seen())
		})
	seen.addTo(command)
	return command
}

func newAppStartCommand() *cobra.Command {
	return newAppActionCommand("start", "Start an app, and wait until it is ready", `Start an app, and wait until it is ready, which is when its health check passes. An
app without a health check is ready once it ran for 10 seconds in a row. From then on,
the app also starts with its machine.

An app that is running goes on as it is. One that is waiting for its next attempt
after it failed starts at once.

If the app depends on others, it first waits for them, and never starts them. If one
of them does not get there, the app stays as it was.

An app has 2 minutes to become ready, unless it has a --ready-timeout of its own. If
it does not, the command exits with 7, and the machine goes on starting it. To end
that, stop the app.
Ctrl+C stops only the watching: the operation goes on.`, plainly((*client.Change).StartApp))
}

func newAppStopCommand() *cobra.Command {
	return newAppActionCommand("stop", "Stop an app until someone starts it", `Stop an app until someone starts it. It stays stopped when its machine starts again.
Its configuration and its revision stay as they are.

A job stops also while an operation runs it. If that operation did nothing else, it is
cancelled. Otherwise it ends as if the job had ended with an error.

Ctrl+C stops only the watching: the operation goes on.`, plainly((*client.Change).StopApp))
}

func newAppRestartCommand() *cobra.Command {
	return newAppActionCommand("restart", "Stop an app and start it again, and wait until it is ready", `Stop an app and start it again, and wait until it is ready. An app that was stopped
starts. It goes on running while it waits for the apps that it depends on. It ends as
nori app start does.

Ctrl+C stops only the watching: the operation goes on.`, plainly((*client.Change).RestartApp))
}

func newAppApplyCommand() *cobra.Command {
	return newAppActionCommand("apply", "Make an app as Nori recorded it again, and wait until it is ready", `Make an app as Nori recorded it again, and wait until it is ready. The app gets its
current revision again with a new container, and loses what is different on its machine,
which nori app show says. Its data stays.

An app that should be stopped stays stopped. Any other one ends as with nori app start.
Ctrl+C stops only the watching: the operation goes on.`, plainly((*client.Change).ApplyApp))
}

func newAppRunCommand() *cobra.Command {
	return newAppActionCommand("run", "Run a job once more, and wait until it ends", `Run a job once more, as it is, and wait until it ends, however long that takes. A job is
an app that was created with --job.

If the job depends on other apps, it first waits for them, and never starts them. If
the job ends with an error, the command exits with 7. Nori never runs a job by itself.
Ctrl+C stops only the watching: the job goes on.`, plainly((*client.Change).RunApp))
}

func newAppRemoveCommand() *cobra.Command {
	var yes bool
	var seen seenFlag
	var following followFlags
	command := &cobra.Command{
		Use:   "remove <project>/<app>",
		Short: "Remove an app from its machine",
		Long: `Remove an app from its machine: its container, and what Nori created for it. Its
volumes stay with their data, and nori volume delete deletes them. An image that Nori
downloaded goes too, unless something else on the machine has it. Other containers stay
unless you gave one the exact name reserved for this app. Another app can then have the
name. An app that others depend on cannot be removed.

It shows the app and asks first. If someone changes the app meanwhile, or another app
gets the name, it removes nothing, and asks again. With --if-revision, removal stops
on a mismatch without asking again.
Ctrl+C stops only the watching: the operation goes on.`,
		Example: "  nori app remove blog/web",
		Args:    cobra.ExactArgs(1),
	}
	command.Flags().BoolVar(&yes, "yes", false, "remove the app without asking")
	seen.addTo(command)
	following.addTo(command)
	return changes(command, func(command *cobra.Command, c *client.Client, with *client.Change, args []string) (api.Operation, error) {
		project, name, err := splitFullName(args[0])
		if err != nil {
			return api.Operation{}, err
		}
		return removeApp(command, c, with, project, name, seen, yes)
	}, following.follow)
}

// removeApp shows an app, and starts the operation that removes it if the person says
// so.
func removeApp(command *cobra.Command, c *client.Client, with *client.Change, project, name string, seen seenFlag, yes bool) (api.Operation, error) {
	for {
		found, err := c.App(command.Context(), project, name)
		if err != nil {
			return api.Operation{}, err
		}
		if err := seen.check(found.Seen()); err != nil {
			return api.Operation{}, err
		}
		if !yes {
			removes, err := confirm(command, fmt.Sprintf("This removes the app %s from %s, with its container:\n  ID:    %s\n  Image: %s\n  State: %s\nRemove it?",
				fullName(found.Project, found.Name), found.Machine, found.ID, found.Document.Image, stateText(&found)))
			if err != nil {
				return api.Operation{}, err
			}
			if !removes {
				return api.Operation{}, errNotConfirmed
			}
		}
		started, err := with.RemoveApp(command.Context(), project, name, found.Seen())
		refused, ok := errors.AsType[*api.Error](err)
		if !ok || refused.Code != "revision-changed" || yes || seen.isGiven() {
			return started, err
		}
		happened := "someone changed the app"
		if refused.Current != nil && string(refused.Current.ID) != found.ID {
			happened = "another app got the name"
		}
		fmt.Fprintf(command.ErrOrStderr(), "Nothing was removed: meanwhile, %s.\n", happened) //nolint:errcheck // the question that follows fails too
	}
}

// newAppActionCommand returns a command that starts an operation on an app that
// exists, and that needs nothing but its name.
func newAppActionCommand(action, short, long string,
	start func(command *cobra.Command, c *client.Client, with *client.Change, project, name string) (api.Operation, error),
) *cobra.Command {
	var following followFlags
	command := &cobra.Command{
		Use:     action + " <project>/<app>",
		Short:   short,
		Long:    long,
		Example: "  nori app " + action + " blog/web",
		Args:    cobra.ExactArgs(1),
	}
	following.addTo(command)
	return changes(command, func(command *cobra.Command, c *client.Client, with *client.Change, args []string) (api.Operation, error) {
		project, name, err := splitFullName(args[0])
		if err != nil {
			return api.Operation{}, err
		}
		return start(command, c, with, project, name)
	}, func(command *cobra.Command, c *client.Client, args []string, o api.Operation) error {
		if action == "stop" && app.Action(o.Action) != app.Stop {
			return following.followStoppedJob(command, c, o)
		}
		return following.follow(command, c, args, o)
	})
}

// plainly starts an operation that needs to know nothing of the app but its name.
func plainly(start func(with *client.Change, ctx context.Context, project, name string) (api.Operation, error),
) func(*cobra.Command, *client.Client, *client.Change, string, string) (api.Operation, error) {
	return func(command *cobra.Command, _ *client.Client, with *client.Change, project, name string) (api.Operation, error) {
		return start(with, command.Context(), project, name)
	}
}

// stateText says what happens to an app, and how often it failed. An app that runs
// for a while and then ends, again and again, must not look as if it works.
func stateText(a *api.App) string {
	text := string(a.State)
	switch a.Failures {
	case 0:
	case 1:
		text += " (failed once)"
	default:
		text += fmt.Sprintf(" (failed %d times)", a.Failures)
	}
	if len(a.Drift) > 0 {
		text += ", with drift"
	}
	if len(a.Outdated) > 0 {
		text += ", outdated"
	}
	return text
}

// reasonText says why the machine cannot tell or change how an app is, and what to do. It
// is empty if the machine can.
func reasonText(a *api.App) string {
	switch app.StateReason(a.Reason) {
	case "":
		return ""
	case app.PodmanDamaged:
		return " — Podman reports database damage. See “If Podman reports database damage” in the Nori guide."
	default:
		return fmt.Sprintf(" — Podman could not list containers. Run nori doctor on %s as nori.", a.Machine)
	}
}

// shownDrift says how an app is not as Nori recorded it, and what a person can do. It is
// empty if the app is as Nori recorded it.
func shownDrift(drift []api.Drift, name string) string {
	if len(drift) == 0 {
		return ""
	}
	var text strings.Builder
	text.WriteString("Drift:    this app is not as Nori recorded it\n")
	for _, d := range drift {
		fmt.Fprintf(&text, "  - %s\n", app.Drift(d))
	}
	fmt.Fprintf(&text, "  To make it as Nori recorded it again, which loses those changes: nori app apply %s\n", name)
	return text.String()
}

// exposedSecretsWarning is empty unless a document puts secrets where every user of the
// machine can see them. The names come from the document, so they are only letters,
// digits and _.
func exposedSecretsWarning(document app.Document) string {
	exposed := document.ExposedSecrets()
	if len(exposed) == 0 {
		return ""
	}
	return "every user of the machine can see the value of these secrets, because the entrypoint, the command or the health check has them: " + strings.Join(exposed, ", ")
}

// readVariables reads the variables of a command, each one as NAME=value. A mistake
// names a variable only if it has a name, because the text can be a password.
func readVariables(texts []string) (map[string]string, error) {
	variables := make(map[string]string, len(texts))
	for _, text := range texts {
		name, value, found := strings.Cut(text, "=")
		if !found {
			return nil, usageError{errors.New("a variable needs its name and its value, as in --variable NAME=value")}
		}
		if _, repeated := variables[name]; repeated {
			return nil, usageError{fmt.Errorf("the variable %q is there twice, and an app can have only one with each name", name)}
		}
		variables[name] = value
	}
	return variables, nil
}

// shownText is a text of an app in one line. If the line cannot show it exactly, it is
// between quotes, as in Go.
func shownText(text string) string {
	if quoted := strconv.Quote(text); quoted != `"`+text+`"` || strings.TrimSpace(text) != text {
		return quoted
	}
	return text
}

// shownVariables is how a person reads the variables of an app, one in each line.
func shownVariables(variables map[string]string) string {
	if len(variables) == 0 {
		return ""
	}
	var text strings.Builder
	text.WriteString("Variables:\n")
	for _, name := range slices.Sorted(maps.Keys(variables)) {
		fmt.Fprintf(&text, "  %s=%s\n", name, shownText(variables[name]))
	}
	return text.String()
}

// splitFullName splits the name of an app, such as blog/web, into the one of its
// project and its own.
func splitFullName(text string) (project, name string, err error) {
	return splitName(text, "the name of an app needs the one of its project before it, as in blog/web")
}

// splitName splits the full name of something that belongs to a project. If it is
// not one, the error is the hint.
func splitName(text, hint string) (project, name string, err error) {
	project, name, found := strings.Cut(text, "/")
	if !found || strings.Contains(name, "/") {
		return "", "", usageError{errors.New(hint)}
	}
	return project, name, nil
}

func fullName(project api.ProjectName, name api.AppName) string {
	return app.FullName(string(project), string(name))
}
