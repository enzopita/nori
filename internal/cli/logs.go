package cli

import (
	"bufio"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/enzopita/nori/internal/api"
	"github.com/enzopita/nori/internal/client"
)

func newAppLogsCommand() *cobra.Command {
	var lines int
	var since sinceFlag
	command := &cobra.Command{
		Use:   "logs <project>/<app>",
		Short: "Show what an app wrote",
		Long: `Show what an app wrote to its standard output and to its standard error.

The machine of the app keeps the log, also after the app or the machine starts
again. The server has no copy, so nobody can read it while the machine is offline.

What could control your terminal is replaced, and colors are left out. With
--json, each line is exactly as the app wrote it.`,
		Example: "  nori app logs blog/web\n  nori app logs blog/web --since 10m --lines 1000",
		Args:    cobra.ExactArgs(1),
		RunE: signedIn(func(command *cobra.Command, c *client.Client, args []string) error {
			project, name, err := splitFullName(args[0])
			if err != nil {
				return err
			}
			found, err := c.Logs(command.Context(), project, name, client.LogQuery{Lines: lines, Since: since.time})
			if err != nil {
				return err
			}
			if answersInJSON(command) {
				return json.NewEncoder(command.OutOrStdout()).Encode(found)
			}
			switch {
			case found.Older != "":
				report(command, "Older lines are not shown. For more of them, use --lines")
			case len(found.Lines) == 0 && since.time.IsZero():
				report(command, "The app wrote nothing")
			case len(found.Lines) == 0:
				report(command, "The app wrote nothing since then")
			}
			return printLog(bufio.NewWriter(command.OutOrStdout()), found.Lines)
		}),
	}
	command.Flags().IntVar(&lines, "lines", 100, "how many lines to show, counted from the newest one")
	command.Flags().Var(&since, "since", "show nothing older than this `time`, such as 10m, 2d or 2026-12-23T10:00:00Z")
	return command
}

func printLog(out *bufio.Writer, lines []api.LogLine) error {
	printer := logPrinter{out: out}
	for i := range lines {
		if err := printer.print(lines[i]); err != nil {
			return err
		}
	}
	if err := printer.end(); err != nil {
		return err
	}
	return out.Flush()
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
