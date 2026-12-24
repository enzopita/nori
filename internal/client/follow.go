package client

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/enzopita/nori/internal/api"
)

// FollowLogs gives to each the lines that the app with a name of a project writes after
// a position, or from now on without one, as it writes them. It also says whether
// more of the answer is here already, which can be another line, a part of one, or the end.
// It goes on until ctx is done, each fails, or the server ends it, and returns why.
func (c *Client) FollowLogs(ctx context.Context, project, name string, source LogSource, after api.LogPosition, each func(line api.LogLine, more bool) error) error {
	path, err := pathOf(appPath+"/logs/follow", []segment{api.ProjectName(project), api.AppName(name)})
	if err != nil {
		return err
	}
	parameters := source.parameters()
	if after != "" {
		parameters.Set("after", string(after))
	}
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	response, err := c.open(ctx, stop, path+"?"+parameters.Encode())
	if err != nil {
		return err
	}
	defer response.Body.Close()
	received := bufio.NewReader(response.Body)
	for {
		text, err := received.ReadBytes('\n')
		if err != nil {
			if errors.Is(err, io.EOF) {
				err = io.ErrUnexpectedEOF // the server says when it ends
			}
			return c.disconnected(false, err)
		}
		var record api.LogRecord
		if err := json.Unmarshal(text, &record); err != nil {
			return fmt.Errorf("%w: %s sent it", ErrUnexpectedAnswer, c.address)
		}
		switch {
		case record.End != nil:
			return c.explain(record.End)
		case record.Line != nil:
			if err := each(*record.Line, received.Buffered() > 0); err != nil {
				return err
			}
		}
	}
}

// open asks the server for an answer that goes on for as long as the caller wants. Only
// its beginning has a limit of time, after which open calls stop.
func (c *Client) open(ctx context.Context, stop context.CancelFunc, path string) (*http.Response, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+c.address+path, http.NoBody)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Authorization", "Bearer "+c.token)
	unlimited := c.http
	unlimited.Timeout = 0
	late := time.AfterFunc(c.http.Timeout, stop)
	response, err := unlimited.Do(request)
	if !late.Stop() {
		if err == nil {
			_ = response.Body.Close() //nolint:errcheck // stop ended it
		}
		return nil, c.disconnected(false, context.DeadlineExceeded)
	}
	if err != nil {
		return nil, c.disconnected(false, withoutURL(err))
	}
	if response.StatusCode != http.StatusOK {
		defer response.Body.Close()
		return nil, c.refusal(response)
	}
	return response, nil
}
