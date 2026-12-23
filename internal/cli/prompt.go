package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"unicode/utf8"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/enzopita/nori/internal/app"
	"github.com/enzopita/nori/internal/trust"
)

var errNoToken = errors.New("no access token was given")

// readToken reads an access token, as readHidden does.
func readToken(command *cobra.Command) (string, error) {
	const longest = 4096 // bytes, which is far more than an access token has
	input, err := readHidden(command, "Access token: ", longest)
	switch {
	case errors.Is(err, errNothingGiven):
		return "", errNoToken
	case errors.Is(err, errTooLong), errors.Is(err, errNotText):
		return "", trust.ErrNotCredential
	case err != nil:
		return "", err
	}
	token := strings.TrimSpace(string(input))
	if token == "" {
		return "", errNoToken
	}
	return token, nil
}

// What is wrong with a value that a person or a script gave, without the value.
var (
	errNothingGiven = errors.New("nothing was given")
	errTooLong      = errors.New("it is too long")
	errNotText      = errors.New("it is not text in UTF-8")
)

// readHidden asks for a value that nobody else may see, such as a password, in the
// terminal, without showing what is typed. When a script provides the value, it
// reads the whole standard input. A line break at the end, which echo and most
// editors add, is not part of the value.
//
// The value is never an argument: arguments stay in the shell history, and other
// users can see the ones of a program that runs. A command checks all that it can
// before it asks.
//
// It returns errNothingGiven, errTooLong if the value has more bytes than the limit,
// or errNotText, because JSON would change what is not text.
func readHidden(command *cobra.Command, question string, limit int) (app.Hidden, error) {
	return readExactly(command, question, limit, withoutLineBreak)
}

// readExactly does what readHidden says, and takes out of the text only what trim
// does.
func readExactly(command *cobra.Command, question string, limit int, trim func(string) string) (app.Hidden, error) {
	input, err := readInput(command, question, limit+len("\r\n"))
	if err != nil {
		return "", err
	}
	text := trim(string(input))
	switch {
	case text == "":
		return "", errNothingGiven
	case len(text) > limit:
		return "", fmt.Errorf("%w: it has more than %d bytes", errTooLong, limit)
	case !utf8.ValidString(text):
		return "", errNotText
	}
	return app.Hidden(text), nil
}

// withoutLineBreak takes out the line break at the end of a text, if there is one.
func withoutLineBreak(text string) string {
	return strings.TrimSuffix(strings.TrimSuffix(text, "\n"), "\r")
}

var (
	// errNeedsYes means that nobody can be asked.
	errNeedsYes = errors.New("this asks first, and there is no terminal to ask in. To go on without asking, use --yes")
	// errNotConfirmed means that the person was asked, and did not say yes.
	errNotConfirmed = errors.New("nothing changed, because the answer was not yes")
)

// consent returns nil once a person agreed to a change: yes says that they did before, and
// otherwise they have to say yes to each question. A command that asks calls it before it
// sends the change, whatever it read. The refusal is why the server would not make the
// change now. Then nobody is asked, and nothing is sent either: the server could have no
// reason to refuse it anymore, and the person never agreed.
func consent(command *cobra.Command, yes bool, refusal error, questions ...string) error {
	if yes {
		return nil
	}
	if refusal != nil {
		return refusal
	}
	for _, question := range questions {
		confirmed, err := confirm(command, question)
		if err != nil {
			return err
		}
		if !confirmed {
			return errNotConfirmed
		}
	}
	return nil
}

// terminalOf returns the terminal of the command, if a person can answer there.
func terminalOf(command *cobra.Command) (*os.File, bool) {
	file, ok := command.InOrStdin().(*os.File)
	return file, ok && term.IsTerminal(int(file.Fd()))
}

// confirm asks the person at the terminal, and reports whether the answer is yes.
// It returns errNeedsYes if there is no terminal.
func confirm(command *cobra.Command, question string) (bool, error) {
	terminal, canAsk := terminalOf(command)
	if !canAsk {
		return false, errNeedsYes
	}
	line, err := readLine(command, terminal, question+" [y/N] ")
	if errors.Is(err, io.EOF) {
		line, err = "", nil // Ctrl+D
	}
	if err != nil {
		return false, err
	}
	answer := strings.ToLower(strings.TrimSpace(line))
	return answer == "y" || answer == "yes", nil
}

