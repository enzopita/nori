package app_test

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/enzopita/nori/internal/app"
)

func TestHiddenValueIsNotPrinted(t *testing.T) {
	t.Parallel()
	const value = "hunter2"
	inside := struct{ Password app.Hidden }{value}
	for _, format := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%d"} {
		for name, printed := range map[string]string{
			"alone":    fmt.Sprintf(format, app.Hidden(value)),
			"inside":   fmt.Sprintf(format, inside),
			"in a map": fmt.Sprintf(format, map[string]app.Hidden{"password": value}),
			"in error": fmt.Errorf("refused "+format, app.Hidden(value)).Error(),
		} {
			t.Run(name+" with "+format, func(t *testing.T) {
				t.Parallel()
				if strings.Contains(printed, value) {
					t.Errorf("it is printed as %q", printed)
				}
				if strings.Contains(printed, fmt.Sprintf("%x", value)) {
					t.Errorf("its bytes are printed as %q", printed)
				}
			})
		}
	}
	var log bytes.Buffer
	for _, logger := range []*slog.Logger{slog.New(slog.NewTextHandler(&log, nil)), slog.New(slog.NewJSONHandler(&log, nil))} {
		logger.Error("refused", "password", app.Hidden(value), "error", errors.New("no"))
	}
	if strings.Contains(log.String(), value) {
		t.Errorf("the log has %s", log.String())
	}
}
