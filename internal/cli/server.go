package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/enzopita/nori/internal/server"
)

const (
	defaultPort   = "6674" // "nori" on a phone keypad
	defaultListen = "127.0.0.1:" + defaultPort
)

func newServerCommand() *cobra.Command {
	var config server.Config
	command := &cobra.Command{
		Use:   "server",
		Short: "Run the server",
		Args:  cobra.NoArgs,
		RunE: func(command *cobra.Command, _ []string) error {
			// An empty address would mean every address of the computer, which a
			// script could ask for by accident with an unset variable.
			if config.Listen == "" {
				return errors.New("--listen needs an address, such as " + defaultListen)
			}
			if config.Data == "" {
				var err error
				if config.Data, err = defaultData(); err != nil {
					return err
				}
			}
			asJSON, err := command.Flags().GetBool("json")
			if err != nil {
				return err
			}
			return server.Run(command.Context(), config, func(started server.Started) error {
				var out strings.Builder
				var warning string
				if started.Public {
					warning = fmt.Sprintf("the internet may be able to reach %s. "+
						"A private network between your machines, such as Tailscale or WireGuard, is safer.", started.Address)
					// A tool reads the warning in the answer, and expects nothing else.
					if !asJSON {
						fmt.Fprintln(command.ErrOrStderr(), "Warning:", warning) //nolint:errcheck // the audit log keeps it too
					}
				}
				if started.AccessToken != "" {
					fmt.Fprintf(&out, "Your access token, shown only this once:\n\n  %s\n\n"+
						"Sign in on this computer with: nori login %s\n\n", started.AccessToken, started.Address)
				}
				fmt.Fprintf(&out, "Fingerprint %s\nListening on %s\n", started.Fingerprint, started.Address)
				return answer(command, struct {
					Address     string `json:"address"`
					Fingerprint string `json:"fingerprint"`
					AccessToken string `json:"access_token,omitempty"`
					Warning     string `json:"warning,omitempty"`
				}{started.Address, started.Fingerprint.String(), started.AccessToken, warning}, out.String())
			})
		},
	}
	command.Flags().StringVar(&config.Listen, "listen", defaultListen, "address to listen on")
	command.Flags().StringVar(&config.Data, "data", "", "directory of the server's data (default ~/.local/share/nori)")
	return command
}

func defaultData() (string, error) {
	if dir := os.Getenv("XDG_DATA_HOME"); filepath.IsAbs(dir) {
		return filepath.Join(dir, "nori"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("choose where to keep the data with --data: %w", err)
	}
	return filepath.Join(home, ".local", "share", "nori"), nil
}
