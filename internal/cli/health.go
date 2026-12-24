package cli

import (
	"fmt"
	"reflect"
	"strings"
	"unicode/utf8"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/enzopita/nori/internal/api"
	"github.com/enzopita/nori/internal/app"
)

// healthFlags are the flags of the health check of an app, with the names that Docker
// gives them.
type healthFlags struct {
	command                        string
	interval, timeout, startPeriod string
	retries                        int
	disabled                       bool
}

func (h *healthFlags) addTo(command *cobra.Command) {
	flags := command.Flags()
	flags.StringVar(&h.command, "health-cmd", "", `command that ends well if the app works, for the shell of the app ("" for the health check of the image)`)
	flags.StringVar(&h.interval, "health-interval", "", "time from one health check to the next, such as 1m30s (30s without this)")
	flags.StringVar(&h.timeout, "health-timeout", "", "how long a health check can take (30s without this)")
	flags.StringVar(&h.startPeriod, "health-start-period", "", "how long after the container starts a health check that fails does not count (0s without this)")
	flags.IntVar(&h.retries, "health-retries", 0, "how many health checks have to fail in a row for the app to be unhealthy (3 without this)")
	flags.BoolVar(&h.disabled, "no-healthcheck", false, "do without a health check, also without the one of the image")
	for _, other := range []string{"health-cmd", "health-interval", "health-timeout", "health-start-period", "health-retries"} {
		command.MarkFlagsMutuallyExclusive("no-healthcheck", other)
	}
}

// apply changes the health check of a document. What nobody gave stays as it is.
func (h *healthFlags) apply(flags *pflag.FlagSet, document *app.Document) error {
	if !utf8.ValidString(h.command) {
		return api.InvalidField("body.document.health_check.test", app.ErrNotUnicode)
	}
	var check app.HealthCheck
	if document.HealthCheck != nil {
		check = *document.HealthCheck
	}
	flags.Visit(func(given *pflag.Flag) {
		switch given.Name {
		case "health-cmd":
			check.Disabled, check.Test = false, nil
			if h.command != "" {
				check.Test = []string{"CMD-SHELL", h.command}
			}
		case "health-interval":
			check.Interval = h.interval
		case "health-timeout":
			check.Timeout = h.timeout
		case "health-start-period":
			check.StartPeriod = h.startPeriod
		case "health-retries":
			check.Retries = h.retries
		case "no-healthcheck":
			if h.disabled {
				check = app.HealthCheck{}
			}
			check.Disabled = h.disabled
		}
	})
	document.HealthCheck = &check
	if reflect.ValueOf(check).IsZero() {
		document.HealthCheck = nil
	}
	return nil
}

// shownReadiness is how a person reads when an app is ready, and what happens if it is
// not.
func shownReadiness(document app.Document) string {
	text := shownHealthCheck(document.HealthCheck)
	if document.ReadyTimeout != "" {
		text += "Ready within: " + shownText(document.ReadyTimeout) + "\n"
	}
	if document.StayAfterFailure {
		text += "After a change that does not become ready: stays\n"
	}
	return text
}

// shownHealthCheck is how a person reads the health check that an app has in its
// document.
func shownHealthCheck(check *app.HealthCheck) string {
	if check == nil {
		return ""
	}
	if check.Disabled {
		return "Health check: none, not even the one of the image\n"
	}
	texts := make([]string, len(check.Test))
	for i, text := range check.Test {
		texts[i] = shownText(text)
	}
	var options strings.Builder
	for _, option := range []struct{ name, text string }{
		{"every", check.Interval}, {"for at most", check.Timeout}, {"after", check.StartPeriod},
	} {
		if option.text != "" {
			fmt.Fprintf(&options, ", %s %s", option.name, option.text)
		}
	}
	if check.Retries != 0 {
		options.WriteString(", unhealthy after " + amountOf(check.Retries, "failure"))
	}
	return fmt.Sprintf("Health check: %s%s\n", strings.Join(texts, " "), options.String())
}
