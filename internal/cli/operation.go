package cli

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/enzopita/nori/internal/api"
	"github.com/enzopita/nori/internal/app"
	"github.com/enzopita/nori/internal/client"
)

func newOperationCommand() *cobra.Command {
	return newGroupCommand("operation", "Follow what Nori does to apps, volumes, projects and secrets", newOperationShowCommand(), newOperationWatchCommand(), newOperationCancelCommand())
}

func newOperationShowCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "show <id>",
		Short: "Show how an operation goes, or how it ended",
		Args:  cobra.ExactArgs(1),
		RunE: signedIn(func(command *cobra.Command, c *client.Client, args []string) error {
			o, err := c.Operation(command.Context(), args[0])
			if err != nil {
				return err
			}
			ended, result := "-", string(o.Result)
			if o.CancelRequested {
				result += " (someone cancelled it, and the machine did not say yet whether that was in time)"
			}
			if o.StopRequested {
				result += " (someone stopped the job, and the machine did not say yet how it ended)"
			}
			if o.EndedAt != nil {
				ended = o.EndedAt.UTC().Format(time.RFC3339)
			}
			kind := "App:    "
			switch {
			case o.Volume != "":
				kind = "Volume: "
			case o.Secret != "":
				kind = "Secret: "
			case o.App == "":
				kind = "Project:"
			}
			machines, steps := partsText(o)
			more := shownReplaced(o)
			if app.Action(o.Action) == app.Import {
				more = "\n" + tableOfImport(o)
			}
			return answer(command, o, fmt.Sprintf("ID:      %s\nAction:  %s\n%s %s\nMachine: %s\nResult:  %s\nReason:  %s\nSteps:   %s\nBegan:   %s\nEnded:   %s\nLog:     %s\n%s",
				o.ID, o.Action, kind, subject(o), machines, result, cmp.Or(o.Reason, "-"), steps,
				o.CreatedAt.UTC().Format(time.RFC3339), ended, cmp.Or(logCommand(o), "-"), more))
		}),
	}
}

func newOperationWatchCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "watch <id>",
		Short: "Follow an operation until it ends",
		Long: `Follow an operation until it ends. It exits as the command that started the
operation would. Ctrl+C stops only the watching: the operation goes on.

If the machine does not answer, it stops with the exit code 10. The machine
finishes the operation on its own, and the server has the result once it is back.`,
		Args: cobra.ExactArgs(1),
		RunE: signedIn(func(command *cobra.Command, c *client.Client, args []string) error {
			o, err := c.Operation(command.Context(), args[0])
			if err != nil {
				return err
			}
			return watch(command, c, o)
		}),
	}
}

func newOperationCancelCommand() *cobra.Command {
	var following followFlags
	command := &cobra.Command{
		Use:   "cancel <id>",
		Short: "Cancel an operation that did not change its app yet",
		Long: `Cancel an operation that did not change its app yet, and wait until it ends.

An operation can be cancelled while it downloads the image or waits for other apps,
until it begins to replace the container of the app. After that, it goes on, and the
command exits with 8. An operation that only runs a job can be cancelled until the job
ends. It needs the permission that starting the operation needs.

An import can be cancelled at any time. While it downloads the images, nothing stays.
Later, it stops the job that runs and starts nothing else, and what it created stays.

If the machine does not answer, the command stops with the exit code 10. The
machine is told once it is back, and cancels what it did not begin meanwhile.`,
		Args: cobra.ExactArgs(1),
	}
	following.addTo(command)
	return changes(command, func(r changeRun, args []string) (api.Operation, error) {
		return r.change.CancelOperation(r.command.Context(), args[0])
	}, func(command *cobra.Command, c *client.Client, _ []string, o api.Operation) error {
		if following.noWait && o.EndedAt == nil {
			told := "The machine is told to cancel the operation "
			if o.Result == api.OperationUnknown {
				told = "This is recorded, but " + silenceText(o) + ". Once it is back, it is told to cancel the operation "
			}
			return answer(command, o, fmt.Sprintf("%s%s. To follow it: %s\n", told, o.ID, watchCommand(o)))
		}
		o, err := waitForEnd(command, c, o)
		if err != nil {
			return err
		}
		switch o.Result {
		case api.OperationCancelled:
			return answer(command, o, fmt.Sprintf("Cancelled the operation %s, and %s\n", o.ID, failedText(o)))
		case api.OperationUnknown:
			return operationError{api.Code(o.Result), o.ID, fmt.Sprintf("%s. Once it is back, it is told to cancel the operation %s, "+
				"which works unless the operation went on meanwhile. To see how it ends: %s", silenceText(o), o.ID, watchCommand(o))}
		case api.OperationAbandoned:
			return answerWithResult(command, o)
		default:
			return operationError{"too-late-to-cancel", o.ID, fmt.Sprintf("it was too late to cancel the operation %s, and its result is %s", o.ID, o.Result)}
		}
	})
}

