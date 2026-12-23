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
	Test        []string `json:"test,omitempty" maxItems:"1000" doc:"What runs in the app, and ends with the exit code 0 if the app works. As in Docker, it is CMD with a program and its arguments, or CMD-SHELL with one text for the shell of the app. In each text but the name of the program after CMD, ${NAME} becomes the value of the secret NAME of the project, which every user of the machine can then see, and $${ becomes ${. Any other ${ is refused. All of them have at most 16 KiB together, with the values of the secrets"`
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

// ErrSecretCheck is why no app can have a secret in the name of the program of its health
// check. An import says it in its own words, as ErrSecretProgram.
var ErrSecretCheck = errors.New("the name of the program of a health check cannot have a secret, because it is in the logs of the machine if the program cannot run. Give it the secret in an argument, or in a variable or a file of the app that it reads")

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

const testOption = "health_check.test"

// The kinds of a test, as Docker names them.
const (
	forProgram = "CMD"
	forShell   = "CMD-SHELL"
)

// IsLogged reports whether the journal of the machine can get a text of a test, by its
// kind and its place after the kind, from 1 on. If the program of a check cannot run, some
// versions of Podman write its name there each time that they try. Nothing writes the
// arguments, or the text for the shell, whose program is always the same.
func IsLogged(kind string, place int) bool { return kind == forProgram && place == 1 }

// Command returns the program that the health check runs, with its arguments and the
// values of the secrets, or nil if it is disabled. It returns an InvalidError if no app
// can have the test.
func (h HealthCheck) Command(secrets map[string]Hidden) ([]Hidden, error) {
	texts, err := h.parseTest()
	if err != nil || h.Disabled {
		return nil, err
	}
	// The size comes first, because a short text can ask for the same secret many times.
	if err := checkTest(texts, sizesOf(secrets)); err != nil {
		return nil, err
	}
	command := h.fill(texts, secrets)
	if err := checkProgram(command); err != nil {
		return nil, err
	}
	return command, nil
}

// fill returns the command of a test with the values of the secrets.
func (h HealthCheck) fill(texts []template, secrets map[string]Hidden) []Hidden {
	command := make([]Hidden, 0, len(texts)+2)
	if h.Test[0] == forShell {
		command = append(command, "/bin/sh", "-c") // as Docker does
	}
	for _, text := range texts {
		command = append(command, text.fill(secrets).Text)
	}
	return command
}

// checkProgram returns an InvalidError if Podman would take the program of a command for
// something else.
func checkProgram(command []Hidden) error {
	program := string(command[0])
	if slices.Contains([]string{"CMD", "CMD-SHELL", "NONE"}, strings.ToUpper(program)) {
		return InvalidError{testOption, errPodmanWord}
	}
	if len(command) == 1 && strings.ContainsFunc(program, unicode.IsSpace) {
		return InvalidError{testOption, errSpaceInTest}
	}
	return nil
}

// parseTest reads the texts that come after the kind of the test, or none if it is
// disabled. It returns an InvalidError if the test is wrong whatever the secrets are.
func (h HealthCheck) parseTest() ([]template, error) {
	if h.Disabled {
		return nil, nil
	}
	if len(h.Test) == 0 {
		return nil, InvalidError{testOption, errNoTest}
	}
	kind, written := h.Test[0], h.Test[1:]
	if len(written) == 0 || written[0] == "" || (kind != forProgram && kind != forShell) || (kind == forShell && len(written) > 1) {
		return nil, InvalidError{testOption, errTest}
	}
	texts := make([]template, 0, len(written))
	for i, text := range written {
		parsed, err := parse(text)
		if err != nil {
			return nil, InvalidError{testOption, err}
		}
		if IsLogged(kind, i+1) && len(parsed.secrets()) > 0 {
			return nil, InvalidError{testOption, ErrSecretCheck}
		}
		texts = append(texts, parsed)
	}
	return texts, nil
}

// checkTest returns an InvalidError if a test uses a secret that sizeOf does not know,
// or if it is too large with the values.
func checkTest(texts []template, sizeOf func(secret string) (int, bool)) error {
	all := 0
	for _, text := range texts {
		size, err := text.size(sizeOf)
		if err != nil {
			return InvalidError{testOption, err}
		}
		all += size
	}
	if all > maxTest {
		return InvalidError{testOption, errLongTest}
	}
	return nil
}

// Times returns the times that a person chose, or an InvalidError.
func (h HealthCheck) Times() (HealthTimes, error) {
	interval, ok := parseTime(h.Interval, time.Second, maxTime)
	if !ok {
		return HealthTimes{}, InvalidError{"health_check.interval", errCheckTime}
	}
	timeout, ok := parseTime(h.Timeout, time.Second, maxTime)
	if !ok {
		return HealthTimes{}, InvalidError{"health_check.timeout", errCheckTime}
	}
	startPeriod, ok := parseTime(h.StartPeriod, 0, maxTime)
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
	texts, err := h.parseTest()
	if err != nil {
		return err
	}
	// Without the values of the secrets, only what the person wrote counts.
	if err := checkTest(texts, func(string) (int, bool) { return 0, true }); err != nil {
		return err
	}
	if !h.Disabled {
		if err := checkProgram(h.fill(texts, nil)); err != nil {
			return err
		}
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
	chosen, ok := parseTime(text, minReadyTime, maxTime)
	if !ok {
		return 0, errReadyTime
	}
	return chosen, nil
}

// parseTime reads a time that a person wrote, in whole seconds, and reports whether it
// is long enough and not too long. An empty text is zero: nobody chose the time.
func parseTime(text string, least, most time.Duration) (parsed time.Duration, ok bool) {
	if text == "" {
		return 0, true
	}
	parsed, err := time.ParseDuration(text)
	if err != nil || parsed < least || parsed > most || parsed%time.Second != 0 {
		return 0, false
	}
	return parsed, true
}
