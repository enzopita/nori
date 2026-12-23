package cli

import (
	_ "embed"

	"github.com/spf13/cobra"
)

// instructions are for an AI agent. They are in the program so that they always match
// its commands.
//
//go:embed skill.md
var instructions string

func newSkillCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "skill",
		Short: "Print the instructions of this version for AI agents",
		Long: `Print the instructions with which an AI agent uses this version of Nori.

They only guide it. What it can do is what its access token allows, so give it one of
its own, with the permission read unless it needs more. After you update nori, print
them again.`,
		Example: "  nori skill > SKILL.md",
		Args:    cobra.NoArgs,
		RunE: func(command *cobra.Command, _ []string) error {
			return answer(command, struct {
				Instructions string `json:"instructions"`
			}{instructions}, instructions)
		},
	}
}