// followFlags are what a person can choose about following the operation that a
// command starts.
type followFlags struct{ noWait bool }

func (f *followFlags) addTo(command *cobra.Command) {
	command.Flags().BoolVar(&f.noWait, "no-wait", false, "print the operation and end, without waiting for its result")
}

// follow answers a command that started an operation.
func (f *followFlags) follow(command *cobra.Command, c *client.Client, _ []string, started api.Operation) error {
	if f.noWait {
		return answer(command, started, fmt.Sprintf("The operation %s started. To follow it: %s\n", started.ID, watchCommand(started)))
	}
	return watch(command, c, started)
}

// followStoppedJob answers a command that stopped the job of an operation, which someone
// started before.
func (f *followFlags) followStoppedJob(command *cobra.Command, c *client.Client, o api.Operation) error {
	if f.noWait && o.EndedAt == nil {
		return answer(command, o, fmt.Sprintf("The machine is told to stop the job %s. To follow the operation that runs it: %s\n", subject(o), watchCommand(o)))
	}
	o, err := waitForEnd(command, c, o)
	if err != nil {
		return err
	}
	switch o.Result {
	case api.OperationSucceeded:
		return answer(command, o, fmt.Sprintf("The job %s ended well before its machine could stop it\n", subject(o)))
	case api.OperationUnknown:
		return operationError{api.Code(o.Result), o.ID, fmt.Sprintf("the machine %s does not answer. Once it is back, it is told to stop the job %s. "+
			"To see how its operation ends: %s", o.Machine, subject(o), watchCommand(o))}
	case api.OperationAbandoned:
		return answerWithResult(command, o)
	default:
		return answer(command, o, fmt.Sprintf("Stopped the job %s on %s. The operation %s, which ran it, has the result %s\n", subject(o), o.Machine, o.ID, o.Result))
	}
}

func watchCommand(o api.Operation) string { return "nori operation watch " + o.ID }

// watchInterval is how often a command asks how an operation goes.
const watchInterval = 500 * time.Millisecond

// watch shows the progress of an operation until it ends, and answers the command
// with the result.
func watch(command *cobra.Command, c *client.Client, o api.Operation) error {
	o, err := waitForEnd(command, c, o)
	if err != nil {
		return err
	}
	return answerWithResult(command, o)
}

// answerWithResult answers a command that waited for an operation.
func answerWithResult(command *cobra.Command, o api.Operation) error {
	if o.Result == api.OperationSucceeded {
		return answer(command, o, doneText(o))
	}
	report(command, strings.TrimSuffix(replacedText(o), "\n"))
	return resultError(command, o)
}

// resultError says how an operation ended that did not succeed, or that nobody knows how
// it goes.
func resultError(command *cobra.Command, o api.Operation) error {
	switch o.Result {
	case api.OperationCancelled:
		if app.Action(o.Action) == app.Import {
			return failedImport(command, o)
		}
		return operationError{api.Code(o.Result), o.ID, failedText(o) + ": someone cancelled the operation"}
	case api.OperationUnknown:
		return operationError{api.Code(o.Result), o.ID, fmt.Sprintf("%s, so nobody knows how the operation goes, and it may go on there. "+
			"To follow it once the machine is back: %s", silenceText(o), watchCommand(o))}
	case api.OperationAbandoned:
		return operationError{api.Code(o.Result), o.ID, fmt.Sprintf("nobody will ever know how the operation ended, because %s. %s", o.Reason, afterAbandonedText(o))}
	default:
		if app.Action(o.Action) == app.Import {
			return failedImport(command, o)
		}
		if ranApp(o) || began(o, api.StepGoingBack) { // otherwise, the machine removed them again
			report(command, strings.TrimSuffix(createdVolumesText(o), "\n"))
		}
		text := fmt.Sprintf("%s: %s", failedText(o), o.Reason)
		if log := logCommand(o); log != "" {
			text = strings.TrimSuffix(text, ".") + ". To see what the app wrote: " + log
		}
		return operationError{api.Code(o.Result), o.ID, text}
	}
}

