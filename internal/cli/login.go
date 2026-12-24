package cli

import (
	"fmt"
	"net"
	"strings"

	"github.com/spf13/cobra"

	"github.com/enzopita/nori/internal/api"
	"github.com/enzopita/nori/internal/client"
)

func newLoginCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "login <address>",
		Short: "Sign in to a server",
		Long: `Sign in to a server with an access token, read from the terminal or from
standard input. The address is a host name or an IP address, with an optional port.`,
		Example: "  nori login 127.0.0.1\n  nori login nori.example.com:6674 < token.txt",
		Args:    cobra.ExactArgs(1),
		RunE: func(command *cobra.Command, args []string) error {
			address := withPort(args[0])
			if err := client.CheckAddress(address); err != nil {
				return usageError{err}
			}
			token, err := readToken(command)
			if err != nil {
				return err
			}
			c, err := client.New(address, token)
			if err != nil {
				return err
			}
			identity, err := c.WhoAmI(command.Context())
			if err != nil {
				return err
			}
			if err := (session{Address: address, AccessToken: token}).save(); err != nil {
				return err
			}
			// The folder can decide who reads the file, whatever nori asks for.
			warning := sessionWarning()
			warn(command, warning)
			return answer(command, struct {
				Address string `json:"address"`
				api.Identity
				Warning string `json:"warning,omitempty"`
			}{address, identity, warning}, fmt.Sprintf("Signed in to %s as %s, with %s permission over %s.\n",
				address, identity.User, identity.Permission, scopeText(identity.Scope)))
		},
	}
}

// withPort completes an address that has no port with the default one.
func withPort(address string) string {
	address = strings.TrimSuffix(strings.TrimPrefix(address, "https://"), "/")
	if _, _, err := net.SplitHostPort(address); err == nil {
		return address
	}
	return net.JoinHostPort(strings.Trim(address, "[]"), defaultPort)
}
