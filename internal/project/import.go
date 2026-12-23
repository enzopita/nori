package project

import (
	"context"
	"slices"

	"github.com/enzopita/nori/internal/access"
	"github.com/enzopita/nori/internal/compose"
	"github.com/enzopita/nori/internal/store"
)

// ImportPlan is what importing a Compose file would create on a machine.
type ImportPlan struct {
	compose.Plan
	Machine string // name
}

// firstPort is the first port that the user nori can open, once its machine was
// prepared.
const firstPort = 80

// PlanImport returns the plan of a Compose file for the machine with a name, or for the
// only one if the name is empty. It creates nothing, and still needs admin permission
// over the whole installation, as the import does. It returns access.ErrMachineNotFound,
// ErrMachineRequired and ErrMachineOffline as CreateApp does.
func (m *Manager) PlanImport(ctx context.Context, by access.Identity, machine string, source compose.Source, choices compose.Choices) (ImportPlan, error) {
	if err := m.control.AskInstallation(ctx, by, access.ActionPlanImport, choices.Project); err != nil {
		return ImportPlan{}, err
	}
	machines, err := m.control.Machines(ctx)
	if err != nil {
		return ImportPlan{}, err
	}
	chosen, err := choose(machines, machine)
	if err != nil {
		return ImportPlan{}, err
	}
	if !chosen.Online {
		return ImportPlan{}, ErrMachineOffline
	}
	projects, err := m.control.View(by).Projects(ctx)
	if err != nil {
		return ImportPlan{}, err
	}
	plan := compose.Convert(source, choices, compose.Machine{
		// Nothing says yet which ports of the machine are taken.
		FreePort: func(port int, _ string) bool { return port >= firstPort },
	})
	if slices.ContainsFunc(projects, func(p store.Project) bool { return p.Name == plan.Project }) {
		plan.Stops = append(plan.Stops, compose.Finding{
			Key: "name", Text: "another project already has the name " + plan.Project, Options: []string{"--project <name>"},
		})
	}
	return ImportPlan{Plan: plan, Machine: chosen.Name}, nil
}
