package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/spf13/cobra"
	"golang.org/x/term"
)

var errNoToken = errors.New("no access token was given")

// readToken reads an access token from the terminal, without showing it, or
// from standard input when a script provides it. It is never an argument,
// because arguments stay in the shell history.
func readToken(command *cobra.Command) (string, error) {
	input, err := readInput(command)
	if err != nil {
		return "", err
	}
	token := strings.TrimSpace(string(input))
	if token == "" {
		return "", errNoToken
	}
	return token, nil
}

var (
	// errNeedsYes means that nobody can be asked.
	errNeedsYes = errors.New("this asks first, and there is no terminal to ask in. To go on without asking, use --yes")
	// errNotConfirmed means that the person was asked, and did not say yes.
	errNotConfirmed = errors.New("nothing changed, because the answer was not yes")
)

// confirm asks the person at the terminal, and reports whether the answer is yes.
// It returns errNeedsYes if there is no terminal.
func confirm(command *cobra.Command, question string) (bool, error) {
	file, ok := command.InOrStdin().(*os.File)
	if !ok || !term.IsTerminal(int(file.Fd())) {
		return false, errNeedsYes
	}
	line, err := readLine(command, file, question+" [y/N] ")
	if errors.Is(err, io.EOF) {
		line, err = "", nil // Ctrl+D
	}
	if err != nil {
		return false, err
	}
	answer := strings.ToLower(strings.TrimSpace(line))
	return answer == "y" || answer == "yes", nil
}

// maxInput is far more than an access token takes, and far less than what
// would fill the memory.
const maxInput = 4096

func readInput(command *cobra.Command) ([]byte, error) {
	stdin := command.InOrStdin()
	file, ok := stdin.(*os.File)
	if !ok || !term.IsTerminal(int(file.Fd())) {
		return waitFor(command.Context(), func() ([]byte, error) { return io.ReadAll(io.LimitReader(stdin, maxInput)) })
	}
	input, err := readHiddenLine(command, file, "Access token: ")
	if errors.Is(err, io.EOF) {
		return nil, errNoToken // Ctrl+C or Ctrl+D
	}
	return input, err
}

// readHiddenLine asks the person at a terminal for a line, without showing it. It returns
// io.EOF if they gave up, with Ctrl+C or Ctrl+D.
func readHiddenLine(command *cobra.Command, file *os.File, question string) ([]byte, error) {
	// The terminal stops showing what is typed before it asks, and shows it
	// again however the reading ends.
	terminal := int(file.Fd())
	before, err := term.MakeRaw(terminal)
	if err != nil {
		return nil, err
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
		return []byte(line), nil
	})
	if restoreErr := term.Restore(terminal, before); restoreErr != nil {
		return nil, errors.Join(err, restoreErr)
	}
	if err != nil {
		// The error goes below what was asked, and matters more than this line.
		fmt.Fprintln(stderr) //nolint:errcheck // see above
		return nil, err
	}
	return input, nil
}

// readLine asks the person at a terminal for a line. It returns io.EOF if they gave up,
// with Ctrl+D.
func readLine(command *cobra.Command, file *os.File, question string) (string, error) {
	if _, err := io.WriteString(command.ErrOrStderr(), question); err != nil {
		return "", err
	}
	line, err := waitFor(command.Context(), func() ([]byte, error) {
		line := make([]byte, maxInput)
		n, err := file.Read(line) // a terminal gives one line at a time
		return line[:n], err
	})
	return strings.TrimRight(string(line), "\r\n"), err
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
