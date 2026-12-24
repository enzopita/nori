package app

import (
	"errors"
	"regexp"
	"strings"
	"time"
)

// LogSource says whose log it is.
type LogSource struct {
	App string // ID
	// Operations are the IDs of the ones whose mark the lines have: each one gave the app
	// its configuration, or ran the job. There are none for everything that the app wrote.
	Operations []string
}

// MaxLogOperations is of how many operations a request can ask for the lines at once.
const MaxLogOperations = 1000

// LogQuery says which lines of a log to read: the newest ones of those that it
// allows.
type LogQuery struct {
	LogSource
	Since  time.Time   // none that is older, unless this is zero
	Before LogPosition // none from there on, unless this is empty
	Lines  int         // at most so many, from 1 to MaxLogLines
}

// Limits of one request for a log. The text of the lines has MaxLogText at most, or
// a line that has more on its own.
const (
	MaxLogLines = 1000
	MaxLogText  = 256 << 10
	// MaxLineText is more than conmon gives at once: it divides what is longer.
	MaxLineText = 32 << 10
)

// LogPosition is a place in the log of an app, right after a line of it. Only the
// machine that gave it knows where it is.
type LogPosition string

// LogPositionPattern takes a cursor of the journal of systemd, which is what a
// position is. Only Check knows how many digits each part has.
var LogPositionPattern = regexp.MustCompile("^s=[0-9a-f]+;i=[0-9a-f]+;b=[0-9a-f]+;m=[0-9a-f]+;t=[0-9a-f]+;x=[0-9a-f]+$")

var errLogPosition = errors.New("it is not a position in a log, which only the answer to a request for one has")

// Check returns why no machine gives a position like this, if none does.
func (p LogPosition) Check() error {
	if !LogPositionPattern.MatchString(string(p)) {
		return errLogPosition
	}
	for part := range strings.SplitSeq(string(p), ";") {
		name, value, _ := strings.Cut(part, "=")
		isID := name == "s" || name == "b" // the others are numbers
		if isID && len(value) != 32 || !isID && len(value) > 16 {
			return errLogPosition
		}
	}
	return nil
}

// LogStream is where an app wrote something.
type LogStream string

// The streams.
const (
	Stdout LogStream = "stdout"
	Stderr LogStream = "stderr"
)

// LogLine is a line that an app wrote, or a part of a long one.
type LogLine struct {
	At     time.Time `json:"at"`
	Stream LogStream `json:"stream"`
	Text   []byte    `json:"text"` // exactly as the app wrote it, without the end of the line
	// Continues says that the line did not end there. The next part, if there is one,
	// has the same stream and the same container.
	Continues bool   `json:"continues,omitempty"`
	Operation string `json:"operation"` // ID of the one that gave the app its configuration, or that ran the job
	Container string `json:"container"` // ID, which is another one each time that the app starts
}

// Logs are lines of the log of an app, the oldest first.
type Logs struct {
	Lines []LogLine `json:"lines"`
	// Older is the position before which there are more lines that the query allows,
	// or empty if there are none.
	Older LogPosition `json:"older,omitempty"`
	// Newest is where to go on from to get every line that is not here yet.
	Newest LogPosition `json:"newest"`
}

// ErrLogsUnreadable means that a machine cannot read what its apps wrote.
var ErrLogsUnreadable = errors.New("the machine cannot read the logs of its apps. To find out how to solve it, run there, as the user of the agent: nori doctor")

var hexadecimal = regexp.MustCompile("^[0-9a-f]+$")

func isContainerID(text string) bool {
	return len(text) >= 12 && len(text) <= 64 && hexadecimal.MatchString(text)
}

// Check returns why the line is not one that an agent sends, if it is not. Someone
// else can control the machine that sent it. The text can be anything.
func (l LogLine) Check() error {
	switch {
	case l.Stream != Stdout && l.Stream != Stderr:
		return errors.New("a line of a log has a stream that nobody knows")
	case len(l.Text) > MaxLineText:
		return errors.New("a line of a log is too long")
	case !IsID(l.Operation):
		return errors.New("a line of a log has no operation")
	case !isContainerID(l.Container):
		return errors.New("a line of a log has no container")
	case l.At.Year() < 1970 || l.At.Year() > 9999:
		return errors.New("a line of a log has no time")
	}
	return nil
}

// Check returns why the lines are not an answer to the query, if they are not.
func (l Logs) Check(query LogQuery) error {
	if len(l.Lines) > query.Lines {
		return errors.New("a log has more lines than the server asked for")
	}
	for i := range l.Lines {
		if err := l.Lines[i].Check(); err != nil {
			return err
		}
	}
	if err := l.Newest.Check(); err != nil {
		return err
	}
	if l.Older == "" {
		return nil
	}
	return l.Older.Check()
}
