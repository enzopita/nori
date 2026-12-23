package podman

import (
	"bytes"
	"cmp"
	"context"
	"log/slog"
	"slices"
	"time"

	"github.com/enzopita/nori/internal/app"
	"github.com/enzopita/nori/internal/journal"
)

// The fields that conmon, which holds the output of a container, gives to what it
// writes in the journal.
const (
	textField       = "MESSAGE"
	priorityField   = "PRIORITY"
	nameField       = "CONTAINER_NAME"
	markField       = "CONTAINER_TAG" // the ID of the operation, as logMark asks for
	containerField  = "CONTAINER_ID"
	unfinishedField = "CONTAINER_PARTIAL_MESSAGE"
)

// stderrPriority is the one of what a container writes to its standard error.
const stderrPriority = "3"

func entriesOf(source app.LogSource) journal.Query {
	query := journal.Query{
		Matches: []string{nameField + "=" + containerName(source.App)},
		Fields:  []string{textField, priorityField, markField, containerField, unfinishedField},
	}
	for _, operation := range source.Operations {
		query.Matches = append(query.Matches, markField+"="+operation)
	}
	return query
}

// lineOf returns the line that an entry of the journal has, if conmon wrote it for a
// container of Nori.
func lineOf(entry journal.Entry) (line app.LogLine, ok bool) {
	text, found := entry.Fields[textField]
	if !found {
		return app.LogLine{}, false
	}
	_, unfinished := entry.Fields[unfinishedField]
	line = app.LogLine{
		At: entry.At, Stream: app.Stdout, Text: bytes.TrimSuffix(text, []byte("\n")), Continues: unfinished,
		Operation: string(entry.Fields[markField]), Container: string(entry.Fields[containerField]),
	}
	if string(entry.Fields[priorityField]) == stderrPriority {
		line.Stream = app.Stderr
	}
	return line, line.Check() == nil
}

// Logs returns the newest lines that a query allows of the log of an app. It returns
// app.ErrLogsUnreadable if the user cannot read them.
func Logs(ctx context.Context, query app.LogQuery) (app.Logs, error) {
	found, err := readLogs(ctx, query)
	if err == nil && len(found.Lines) > 0 {
		return found, nil
	}
	if query.Before != "" && err == nil {
		found.Newest = query.Before // whoever has a position could read the log
		return found, nil
	}
	end, err := endOfLogs(ctx)
	if err != nil {
		return app.Logs{}, err
	}
	// The app can have written something before that end.
	if found, err = readLogs(ctx, query); err != nil {
		return app.Logs{}, err
	}
	found.Newest = cmp.Or(found.Newest, end)
	return found, nil
}

// FollowLogs gives what an app writes after a position to each, line by line, until ctx
// is done. Without a position, it begins now. It calls pause once it began, and then
// whenever it has nothing else to give yet. If one of them fails, it stops and returns
// that error. It returns app.ErrLogsUnreadable before it calls either if the user
// cannot read the log.
func FollowLogs(ctx context.Context, source app.LogSource, after app.LogPosition, each func(app.LogLine) error, pause func() error) error {
	if after == "" {
		end, err := endOfLogs(ctx)
		if err != nil {
			return err
		}
		after = end
	}
	if err := pause(); err != nil {
		return err
	}
	return journal.After(ctx, entriesOf(source), string(after), func(entry journal.Entry) error {
		line, ok := lineOf(entry)
		if !ok {
			return nil
		}
		return each(line)
	}, pause)
}

// checkPatience is how long the journal has to show a line that Nori wrote.
const checkPatience = 5 * time.Second

// endOfLogs returns a position after everything that the apps wrote so far.
func endOfLogs(ctx context.Context) (app.LogPosition, error) {
	ctx, cancel := context.WithTimeout(ctx, checkPatience)
	defer cancel()
	cursor, err := journal.Check(ctx)
	if err != nil {
		slog.Error("cannot read the journal, where the logs of the apps are", "error", err)
		return "", app.ErrLogsUnreadable
	}
	return app.LogPosition(cursor), nil
}

func readLogs(ctx context.Context, query app.LogQuery) (app.Logs, error) {
	found := app.Logs{Lines: []app.LogLine{}}
	size, oldest := 0, ""
	// One more than the limit tells whether there are more.
	err := journal.Before(ctx, entriesOf(query.LogSource), string(query.Before), query.Lines+1, func(entry journal.Entry) bool {
		if entry.At.Before(query.Since) {
			return false
		}
		line, ok := lineOf(entry)
		if !ok {
			return true
		}
		size += len(line.Text)
		if len(found.Lines) == query.Lines || len(found.Lines) > 0 && size > app.MaxLogText {
			found.Older = app.LogPosition(oldest)
			return false
		}
		if len(found.Lines) == 0 {
			found.Newest = app.LogPosition(entry.Cursor)
		}
		found.Lines, oldest = append(found.Lines, line), entry.Cursor
		return true
	})
	if err != nil {
		return app.Logs{}, err
	}
	slices.Reverse(found.Lines)
	return found, nil
}
