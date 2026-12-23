package cli

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/enzopita/nori/internal/api"
	"github.com/enzopita/nori/internal/app"
	"github.com/enzopita/nori/internal/client"
)

func newAppLogsCommand() *cobra.Command {
	var lines int
	var since sinceFlag
	var source client.LogSource
	var follow bool
	command := &cobra.Command{
		Use:   "logs <project>/<app>",
		Short: "Show what an app wrote",
		Long: `Show what an app wrote to its standard output and to its standard error.

The machine of the app keeps the log, also after the app or the machine starts
again. The server has no copy, so nobody can read it while the machine is offline.

With --follow, the command goes on with what the app writes, until you stop it with
Ctrl+C. It also ends if the app is removed, if the access token is revoked, if the
machine goes offline, or if nothing reads its output for too long.

What could control your terminal is replaced, and colors are left out. With
--json, each line is exactly as the app wrote it. With --follow, each one is then an
object of its own.`,
		Example: "  nori app logs blog/web\n  nori app logs blog/web --since 10m --lines 1000\n  nori app logs blog/web --follow",
		Args:    cobra.ExactArgs(1),
		RunE: signedIn(func(command *cobra.Command, c *client.Client, args []string) error {
			project, name, err := splitFullName(args[0])
			if err != nil {
				return err
			}
			if err := checkSource(command, source); err != nil {
				return err
			}
			query := client.LogQuery{Lines: lines, Since: since.time, LogSource: source}
			if follow {
				return followLog(command, c, project, name, query)
			}
			found, err := c.Logs(command.Context(), project, name, query)
			if err != nil {
				return err
			}
			if answersInJSON(command) {
				return answer(command, found, "")
			}
			if len(found.Lines) == 0 {
				nothing := "The app wrote nothing"
				if !query.Since.IsZero() {
					nothing += " since then"
				}
				report(command, nothing)
			}
			return showLog(command, found)
		}),
	}
	command.Flags().IntVar(&lines, "lines", 100, "how many lines to show, counted from the newest one")
	command.Flags().Var(&since, "since", "show nothing older than this `time`, such as 10m, 2d or 2026-12-23T10:00:00Z")
	command.Flags().Int64Var(&source.Revision, "revision", 0, "show only what the app wrote with this `number` of revision, each time that it ran if it is a job")
	command.Flags().StringVar(&source.Operation, "operation", "", "show only what the app wrote with the configuration of the operation with this `ID`, or when it ran the job")
	command.Flags().BoolVarP(&follow, "follow", "f", false, "go on with what the app writes from now on")
	command.MarkFlagsMutuallyExclusive("revision", "operation")
	return command
}

// checkSource refuses a revision or an operation that was given and is none.
// Otherwise, the server would take it for one that was not given.
func checkSource(command *cobra.Command, source client.LogSource) error {
	if command.Flags().Changed("revision") && source.Revision < 1 {
		return api.InvalidField("query.revision", errors.New("the revisions of an app count from 1"))
	}
	if command.Flags().Changed("operation") {
		return api.InvalidField("query.operation", api.OperationID(source.Operation).Check())
	}
	return nil
}

// showLog shows lines of a log to a person.
func showLog(command *cobra.Command, found api.Logs) error {
	out := newLogOutput(command)
	if err := out.showAll(found); err != nil {
		return err
	}
	return out.end()
}

// followLog shows the lines of a query, and then the ones that the app writes, until
// the person stops it.
func followLog(command *cobra.Command, c *client.Client, project, name string, query client.LogQuery) error {
	ctx, out := command.Context(), newLogOutput(command)
	var found api.Logs
	if query.Lines != 0 {
		var err error
		if found, err = c.Logs(ctx, project, name, query); err != nil {
			return err
		}
		if err := out.showAll(found); err != nil {
			return err
		}
	}
	// It goes on from the last line that was read, so none is missing or there twice.
	err := c.FollowLogs(ctx, project, name, query.LogSource, found.Newest, out.show)
	if endErr := out.end(); ctx.Err() == nil && !errors.Is(err, errOutputClosed) {
		if errors.Is(err, client.ErrUnreachable) && out.waits.longest >= noticeableWait {
			return fmt.Errorf("%w for %s, so the server stopped sending the log. The machine still has the lines: run the command again",
				errOutputNotRead, out.waits.longest.Round(time.Second))
		}
		return errors.Join(err, endErr)
	}
	return nil // this is how a person ends it
}

