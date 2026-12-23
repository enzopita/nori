package agent

import (
	"context"
	"errors"

	"github.com/enzopita/nori/internal/app"
	"github.com/enzopita/nori/internal/podman"
)

func (o *operations) Logs(ctx context.Context, query app.LogQuery) (app.Logs, error) {
	if err := checkSource(query.LogSource); err != nil {
		return app.Logs{}, err
	}
	if query.Lines < 1 || query.Lines > app.MaxLogLines {
		return app.Logs{}, errors.New("the server asked for more lines of a log than an answer has")
	}
	if query.Before != "" {
		if err := query.Before.Check(); err != nil {
			return app.Logs{}, err
		}
	}
	return podman.Logs(ctx, query)
}

// checkSource returns why no log is of a source that the server asked for, if none
// can be. The agent trusts nothing that the server says.
func checkSource(source app.LogSource) error {
	if !app.IsID(source.App) || source.Operation != "" && !app.IsID(source.Operation) {
		return errors.New("the server asked for a log with an ID that it does not create")
	}
	return nil
}
