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

func readInput(command *cobra.Command) ([]byte, error) {
	stdin := command.InOrStdin()
	read := func() ([]byte, error) { return io.ReadAll(stdin) }
	undo := func() error { return nil }

	if file, ok := stdin.(*os.File); ok && term.IsTerminal(int(file.Fd())) {
		terminal := int(file.Fd())
		before, err := term.GetState(terminal)
		if err != nil {
			return nil, err
		}
		read = func() ([]byte, error) { return term.ReadPassword(terminal) }
		undo = func() error { return term.Restore(terminal, before) }
		fmt.Fprint(command.ErrOrStderr(), "Access token: ")
		defer fmt.Fprintln(command.ErrOrStderr())
	}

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
		return r.input, r.err
	case <-command.Context().Done():
		// The read cannot be canceled, so only undo what it did to the terminal.
		return nil, errors.Join(context.Cause(command.Context()), undo())
	}
}
