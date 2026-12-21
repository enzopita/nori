package cli

import (
	"fmt"
	"net"
	"net/netip"
	"time"

	"github.com/spf13/cobra"

	"github.com/enzopita/nori/internal/client"
)

func newMachineCommand() *cobra.Command {
	return newGroupCommand("machine", "Manage machines", newMachineAddCommand(), newMachineListCommand())
}

func newMachineAddCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "add",
		Short: "Print the command that joins a new machine",
		Args:  cobra.NoArgs,
		RunE: signedIn(func(command *cobra.Command, c *client.Client, _ []string) error {
			created, err := c.CreateJoinToken(command.Context())
			if err != nil {
				return err
			}
			warning := unreachableWarning(c.Address(), created.ListensOn)
			if err := warn(command, warning); err != nil {
				return err
			}
			join := fmt.Sprintf("nori agent --server %s --join-token %s", c.Address(), created.Secret)
			return answer(command, struct {
				Command   string    `json:"command"`
				JoinToken string    `json:"join_token"`
				ExpiresAt time.Time `json:"expires_at"`
				Warning   string    `json:"warning,omitempty"`
			}{join, created.Secret, created.ExpiresAt, warning},
				fmt.Sprintf("Run this on the new machine, before %s. It works only once:\n\n  %s\n",
					created.ExpiresAt.UTC().Format(time.RFC3339), join))
		}),
	}
}

// unreachableWarning is empty unless other machines cannot reach the server at
// the address that this computer uses.
func unreachableWarning(address, listensOn string) string {
	switch {
	case isLoopback(listensOn):
		return fmt.Sprintf("the server listens only on %s, so other machines cannot reach it. "+
			"To change that, start it with an address in a private network, such as "+
			"nori server --listen 100.64.0.1:%s, and sign in to that address.", listensOn, defaultPort)
	case isLoopback(address):
		return fmt.Sprintf("other machines cannot reach the server at %s, which means this computer only. "+
			"Sign in to an address of the server in your network, and add the machine again.", address)
	default:
		return ""
	}
}

// isLoopback reports whether an address, as host:port, never leaves the
// computer.
func isLoopback(address string) bool {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return false
	}
	if host == "localhost" {
		return true
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.Unmap().IsLoopback()
}

func newMachineListCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List the machines",
		Args:  cobra.NoArgs,
		RunE: signedIn(func(command *cobra.Command, c *client.Client, _ []string) error {
			list, err := c.Machines(command.Context())
			if err != nil {
				return err
			}
			rows := [][]string{{"NAME", "ARCHITECTURE", "PODMAN"}}
			for _, machine := range list.Machines {
				rows = append(rows, []string{string(machine.Name), machine.Architecture, string(machine.PodmanVersion)})
			}
			return answer(command, list, table(rows))
		}),
	}
}
