// Package cli is the nori command line.
package cli

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"unicode"
	"unicode/utf16"

	"github.com/spf13/cobra"

	"github.com/enzopita/nori/internal/private"
)

// Exit codes, so that a tool can tell failures apart without reading messages.
// Keep the help of the root command in step.
const (
	exitOK              = 0
	exitFailure         = 1
	exitUnauthenticated = 3
	exitUntrusted       = 4
	exitDenied          = 5
	exitNotReady        = 6
	exitNotDone         = 7
	exitConflict        = 8
	exitOffline         = 9
	exitNotKnown        = 10
)

// Run executes one command and returns its exit code.
func Run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	root := &cobra.Command{
		Use:   "nori",
		Short: "Manage containerized applications across machines, without root",
		Long: `Manage containerized applications across machines, without root.

Exit codes:
  0  success
  1  failure
  3  the access token, the join token or the machine was refused, or is missing
  4  the server is not the one that created the token
  5  the permission of the access token is not enough
  6  nori doctor found that this machine is not ready
  7  the change did not work, was canceled, or nobody will know its result
  8  it changed meanwhile, or something is in the way: look at it again before you decide
  9  the machine is offline, and nothing changed
 10  the result is not known yet: find it out before you repeat the command

With --json, an error has a code that tells more.`,
		SilenceErrors: true,
		SilenceUsage:  true,
	}
	root.PersistentFlags().Bool("json", false, "answer in JSON")
	//nolint:contextcheck // Cobra gives each command its context when it runs
	root.AddCommand(newServerCommand(), newLoginCommand(), newWhoAmICommand(), newAuthorityCommand(), newTokenCommand(), newAuditCommand(),
		newMachineCommand(), newProjectCommand(), newAppCommand(), newVolumeCommand(), newImportCommand(), newRegistryCommand(), newSecretCommand(), newOperationCommand(), newContainerCommand(), newAgentCommand(), newDoctorCommand(), newSkillCommand())
	root.SetArgs(args)
	root.SetIn(stdin)
	root.SetOut(stdout)
	root.SetErr(stderr)

	// A mistake in the flags stops the command before it has read all of them.
	readFlags := true
	root.SetFlagErrorFunc(func(_ *cobra.Command, err error) error {
		readFlags = false
		return err
	})
	// Whatever fails before the command starts is a mistake in how it was called.
	started := false
	root.PersistentPreRunE = func(command *cobra.Command, _ []string) error {
		// Cobra would check these after this.
		if err := cmp.Or(command.ValidateRequiredFlags(), command.ValidateFlagGroups()); err != nil {
			return err
		}
		started = true
		return nil
	}

	// A command that only groups others shows its help and succeeds, but a tool
	// that asked for JSON cannot read the help. Cobra itself shows the help of
	// nori and of nori completion, so only the function that shows it can refuse.
	var groupErr error
	showHelp := root.HelpFunc()
	root.SetHelpFunc(func(command *cobra.Command, args []string) {
		if calledAsGroup(command) && answersInJSON(command) {
			groupErr = groupError(command)
			return
		}
		showHelp(command, args)
	})

	command, err := root.ExecuteContextC(ctx)
	if err != nil && !started {
		err = usageError{withoutValue(err)}
	}
	if err == nil {
		err = groupErr
	}
	if err == nil {
		return exitOK
	}
	shown := show(err)
	if asksForJSON(command, readFlags, args) {
		_ = writeJSON(stderr, shown) //nolint:errcheck // nothing else can take the error
	} else {
		fmt.Fprintln(stderr, "Error:", shown.Text) //nolint:errcheck // nothing else can take the error
	}
	return exitCode(shown.Code)
}

// asksForJSON reports whether the arguments ask for JSON. The command that
// failed knows, once it has read its flags. A mistake in the arguments stops it
// before that, and then the arguments have to say, although the one that reads
// --json can be the value of another flag.
func asksForJSON(command *cobra.Command, readFlags bool, args []string) bool {
	if readFlags && command.Flags().Parsed() {
		return answersInJSON(command)
	}
	asks := false
	for _, arg := range args {
		if arg == "--" {
			break // what follows are not flags
		}
		if arg == "--json" {
			asks = true
		}
		if value, found := strings.CutPrefix(arg, "--json="); found {
			chosen, err := strconv.ParseBool(value)
			asks = err == nil && chosen
		}
	}
	return asks
}

// answersInJSON reports whether a command that has read its flags answers a tool,
// and not a person.
func answersInJSON(command *cobra.Command) bool {
	asks, err := command.Flags().GetBool("json")
	return err == nil && asks // it cannot fail, because every command has the flag
}

