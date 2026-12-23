package cli

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/enzopita/nori/internal/api"
	"github.com/enzopita/nori/internal/app"
	"github.com/enzopita/nori/internal/client"
)

func newSecretReplaceCommand() *cobra.Command {
	var generate, show, skipOffline, yes bool
	var following followFlags
	command := &cobra.Command{
		Use:   "replace <project>/<NAME>",
		Short: "Replace a secret in every app that uses it",
		Long: `Replace a secret in every app that uses it. It reads the new value as nori secret
create does, shows the apps, and asks first.

The apps that run get a new container with the new value. The ones that are stopped
get it the next time that they start, and jobs the next time that they run. A job that
runs now goes on with the value from before.

This does not change the password inside a database, or in any other service that
checks it. The apps cannot connect until both have the same one.

If an app does not become ready with the new value, nothing is undone, and the
command exits with 7. It says what happened to each app. One that is outdated has the
value from before, until nori app apply gives it the new one.

All the machines of the apps have to be online. With --skip-offline, the apps of the
others stay outdated.`,
		Example: "  nori secret replace blog/DB_PASSWORD\n  nori secret replace blog/TLS_KEY --yes < key.pem\n  nori secret replace blog/DB_PASSWORD --generate --show",
		Args:    cobra.ExactArgs(1),
	}
	command.Flags().BoolVar(&generate, "generate", false, "make a value of 32 letters and digits, instead of asking for one")
	command.Flags().BoolVar(&show, "show", false, "print the value that --generate makes")
	command.Flags().BoolVar(&skipOffline, "skip-offline", false, "leave the apps on machines that are not online with the value that they have")
	command.Flags().BoolVar(&yes, "yes", false, "replace the secret without asking")
	following.addTo(command)
	return changesWith(command, func(command *cobra.Command, args []string) (app.Hidden, error) {
		_, name, err := splitSecretName(args[0])
		if err != nil {
			return "", err
		}
		if err := checkShow(show, generate); err != nil {
			return "", err
		}
		if !yes && !asksPeople(command) { // before anybody gives a value
			return "", errNeedsYes
		}
		if generate {
			return "", nil
		}
		return readSecret(command, fmt.Sprintf("New value of the secret %s: ", name))
	}, func(command *cobra.Command, c *client.Client, with *client.Change, args []string, value app.Hidden) (api.StartedReplacement, error) {
		project, name, err := splitSecretName(args[0])
		if err != nil {
			return api.StartedReplacement{}, err
		}
		return replaceSecret(command, c, with, project, name, api.SecretReplacement{
			Value: value, Generate: generate, Show: show, SkipOffline: skipOffline,
		}, yes)
	}, func(command *cobra.Command, c *client.Client, args []string, started api.StartedReplacement) error {
		if !show {
			return following.follow(command, c, args, started.Operation)
		}
		return following.followShowing(command, c, args, started)
	})
}

// asksPeople reports whether there is a person at a terminal to ask.
func asksPeople(command *cobra.Command) bool {
	file, ok := command.InOrStdin().(*os.File)
	return ok && term.IsTerminal(int(file.Fd()))
}

// replaceSecret shows which apps use a secret, and starts the operation that replaces it
// if the person says so.
func replaceSecret(
	command *cobra.Command, c *client.Client, with *client.Change, project string, name api.SecretName, replacement api.SecretReplacement, yes bool,
) (api.StartedReplacement, error) {
	for {
		found, err := c.SecretUses(command.Context(), project, name)
		if err != nil {
			return api.StartedReplacement{}, err
		}
		offline := slices.ContainsFunc(found.Apps, func(a api.SecretUser) bool { return !a.Online })
		refused := found.Replacement != "" || offline && !replacement.SkipOffline // by the server, which says why
		if !yes && !refused {
			confirmed, err := confirm(command, fmt.Sprintf("This replaces the secret %s of the project %s, %s\n"+
				"It does not change the password inside a database, or in any other service that checks it.\nReplace it?", name, project, usersText(found.Apps)))
			if err != nil {
				return api.StartedReplacement{}, err
			}
			if !confirmed {
				return api.StartedReplacement{}, errNotConfirmed
			}
		}
		replacement.Seen = found.Seen
		started, err := with.ReplaceSecret(command.Context(), project, name, replacement)
		failed, ok := errors.AsType[*api.Error](err)
		if ok && failed.Code == "revision-changed" && !yes {
			fmt.Fprintln(command.ErrOrStderr(), "Nothing was replaced: meanwhile, an app began or stopped using the secret, or someone replaced it.") //nolint:errcheck // the question that follows fails too
			continue
		}
		if ok && failed.Code == "machine-offline" && !replacement.SkipOffline {
			failed.Detail += ". To leave those apps with the value that they have, use --skip-offline"
		}
		return started, err
	}
}

