// Package cli is the nori command line.
package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"

	"github.com/spf13/cobra"

	"github.com/enzopita/nori/internal/client"
	"github.com/enzopita/nori/internal/trust"
)

// Exit codes, so that a tool can tell failures apart without reading messages.
// Keep the help of the root command in step.
const (
	exitOK              = 0
	exitFailure         = 1
	exitUnauthenticated = 3
	exitUntrusted       = 4
)

func exitCode(err error) int {
	switch {
	case errors.Is(err, errNotSignedIn), errors.Is(err, errNoToken),
		errors.Is(err, trust.ErrNotCredential), errors.Is(err, client.ErrTokenRefused):
		return exitUnauthenticated
	case errors.Is(err, trust.ErrUntrustedServer):
		return exitUntrusted
	default:
		return exitFailure
	}
}

// Run executes one command and returns its exit code.
func Run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	root := &cobra.Command{
		Use:   "nori",
		Short: "Manage containerized applications across machines, without root",
		Long: `Manage containerized applications across machines, without root.

Exit codes:
  0  success
  1  failure
  3  the access token is missing or was refused
  4  the server is not the one that created the access token`,
		SilenceErrors: true,
		SilenceUsage:  true,
	}
	var asJSON bool
	root.PersistentFlags().BoolVar(&asJSON, "json", false, "answer in JSON")
	root.AddCommand(newServerCommand(), newLoginCommand(), newWhoAmICommand())
	root.SetArgs(args)
	root.SetIn(stdin)
	root.SetOut(stdout)
	root.SetErr(stderr)

	if err := root.ExecuteContext(ctx); err != nil {
		// A mistake in the arguments can come before --json is read.
		if asJSON || slices.Contains(args, "--json") {
			_ = json.NewEncoder(stderr).Encode(map[string]string{"error": err.Error()})
		} else {
			fmt.Fprintln(stderr, "Error:", err)
		}
		return exitCode(err)
	}
	return exitOK
}

// answer prints the result of a command: value for a tool that asked for JSON,
// or text for a person.
func answer(command *cobra.Command, value any, text string) error {
	if asJSON, err := command.Flags().GetBool("json"); err != nil {
		return err
	} else if asJSON {
		return json.NewEncoder(command.OutOrStdout()).Encode(value)
	}
	_, err := fmt.Fprint(command.OutOrStdout(), text)
	return err
}