// errOutputNotRead means that whoever should read what the command prints did not.
var errOutputNotRead = errors.New("nothing read the output of this command")

// noticeableWait is how long the output has to stop to be the reason why the server
// hung up. The server waits for longer, but it can take a while to notice.
const noticeableWait = 10 * time.Second

// logOutput is where a command shows a log: to a person, or to a tool as one object of
// JSON for each line.
type logOutput struct {
	command *cobra.Command
	waits   *waitingWriter
	out     *bufio.Writer
	printer logPrinter
	inJSON  bool
}

func newLogOutput(command *cobra.Command) *logOutput {
	waits := &waitingWriter{to: command.OutOrStdout()}
	out := bufio.NewWriter(waits)
	return &logOutput{command: command, waits: waits, out: out, printer: logPrinter{out: out}, inJSON: answersInJSON(command)}
}

// showAll shows lines that were read together, and says if there are older ones.
func (o *logOutput) showAll(found api.Logs) error {
	if found.Older != "" {
		report(o.command, "Older lines are not shown. For more of them, use --lines")
	}
	for i := range found.Lines {
		if err := o.show(found.Lines[i], i < len(found.Lines)-1); err != nil {
			return err
		}
	}
	return nil
}

// show shows a line, at once unless more follow.
func (o *logOutput) show(line api.LogLine, more bool) error {
	var err error
	if o.inJSON {
		err = json.NewEncoder(o.out).Encode(line)
	} else {
		err = o.printer.print(line)
	}
	if err != nil || more {
		return err
	}
	return o.out.Flush()
}

// end shows what is left: of a line that did not end, and the lines that show kept because
// more followed.
func (o *logOutput) end() error {
	if !o.inJSON {
		if err := o.printer.end(); err != nil {
			return err
		}
	}
	return o.out.Flush()
}

// errOutputClosed means that whoever read what the command prints has enough.
var errOutputClosed = errors.New("nobody reads the output anymore")

// waitingWriter learns for how long a write waited at most.
type waitingWriter struct {
	to      io.Writer
	longest time.Duration
}

func (w *waitingWriter) Write(text []byte) (int, error) {
	began := time.Now()
	n, err := w.to.Write(text)
	w.longest = max(w.longest, time.Since(began))
	if errors.Is(err, syscall.EPIPE) {
		err = errOutputClosed
	}
	return n, err
}

// logCommand is how a person reads what an app wrote with the configuration of an
// operation. It is empty if the operation did not run the app, or if the app is gone. An
// operation without a configuration, such as one that starts an app again, has no lines of
// its own, so it leads to all of them. One that runs a job does.
func logCommand(o api.Operation) string {
	if !ranApp(o) || o.Gone {
		return ""
	}
	name := fullName(o.Project, o.App)
	if o.Document == nil && app.Action(o.Action) != app.Run {
		return "nori app logs " + name
	}
	return logOfOperation(name, o.ID)
}

// logOfOperation is how a person reads what an app wrote because of one operation.
func logOfOperation(name, operation string) string {
	return "nori app logs " + name + " --operation " + operation
}

// sinceFlag is a moment that a person gives as itself, or as how long ago it was.
type sinceFlag struct {
	text string
	time time.Time
}

func (f *sinceFlag) String() string { return f.text }
func (f *sinceFlag) Type() string   { return "duration (10m, 2h30m, 7d) or time (2026-12-23T10:00:00Z)" }

func (f *sinceFlag) Set(text string) error {
	moment, err := momentOf(text, time.Now())
	if err != nil {
		return err
	}
	f.text, f.time = text, moment
	return nil
}

func momentOf(text string, now time.Time) (time.Time, error) {
	if moment, err := time.Parse(time.RFC3339, text); err == nil {
		return moment, nil
	}
	if number, found := strings.CutSuffix(text, "d"); found {
		days, err := strconv.ParseUint(number, 10, 16)
		if err != nil {
			return time.Time{}, err
		}
		return now.AddDate(0, 0, -int(days)), nil
	}
	age, err := time.ParseDuration(text)
	if err != nil {
		return time.Time{}, err
	}
	if age < 0 {
		return time.Time{}, errors.New("nothing is that new")
	}
	return now.Add(-age), nil
}