// waitForEnd shows the progress of an operation until it ends, or until nobody can say
// how it goes, and returns it then.
func waitForEnd(command *cobra.Command, c *client.Client, o api.Operation) (api.Operation, error) {
	ctx := command.Context()
	shown := map[string]int{}     // how many steps of the operation and of each part, by ID
	waited := map[string]string{} // why each of them did not go on when that was shown
	for {
		for _, step := range newSteps(shown, o.ID, o.Steps) {
			report(command, stepText(o, step.Step))
		}
		for i := range o.Parts {
			part := &o.Parts[i]
			for _, step := range newSteps(shown, part.ID, part.Steps) {
				report(command, partStepText(o, part, step.Step))
			}
			if o.Reason == "" && part.Result == api.OperationRunning && part.Reason != waited[part.ID] {
				reportWaiting(command, part.Reason)
				waited[part.ID] = part.Reason
			}
		}
		switch o.Result {
		case api.OperationRunning:
			if o.Reason != waited[o.ID] {
				reportWaiting(command, o.Reason)
				waited[o.ID] = o.Reason
			}
		case api.OperationSucceeded, api.OperationUndone, api.OperationFailed, api.OperationCancelled, api.OperationUnknown, api.OperationAbandoned:
			return o, nil
		default:
			return api.Operation{}, fmt.Errorf("%w: the operation %s has a result that only a newer version of it knows", client.ErrUnexpectedAnswer, o.ID)
		}
		select {
		case <-ctx.Done():
			return api.Operation{}, stoppedWatching(o, errStoppedWatching)
		case <-time.After(watchInterval):
		}
		next, err := c.Operation(ctx, o.ID)
		if err != nil && ctx.Err() != nil {
			return api.Operation{}, stoppedWatching(o, errStoppedWatching)
		}
		if err != nil {
			return api.Operation{}, stoppedWatching(o, err)
		}
		o = next
	}
}

// errStoppedWatching means that the person ended the command, and not the operation.
var errStoppedWatching = errors.New("stopped watching")

// reportWaiting shows why an operation does not go on now, if there is a reason.
func reportWaiting(command *cobra.Command, reason string) {
	if reason != "" {
		report(command, "Waiting: "+reason)
	}
}

// newSteps returns the steps that were not shown yet, and remembers that they were.
func newSteps(shown map[string]int, id string, steps []api.BegunStep) []api.BegunStep {
	steps = steps[min(shown[id], len(steps)):]
	shown[id] += len(steps)
	return steps
}

// operationError says that an operation did not work, or that its result is not
// known yet.
type operationError struct {
	code api.Code
	id   string
	text string
}

func (e operationError) Error() string { return e.text }

// stoppedWatching says how to go back to an operation that goes on.
func stoppedWatching(o api.Operation, why error) error {
	return operationError{api.Code(api.OperationRunning), o.ID, fmt.Sprintf("%s. The operation goes on, and its result is not known yet. To go back to it: %s", why, watchCommand(o))}
}

// report shows to a person what a command is doing. A tool that asked for JSON
// expects nothing besides the answer.
func report(command *cobra.Command, text string) {
	if text != "" && !answersInJSON(command) {
		fmt.Fprintln(command.ErrOrStderr(), text) //nolint:errcheck // nothing else can take it
	}
}

