package cli

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/enzopita/nori/internal/api"
	"github.com/enzopita/nori/internal/client"
)

func newMachineCommand() *cobra.Command {
	return newGroupCommand("machine", "Manage machines",
		newMachineAddCommand(), newMachineListCommand(), newMachineAcceptCommand(), newMachineRemoveCommand(), newMachineForgetCommand())
}

func newMachineAddCommand() *cobra.Command {
	return changes(&cobra.Command{
		Use:   "add",
		Short: "Print the command that joins a new machine",
		Args:  cobra.NoArgs,
	}, func(command *cobra.Command, _ *client.Client, with *client.Change, _ []string) (api.CreatedJoinToken, error) {
		return with.CreateJoinToken(command.Context())
	}, func(command *cobra.Command, c *client.Client, _ []string, created api.CreatedJoinToken) error {
		expires := created.ExpiresAt.UTC().Format(time.RFC3339)
		if created.Secret == "" {
			return fmt.Errorf("nobody has the join token: %w. It expires by itself at %s. To get another, use nori machine add without the key", errTokenLost, expires)
		}
		warning := unreachableWarning(c.Address(), created.ListensOn)
		warn(command, warning)
		join := fmt.Sprintf("nori agent install --server %s --join-token %s", c.Address(), created.Secret)
		return answer(command, struct {
			Command   string    `json:"command"`
			JoinToken string    `json:"join_token"`
			ExpiresAt time.Time `json:"expires_at"`
			Warning   string    `json:"warning,omitempty"`
		}{join, created.Secret, created.ExpiresAt, warning},
			fmt.Sprintf("Run this on the new machine as the user nori, before %s. It works only once:\n\n  %s\n", expires, join))
	})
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
				if machine.Refusal != nil {
					status = fmt.Sprintf("offline (%s)", machine.Refusal.Reason)
					warn(command, fmt.Sprintf("%s. If you know that it is the right one: nori machine accept %s", refusalText(machine), machine.Name))
				}
				rows = append(rows, []string{string(machine.Name), status, lastSeen, machine.Architecture, string(machine.PodmanVersion)})
			}
			return answer(command, list, table(rows))
		}),
	}
}

// refusalText says why the server refused the agent of a machine that has a
// refusal.
func refusalText(machine api.Machine) string {
	var why string
	switch machine.Refusal.Reason {
	case api.ReasonOldNumber:
		why = "because it does not have the number of the last connection of the machine. " +
			"It is a copy, or the machine or the server was restored from a backup"
	case api.ReasonMissingOperation:
		why = "because it has no record, or an old one, of an operation that the server let it begin. " +
			"It is a copy, or the machine was restored from a backup, or the connection failed just then"
	default:
		why = "for a reason that only a newer version of Nori knows: " + string(machine.Refusal.Reason)
	}
	if missing := machine.Refusal.Operations; len(missing) > 0 {
		why += fmt.Sprintf(". Accepting it ends what nobody can know the result of anymore, as abandoned: %s", strings.Join(missing, ", "))
	}
	return fmt.Sprintf("the server refused the agent of %s, %s", machine.Name, why)
}

func newMachineAcceptCommand() *cobra.Command {
	var yes bool
	command := &cobra.Command{
		Use:   "accept <name>",
		Short: "Let in the agent of a machine that the server refused",
		Long: `Let in the agent of a machine that the server refused, which nori machine list
shows. The agent goes on trying, and connects by itself within half a minute.

The server refuses an agent that does not have the number of the last connection
of its machine. It is a copy, or the machine or the server was restored from a
backup. Accept it only if you know that it is the right one: from then on, the
server refuses the agent that was connected before.

It also refuses an agent that has no record, or an old one, of an operation that the
server let it begin. Accepting it ends the operation as abandoned: the machine may
have done it or not, so look at the app.

It shows the reason and asks first. If the agent or the reason changes meanwhile,
it accepts nothing, and asks again.`,
		Args: cobra.ExactArgs(1),
	}
	command.Flags().BoolVar(&yes, "yes", false, "accept the agent without asking")
	return changes(command, func(command *cobra.Command, c *client.Client, with *client.Change, args []string) (api.AcceptedAgent, error) {
		return acceptMachine(command, c, with, args[0], yes)
	}, func(command *cobra.Command, _ *client.Client, _ []string, accepted api.AcceptedAgent) error {
		return answer(command, struct {
			Name   api.MachineName   `json:"name"`
			Reason api.RefusalReason `json:"reason"`
		}{accepted.Machine, accepted.Reason},
			fmt.Sprintf("Accepted the agent of %s, which connects by itself within half a minute.\n", accepted.Machine))
	})
}

