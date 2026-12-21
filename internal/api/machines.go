package api

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/enzopita/nori/internal/access"
)

// MachineName is the name of a machine. Wherever the API receives one, it
// accepts the same names as for an access token.
type MachineName string

// Schema describes the names that the API accepts.
func (MachineName) Schema(huma.Registry) *huma.Schema { return machineNameRule.schema() }

// Check returns why the API would refuse the name, if it would.
func (n MachineName) Check() error { return machineNameRule.check(string(n)) }

// PodmanVersion is a version of Podman, as Podman says it.
type PodmanVersion string

// Schema describes the versions that the API accepts.
func (PodmanVersion) Schema(huma.Registry) *huma.Schema { return podmanVersionRule.schema() }

// MachineDescription is what a machine says of itself.
type MachineDescription struct {
	Architecture  string        `json:"architecture" enum:"amd64,arm64" doc:"Architecture of the machine"`
	PodmanVersion PodmanVersion `json:"podman_version" doc:"Version of Podman on the machine"`
}

// Check returns why the API would refuse the description, if it would.
func (d MachineDescription) Check() error {
	if d.Architecture != "amd64" && d.Architecture != "arm64" {
		return fmt.Errorf("%q is not an architecture that Nori runs on", d.Architecture)
	}
	return podmanVersionRule.check(string(d.PodmanVersion))
}

// Machine describes a machine.
type Machine struct {
	Name MachineName `json:"name" doc:"Name that tells the machine apart from the others"`
	MachineDescription
}

func machineOf(machine access.Machine) Machine {
	return Machine{
		Name:          MachineName(machine.Name),
		Architecture:  machine.Architecture,
		PodmanVersion: PodmanVersion(machine.PodmanVersion),
	}
}

// Machines lists machines.
type Machines struct {
	Machines []Machine `json:"machines" doc:"Machines, by name"`
}

// CreatedJoinToken is a new join token, along with what a machine needs to use
// it.
type CreatedJoinToken struct {
	Secret    string    `json:"join_token" doc:"The join token itself. The server does not keep it, so it cannot be shown again"`
	ExpiresAt time.Time `json:"expires_at" doc:"When the join token stops working, unless a machine uses it before"`
	ListensOn string    `json:"listens_on" doc:"Address that the server listens on, which other machines may know by another name"`
}

// JoiningMachine is a machine that asks to join.
type JoiningMachine struct {
	Machine
	CertificateRequest []byte `json:"certificate_request" doc:"Request for the certificate of the agent, as PKCS #10 in DER"`
}

// JoinedMachine is what a machine receives when it joins.
type JoinedMachine struct {
	Certificate []byte `json:"certificate" doc:"Certificate with which the agent connects, in DER"`
}

func registerMachines(api huma.API, control *access.Control, listensOn string) {
	type listResponse struct{ Body Machines }
	huma.Register(api, huma.Operation{
		OperationID: "list-machines",
		Method:      http.MethodGet,
		Path:        MachinesPath,
		Summary:     "List the machines",
	}, func(ctx context.Context, _ *struct{}) (*listResponse, error) {
		machines, err := control.Machines(ctx)
		if err != nil {
			return nil, apiError(err)
		}
		return &listResponse{Body: Machines{Machines: each(machines, machineOf)}}, nil
	})

	type createResponse struct{ Body CreatedJoinToken }
	huma.Register(api, huma.Operation{
		OperationID:   "create-join-token",
		Method:        http.MethodPost,
		Path:          JoinTokensPath,
		Summary:       "Create a join token, with which one machine can join",
		DefaultStatus: http.StatusCreated,
		Errors:        []int{http.StatusForbidden},
	}, func(ctx context.Context, _ *struct{}) (*createResponse, error) {
		token, expiresAt, err := control.AddMachine(ctx, identityFrom(ctx))
		if err != nil {
			return nil, apiError(err)
		}
		return &createResponse{Body: CreatedJoinToken{Secret: token, ExpiresAt: expiresAt, ListensOn: listensOn}}, nil
	})

	type joinResponse struct{ Body JoinedMachine }
	huma.Register(api, huma.Operation{
		OperationID:   "join",
		Method:        http.MethodPost,
		Path:          JoinPath,
		Summary:       "Join a machine, with a join token instead of an access token",
		DefaultStatus: http.StatusCreated,
		Security:      []map[string][]string{{"joinToken": {}}},
		Errors:        []int{http.StatusConflict},
	}, func(ctx context.Context, request *struct{ Body JoiningMachine }) (*joinResponse, error) {
		machine := access.Machine{
			Name:          string(request.Body.Name),
			Architecture:  request.Body.Architecture,
			PodmanVersion: string(request.Body.PodmanVersion),
		}
		certificate, err := control.Join(ctx, joiningFrom(ctx), machine, request.Body.CertificateRequest)
		if err != nil {
			return nil, apiError(err)
		}
		return &joinResponse{Body: JoinedMachine{Certificate: certificate}}, nil
	})
}
