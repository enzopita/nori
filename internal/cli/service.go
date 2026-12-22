package cli

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/enzopita/nori/internal/doctor"
	"github.com/enzopita/nori/internal/service"
)

// newUninstallCommand returns the command that uninstalls the service of a
// program, "server" or "agent".
func newUninstallCommand(program string, s service.Service) *cobra.Command {
	return &cobra.Command{
		Use:   "uninstall",
		Short: fmt.Sprintf("Stop running the %s as a service, and keep its data", program),
		Args:  cobra.NoArgs,
		RunE: func(command *cobra.Command, _ []string) error {
			flags, err := installedFlags(s)
			if err != nil {
				return err
			}
			if err := s.Uninstall(command.Context()); err != nil {
				return err
			}
			data := flags["data"]
			return answer(command, struct {
				Data string `json:"data"`
			}{data}, fmt.Sprintf("The %s does not run as a service anymore. Its data is still in %s\n", program, data))
		},
	}
}

// runsAsService tells a person about a service that was just installed.
func runsAsService(program string, s service.Service) string {
	return fmt.Sprintf("The %s runs as the service %s. See its log with: %s\n", program, s.Name, s.LogCommand())
}

// lingeringWarning is empty if the services of the current user run while nobody
// is logged in.
func lingeringWarning() (string, error) {
	reason, fix, err := doctor.Lingering()
	if err != nil || reason == "" {
		return "", err
	}
	return fmt.Sprintf("%s. To change that: %s", reason, fix), nil
}

// installedFlags returns the flags that a service runs nori with, by name.
func installedFlags(s service.Service) (map[string]string, error) {
	arguments, err := s.Arguments()
	if err != nil {
		return nil, err
	}
	flags := map[string]string{}
	for pair := range slices.Chunk(arguments[1:], 2) { // after the program
		name, found := strings.CutPrefix(pair[0], "--")
		if !found || len(pair) != 2 {
			return nil, fmt.Errorf("the service %s was changed by hand: it runs nori %s", s.Name, strings.Join(arguments, " "))
		}
		flags[name] = pair[1]
	}
	return flags, nil
}

// keepInstalledFlags gives the flags that the person did not choose the values
// that the service has, if it is installed already.
func keepInstalledFlags(command *cobra.Command, s service.Service) error {
	flags, err := installedFlags(s)
	if errors.Is(err, service.ErrNotInstalled) {
		return nil
	}
	if err != nil {
		return err
	}
	for name, value := range flags {
		if flag := command.Flags().Lookup(name); flag != nil && !flag.Changed {
			if err := command.Flags().Set(name, value); err != nil {
				return err
			}
		}
	}
	return nil
}