// calledAsGroup reports whether a command that is about to show its help does so
// because it only groups others. Otherwise, someone asked for the help, with --help
// or with nori help, which shows the help of a command that was not called.
func calledAsGroup(command *cobra.Command) bool {
	asksForHelp, err := command.Flags().GetBool("help")
	return command.HasSubCommands() && command.CalledAs() != "" && err == nil && !asksForHelp
}

// groupError names the commands that a command groups, for a tool that did not
// call any of them.
func groupError(group *cobra.Command) error {
	var commands []string
	for _, command := range group.Commands() {
		if command.IsAvailableCommand() {
			commands = append(commands, command.CommandPath())
		}
	}
	return usageError{fmt.Errorf("%s only groups other commands. Use one of these: %s", group.CommandPath(), strings.Join(commands, ", "))}
}

// answer prints the result of a command: value for a tool that asked for JSON,
// or text for a person.
func answer(command *cobra.Command, value any, text string) error {
	if answersInJSON(command) {
		return writeJSON(command.OutOrStdout(), value)
	}
	_, err := fmt.Fprint(command.OutOrStdout(), text)
	return err
}

// writeJSON prints a value in JSON, in which nothing controls a terminal or hides
// what it says. The package json leaves as they are some characters that can.
func writeJSON(w io.Writer, value any) error {
	content, err := json.Marshal(value)
	if err != nil {
		return err
	}
	var text strings.Builder
	for _, r := range string(content) { // what is not printable is always inside a text
		if unicode.IsPrint(r) {
			text.WriteRune(r)
			continue
		}
		for _, unit := range utf16.Encode([]rune{r}) {
			fmt.Fprintf(&text, `\u%04x`, unit)
		}
	}
	_, err = fmt.Fprintln(w, text.String())
	return err
}

// tell adds something for a person to what a command answered. A tool that asked
// for JSON expects only one answer.
func tell(command *cobra.Command, text string) error {
	if answersInJSON(command) {
		return nil
	}
	_, err := fmt.Fprint(command.OutOrStdout(), text)
	return err
}

// warn shows to a person the warnings that are not empty. A tool that asked for
// JSON expects nothing besides the answer, so what it has to know goes there.
func warn(command *cobra.Command, warnings ...string) {
	if answersInJSON(command) {
		return
	}
	for _, warning := range warnings {
		if warning != "" {
			fmt.Fprintln(command.ErrOrStderr(), "Warning:", warning) //nolint:errcheck // nothing else can take the warning
		}
	}
}

// joinWarnings puts the warnings that are not empty in one text, for an answer in
// JSON.
func joinWarnings(warnings ...string) string {
	return strings.Join(slices.DeleteFunc(slices.Clone(warnings), func(warning string) bool { return warning == "" }), "\n")
}

// exposedWarning is empty unless there are files that other users can read. The
// command that it gives works in a shell, whatever the names of the files are. A
// folder of Windows takes the command and changes nothing.
func exposedWarning(what string, files []string) string {
	if len(files) == 0 {
		return ""
	}
	fix := "chmod 600 " + quoteAll(files)
	if foreign := private.OwnedByOther(files...); len(foreign) > 0 {
		// With the command above alone, nori could not read them anymore.
		fix = fmt.Sprintf("sudo chown %d %s && sudo %s", os.Getuid(), quoteAll(foreign), fix)
	}
	return fmt.Sprintf("other users can read %s. To change that: %s "+
		"(in WSL, a folder of Windows ignores that, so use another folder)", what, fix)
}

// quoteAll writes the names of files as arguments of a command in a shell.
func quoteAll(files []string) string {
	quoted := make([]string, 0, len(files))
	for _, file := range files {
		quoted = append(quoted, "'"+strings.ReplaceAll(file, "'", `'\''`)+"'")
	}
	return strings.Join(quoted, " ")
}

// newGroupCommand returns a command that only groups others.
func newGroupCommand(use, short string, commands ...*cobra.Command) *cobra.Command {
	group := &cobra.Command{
		Use:   use,
		Short: short,
		// Without these, a mistyped command would show the help and succeed.
		Args: cobra.NoArgs,
		RunE: func(command *cobra.Command, _ []string) error { return command.Help() },
	}
	group.AddCommand(commands...)
	return group
}

// amountOf says how many there are of something, as in 1 byte or 2 bytes.
func amountOf[N int | int64 | uint64](n N, what string) string {
	if n == 1 {
		return "1 " + what
	}
	return fmt.Sprintf("%d %ss", n, what)
}

// table aligns rows in columns, for a person to read.
func table(rows [][]string) string {
	var out strings.Builder
	w := tabwriter.NewWriter(&out, 0, 0, 2, ' ', 0)
	for _, row := range rows {
		fmt.Fprintln(w, strings.Join(row, "\t")) //nolint:errcheck // writing to a strings.Builder cannot fail
	}
	_ = w.Flush() //nolint:errcheck // as above
	return out.String()
}
