package cli

import (
	"errors"
	"fmt"
	"io"
	"net"
	"strings"

	"github.com/spf13/cobra"

	"github.com/enzopita/nori/internal/access"
	"github.com/enzopita/nori/internal/client"
)

var errNoToken = errors.New("no access token was given")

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
			input, err := io.ReadAll(command.InOrStdin())
			if err != nil {
				return err
			}
			token := strings.TrimSpace(string(input))
			if token == "" {
				return errNoToken
			}
			server, err := client.New(address, token)
			if err != nil {
				return err
			}
			identity, err := server.WhoAmI(command.Context())
			if err != nil {
				return err
			}
			if err := (session{Address: address, AccessToken: token}).save(); err != nil {
				return err
			}
			return answer(command, struct {
				Address string `json:"address"`
				access.Identity
			}{address, identity}, fmt.Sprintf("Signed in to %s as %s, with %s permission.\n",
				address, identity.User, identity.Permission))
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
