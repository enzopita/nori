package api

import (
	"context"
	"errors"
	"log/slog"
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

// Check returns why the API would refuse the name, if it would. A client checks a
// name before putting it in a path, as with the name of an access token.
func (n MachineName) Check() error { return machineNameRule.check(string(n)) }

// PodmanVersion is a version of Podman, as Podman says it.
type PodmanVersion string

// Schema describes the versions that the API accepts.
func (PodmanVersion) Schema(huma.Registry) *huma.Schema { return podmanVersionRule.schema() }

// MachineDescription is what a machine says of itself.
type MachineDescription struct {
	Architecture  string        `json:"architecture" enum:"amd64,arm64" doc:"Architecture of the machine"`
	PodmanVersion PodmanVersion `json:"podman_version" doc:"Version of Podman on the machine. An update of Podman can take half a minute to show here"`
}

// Check returns why the API would refuse the description, if it would.
func (d MachineDescription) Check() error {
	if d.Architecture != "amd64" && d.Architecture != "arm64" {
		return errors.New("what the machine says is not an architecture that Nori runs on")
	}
	return podmanVersionRule.check(string(d.PodmanVersion))
}

// Machine describes a machine.
type Machine struct {
	Name     MachineName `json:"name" doc:"Name that tells the machine apart from the others"`
	Online   bool        `json:"online" doc:"Whether the agent of the machine is connected to the server"`
	LastSeen time.Time   `json:"last_seen" doc:"When the server last heard from the machine"`
	MachineDescription
}

func machineOf(machine access.Machine) Machine {
	return Machine{
		Name:          MachineName(machine.Name),
		Online:        machine.Online,
		LastSeen:      machine.LastSeen,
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
	Name MachineName `json:"name" doc:"Name for the machine, which no other machine has"`
	MachineDescription
	CertificateRequest []byte `json:"certificate_request" doc:"Request for the certificate of the agent, which has an ML-DSA-65 key, as PKCS #10 in DER"`
}

// JoinedMachine is what a machine receives when it joins.
type JoinedMachine struct {
	Certificate []byte `json:"certificate" doc:"Certificate with which the agent connects, in DER"`
}

func (r routes) registerMachines() {
	type listResponse struct{ Body Machines }
	register(r.api, huma.Operation{
		OperationID: "list-machines",
		Method:      http.MethodGet,
		Path:        MachinesPath,
		Summary:     "List the machines",
	}, nil, func(ctx context.Context, _ *struct{}) (*listResponse, error) {
		machines, err := r.control.Machines(ctx)
		if err != nil {
			return nil, err
		}
		return &listResponse{Body: Machines{Machines: each(machines, machineOf)}}, nil
	})

	register(r.api, huma.Operation{
		OperationID: "remove-machine",
		Method:      http.MethodDelete,
		Path:        MachinesPath + "/{name}",
		Summary:     "Remove a machine, whose agent is disconnected and cannot connect again",
	}, []failure{permissionDenied, machineNotFound}, func(ctx context.Context, request *struct {
		Name MachineName `path:"name" doc:"Name of the machine"`
	},
	) (*struct{}, error) {
		if err := r.control.RemoveMachine(ctx, identityFrom(ctx), string(request.Name)); err != nil {
			return nil, err
		}
		return nil, nil //nolint:nilnil // Huma answers that there is no content
	})

	type createResponse struct{ Body CreatedJoinToken }
	register(r.api, huma.Operation{
		OperationID:   "create-join-token",
		Method:        http.MethodPost,
		Path:          JoinTokensPath,
		Summary:       "Create a join token, with which one machine can join",
		DefaultStatus: http.StatusCreated,
	}, []failure{permissionDenied}, func(ctx context.Context, _ *struct{}) (*createResponse, error) {
		token, expiresAt, err := r.control.CreateJoinToken(ctx, identityFrom(ctx))
		if err != nil {
			return nil, err
		}
		return &createResponse{Body: CreatedJoinToken{Secret: token, ExpiresAt: expiresAt, ListensOn: r.listensOn}}, nil
	})

	type joinResponse struct{ Body JoinedMachine }
	register(r.api, huma.Operation{
		OperationID:   "join",
		Method:        http.MethodPost,
		Path:          JoinPath,
		Summary:       "Join a machine, with a join token instead of an access token",
		DefaultStatus: http.StatusCreated,
		Security:      []map[string][]string{{"joinToken": {}}},
		Middlewares:   huma.Middlewares{r.recordUnclearJoin},
	}, []failure{machineNameTaken}, func(ctx context.Context, request *struct{ Body JoiningMachine }) (*joinResponse, error) {
		machine := access.Machine{
			Name:          string(request.Body.Name),
			Architecture:  request.Body.Architecture,
			PodmanVersion: string(request.Body.PodmanVersion),
		}
		certificate, err := r.control.Join(ctx, joiningFrom(ctx), machine, request.Body.CertificateRequest)
		if errors.Is(err, access.ErrNotCertificateRequest) {
			return nil, InvalidField("body.certificate_request", err)
		}
		if err != nil {
			return nil, err
		}
		return &joinResponse{Body: JoinedMachine{Certificate: certificate}}, nil
	})
}

// recordUnclearJoin records in the audit log a machine that was refused for what
// its request says. Most of those requests never reach the handler. The other
// refusals are recorded where they are decided.
func (r routes) recordUnclearJoin(ctx huma.Context, next func(huma.Context)) {
	next(ctx)
	switch ctx.Status() {
	case http.StatusCreated, http.StatusUnauthorized, http.StatusConflict, http.StatusInternalServerError:
		return
	}
	if err := r.control.RefuseJoin(ctx.Context(), joiningFrom(ctx.Context())); err != nil {
		slog.Error("could not record a refused join", "error", err)
	}
}
