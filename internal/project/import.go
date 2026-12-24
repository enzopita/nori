package project

import (
	"context"
	"crypto/hmac"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"

	"github.com/enzopita/nori/internal/access"
	"github.com/enzopita/nori/internal/app"
	"github.com/enzopita/nori/internal/compose"
	"github.com/enzopita/nori/internal/store"
	"github.com/enzopita/nori/internal/trust"
)

// ErrPlanChanged means that an import would not create what its plan showed, or that
// something keeps it from doing that now.
var ErrPlanChanged = errors.New("the import would not create what the plan showed, because a file, a value, a choice or the server changed since, and nothing was created. Ask for a new plan")

// NewImport is what a person wants to import, with what they chose.
type NewImport struct {
	Machine string // name, or empty for the only one
	Source  compose.Source
	Choices compose.Choices
	// Passwords are the ones of the credentials of compose.Choices.Registries, by the
	// registry.
	Passwords map[string]app.Hidden
}

// ImportPlan is what importing a Compose file would create on a machine.
type ImportPlan struct {
	compose.Plan
	Machine string // name
	// Mark stands for the plan with all that it hides. Only this server makes it, so nobody
	// finds out from it what is hidden. It is empty if the import is not possible.
	Mark string
}

// PlanImport returns the plan of an import. It creates nothing, and still needs admin
// permission over the whole installation, as the import does. It returns
// access.ErrMachineNotFound, ErrMachineRequired and ErrMachineOffline as CreateApp does.
// The ports of the plan are free now, and something else can take one before the import.
func (m *Manager) PlanImport(ctx context.Context, by access.Identity, wanted NewImport) (ImportPlan, error) {
	if err := m.control.AskInstallation(ctx, by, access.ActionPlanImport, wanted.Choices.Project); err != nil {
		return ImportPlan{}, err
	}
	plan, _, err := m.planImport(ctx, by, wanted)
	return plan, err
}

// planImport is what PlanImport and Import share, so that one creates what the other
// showed. It also returns the certificate of the machine.
func (m *Manager) planImport(ctx context.Context, by access.Identity, wanted NewImport) (ImportPlan, trust.Fingerprint, error) {
	var nothing trust.Fingerprint
	machines, err := m.control.Machines(ctx)
	if err != nil {
		return ImportPlan{}, nothing, err
	}
	chosen, err := choose(machines, wanted.Machine)
	if err != nil {
		return ImportPlan{}, nothing, err
	}
	if !chosen.Online {
		return ImportPlan{}, nothing, ErrMachineOffline
	}
	projects, err := m.control.View(by).Projects(ctx)
	if err != nil {
		return ImportPlan{}, nothing, err
	}
	ofApps, err := m.control.View(by).PortsOfMachine(ctx, chosen.Fingerprint)
	if err != nil {
		return ImportPlan{}, nothing, err
	}
	free := portSearch{isFree: map[int]bool{}, ofApps: ofApps, ask: func(ports []int) ([]app.UsedPort, error) {
		return m.usedPorts(ctx, chosen.Machine, ports)
	}}
	plan := compose.Convert(wanted.Source, wanted.Choices, compose.Machine{FreePort: free.has, Architecture: chosen.Architecture})
	if free.failed != nil {
		return ImportPlan{}, nothing, free.failed
	}
	if slices.ContainsFunc(projects, func(p store.Project) bool { return p.Name == plan.Project }) {
		plan.Stops = append(plan.Stops, compose.Finding{
			Key: "name", Text: "another project already has the name " + plan.Project, Options: []string{"--project <name>"},
		})
	}
	mark, err := m.markOf(plan, wanted, chosen.Fingerprint)
	if err != nil {
		return ImportPlan{}, nothing, err
	}
	return ImportPlan{Plan: plan, Machine: chosen.Name, Mark: mark}, chosen.Fingerprint, nil
}

// markOf returns the mark of a plan, as ImportPlan says. It is another one if anything
// that the import receives or creates is, also what the plan does not show.
func (m *Manager) markOf(plan compose.Plan, wanted NewImport, machine trust.Fingerprint) (string, error) {
	if len(plan.Stops) != 0 || len(plan.Missing) != 0 {
		return "", nil
	}
	type created struct {
		Name     string
		Document app.Document
	}
	apps := make([]created, 0, len(plan.Apps))
	for i := range plan.Apps {
		apps = append(apps, created{plan.Apps[i].Name, plan.Apps[i].Created.Document})
	}
	// Nothing else that the server makes a digest of begins like this.
	content, err := json.Marshal([]any{"mark of a plan", machine, wanted.Source, wanted.Choices, wanted.Passwords, plan.Project, apps})
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(m.control.Mark(content)[:16]), nil // which nobody guesses either, and a person can copy
}

