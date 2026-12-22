package cli

import (
	"fmt"
	"net"
	"net/netip"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/enzopita/nori/internal/client"
)

func newMachineCommand() *cobra.Command {
	return newGroupCommand("machine", "Manage machines", newMachineAddCommand(), newMachineListCommand(), newMachineRemoveCommand())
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
			join := fmt.Sprintf("nori agent install --server %s --join-token %s", c.Address(), created.Secret)
			return answer(command, struct {
				Command   string    `json:"command"`
				JoinToken string    `json:"join_token"`
				ExpiresAt time.Time `json:"expires_at"`
				Warning   string    `json:"warning,omitempty"`
			}{join, created.Secret, created.ExpiresAt, warning},
				fmt.Sprintf("Run this on the new machine as the user nori, before %s. It works only once:\n\n  %s\n",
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
			"nori server install --listen 100.64.0.1:%s, sign in to that address, and add the machine again.", listensOn, defaultPort)
	case meansThisComputer(address):
		return fmt.Sprintf("other machines cannot reach the server at %s, which each of them takes for itself. "+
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
	if strings.EqualFold(strings.TrimSuffix(host, "."), "localhost") {
		return true
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.Unmap().IsLoopback()
}

// meansThisComputer reports whether an address, as host:port, reaches whichever
// computer uses it. That includes the unspecified address: a server listens
// there on every address, but whoever connects to it reaches itself.
func meansThisComputer(address string) bool {
	ip, err := netip.ParseAddrPort(address)
	return isLoopback(address) || err == nil && ip.Addr().Unmap().IsUnspecified()
}

func newMachineListCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List the machines, and when the ones that are offline were last seen",
		Args:  cobra.NoArgs,
		RunE: signedIn(func(command *cobra.Command, c *client.Client, _ []string) error {
			list, err := c.Machines(command.Context())
			if err != nil {
				return err
			}
			rows := [][]string{{"NAME", "STATUS", "LAST SEEN", "ARCHITECTURE", "PODMAN"}}
			for _, machine := range list.Machines {
				status, lastSeen := "offline", machine.LastSeen.UTC().Format(time.RFC3339)
				if machine.Online {
					status, lastSeen = "online", "now"
				}
				rows = append(rows, []string{string(machine.Name), status, lastSeen, machine.Architecture, string(machine.PodmanVersion)})
			}
			return answer(command, list, table(rows))
		}),
	}
}

func newMachineRemoveCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "remove <name>",
		Short: "Remove a machine, which loses access at once",
		Long: `Remove a machine, which loses access at once.

Its agent is disconnected and cannot connect again. Its containers stay as they
are. To join the machine again, use nori machine add.`,
		Args: cobra.ExactArgs(1),
		RunE: signedIn(func(command *cobra.Command, c *client.Client, args []string) error {
			if err := c.RemoveMachine(command.Context(), args[0]); err != nil {
				return err
			}
			return answer(command, struct {
				Name string `json:"name"`
			}{args[0]}, fmt.Sprintf("Removed the machine %s.\n", args[0]))
		}),
	}
}