// stepText says to a person what an operation is doing. It is empty for a step that
// only a newer server knows.
func stepText(o api.Operation, step api.OperationStep) string {
	switch step {
	case api.StepDownloading:
		if o.Document == nil {
			return "Downloading the image on " + string(o.Machine)
		}
		return fmt.Sprintf("Downloading %s on %s", o.Document.Image, o.Machine)
	case api.StepWaiting:
		text := "Waiting for the apps that it depends on"
		if o.Document == nil {
			return text
		}
		return text + ": " + dependencyList(o.Document.Dependencies)
	case api.StepStopping:
		return "Stopping the container"
	case api.StepStarting:
		return "Starting the container"
	case api.StepChecking:
		return "Waiting until the app is ready"
	case api.StepRunning:
		return "Waiting until the job ends"
	case api.StepGoingBack:
		return "The app did not become ready. Going back to the revision that it had"
	case api.StepDeleting:
		return "Deleting the data"
	default:
		return ""
	}
}

// doneText and failedText say how an operation ended. A new action has words of its
// own in both.
func doneText(o api.Operation) string {
	kind := "app"
	if o.Job {
		kind = "job"
	}
	where := fmt.Sprintf("the %s %s on %s", kind, subject(o), o.Machine)
	switch app.Action(o.Action) {
	case app.Create:
		if began(o, api.StepRunning) {
			return "Created " + where + ", and it ended well\n" + createdVolumesText(o)
		}
		return "Created " + where + ", and it is running\n" + createdVolumesText(o) + howToOpenAppOf(o)
	case app.Change:
		if o.Revision == 0 {
			name := subject(o)
			return fmt.Sprintf("The app %s is like that already, so nothing changed\n", name) + shownDrift(o.Drift, name)
		}
		changed := fmt.Sprintf("Changed %s to the revision %d", where, o.Revision)
		switch {
		case !began(o, api.StepStarting):
			return changed + untriedText(o) + createdVolumesText(o)
		case began(o, api.StepRunning):
			return changed + ", and it ended well\n" + createdVolumesText(o)
		default:
			return changed + ", and it is running\n" + createdVolumesText(o) + howToOpenAppOf(o)
		}
	case app.GoBack:
		if o.Revision == 0 {
			name := subject(o)
			return fmt.Sprintf("The app %s is as its revision %d already, so nothing changed\n", name, o.BackTo) + shownDrift(o.Drift, name)
		}
		went := fmt.Sprintf("The %s %s on %s went back to its revision %d, which is now also its revision %d", kind, subject(o), o.Machine, o.BackTo, o.Revision)
		const restored = "Nori restored the configuration and image using current secret values. It left the data as it was.\n"
		if !began(o, api.StepStarting) {
			return went + untriedText(o) + restored + createdVolumesText(o)
		}
		return went + ", and it is running\n" + restored + createdVolumesText(o) + howToOpenAppOf(o)
	case app.UpdateImage:
		image := "its image"
		if o.Document != nil {
			image = o.Document.Image
		}
		if o.Revision == 0 {
			return fmt.Sprintf("The app %s has the newest version of %s already, so nothing changed\n", subject(o), image)
		}
		has := fmt.Sprintf("The %s %s on %s has the newest version of %s now, as its revision %d", kind, subject(o), o.Machine, image, o.Revision)
		if !began(o, api.StepStarting) {
			return has + untriedText(o) + createdVolumesText(o)
		}
		return has + ", and it is running\n" + createdVolumesText(o) + howToOpenAppOf(o)
	case app.Start:
		return "Started " + where + ", and it is running\n"
	case app.Stop:
		if len(o.Steps) == 0 { // which happens only to a job
			return fmt.Sprintf("The job %s does not run, so nothing changed\n", subject(o))
		}
		return "Stopped " + where + ". It stays stopped until someone starts it\n"
	case app.Restart:
		return "Restarted " + where + ", and it is running\n"
	case app.Run:
		return "Ran " + where + ", and it ended well\n"
	case app.Apply:
		if o.Job {
			return "Applied again what Nori recorded of " + where + ". It did not run because of that\n"
		}
		if !began(o, api.StepStarting) {
			return "Applied again what Nori recorded of " + where + ". It stays stopped until someone starts it\n"
		}
		return "Applied again what Nori recorded of " + where + ", and it is running\n"
	case app.Remove:
		return fmt.Sprintf("Removed the app %s from %s\n", subject(o), o.Machine)
	case app.DeleteVolume:
		return fmt.Sprintf("Deleted the volume %s from %s, with its data\n", subject(o), o.Machine)
	case app.RemoveProject:
		if len(o.Parts) == 0 {
			return fmt.Sprintf("Removed the project %s\n", subject(o))
		}
		return fmt.Sprintf("Removed the project %s, with all that it had on %s\n", subject(o), machinesText(o))
	case app.Import:
		return doneImportText(o)
	case app.Download: // which is only a part
		return "Downloaded the images on " + string(o.Machine) + "\n"
	case app.ReplaceSecret:
		if len(o.Apps) == 0 {
			return fmt.Sprintf("Replaced the secret %s of the project %s, which no app uses\n", o.Secret, o.Project)
		}
		return fmt.Sprintf("Replaced the secret %s of the project %s:\n", o.Secret, o.Project) + replacedText(o)
	default:
		return fmt.Sprintf("Did what was asked of %s on %s\n", subject(o), o.Machine) // only a newer server knows what
	}
}