// typedLimit is how many characters a terminal takes, with the end of the line. It drops
// the ones after them without a word.
const typedLimit = 4096

// checkTyped returns errTooLong if the terminal may have dropped a part of a line.
func checkTyped(line string) error {
	if utf8.RuneCountInString(line) >= typedLimit-1 {
		return fmt.Errorf("%w to type it", errTooLong)
	}
	return nil
}

// readInput returns what a person types after a question, or the standard input if
// it is not a terminal. If that has more bytes than the limit, it returns one more
// than the limit.
func readInput(command *cobra.Command, question string, limit int) ([]byte, error) {
	terminal, canAsk := terminalOf(command)
	if !canAsk {
		return waitFor(command.Context(), func() ([]byte, error) {
			return io.ReadAll(io.LimitReader(command.InOrStdin(), int64(limit)+1))
		})
	}
	line, err := readHiddenLine(command, terminal, question)
	switch {
	case errors.Is(err, io.EOF):
		return nil, errNothingGiven // Ctrl+C or Ctrl+D
	case errors.Is(err, errTooLong):
		return nil, fmt.Errorf("%w: use standard input", err)
	case err != nil:
		return nil, err
	default:
		return []byte(line), nil
	}
}

// readHiddenLine asks the person at a terminal for a line, without showing it. It returns
// io.EOF if they gave up, with Ctrl+C or Ctrl+D, or errTooLong.
func readHiddenLine(command *cobra.Command, file *os.File, question string) (string, error) {
	// The terminal stops showing what is typed before it asks, and shows it
	// again however the reading ends.
	terminal := int(file.Fd())
	before, err := term.MakeRaw(terminal)
	if err != nil {
		return "", err
	}
	stderr := command.ErrOrStderr()
	prompt := term.NewTerminal(struct {
		io.Reader
		io.Writer
	}{file, stderr}, "")
	input, err := waitFor(command.Context(), func() ([]byte, error) {
		// The terminal would not say that it could not ask.
		if _, err := io.WriteString(stderr, question); err != nil {
			return nil, err
		}
		line, err := prompt.ReadPassword("")
		// A line that was pasted comes with an error that only says so.
		if err != nil && !errors.Is(err, term.ErrPasteIndicator) {
			return nil, err
		}
		if err := checkTyped(line); err != nil {
			return nil, err
		}
		return []byte(line), nil
	})
	if restoreErr := term.Restore(terminal, before); restoreErr != nil {
		return "", errors.Join(err, restoreErr)
	}
	if err != nil {
		// The error goes below what was asked, and matters more than this line.
		fmt.Fprintln(stderr) //nolint:errcheck // see above
		return "", err
	}
	return string(input), nil
}

// readLine asks the person at a terminal for a line, which it shows. It returns io.EOF if
// they gave up, with Ctrl+D, or errTooLong.
func readLine(command *cobra.Command, file *os.File, question string) (string, error) {
	if _, err := io.WriteString(command.ErrOrStderr(), question); err != nil {
		return "", err
	}
	input, err := waitFor(command.Context(), func() ([]byte, error) {
		line := make([]byte, 4*typedLimit) // each character has up to 4 bytes
		n, err := file.Read(line)          // a terminal gives one line at a time
		if err != nil {
			return nil, err
		}
		return line[:n], nil
	})
	if err != nil {
		return "", err
	}
	line := strings.TrimRight(string(input), "\r\n")
	if err := checkTyped(line); err != nil {
		return "", err
	}
	return line, nil
}

// waitFor returns what read returns, or why ctx ended before it did. A read
// cannot be canceled, so it is left behind.
func waitFor(ctx context.Context, read func() ([]byte, error)) ([]byte, error) {
	type result struct {
		input []byte
		err   error
	}
	done := make(chan result, 1)
	go func() {
		input, err := read()
		done <- result{input, err}
	}()
	select {
	case r := <-done:
		if r.err != nil {
			return nil, r.err
		}
		return r.input, nil
	case <-ctx.Done():
		return nil, context.Cause(ctx)
	}
}
