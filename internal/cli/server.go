package cli

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/enzopita/nori/internal/client"
	"github.com/enzopita/nori/internal/server"
	"github.com/enzopita/nori/internal/service"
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
		Long: `Run the server until it is stopped.

To keep it running, and to start it with the machine, use nori server install.`,
		Args: cobra.NoArgs,
		RunE: withoutRoot(func(command *cobra.Command, _ []string) error {
			if err := completeServerConfig(&config); err != nil {
				return err
			}
			return server.Run(command.Context(), config, func(started server.Started) error {
				if err := announce(command, started); err != nil {
					return err
				}
				return service.SayReady()
			})
		}),
	}
	addServerFlags(command, &config)
	command.AddCommand(newServerInstallCommand(), newUninstallCommand("server", serverService))
	return command
}

var serverService = service.Service{
	Name:        "nori-server",
	Description: "Nori server",
	SaysReady:   true,
	GivesUpWith: exitUnauthenticated, // nobody could receive the first access token
}

func newServerInstallCommand() *cobra.Command {
	var config server.Config
	command := &cobra.Command{
		Use:   "install",
		Short: "Run the server as a service, which starts with this machine",
		Long: `Run the server as a service of the current user, without root. It starts with the
machine, and again if it fails.

The first time, it shows an access token, only once. Installing it again keeps
what was chosen before, except for the flags that you give. Each one replaces
what it had, so give all the hosts again to add one, or --host "" for none.`,
		Args: cobra.NoArgs,
		RunE: withoutRoot(func(command *cobra.Command, _ []string) error {
			if err := keepInstalledFlags(command, serverService); err != nil {
				return err
			}
			if err := completeServerConfig(&config); err != nil {
				return err
			}
			arguments := []string{"server", "--listen", config.Listen, "--data", config.Data}
			if len(config.Hosts) > 0 {
				arguments = append(arguments, "--host", strings.Join(config.Hosts, ","))
			}
			if err := serverService.Install(command.Context(), arguments, func() error {
				return startOnce(command, config)
			}); err != nil {
				return err
			}
			return tell(command, runsAsService("server", serverService))
		}),
	}
	addServerFlags(command, &config)
	return command
}

// startOnce starts the server until it is ready, and stops it. That shows the
// first access token to the person, and not to the log of the service, and it
// finds out whether the server can work.
func startOnce(command *cobra.Command, config server.Config) error {
	lingering, err := lingeringWarning()
	if err != nil {
		return err
	}
	ctx, stop := context.WithCancel(command.Context())
	defer stop()
	return server.Run(ctx, config, func(started server.Started) error {
		defer stop()
		return announce(command, started, lingering)
	})
}

func addServerFlags(command *cobra.Command, config *server.Config) {
	command.Flags().StringVar(&config.Listen, "listen", defaultListen, "address to listen on")
	command.Flags().StringArrayVar(&config.Hosts, "host", nil, "`name` or address that also leads to the server, "+
		"for tools that verify it. Repeat it, or use commas, to give all of them")
	command.Flags().StringVar(&config.Data, "data", "", "directory of the server's data (default ~/.local/share/nori)")
}

// completeServerConfig checks what the person chose, and chooses the rest.
func completeServerConfig(config *server.Config) error {
	// An empty address would mean every address of the computer, which a script
	// could ask for by accident with an unset variable.
	if config.Listen == "" {
		return usageError{errors.New("--listen needs an address, such as " + defaultListen)}
	}
	if !canListenOn(config.Listen) {
		return usageError{errors.New("--listen needs an IP address or a host name, and a port, such as " + defaultListen)}
	}
	var err error
	if config.Hosts, err = separateHosts(config.Hosts); err != nil {
		return err
	}
	return completeData(&config.Data, "nori")
}

// canListenOn reports whether a text is an address with a port. Without a host, it
// means every address of the computer.
func canListenOn(address string) bool {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return false
	}
	_, notIP := netip.ParseAddr(host)
	return host == "" || notIP == nil || client.IsHost(host)
}

// separateHosts returns every host in the values of --host, which can each have
// several, with commas between them. An empty value stands for no host.
func separateHosts(values []string) ([]string, error) {
	joined := strings.Join(values, ",")
	if joined == "" {
		return nil, nil
	}
	hosts := strings.Split(joined, ",")
	for i, host := range hosts {
		if !client.IsHost(host) {
			return nil, usageError{errors.New("--host needs host names or IP addresses, without a port")}
		}
		// A certificate has the name without the dot that can end it.
		hosts[i] = strings.TrimSuffix(host, ".")
	}
	return hosts, nil
}

// errTokenInJournal means that nobody but the journal would receive the first
// access token, which must not be kept anywhere.
var errTokenInJournal = errors.New("this is the first start, which shows an access token, and the journal would keep it. " +
	"Use nori server install, which shows it only to you")

// announce prints what a person or a tool needs to use the server that started,
// with the warnings about it and these other ones.
func announce(command *cobra.Command, started server.Started, others ...string) error {
	if started.AccessToken != "" && service.InJournal(command.OutOrStdout()) {
		return errTokenInJournal
	}
	warnings := append([]string{publicWarning(started), exposedWarning("the data of the server", started.Exposed)}, others...)
	warn(command, warnings...)
	return answer(command, struct {
		Address     string `json:"address"`
		Fingerprint string `json:"fingerprint"`
		AccessToken string `json:"access_token,omitempty"`
		Warning     string `json:"warning,omitempty"`
	}{started.Address, started.Fingerprint.String(), started.AccessToken, joinWarnings(warnings...)}, startedText(started))
}

// publicWarning is empty unless the internet may reach the server.
func publicWarning(started server.Started) string {
	if !started.Public {
		return ""
	}
	return fmt.Sprintf("the internet may be able to reach %s. "+
		"A private network between your machines, such as Tailscale or WireGuard, is safer.", started.Address)
}

// startedText describes the server for a person, with the access token if this
// is the first start.
func startedText(started server.Started) string {
	text := fmt.Sprintf("Fingerprint %s\nListening on %s\n", started.Fingerprint, started.Address)
	if started.AccessToken == "" {
		return text
	}
	return fmt.Sprintf("Your access token, shown only this once:\n\n  %s\n\n"+
		"Sign in on this computer with: nori login %s\n\n", started.AccessToken, started.Address) + text
}

// completeData makes the directory of the data of a program absolute, so that it
// means the same to a service. If the person chose none, it is the one where the
// current user keeps the data of the program.
func completeData(data *string, program string) error {
	if *data == "" {
		var err error
		if *data, err = defaultData(program); err != nil {
			return err
		}
	}
	absolute, err := filepath.Abs(*data)
	if err != nil {
		return err
	}
	*data = absolute
	return nil
}

// defaultData returns where the current user keeps the data of a program.
func defaultData(program string) (string, error) {
	if dir := os.Getenv("XDG_DATA_HOME"); filepath.IsAbs(dir) {
		return filepath.Join(dir, program), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("choose where to keep the data with --data: %w", err)
	}
	return filepath.Join(home, ".local", "share", program), nil
}
