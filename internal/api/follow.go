package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"reflect"
	"strconv"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"

	"github.com/enzopita/nori/internal/access"
	"github.com/enzopita/nori/internal/app"
	"github.com/enzopita/nori/internal/project"
)

const (
	// slowCaller is how long a caller that follows a log can let the server wait before
	// it is too slow. The machine keeps the lines meanwhile, and the server waits with
	// a few of them.
	slowCaller = 20 * time.Second
	// deafCaller is when the server hangs up on one that takes nothing at all, which
	// cannot hear why either. It is as long as a caller has for any other answer.
	deafCaller = 30 * time.Second
	// lastRecord is how long a caller has to take the reason why nothing else comes. One
	// that was too slow does not get as long again.
	lastRecord = 10 * time.Second
)

// recordsType is the type of an answer with an object of JSON in each line.
const recordsType = "application/x-ndjson"

// LogRecord is what following a log sends, one in each line. It has a line of the log or
// the end.
type LogRecord struct {
	Line *LogLine `json:"line,omitempty" doc:"Line that the app wrote"`
	End  *Error   `json:"end,omitempty" doc:"Why the server sends nothing else. An answer that stops without it was cut"`
}

// The ways in which following a log can also end.
var (
	tooManyFollowers = failure{status: http.StatusTooManyRequests, code: "too-many-followers", cause: project.ErrTooManyFollowers}
	callerTooSlow    = failure{status: http.StatusRequestTimeout, code: "too-slow", cause: errTooSlow}
	serverStopping   = failure{status: http.StatusServiceUnavailable, code: "server-stopping", cause: access.ErrStopping}
)

var errTooSlow = errors.New("the lines of the log were not read for too long. The machine still has them: read the log again")

func (r routes) registerFollowLogs() {
	type request struct {
		LogSource
		After LogPosition `query:"after" doc:"Begin with what comes after this position, which is the newest of the lines that were read before. Without it, begin with what the app writes from now on"`
	}
	type response struct{ Body func(huma.Context) }
	failures := append([]failure{tooManyFollowers, callerTooSlow, serverStopping}, logFailures...)
	record := r.api.OpenAPI().Components.Schemas.Schema(reflect.TypeFor[LogRecord](), true, "LogRecord")
	add(r, huma.Operation{
		OperationID: "follow-logs",
		Method:      http.MethodGet,
		Path:        ProjectsPath + "/{project}/apps/{app}/logs/follow",
		Summary:     "Send the lines that an app writes, as it writes them",
		Description: "The answer has an object of JSON in each line, and no end: it goes on until the caller hangs up, or until it says why it ends. " +
			"It ends if the app is removed, if the access token is revoked, if the machine goes offline, if the server stops, and if the caller does not read for too long.",
		Responses: map[string]*huma.Response{strconv.Itoa(http.StatusOK): {
			Description: "Lines of the log",
			Content:     map[string]*huma.MediaType{recordsType: {Schema: record}},
		}},
	}, failures, func(ctx context.Context, request *request) (*response, error) {
		if err := request.check(); err != nil {
			return nil, err
		}
		if err := request.After.check("query.after"); err != nil {
			return nil, err
		}
		by := identityFrom(ctx)
		stream, err := r.projects.FollowLogs(ctx, by, string(request.Project), string(request.App), request.source(), app.LogPosition(request.After))
		if err != nil {
			return nil, request.refused(err)
		}
		return &response{Body: func(ctx huma.Context) {
			defer stream.Close()
			ctx.SetHeader("Content-Type", recordsType)
			if ctx.Version().ProtoMajor == 1 {
				// Otherwise, the connection of a caller that was too slow would stay, with all
				// that the caller did not read, until the server closes it for being idle. In
				// HTTP/2, other requests use the same one.
				ctx.SetHeader("Connection", "close")
			}
			sender := newRecordSender(ctx)
			err := sender.sendAll(stream)
			if errors.Is(err, errDeaf) || errors.Is(err, errTooSlow) {
				slog.Warn("stopped sending a log to a caller that does not read it", "access_token", by.AccessTokenName)
			}
			if errors.Is(err, errDeaf) || ctx.Context().Err() != nil {
				return // nobody is there to tell
			}
			sender.end(answerTo(err, failuresOf(failures, false)))
		}}, nil
	})
}

// recordSender sends records to a caller for as long as it reads them. It has no other
// limit of time, unlike the answers of the other operations.
type recordSender struct {
	records    *json.Encoder
	controller *http.ResponseController
}

func newRecordSender(ctx huma.Context) recordSender {
	_, w := humago.Unwrap(ctx)
	if hidden, ok := w.(deadlinesKept); ok {
		w = hidden.ResponseWriter
	}
	return recordSender{records: json.NewEncoder(w), controller: http.NewResponseController(w)}
}

// errDeaf means that a caller did not even take what the server had sent it already.
var errDeaf = errors.New("the caller takes nothing")

// sendAll sends the lines of a log until the stream ends, or the caller leaves or does
// not keep up. It returns why.
func (s recordSender) sendAll(stream project.LogStream) error {
	// The limit for a request to arrive counts until the answer ends, although this one
	// arrived already.
	if err := s.controller.SetReadDeadline(time.Time{}); err != nil {
		return err
	}
	if err := s.controller.Flush(); err != nil {
		return err
	}
	for {
		// Without this, the limit for the last line would end the answer while the app
		// writes nothing.
		if err := s.controller.SetWriteDeadline(time.Time{}); err != nil {
			return err
		}
		line, more, err := stream.Next()
		if err != nil {
			return err
		}
		described, began := logLineOf(line), time.Now()
		err = s.send(LogRecord{Line: &described}, more, deafCaller)
		switch took := time.Since(began); {
		case took >= deafCaller:
			return errDeaf
		case err != nil:
			return err
		case took >= slowCaller:
			return errTooSlow
		}
	}
}

// send sends a record, at once unless more follow. It gives up after a limit.
func (s recordSender) send(record LogRecord, more bool, limit time.Duration) error {
	if err := s.controller.SetWriteDeadline(time.Now().Add(limit)); err != nil {
		return err
	}
	if err := s.records.Encode(record); err != nil || more {
		return err
	}
	return s.controller.Flush()
}

// end tells the caller why nothing else comes.
func (s recordSender) end(why *Error) {
	_ = s.send(LogRecord{End: why}, false, lastRecord) //nolint:errcheck // it fails when the caller left, and nobody is there to tell
}