// untriedText says that an app or a job got another revision and did not run with it.
func untriedText(o api.Operation) string {
	switch {
	case o.Job && o.Gone:
		return ". It did not run with it\n"
	case o.Job:
		return ". It did not run with it. To run it: nori app run " + subject(o) + "\n"
	default:
		return ". It is stopped, so nobody tried that revision yet\n"
	}
}

// howToOpenAppOf is howToOpen for the app of an operation, if there still is one.
func howToOpenAppOf(o api.Operation) string {
	if o.Gone {
		return ""
	}
	return howToOpen(o.Machine, o.Ports)
}

// goesOnText says what the machine of an app that is not ready does, if the app still
// exists. If the operation did not get as far as checking the app, systemd did not take the
// start, and nothing starts the app. One that went back without a start is Unrestored.
func goesOnText(o api.Operation) string {
	if o.Gone || !began(o, api.StepChecking) && !began(o, api.StepGoingBack) {
		return ""
	}
	return fmt.Sprintf(". Its machine goes on starting it, which nori app stop %s ends", subject(o))
}

// leftOfChangeText says what a person can do about an app that Nori could not give back what
// it had, if the app still exists.
func leftOfChangeText(o api.Operation) string {
	if o.Gone {
		return ""
	}
	return fmt.Sprintf(". It can still have what the change gave it, until nori app apply %s makes it as Nori recorded it again", subject(o))
}

// subject is the full name of what an operation is about.
func subject(o api.Operation) string {
	of := cmp.Or(string(o.App), string(o.Volume), string(o.Secret))
	if of == "" {
		return string(o.Project)
	}
	return app.FullName(string(o.Project), of)
}

// began reports whether an operation began a step.
func began(o api.Operation, step api.OperationStep) bool {
	return slices.ContainsFunc(o.Steps, func(s api.BegunStep) bool { return s.Step == step })
}

// ranApp reports whether an operation got as far as running the app. The app then
// exists, with the volumes that the operation created.
func ranApp(o api.Operation) bool {
	return began(o, api.StepStarting) || began(o, api.StepChecking) || began(o, api.StepRunning)
}