// usersText says what replacing a secret does to each app that uses it.
func usersText(apps []api.SecretUser) string {
	if len(apps) == 0 {
		return "which no app uses."
	}
	var text strings.Builder
	text.WriteString("in every app that uses it:")
	for _, a := range apps {
		happens := "stopped, and gets the new value once it starts"
		switch {
		case !a.Online:
			happens = "offline, and keeps the value from before until someone applies it again"
		case a.Running:
			happens = "a job that runs now, which goes on with the value from before, and gets the new value the next time that it runs"
		case a.Job:
			happens = "a job, and gets the new value the next time that it runs"
		case a.Runs:
			happens = "gets a new container with the new value"
		}
		fmt.Fprintf(&text, "\n  %s on %s: %s", a.Name, a.Machine, happens)
	}
	return text.String()
}

// followShowing does what follow does for the replacement of a secret whose new value the
// person asked to see. It shows the only copy of it, whatever happens to the operation.
func (f *followFlags) followShowing(command *cobra.Command, c *client.Client, args []string, started api.StartedReplacement) error {
	name := subject(started.Operation)
	if started.Value == "" {
		return fmt.Errorf("the operation %s replaced the secret %s, and nobody has the new value: %w. Its apps can use it as it is. For one that you can see, replace it again: %s",
			started.ID, name, errSecretLost, replaceCommand(name))
	}
	if !answersInJSON(command) {
		if err := answer(command, nil, fmt.Sprintf("The new value of the secret %s, shown only this once:\n\n  %s\n\n", started.Secret, started.Value)); err != nil {
			return notShownError(started, err)
		}
		return f.follow(command, c, args, started.Operation)
	}
	last, failed := started.Operation, error(nil)
	if !f.noWait {
		if last, failed = waitForEnd(command, c, started.Operation); failed != nil {
			last = started.Operation
		} else if last.Result != api.OperationSucceeded {
			failed = resultError(command, last)
		}
	}
	if err := answer(command, api.StartedReplacement{Operation: last, Value: started.Value}, ""); err != nil {
		return notShownError(started, err)
	}
	return failed
}

func notShownError(started api.StartedReplacement, why error) error {
	name := subject(started.Operation)
	return fmt.Errorf("the operation %s replaced the secret %s, and its new value could not be shown: %w. For one that you can see, replace it again: %s",
		started.ID, name, why, replaceCommand(name))
}

// replaceCommand is how a person gets a generated value that they can see.
func replaceCommand(secret string) string {
	return "nori secret replace " + secret + " --generate --show"
}

// replacedText says what happened to each app that used a secret when it was replaced. It
// is empty for any other operation.
func replacedText(o api.Operation) string {
	var text strings.Builder
	for _, a := range o.Apps {
		happened := string(a.Result) // of which only a newer server knows more
		switch {
		case a.Gone:
			happened = strings.ReplaceAll(happened, "-", " ") + ", and the project does not have it anymore"
		case a.Result == api.SecretReplacing:
			happened = "being replaced"
		case a.Result == api.SecretUpdated:
			happened = "updated, and running with the new value"
		case a.Result == api.SecretNotReady:
			happened = "not ready. It has the new value, and its machine goes on starting it"
		case a.Result == api.SecretPrepared:
			happened = "prepared: " + a.Reason
		case a.Result == api.SecretOutdated:
			happened = "outdated. It has the value from before until someone applies it again: " + applyCommand(o, a)
		case a.Result == api.SecretUnknown:
			happened = "unknown. Nobody knows which value it has"
		}
		fmt.Fprintf(&text, "  %s on %s: %s\n", a.App, a.Machine, happened)
	}
	return text.String()
}

func applyCommand(o api.Operation, a api.ReplacedApp) string {
	return "nori app apply " + fullName(o.Project, a.App)
}

// applyUnknownText says how to give the new value of a secret to the apps of which nobody
// knows which one they have.
func applyUnknownText(o api.Operation) string {
	var commands []string
	for _, a := range o.Apps {
		if a.Result == api.SecretUnknown && !a.Gone {
			commands = append(commands, applyCommand(o, a))
		}
	}
	if len(commands) == 0 {
		return "The project does not have the apps that may lack the new value anymore"
	}
	return "To give the new value to the apps that may not have it: " + strings.Join(commands, " and ")
}

// partName says which part of an operation this is.
func partName(part api.OperationPart) string {
	if part.App == "" {
		return string(part.Machine)
	}
	return fmt.Sprintf("%s on %s", part.App, part.Machine)
}

// shownOutdated says of which secrets an app has an older value, and what a person can do.
// It is empty if there is none.
func shownOutdated(secrets []api.SecretName, name string) string {
	if len(secrets) == 0 {
		return ""
	}
	return fmt.Sprintf("Outdated: this app has the value from before of %s\n  To give it the one of now: nori app apply %s\n",
		shownList(each(secrets, func(s api.SecretName) string { return string(s) })), name)
}

// shownReplaced is replacedText below a title.
func shownReplaced(o api.Operation) string {
	if len(o.Apps) == 0 {
		return ""
	}
	return "Apps:\n" + replacedText(o)
}
