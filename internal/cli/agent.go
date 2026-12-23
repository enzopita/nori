package cli

import (
	"errors"
	"fmt"
	"os"
	"sync"

	"github.com/spf13/cobra"

	"github.com/enzopita/nori/internal/agent"
	"github.com/enzopita/nori/internal/api"
	"github.com/enzopita/nori/internal/client"
	"github.com/enzopita/nori/internal/service"
)

func newAgentCommand() *cobra.Command {
	var chosen agentFlags
	command := &cobra.Command{
		Use:   "agent",
		Short: "Run the agent of this machine",
		Long: `Run the agent of this machine until it is stopped. It connects to the server
and opens no port.

The first time, the machine joins the server with the flags that nori machine add
prints. After that, nori agent needs no flags.

To keep it running, and to start it with the machine, use nori agent install.`,
		Args: cobra.NoArgs,
		RunE: withoutRoot(func(command *cobra.Command, _ []string) error {
			config, err := chosen.config(command)
			if err != nil {
				return err
			}
			var warned sync.Once // the agent connects again and again
			return agent.Run(command.Context(), config, func(machine agent.Machine) error {
				warning := agentDataWarning(machine)
				warned.Do(func() { warn(command, warning) })
				return answer(command, joinedMachine{Name: machine.Name, Server: machine.Server, Warning: warning},
					fmt.Sprintf("The machine %s is connected to %s\n", machine.Name, machine.Server))
			})
		}),
	}
	chosen.addTo(command)
	command.AddCommand(newAgentInstallCommand(), newUninstallCommand("agent", agentService))
	return command
}

// joinedMachine is what the agent tells a tool.
type joinedMachine struct {
	Name    string `json:"name"`
	Server  string `json:"server"`
	Warning string `json:"warning,omitempty"`
}

// agentDataWarning is empty unless other users can read the data of the agent.
func agentDataWarning(machine agent.Machine) string {
	return exposedWarning("the data of the agent", machine.Exposed)
}

// refusedWarning is empty unless the server does not accept the agent for now. The
// service goes on trying.
func refusedWarning(machine agent.Machine) string {
	if machine.Refused == nil {
		return ""
	}
	return machine.Refused.Error()
}

var agentService = service.Service{
	Name:        "nori-agent",
	Description: "Nori agent",
	GivesUpWith: exitUnauthenticated, // the server refused the machine
}

func newAgentInstallCommand() *cobra.Command {
	var chosen agentFlags
	command := &cobra.Command{
		Use:   "install",
		Short: "Run the agent as a service, which starts with this machine",
		Long: `Run the agent of this machine as a service of the current user, without root. It
starts with the machine, and again if it fails.

The first time, the machine joins the server with the command that nori machine
add prints. After that, nori agent install needs no flags.`,
		Args: cobra.NoArgs,
		RunE: withoutRoot(func(command *cobra.Command, _ []string) error {
			if err := keepInstalledFlags(command, agentService); err != nil {
				return err
			}
			config, err := chosen.config(command)
			if err != nil {
				return err
			}
			lingering, err := lingeringWarning()
			if err != nil {
				return err
			}
			// The service gets no join token, which works only once.
			var machine agent.Machine
			err = agentService.Install(command.Context(), []string{"agent", "--data", config.Data}, func() (err error) {
				machine, err = agent.CheckOrJoin(command.Context(), config)
				return err
			})
			if err != nil {
				return err
			}
			exposed, refused := agentDataWarning(machine), refusedWarning(machine)
			warn(command, exposed, lingering, refused)
			return answer(command, joinedMachine{Name: machine.Name, Server: machine.Server, Warning: joinWarnings(exposed, lingering, refused)},
				fmt.Sprintf("The machine %s joined the server at %s\n%s", machine.Name, machine.Server, runsAsService("agent", agentService)))
		}),
	}
	chosen.addTo(command)
	return command
}

// agentFlags are what a person can choose about an agent.
type agentFlags struct {
	data string
	join agent.Join
}

func (f *agentFlags) addTo(command *cobra.Command) {
	command.Flags().StringVar(&f.join.Server, "server", "", "address of the server to join")
	command.Flags().StringVar(&f.join.Token, "join-token", "", "join token that nori machine add printed")
	command.Flags().StringVar(&f.join.Name, "name", "", "name for the machine that joins (default its host name)")
	command.Flags().StringVar(&f.data, "data", "", "directory of the agent's data (default ~/.local/share/nori-agent)")
	command.MarkFlagsRequiredTogether("server", "join-token")
}

// config checks what the person chose, and chooses the rest.
func (f *agentFlags) config(command *cobra.Command) (agent.Config, error) {
	if err := completeData(&f.data, "nori-agent"); err != nil {
		return agent.Config{}, err
	}
	if !command.Flags().Changed("join-token") {
		if command.Flags().Changed("name") {
			return agent.Config{}, usageError{errors.New("--name is only for a machine that joins, with --join-token")}
		}
		return agent.Config{Data: f.data}, nil
	}
	server := withPort(f.join.Server)
	if err := client.CheckAddress(server); err != nil {
		return agent.Config{}, usageError{fmt.Errorf("--server: %w", err)}
	}
	name, err := machineName(f.join.Name)
	if err != nil {
		return agent.Config{}, err
	}
	return agent.Config{Data: f.data, Join: &agent.Join{Server: server, Token: f.join.Token, Name: name}}, nil
}

// machineName returns the name that a person chose, or the one of the host.
func machineName(chosen string) (string, error) {
	if chosen != "" {
		return chosen, nil
	}
	host, err := os.Hostname()
	if err == nil {
		err = api.MachineName(host).Check()
	}
	if err != nil {
		return "", usageError{fmt.Errorf("choose a name for the machine with --name: the one of the host does not work: %w", err)}
	}
	return host, nil
}