func failedText(o api.Operation) string {
	name := subject(o)
	switch action := app.Action(o.Action); {
	case action == app.Create && began(o, api.StepRunning):
		return fmt.Sprintf("the job %s was created, but it did not end well, and nothing runs it again by itself", name)
	case action == app.Create && ranApp(o):
		return fmt.Sprintf("the app %s was created, but did not become ready, so it is stopped", name)
	case action == app.Create:
		return fmt.Sprintf("the app %s was not created", name)
	case action.Changes() && o.Unrestored:
		return fmt.Sprintf("the change of %s did not work, and Nori could not give it back the revision that it had%s", name, leftOfChangeText(o))
	case action.Changes() && began(o, api.StepGoingBack) && !began(o, api.StepStarting):
		return fmt.Sprintf("the app %s was not changed, and has the configuration and the image that it had", name)
	case o.Result == api.OperationUndone:
		return fmt.Sprintf("the app %s did not become ready, so Nori went back to the revision that it had, and it runs. "+
			"Going back restores the configuration and image using current secret values. It never restores data", name)
	case action.Changes() && began(o, api.StepGoingBack):
		return fmt.Sprintf("the app %s did not become ready, and the revision that it had did not either after Nori went back to it. "+
			"Going back restores the configuration and image using current secret values. It never restores data%s", name, goesOnText(o))
	case action.Changes() && began(o, api.StepRunning):
		return fmt.Sprintf("the job %s was changed to the revision %d, but it did not end well with it, and nothing runs it again or undoes it by itself", name, o.Revision)
	case action.Changes() && o.Revision != 0:
		return fmt.Sprintf("the app %s did not become ready with the revision %d, and stays at it, because it has the option stay_after_failure%s", name, o.Revision, goesOnText(o))
	case action.Changes():
		return fmt.Sprintf("the app %s was not changed, and is as it was", name)
	case action == app.Stop:
		return fmt.Sprintf("the app %s was not stopped", name)
	case action == app.Remove:
		return fmt.Sprintf("the app %s was not removed", name)
	case action == app.DeleteVolume:
		return fmt.Sprintf("the volume %s was not deleted", name)
	case action == app.RemoveProject && !slices.ContainsFunc(o.Parts, func(p api.OperationPart) bool { return len(p.Steps) > 0 }):
		return fmt.Sprintf("the project %s was not removed, and is as it was", name)
	case action == app.RemoveProject:
		return fmt.Sprintf("the project %s was removed only in part, and removing it again goes on with the rest", name)
	case action == app.Import && !createdProject(o):
		return fmt.Sprintf("the project %s was not created", name)
	case action == app.Import:
		return fmt.Sprintf("the project %s was created, but not everything in it runs", name)
	case action == app.ReplaceSecret:
		return fmt.Sprintf("the secret %s was replaced, and not every app that uses it works with the new value", name)
	case (action == app.Start || action == app.Restart) && ranApp(o):
		return fmt.Sprintf("the app %s did not become ready%s", name, goesOnText(o))
	case action == app.Apply && ranApp(o):
		return fmt.Sprintf("the app %s is as Nori recorded it again, but did not become ready%s", name, goesOnText(o))
	case action == app.Apply:
		return fmt.Sprintf("the app %s was not applied again", name)
	case action == app.Start:
		return fmt.Sprintf("the app %s was not started", name)
	case action == app.Restart:
		return fmt.Sprintf("the app %s was not restarted", name)
	case action == app.Run && ranApp(o) && o.Result == api.OperationCancelled:
		return fmt.Sprintf("the job %s was stopped before it ended", name)
	case action == app.Run && ranApp(o):
		return fmt.Sprintf("the job %s did not end well, and nothing runs it again by itself", name)
	case action == app.Run:
		return fmt.Sprintf("the job %s did not run", name)
	default:
		return fmt.Sprintf("the operation on %s failed", name)
	}
}

// afterAbandonedText says what a person can do after an operation that nobody knows the
// end of.
func afterAbandonedText(o api.Operation) string {
	switch action := app.Action(o.Action); {
	case action == app.DeleteVolume && o.Gone:
		return fmt.Sprintf("Its data may still be on %s. The project does not have the volume anymore", o.Machine)
	case action == app.DeleteVolume:
		return "The volume may still have its data. To delete it again: nori volume delete " + subject(o)
	case action == app.Import && !createdProject(o):
		return "The project was not created"
	case (action == app.RemoveProject || action == app.Import) && o.Gone:
		return projectIsGone
	case action == app.RemoveProject:
		return "Something of the project may be left. To go on with the rest: nori project remove " + subject(o)
	case action == app.Import && !slices.ContainsFunc(partsOfApps(o), func(part *api.OperationPart) bool { return !part.Gone }):
		return "The project does not have its apps anymore. To remove it: nori project remove " + subject(o)
	case action == app.Import:
		return "To see what became of its apps: nori app list"
	case action == app.ReplaceSecret:
		return applyUnknownText(o)
	case o.Gone:
		return "The project does not have the app anymore"
	default:
		return "To see what the app is now: nori app show " + subject(o)
	}
}

const projectIsGone = "The project does not exist anymore"
