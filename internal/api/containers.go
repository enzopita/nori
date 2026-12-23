package api

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/enzopita/nori/internal/access"
)

// ContainerDescription is what a machine says of one of its containers.
type ContainerDescription struct {
	Name      string    `json:"name" doc:"Name of the container, which no other container of the machine has"`
	Image     string    `json:"image" doc:"Image of the container. Empty if it has none, as when it was created from a directory"`
	State     string    `json:"state" doc:"State of the container, as Podman names it, such as running or exited"`
	CreatedAt time.Time `json:"created_at" doc:"When the container was created, by the clock of the machine"`
}

// Check returns why the description is not safe to show, if it is not.
func (d ContainerDescription) Check() error {
	// Go reads times that it cannot write, such as one with a time zone of 24 hours.
	_, err := d.CreatedAt.MarshalText()
	return errors.Join(containerNameRule.check(d.Name), containerImageRule.check(d.Image), containerStateRule.check(d.State), err)
}

// Container describes a container of a machine.
type Container struct {
	Machine MachineName `json:"machine" doc:"Name of the machine where the container is"`
	ContainerDescription
	Kind string `json:"kind" enum:"unmanaged" doc:"Always unmanaged: Nori did not create the container, and never changes it"`
}

// unmanaged is the kind of a container that Nori did not create. There is no
// other yet, because Nori creates none.
const unmanaged = "unmanaged"

// Containers lists containers.
type Containers struct {
	Containers      []Container   `json:"containers" doc:"Containers, by machine and by name"`
	MissingMachines []MachineName `json:"missing_machines" doc:"Names of the machines whose containers the server could not get, and that the list lacks"`
}

// Agents reaches the agents of the machines.
type Agents interface {
	// Containers returns the containers of a machine, in any order, unless the
	// machine did not answer.
	Containers(ctx context.Context, machine access.Machine) (containers []ContainerDescription, answered bool)
}

// registerContainers offers containers only to be read.
func (r routes) registerContainers() {
	type listResponse struct{ Body Containers }
	register(r.api, huma.Operation{
		OperationID: "list-containers",
		Method:      http.MethodGet,
		Path:        ContainersPath,
		Summary:     "List the containers of every machine, including the stopped ones",
		Description: "Only the containers of the nori user of each machine are visible. Those of root and of other users are not, because Nori runs without root. An access token for some projects sees only their containers, and an unmanaged one belongs to no project.",
	}, []failure{machineNotFound}, func(ctx context.Context, request *struct {
		Machine MachineName `query:"machine" doc:"Name of the only machine whose containers to list"`
	},
	) (*listResponse, error) {
		machines, err := r.control.Machines(ctx)
		if err != nil {
			return nil, err
		}
		if request.Machine != "" {
			machines = slices.DeleteFunc(machines, func(m access.Machine) bool { return m.Name != string(request.Machine) })
			if len(machines) == 0 {
				return nil, access.ErrMachineNotFound
			}
		}
		return &listResponse{Body: r.listContainers(ctx, identityFrom(ctx).Scope, machines)}, nil
	})
}

// listContainers asks all machines at the same time, so that the list takes as
// long as the slowest one, and not as long as all of them. It leaves out the
// containers that the scope does not cover.
func (r routes) listContainers(ctx context.Context, scope access.Scope, machines []access.Machine) Containers {
	type answer struct {
		containers []ContainerDescription
		answered   bool
	}
	answers := make([]answer, len(machines))
	var asking sync.WaitGroup
	for i, machine := range machines {
		asking.Go(func() { answers[i].containers, answers[i].answered = r.agents.Containers(ctx, machine) })
	}
	asking.Wait()

	// Neither is nil, so that an empty list is [] in JSON, not null.
	list := Containers{Containers: []Container{}, MissingMachines: []MachineName{}}
	for i, machine := range machines {
		name := MachineName(machine.Name)
		if !answers[i].answered {
			list.MissingMachines = append(list.MissingMachines, name)
			continue
		}
		containers := answers[i].containers
		slices.SortFunc(containers, func(a, b ContainerDescription) int { return strings.Compare(a.Name, b.Name) })
		for _, container := range containers {
			// Nori created none of them, so they belong to no project.
			if !scope.Installation {
				continue
			}
			list.Containers = append(list.Containers, Container{Machine: name, ContainerDescription: container, Kind: unmanaged})
		}
	}
	return list
}
