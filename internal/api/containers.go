package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/enzopita/nori/internal/access"
	"github.com/enzopita/nori/internal/app"
)

// ContainerDescription is what a machine says of one of its containers.
type ContainerDescription struct {
	Name      string    `json:"name" doc:"Name of the container, which no other container of the machine has. One of more than 1000 characters is cut, and ends with …"`
	Image     string    `json:"image" doc:"Image of the container. Empty if it has none, as when it was created from a directory. One of more than 1000 characters is cut, and ends with …"`
	State     string    `json:"state" doc:"State of the container, as Podman names it, such as running or exited"`
	CreatedAt time.Time `json:"created_at" doc:"When the container was created, by the clock of the machine"`
	AppID     string    `json:"app_id,omitempty" doc:"ID of the app that the container belongs to. It is missing if the container is unmanaged"`
}

// Check returns why the description is not safe to show, if it is not.
func (d ContainerDescription) Check() error {
	// Go reads times that it cannot write, such as one with a time zone of 24 hours.
	_, err := d.CreatedAt.MarshalText()
	return errors.Join(checkContainerName(d.Name), checkPrintable("the image of a container", d.Image), containerStateRule.check(d.State), err, checkAppID(d.AppID))
}

func checkContainerName(name string) error {
	if name == "" {
		return errors.New("a container has no name")
	}
	return checkPrintable("the name of a container", name)
}

// checkPrintable returns why a text is not as an agent sends what other people chose, if it
// is not. The agent makes it so, because one text that the server refuses would hide every
// other container of the machine.
func checkPrintable(what, text string) error {
	if text != app.Printable(text) {
		return fmt.Errorf("it cannot be %s: it needs to be one line that a terminal can show, and not too long", what)
	}
	return nil
}

func checkAppID(id string) error {
	if id != "" && !app.IsID(id) {
		return errors.New("a container has an app with an ID that Nori does not create")
	}
	return nil
}

// Container describes a container of a machine.
type Container struct {
	Machine MachineName `json:"machine" doc:"Name of the machine where the container is"`
	ContainerDescription
	Kind    ContainerKind `json:"kind" doc:"With app, the container belongs to an app. With unmanaged, Nori did not create it, or forgot its machine since, and never changes it, unless it has a name that Nori reserves for its apps, nori-app-<id>"`
	Project ProjectName   `json:"project,omitempty" doc:"Name of the project of that app"`
	App     AppName       `json:"app,omitempty" doc:"Name of that app"`
}

// ContainerKind says what a container is for Nori.
type ContainerKind string

// The kinds.
const (
	ContainerOfApp     ContainerKind = "app"
	ContainerUnmanaged ContainerKind = "unmanaged"
)

// Schema lists the kinds.
func (ContainerKind) Schema(huma.Registry) *huma.Schema {
	return enumOf(ContainerOfApp, ContainerUnmanaged)
}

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
		list, err := r.listContainers(ctx, identityFrom(ctx), machines)
		if err != nil {
			return nil, err
		}
		return &listResponse{Body: list}, nil
	})
}

// listContainers asks all machines at the same time, so that the list takes as
// long as the slowest one, and not as long as all of them. An access token for some
// projects sees only the containers of their apps.
func (r routes) listContainers(ctx context.Context, by access.Identity, machines []access.Machine) (Containers, error) {
	type answer struct {
		containers []ContainerDescription
		answered   bool
	}
	answers := make([]answer, len(machines))
	var asking sync.WaitGroup
	for i := range machines {
		asking.Go(func() { answers[i].containers, answers[i].answered = r.agents.Containers(ctx, machines[i]) })
	}
	asking.Wait()
	// Read after the machines answered, so that no container of theirs belongs to an
	// app that is newer than this.
	places, err := r.projects.Places(ctx, by)
	if err != nil {
		return Containers{}, err
	}

	// Neither is nil, so that an empty list is [] in JSON, not null.
	list := Containers{Containers: []Container{}, MissingMachines: []MachineName{}}
	for i := range machines {
		name := MachineName(machines[i].Name)
		if !answers[i].answered {
			list.MissingMachines = append(list.MissingMachines, name)
			continue
		}
		containers := answers[i].containers
		slices.SortFunc(containers, func(a, b ContainerDescription) int { return strings.Compare(a.Name, b.Name) })
		for _, container := range containers {
			listed := Container{Machine: name, ContainerDescription: container, Kind: ContainerUnmanaged}
			// A machine can say anything of its containers, so the app has to be there.
			place, known := places[container.AppID]
			switch {
			case known && place.Machine == machines[i].Name:
				listed.Kind, listed.Project, listed.App = ContainerOfApp, ProjectName(place.Project), AppName(place.App)
			case !by.Scope.Installation:
				continue
			default:
				listed.AppID = ""
			}
			list.Containers = append(list.Containers, listed)
		}
	}
	return list, nil
}
