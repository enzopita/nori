package cli

import (
	"errors"
	"fmt"
	"strings"

	"github.com/spf13/cobra"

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
command exits with 7. It says what happened to each app. If one is outdated, Nori did
not confirm that it has the new value. To give it that one, run nori app apply.

All the machines of the apps have to be online. With --skip-offline, the apps of the
others stay outdated.`,
		Example: "  nori secret replace blog/DB_PASSWORD\n  nori secret replace blog/TLS_KEY --yes < key.pem\n  nori secret replace blog/DB_PASSWORD --generate --show",
		Args:    cobra.ExactArgs(1),
	}
	command.Flags().BoolVar(&generate, "generate", false, "make a value of 32 letters and digits, instead of asking for one")
	command.Flags().BoolVar(&show, "show", false, "print the value that --generate makes")
	command.Flags().BoolVar(&skipOffline, "skip-offline", false, "replace the secret although the apps on machines that are not online do not get the new value")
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
		if _, canAsk := terminalOf(command); !yes && !canAsk { // before anybody gives a value
			return "", errNeedsYes
		}
		if generate {
			return "", nil
		}
		return readSecret(command, fmt.Sprintf("New value of the secret %s: ", name))
	}, func(r changeRun, args []string, value app.Hidden) (api.StartedReplacement, error) {
		project, name, err := splitSecretName(args[0])
		if err != nil {
			return api.StartedReplacement{}, err
		}
		return r.replaceSecret(project, name, api.SecretReplacement{
			Value: value, Generate: generate, Show: show, SkipOffline: skipOffline,
		}, yes)
	}, func(command *cobra.Command, c *client.Client, args []string, started api.StartedReplacement) error {
		if !show {
			return following.follow(command, c, args, started.Operation)
		}
		return following.followShowing(command, c, args, started)
	})
}

// replaceSecret shows which apps use a secret, and starts the operation that replaces it
// if the person says so.
func (r changeRun) replaceSecret(project string, name api.SecretName, replacement api.SecretReplacement, yes bool) (api.StartedReplacement, error) {
	for {
		found, err := r.client.SecretUses(r.command.Context(), project, name)
		if err != nil {
			return api.StartedReplacement{}, err
		}
		question := fmt.Sprintf("This replaces the secret %s of the project %s, %s\n"+
			"It does not change the password inside a database, or in any other service that checks it.\nReplace it?", name, project, usersText(found.Apps))
		if err := consent(r.command, yes, found.CheckReplaceable(name, replacement.SkipOffline), question); err != nil {
			return api.StartedReplacement{}, withSkipOffline(err)
		}
		replacement.Seen = found.Seen
		started, err := r.change.ReplaceSecret(r.command.Context(), project, name, replacement)
		failed, ok := errors.AsType[*api.Error](err)
		if ok && failed.Code == "revision-changed" && !yes {
			fmt.Fprintln(r.command.ErrOrStderr(), "Nothing was replaced: meanwhile, an app began or stopped using the secret, or someone replaced it.") //nolint:errcheck // the question that follows fails too
			continue
		}
		return started, withSkipOffline(err)
	}
}

// withSkipOffline adds what a person can do to the error of a replacement, if a machine is
// not online.
func withSkipOffline(err error) error {
	if refused, ok := errors.AsType[*api.Error](err); ok && refused.Code == "machine-offline" {
		refused.Detail += ". To give the new value only to the other apps, use --skip-offline"
	}
	return err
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
			happens = "offline, and does not get the new value until someone applies it again"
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
		case a.Unrestored:
			happened = "outdated. Nobody knows which value it has until someone applies it again: " + applyCommand(o, a)
		case a.Result == api.SecretOutdated:
			happened = "outdated. It did not get the new value. To give it that, apply it again: " + applyCommand(o, a)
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

// shownOutdated says of which secrets an app may not have the value of now, and what a person
// can do.
// It is empty if there is none.
func shownOutdated(secrets []api.SecretName, name string) string {
	if len(secrets) == 0 {
		return ""
	}
	return fmt.Sprintf("Outdated: Nori did not confirm that this app has the current value of %s\n  To give it that one: nori app apply %s\n",
		shownList(each(secrets, func(s api.SecretName) string { return string(s) })), name)
}

// shownReplaced is replacedText below a title.
func shownReplaced(o api.Operation) string {
	if len(o.Apps) == 0 {
		return ""
	}
	return "Apps:\n" + replacedText(o)
}
