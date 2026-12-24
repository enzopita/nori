package api

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/danielgtaylor/huma/v2"

	"github.com/enzopita/nori/internal/app"
	"github.com/enzopita/nori/internal/project"
)

// Limits of one request for a log.
const (
	// LogMaxLines is how many lines an answer has at most.
	LogMaxLines = app.MaxLogLines
)

// LogStream is where an app wrote a line.
type LogStream string

// Schema lists the streams.
func (LogStream) Schema(huma.Registry) *huma.Schema { return enumOf(app.Stdout, app.Stderr) }

// LogPosition is a place in the log of an app.
type LogPosition string

// Schema describes the positions that the API accepts.
func (LogPosition) Schema(huma.Registry) *huma.Schema { return logPositionRule.schema() }

// check refuses what its rule accepts and no machine gives.
func (p LogPosition) check(location string) error {
	if p == "" {
		return nil
	}
	return InvalidField(location, app.LogPosition(p).Check())
}

// LogLine is a line that an app wrote.
type LogLine struct {
	At        time.Time `json:"at" doc:"When the machine received the line"`
	Stream    LogStream `json:"stream" doc:"Whether the app wrote the line to its standard output or to its standard error"`
	Text      string    `json:"text" doc:"What the app wrote, with every character that controls a terminal. What is not text in UTF-8 is replaced here, and then the line also has base64"`
	Base64    []byte    `json:"base64,omitempty" doc:"Exactly what the app wrote. It is missing if text has that already"`
	Continues bool      `json:"continues,omitempty" doc:"Whether the line goes on. A machine divides a line of more than some thousand characters, and the next part comes in the next line with the same stream and the same container. If there is none, the app ended before the line did"`
	Operation string    `json:"operation" doc:"ID of the operation that gave the app the configuration that it had. For a job, it is the one that ran it"`
	Container string    `json:"container" doc:"ID of the container of the app, which is a new one each time that the app starts"`
}

func logLineOf(l app.LogLine) LogLine {
	line := LogLine{
		At: l.At.UTC(), Stream: LogStream(l.Stream), Text: string(l.Text), Continues: l.Continues, Operation: l.Operation, Container: l.Container,
	}
	if !utf8.Valid(l.Text) {
		line.Text, line.Base64 = strings.ToValidUTF8(line.Text, "\uFFFD"), l.Text
	}
	return line
}

// Logs are lines of the log of an app.
type Logs struct {
	Lines  []LogLine   `json:"lines" doc:"Lines, the oldest first"`
	Older  LogPosition `json:"older,omitempty" doc:"Value of before that shows the lines right before these ones. It is missing if there are none"`
	Newest LogPosition `json:"newest" doc:"Value of after with which following the log goes on from these lines"`
}

// LogSource is what a request for a log says of whose log it is.
type LogSource struct {
	Project   ProjectName `path:"project" doc:"Name of the project"`
	App       AppName     `path:"app" doc:"Name of the app"`
	Revision  int64       `query:"revision" minimum:"1" doc:"Show only what the app wrote with this revision. For a job, that is each time that it ran with it, up to the last 1000"`
	Operation OperationID `query:"operation" doc:"Show only what the app wrote with the configuration that this operation gave to it, also if the operation failed. For a job, show only what it wrote when this operation ran it"`
}

func (s LogSource) check() error {
	if s.Revision != 0 && s.Operation != "" {
		return InvalidField("query.operation", errors.New("a revision has the lines of its own operation, so only one of them can be chosen"))
	}
	return nil
}

// refused returns why a request for a log failed, as the API says it.
func (s LogSource) refused(err error) error {
	if errors.Is(err, project.ErrNoConfiguration) {
		return InvalidField("query.operation", project.ErrNoConfiguration)
	}
	return err
}

func (s LogSource) source() project.LogSource {
	return project.LogSource{Revision: s.Revision, Operation: string(s.Operation)}
}

// logFailures are the ways in which nobody gets a log.
var logFailures = []failure{projectNotFound, appNotFound, revisionNotFound, operationNotFound, machineOffline, logsUnreadable}

func (r routes) registerLogs() {
	type response struct{ Body Logs }
	register(r.api, huma.Operation{
		OperationID: "read-logs",
		Method:      http.MethodGet,
		Path:        ProjectsPath + "/{project}/apps/{app}/logs",
		Summary:     "Show the newest lines that an app wrote",
		Description: "The machine of the app keeps the lines, and the server does not. An app can write a secret, and whoever can read the project sees it here.",
	}, logFailures, func(ctx context.Context, request *struct {
		LogSource
		Lines  int         `query:"lines" minimum:"1" maximum:"1000" default:"100" doc:"How many lines to show at most. The answer has fewer if they are long"`
		Since  time.Time   `query:"since" doc:"Show no line that is older"`
		Before LogPosition `query:"before" doc:"Show only what comes before this position, which is the older of another answer"`
	},
	) (*response, error) {
		if err := request.check(); err != nil {
			return nil, err
		}
		if err := request.Before.check("query.before"); err != nil {
			return nil, err
		}
		found, err := r.projects.Logs(ctx, identityFrom(ctx), string(request.Project), string(request.App), project.LogQuery{
			LogSource: request.source(),
			Since:     request.Since, Before: app.LogPosition(request.Before), Lines: request.Lines,
		})
		if err != nil {
			return nil, request.refused(err)
		}
		return &response{Body: Logs{Lines: each(found.Lines, logLineOf), Older: LogPosition(found.Older), Newest: LogPosition(found.Newest)}}, nil
	})
}
