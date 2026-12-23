package app

import (
	"errors"
	"slices"
	"strings"
	"time"
	"unicode"
)

// HealthCheck is a command that says whether an app works. Podman runs it in the app
// again and again.
type HealthCheck struct {
	Disabled bool `json:"disabled,omitempty" doc:"Whether the app has no health check, not even the one of its image. It takes no other option then"`
	// Test is as a person wrote it. Command says what runs.
	Test        []string `json:"test,omitempty" maxItems:"1000" doc:"What runs in the app, and ends with the exit code 0 if the app works. As in Docker, it is CMD with a program and its arguments, or CMD-SHELL with one text for the shell of the app. In each text, $${ becomes ${, and any other ${ is refused, because it is kept for secrets. All of them have at most 16 KiB together"`
	Interval    string   `json:"interval,omitempty" minLength:"1" maxLength:"64" doc:"How long the machine waits from one check to the next, such as 1m30s, from 1 second to 1 day. Without it, 30 seconds. While Nori waits for the app to become ready, it also checks more often"`
	Timeout     string   `json:"timeout,omitempty" minLength:"1" maxLength:"64" doc:"How long a check can take before it counts as failed, from 1 second to 1 day. Without it, 30 seconds"`
	StartPeriod string   `json:"start_period,omitempty" minLength:"1" maxLength:"64" doc:"For how long after the start of its container the checks that fail do not make the app unhealthy, up to 1 day. Without it, 0s"`
	Retries     int      `json:"retries,omitempty" minimum:"1" maximum:"1000" doc:"How many checks have to fail in a row for the app to be unhealthy. Without it, 3"`
}

// HealthTimes are the times of a health check. One that is zero was not chosen.
type HealthTimes struct{ Interval, Timeout, StartPeriod time.Duration }

const (
	// maxTest is how many bytes the command of a health check can have. Podman gets it
	// in one argument, where JSON can write each byte in six.
	maxTest    = 16 << 10
	maxRetries = 1000
	// maxTime is the longest time that a document can have.
	maxTime = 24 * time.Hour
)

var (
	errDisabledCheck = errors.New("a health check that is disabled has no other option")
	errNoTest        = errors.New("a health check needs a command to run, also to change only the times of the one of the image")
	errTest          = errors.New("it is not a health check, which is CMD with a program and its arguments, or CMD-SHELL with one text for the shell of the app")
	errPodmanWord    = errors.New("a program with this name needs its path, because Podman takes the words CMD, CMD-SHELL and NONE for something else")
	errSpaceInTest   = errors.New("a program without arguments cannot have a space in its name, because Podman takes what follows it for an argument")
	errLongTest      = errors.New("it has more than 16 KiB. A longer one has to be a script in the image")
	errCheckTime     = errors.New("it is not a time, such as 1m30s, in whole seconds, from 1 second to 1 day")
	errStartPeriod   = errors.New("it is not a time, such as 1m30s, in whole seconds, up to 1 day")
	errRetries       = errors.New("it goes from 1 to 1000")
)

// Command returns the program that the health check runs, with its arguments, or nil if
// it is disabled. It returns an InvalidError if no app can have the test.
func (h HealthCheck) Command() ([]string, error) {
	const option = "health_check.test"
	const program, shell = "CMD", "CMD-SHELL"
	if h.Disabled {
		return nil, nil
	}
	if len(h.Test) == 0 {
		return nil, InvalidError{option, errNoTest}
	}
	kind, texts := h.Test[0], h.Test[1:]
	if len(texts) == 0 || texts[0] == "" || (kind != program && kind != shell) || (kind == shell && len(texts) > 1) {
		return nil, InvalidError{option, errTest}
	}
	command, size := make([]string, 0, len(texts)+2), 0
	if kind == shell {
		command = append(command, "/bin/sh", "-c") // as Docker does
	}
	for _, written := range texts {
		text, err := unescape(written)
		if err != nil {
			return nil, InvalidError{option, err}
		}
		command, size = append(command, text), size+len(text)
	}
	if size > maxTest {
		return nil, InvalidError{option, errLongTest}
	}
	if kind == program && slices.Contains([]string{"CMD", "CMD-SHELL", "NONE"}, strings.ToUpper(command[0])) {
		return nil, InvalidError{option, errPodmanWord}
	}
	if len(command) == 1 && strings.ContainsFunc(command[0], unicode.IsSpace) {
		return nil, InvalidError{option, errSpaceInTest}
	}
	return command, nil
}

// Times returns the times that a person chose, or an InvalidError.
func (h HealthCheck) Times() (HealthTimes, error) {
	interval, ok := parseTime(h.Interval, time.Second)
	if !ok {
		return HealthTimes{}, InvalidError{"health_check.interval", errCheckTime}
	}
	timeout, ok := parseTime(h.Timeout, time.Second)
	if !ok {
		return HealthTimes{}, InvalidError{"health_check.timeout", errCheckTime}
	}
	startPeriod, ok := parseTime(h.StartPeriod, 0)
	if !ok {
		return HealthTimes{}, InvalidError{"health_check.start_period", errStartPeriod}
	}
	return HealthTimes{interval, timeout, startPeriod}, nil
}

// check returns an InvalidError if no app can have the health check.
func (h HealthCheck) check() error {
	times := h.Interval + h.Timeout + h.StartPeriod
	if h.Disabled && (len(h.Test) > 0 || times != "" || h.Retries != 0) {
		return InvalidError{"health_check", errDisabledCheck}
	}
	if _, err := h.Command(); err != nil {
		return err
	}
	if _, err := h.Times(); err != nil {
		return err
	}
	if h.Retries < 0 || h.Retries > maxRetries {
		return InvalidError{"health_check.retries", errRetries}
	}
	return nil
}

// minReadyTime is the least that an app without a health check needs to become ready.
const minReadyTime = 10 * time.Second

var errReadyTime = errors.New("it is not a time, such as 5m, in whole seconds, from 10 seconds to 1 day")

// ReadyTime reads how long an app has to become ready, as a document has it. It is zero
// if nobody chose it.
func ReadyTime(text string) (time.Duration, error) {
	chosen, ok := parseTime(text, minReadyTime)
	if !ok {
		return 0, errReadyTime
	}
	return chosen, nil
}

// parseTime reads a time that a person wrote, in whole seconds, and reports whether it
// is long enough and not too long. An empty text is zero: nobody chose the time.
func parseTime(text string, least time.Duration) (parsed time.Duration, ok bool) {
	if text == "" {
		return 0, true
	}
	parsed, err := time.ParseDuration(text)
	if err != nil || parsed < least || parsed > maxTime || parsed%time.Second != 0 {
		return 0, false
	}
	return parsed, true
}
