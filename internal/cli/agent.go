package cli

import (
	"errors"
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"github.com/enzopita/nori/internal/agent"
	"github.com/enzopita/nori/internal/api"
)

func newAgentCommand() *cobra.Command {
	var config agent.Config
	var join agent.Join
	command := &cobra.Command{
		Use:   "agent",
		Short: "Run the agent of this machine",
		Long: `Run the agent of this machine, which connects to the server and opens no port.

The first time, the machine joins the server with the command that
nori machine add prints. After that, nori agent needs no flags.`,
		Args: cobra.NoArgs,
		RunE: func(command *cobra.Command, _ []string) error {
			if config.Data == "" {
				var err error
				if config.Data, err = defaultData("nori-agent"); err != nil {
					return err
				}
			}
			if command.Flags().Changed("join-token") {
				var err error
				if join.Name, err = machineName(join.Name); err != nil {
					return err
				}
				join.Server = withPort(join.Server)
				config.Join = &join
			} else if command.Flags().Changed("name") {
				return errors.New("--name is only for a machine that joins, with --join-token")
			}
			return agent.Run(command.Context(), config, func(connected agent.Connected) error {
				return answer(command, struct {
					Name   string `json:"name"`
					Server string `json:"server"`
				}{connected.Name, connected.Server},
					fmt.Sprintf("The machine %s is connected to %s\n", connected.Name, connected.Server))
			})
		},
	}
	command.Flags().StringVar(&join.Server, "server", "", "address of the server to join")
	command.Flags().StringVar(&join.Token, "join-token", "", "join token that nori machine add printed")
	command.Flags().StringVar(&join.Name, "name", "", "name for the machine that joins (default its host name)")
	command.Flags().StringVar(&config.Data, "data", "", "directory of the agent's data (default ~/.local/share/nori-agent)")
	command.MarkFlagsRequiredTogether("server", "join-token")
	return command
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
		return "", fmt.Errorf("choose a name for the machine with --name: %w", err)
	}
	return host, nil
}
