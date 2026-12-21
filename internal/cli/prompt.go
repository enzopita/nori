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
	var input []byte
	var err error
	if file, ok := command.InOrStdin().(*os.File); ok && term.IsTerminal(int(file.Fd())) {
		input, err = readHidden(command.Context(), int(file.Fd()), command.ErrOrStderr())
	} else {
		input, err = io.ReadAll(command.InOrStdin())
	}
	if err != nil {
		return "", err
	}
	token := strings.TrimSpace(string(input))
	if token == "" {
		return "", errNoToken
	}
	return token, nil
}

func readHidden(ctx context.Context, terminal int, prompt io.Writer) ([]byte, error) {
	before, err := term.GetState(terminal)
	if err != nil {
		return nil, err
	}
	fmt.Fprint(prompt, "Access token: ")
	defer fmt.Fprintln(prompt)

	type read struct {
		input []byte
		err   error
	}
	done := make(chan read, 1)
	go func() {
		input, err := term.ReadPassword(terminal)
		done <- read{input, err}
	}()
	select {
	case r := <-done:
		return r.input, r.err
	case <-ctx.Done():
		// The read cannot be cancelled, so undo what it did to the terminal.
		return nil, errors.Join(context.Cause(ctx), term.Restore(terminal, before))
	}
}
