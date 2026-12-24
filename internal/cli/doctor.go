package cli

import (
	"errors"
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/enzopita/nori/internal/api"
	"github.com/enzopita/nori/internal/doctor"
)

var errNotReady = errors.New("this machine is not ready to run Nori")

func newDoctorCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "doctor",
		Short: "Check whether this machine is ready to run Nori",
		Long: `Check whether this machine is ready to run Nori as the current user.

Nori checks that Podman can list containers and writes a line to the journal to
check that it can read it back. Podman may initialize its storage on first use.
A successful check does not verify all your data. If a check fails, Nori
explains what to do next and exits with 6. Then run it again: Nori does not
show a failure that may only be a consequence of another one.

Nori knows the commands of Debian, Fedora, openSUSE, Arch Linux and the systems
that derive from them. On another one, it says what to install instead.`,
		Args: cobra.NoArgs,
		RunE: func(command *cobra.Command, _ []string) error {
			found, err := doctor.Examine(command.Context())
			if err != nil {
				return err
			}
			if err := answer(command, struct {
				Problems []api.Problem `json:"problems"`
			}{found.Problems}, examinationText(found)); err != nil {
				return err
			}
			if len(found.Problems) > 0 {
				return errNotReady
			}
			return nil
		},
	}
}

// examinationText describes what the doctor found, for a person.
func examinationText(found doctor.Examination) string {
	if len(found.Problems) == 0 {
		return fmt.Sprintf("This machine is ready to run Nori as %s\n", found.User)
	}
	var text strings.Builder
	for _, problem := range found.Problems {
		fmt.Fprintf(&text, "%s: %s\n\n  %s\n\n", problem.Check, problem.Reason, problem.Fix)
	}
	text.WriteString("Solve them in this order, as a user who can use sudo. Then run nori doctor again.\n")
	return text.String()
}