// acceptMachine shows why the server refused the agent of a machine, and accepts
// that agent if the person says so.
func acceptMachine(command *cobra.Command, c *client.Client, with *client.Change, name string, yes bool) (api.AcceptedAgent, error) {
	if err := api.InvalidField("path.name", api.MachineName(name).Check()); err != nil {
		return api.AcceptedAgent{}, err
	}
	for {
		machine, err := refusedMachine(command.Context(), c, name)
		if err != nil {
			return api.AcceptedAgent{}, err
		}
		if yes {
			warn(command, refusalText(machine))
		} else {
			accepts, err := confirm(command, fmt.Sprintf("Warning: %s.\nAccept it?", refusalText(machine)))
			if err != nil {
				return api.AcceptedAgent{}, err
			}
			if !accepts {
				return api.AcceptedAgent{}, errNotConfirmed
			}
		}
		accepted, err := with.AcceptMachine(command.Context(), name, machine.Refusal.ID)
		if refused, ok := errors.AsType[*api.Error](err); ok && refused.Code == "refusal-changed" && !yes {
			fmt.Fprintln(command.ErrOrStderr(), "Nothing was accepted: meanwhile, the server refused another agent, or for another reason.") //nolint:errcheck // the question that follows fails too
			continue
		}
		return accepted, err
	}
}

var (
	errMachineNotFound = errors.New("no machine has this name")
	errNothingToAccept = errors.New("the server is not refusing an agent")
)

// refusedMachine returns the machine with a name, or an error if the server is
// not refusing its agent.
func refusedMachine(ctx context.Context, c *client.Client, name string) (api.Machine, error) {
	list, err := c.Machines(ctx)
	if err != nil {
		return api.Machine{}, err
	}
	for _, machine := range list.Machines {
		if string(machine.Name) != name {
			continue
		}
		if machine.Refusal == nil {
			return api.Machine{}, fmt.Errorf("%w of %s, so there is nothing to accept", errNothingToAccept, name)
		}
		return machine, nil
	}
	return api.Machine{}, errMachineNotFound
}

func newMachineRemoveCommand() *cobra.Command {
	return changes(&cobra.Command{
		Use:   "remove <name>",
		Short: "Remove a machine that no project uses, which loses access at once",
		Long: `Remove a machine, which loses access at once.

Its agent is disconnected and cannot connect again. To join the machine again, use
nori machine add.

A machine that has apps or volumes, or an operation that did not end, is not
removed. Remove them first, or use nori machine forget if the machine does not come
back.`,
		Args: cobra.ExactArgs(1),
	}, func(command *cobra.Command, _ *client.Client, with *client.Change, args []string) (struct{}, error) {
		err := with.RemoveMachine(command.Context(), args[0])
		if refused, ok := errors.AsType[*api.Error](err); ok && refused.Code == "in-use" {
			refused.Detail += ". Remove them first. If the machine does not come back, use nori machine forget " + args[0]
		}
		return struct{}{}, err
	}, func(command *cobra.Command, _ *client.Client, args []string, _ struct{}) error {
		return answer(command, struct {
			Name string `json:"name"`
		}{args[0]}, fmt.Sprintf("Removed the machine %s.\n", args[0]))
	})
}
