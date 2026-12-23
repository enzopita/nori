package link

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/enzopita/nori/internal/app"
)

const (
	logsPath = appsPath + "/{app}/logs"
	// logsTimeout is how long an agent has to find the lines that the server asks for.
	// The journal can be large, and the disk slow.
	logsTimeout = 15 * time.Second
)

// The parameters of a query.
const (
	operationParameter = "operation"
	sinceParameter     = "since"
	beforeParameter    = "before"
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
		operationParameter: {query.Operation},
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
		App: r.PathValue("app"), Operation: parameters.Get(operationParameter),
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