// Import starts the operation that creates what a plan showed, and returns it. The plan is
// the one with the mark, of the same source and choices. It needs admin permission over the
// whole installation. It returns ErrPlanChanged if the import would create anything else
// now, or is not possible anymore, ErrTooMany as Create does, and the errors of PlanImport.
// From then on, others see the project with all of its apps, and the project is gone again
// if an image cannot be downloaded. The audit log has what was accepted or denied.
func (m *Manager) Import(ctx context.Context, by access.Identity, wanted NewImport, mark string) (Operation, error) {
	if err := m.control.AskInstallation(ctx, by, access.ActionImportProject, wanted.Choices.Project); err != nil {
		return Operation{}, err
	}
	// Whether the request was made before is checked below, and then this does not matter.
	plan, machine, unusable := m.planImport(ctx, by, wanted)
	target := plan.Project
	if unusable != nil {
		target = wanted.Choices.Project
	}
	started, err := m.control.ChangeInstallation(ctx, by, access.ActionImportProject, target, func(change *store.InstallationChange) (Operation, error) {
		if errors.Is(unusable, ErrMachineOffline) {
			return Operation{}, access.RefusedError{Reason: unusable}
		}
		if unusable != nil {
			return Operation{}, unusable
		}
		if plan.Mark == "" || !hmac.Equal([]byte(plan.Mark), []byte(mark)) {
			return Operation{}, access.RefusedError{Reason: ErrPlanChanged}
		}
		return createPlanned(ctx, change, plan.Plan, wanted.Passwords, machine)
	})
	if err != nil {
		return Operation{}, err
	}
	// If the server is stopping, the import goes on when it starts again.
	_ = m.work.Go(func(ctx context.Context) { m.goOnWithImport(ctx, started.ID) }) //nolint:errcheck // see above
	return m.now(started), nil
}

// createPlanned reserves all that a plan creates, and starts the import. Something can have
// taken a name or a port since the plan was made, a moment ago.
func createPlanned(
	ctx context.Context, change *store.InstallationChange, plan compose.Plan, passwords map[string]app.Hidden, machine trust.Fingerprint,
) (Operation, error) {
	created, err := change.CreateProject(ctx, plan.Project)
	switch {
	case errors.Is(err, store.ErrNameTaken):
		return Operation{}, access.RefusedError{Reason: ErrPlanChanged}
	case errors.Is(err, store.ErrNoIDRange):
		return Operation{}, access.RefusedError{Reason: ErrTooMany}
	case err != nil:
		return Operation{}, err
	}
	var images []string
	for i := range plan.Apps {
		full, err := app.FullImage(plan.Apps[i].Created.Image)
		if err != nil {
			return Operation{}, err
		}
		if !slices.Contains(images, full) {
			images = append(images, full)
		}
	}
	return change.StartImport(ctx, created, machine, images, func(change *store.ProjectChange) error {
		for _, secret := range plan.Secrets {
			if _, err := change.CreateSecret(ctx, secret.Name, app.Hidden(secret.Value.Value())); err != nil {
				return err
			}
		}
		for _, registry := range plan.Registries {
			credential := store.RegistryCredential{Registry: registry.Name, User: registry.User}
			if err := change.AddRegistryCredential(ctx, credential, passwords[registry.Name]); err != nil {
				return err
			}
		}
		for i := range plan.Apps {
			if err := createPlannedApp(ctx, change, &plan.Apps[i], machine); err != nil {
				return err
			}
		}
		return nil
	})
}

func createPlannedApp(ctx context.Context, change *store.ProjectChange, planned *compose.App, machine trust.Fingerprint) error {
	started, err := change.CreateApp(ctx, planned.Name, machine, planned.Created.Document, nil) // the plan chose each port
	if portRefusal(err) != nil || errors.Is(err, store.ErrNotFound) {
		return access.RefusedError{Reason: ErrPlanChanged}
	}
	if err != nil {
		return err
	}
	if err := useSecrets(ctx, change, started); err != nil {
		return err
	}
	if planned.Created.Job {
		_, err = change.RunJob(ctx, started)
	}
	return err
}
