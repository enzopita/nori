package link

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/enzopita/nori/internal/app"
)

const (
	logsPath   = appsPath + "/{app}/logs"
	followPath = logsPath + "/new"
	// logsTimeout is how long an agent has to find the lines that the server asks for.
	// The journal can be large, and the disk slow.
	logsTimeout = 15 * time.Second
)

// The parameters of a query.
const (
	operationParameter = "operation" // once for each one
	sinceParameter     = "since"
	beforeParameter    = "before"
	afterParameter     = "after"
	linesParameter     = "lines"
)

// offerLogs answers what the server asks about the logs of apps.
func offerLogs(mux *http.ServeMux, apps Apps) {
	mux.HandleFunc("GET "+logsPath, func(w http.ResponseWriter, r *http.Request) {
		query, err := logQueryOf(r)
		if err != nil {
			http.Error(w, "the query is not clear", http.StatusBadRequest)
			return
		}
		found, err := apps.Logs(r.Context(), query)
		if err != nil {
			answerLogsFailure(w, err)
			return
		}
		answer(w, r, func(context.Context) (app.Logs, error) { return found, nil })
	})
	mux.HandleFunc("GET "+followPath, func(w http.ResponseWriter, r *http.Request) {
		parameters := r.URL.Query()
		source := app.LogSource{App: r.PathValue("app"), Operations: parameters[operationParameter]}
		began, controller, lines := false, http.NewResponseController(w), json.NewEncoder(w)
		// A server that takes no more makes this wait, and then nothing reads the journal.
		err := apps.FollowLogs(r.Context(), source, app.LogPosition(parameters.Get(afterParameter)),
			func(line app.LogLine) error { return lines.Encode(line) },
			func() error {
				began = true
				return controller.Flush()
			})
		if !began {
			answerLogsFailure(w, err)
			return
		}
		if r.Context().Err() == nil { // otherwise, the server hung up
			slog.Error("could not go on following a log", "error", err)
		}
	})
}

// unreadableStatus is how an agent answers app.ErrLogsUnreadable.
const unreadableStatus = http.StatusServiceUnavailable

func answerLogsFailure(w http.ResponseWriter, err error) {
	if errors.Is(err, app.ErrLogsUnreadable) {
		http.Error(w, err.Error(), unreadableStatus)
		return
	}
	answerFailure(w, err)
}

// logsFailure is the error that an agent answered with answerLogsFailure.
func logsFailure(err error) error {
	if answered, ok := errors.AsType[answeredError](err); ok && answered.status == unreadableStatus {
		return app.ErrLogsUnreadable
	}
	return err
}

func pathOfLogs(source app.LogSource) string {
	return appsPath + "/" + url.PathEscape(source.App) + "/logs"
}

// parametersOf writes a query, and logQueryOf reads it.
func parametersOf(query app.LogQuery) string {
	parameters := url.Values{
		operationParameter: query.Operations,
		beforeParameter:    {string(query.Before)},
		linesParameter:     {strconv.Itoa(query.Lines)},
	}
	if !query.Since.IsZero() {
		parameters.Set(sinceParameter, query.Since.Format(time.RFC3339Nano))
	}
	return parameters.Encode()
}

func logQueryOf(r *http.Request) (app.LogQuery, error) {
	parameters := r.URL.Query()
	query := app.LogQuery{
		App: r.PathValue("app"), Operations: parameters[operationParameter],
		Before: app.LogPosition(parameters.Get(beforeParameter)),
	}
	var err error
	if query.Lines, err = strconv.Atoi(parameters.Get(linesParameter)); err != nil {
		return app.LogQuery{}, err
	}
	if since := parameters.Get(sinceParameter); since != "" {
		if query.Since, err = time.Parse(time.RFC3339Nano, since); err != nil {
			return app.LogQuery{}, err
		}
	}
	return query, nil
}

// Logs asks the agent for lines of the log of an app. The text of a line can be
// anything. The rest of the answer is safe to show, even if someone else controls the
// machine. It returns app.ErrLogsUnreadable if the agent says so.
func (a *Agent) Logs(ctx context.Context, query app.LogQuery) (app.Logs, error) {
	logs, err := askWithin[app.Logs](ctx, a, logsTimeout, pathOfLogs(query.LogSource)+"?"+parametersOf(query))
	if err != nil {
		return app.Logs{}, logsFailure(err)
	}
	if err := logs.Check(query); err != nil {
		return app.Logs{}, err
	}
	return logs, nil
}

// LogStream gives the lines of a log as the agent sends them.
type LogStream struct {
	body   io.ReadCloser
	read   *bufio.Reader
	record []byte // the last one, whose memory the next one uses
	stop   context.CancelFunc
}

// maxRecord is more than a line takes on its way from the agent: a third more than its
// text, and the other fields.
const maxRecord = 2 * app.MaxLineText

// FollowLogs asks the agent for what an app writes after a position, or from now on
// without one. The caller closes the stream. It returns app.ErrLogsUnreadable if the
// agent says so.
func (a *Agent) FollowLogs(ctx context.Context, source app.LogSource, after app.LogPosition) (*LogStream, error) {
	ctx, stop := context.WithCancel(ctx)
	late := time.AfterFunc(logsTimeout, stop) // only the beginning has a limit
	parameters := url.Values{operationParameter: source.Operations, afterParameter: {string(after)}}
	response, err := a.call(ctx, http.MethodGet, pathOfLogs(source)+"/new?"+parameters.Encode(), http.NoBody)
	if !late.Stop() { // stop ended the call, whose error would say that the caller left
		if err == nil {
			_ = response.Body.Close() //nolint:errcheck // nothing else comes
		}
		return nil, errors.New("the agent took too long to begin to follow a log")
	}
	if err != nil {
		stop()
		return nil, err
	}
	stream := &LogStream{body: response.Body, read: bufio.NewReader(response.Body), stop: stop}
	if response.StatusCode != http.StatusOK {
		stream.Close()
		return nil, logsFailure(failed(response))
	}
	return stream, nil
}

// Next waits for the next line, and says whether something after it is here already.
// The text of the line can be anything. The rest is safe to show, even if someone else
// controls the machine. It fails once the stream ends, because the agent never ends it.
func (s *LogStream) Next() (line app.LogLine, more bool, err error) {
	if err := s.readRecord(); err != nil {
		return app.LogLine{}, false, fmt.Errorf("the agent does not go on with a log: %w", err)
	}
	line, err = decode[app.LogLine](s.record)
	if err != nil {
		return app.LogLine{}, false, err
	}
	if err := line.Check(); err != nil {
		return app.LogLine{}, false, err
	}
	return line, s.read.Buffered() > 0, nil
}

// readRecord reads the next record. Most are short, so only a long one takes more
// memory than the buffer.
func (s *LogStream) readRecord() error {
	s.record = s.record[:0]
	for {
		part, err := s.read.ReadSlice('\n')
		if len(s.record)+len(part) > maxRecord {
			return errors.New("it sent a line that is too long")
		}
		s.record = append(s.record, part...)
		if !errors.Is(err, bufio.ErrBufferFull) {
			return err
		}
	}
}

// Close tells the agent to stop.
func (s *LogStream) Close() {
	s.stop()
	_ = s.body.Close() //nolint:errcheck // nothing else comes
}
