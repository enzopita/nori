package project

import (
	"context"
	"slices"

	"github.com/enzopita/nori/internal/access"
	"github.com/enzopita/nori/internal/app"
	"github.com/enzopita/nori/internal/compose"
	"github.com/enzopita/nori/internal/store"
)

// ImportPlan is what importing a Compose file would create on a machine.
type ImportPlan struct {
	compose.Plan
	Machine string // name
}

// PlanImport returns the plan of a Compose file for the machine with a name, or for the
// only one if the name is empty. It creates nothing, and still needs admin permission
// over the whole installation, as the import does. It returns access.ErrMachineNotFound,
// ErrMachineRequired and ErrMachineOffline as CreateApp does. The ports of the plan are
// free now, and something else can take one before the import.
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
	ofApps, err := m.control.View(by).PortsOfMachine(ctx, chosen.Fingerprint)
	if err != nil {
		return ImportPlan{}, err
	}
	free := portSearch{isFree: map[int]bool{}, ofApps: ofApps, ask: func(ports []int) ([]app.UsedPort, error) {
		return m.usedPorts(ctx, chosen.Machine, ports)
	}}
	plan := compose.Convert(source, choices, compose.Machine{FreePort: free.has})
	if free.failed != nil {
		return ImportPlan{}, free.failed
	}
	if slices.ContainsFunc(projects, func(p store.Project) bool { return p.Name == plan.Project }) {
		plan.Stops = append(plan.Stops, compose.Finding{
			Key: "name", Text: "another project already has the name " + plan.Project, Options: []string{"--project <name>"},
		})
	}
	return ImportPlan{Plan: plan, Machine: chosen.Name}, nil
}
