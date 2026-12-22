package cli

import (
	"encoding/pem"

	"github.com/spf13/cobra"

	"github.com/enzopita/nori/internal/client"
)

func newAuthorityCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "ca",
		Short: "Print the certificate authority of the server, for other tools",
		Long: `Print the certificate authority of the server that you are signed in to, after
checking that it is the one that created your access token. With it, another tool
can verify the server before it sends an access token. The certificate is public.`,
		Example: "  nori ca > nori-ca.pem\n" +
			"  curl --cacert nori-ca.pem --header @header.txt https://100.64.0.1:6674/api/v1/machines",
		Args: cobra.NoArgs,
		RunE: signedIn(func(command *cobra.Command, c *client.Client, _ []string) error {
			raw, fingerprint, err := c.Authority(command.Context())
			if err != nil {
				return err
			}
			certificate := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: raw}))
			return answer(command, struct {
				Fingerprint string `json:"fingerprint"`
				Certificate string `json:"certificate"`
			}{fingerprint.String(), certificate}, certificate)
		}),
	}
}
