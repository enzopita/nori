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
	Refusal *Refusal `json:"refusal,omitempty" doc:"Present if the server refused the agent of the machine and accepted none since, so the machine is offline"`
}

// Refusal says why the server refused the agent of a machine. The agent goes on
// trying, and can be accepted.
type Refusal struct {
	ID     string        `json:"id" doc:"Identifies the agent and the reason, to accept that agent"`
	Reason RefusalReason `json:"reason" doc:"With old-number, the agent does not have the number that the server gave on the last connection of the machine. With missing-operation, it has no record, or an old one, of an operation that the server let it begin. Either way, it is a copy, or the machine or the server was restored from a backup, or the connection failed at the wrong moment"`
	// Operations is empty for most agents with an old number.
	Operations []string `json:"operations" doc:"IDs of the operations that the server let the machine begin, and of which the agent has no record, or an old one. Accepting the agent ends them as abandoned"`
}

// RefusalReason is why the server refused an agent.
type RefusalReason string

// The reasons.
const (
	ReasonOldNumber        RefusalReason = access.ReasonOldNumber
	ReasonMissingOperation RefusalReason = access.ReasonMissingOperation
)

// Schema lists the reasons.
func (RefusalReason) Schema(huma.Registry) *huma.Schema {
	return enumOf(ReasonOldNumber, ReasonMissingOperation)
}

// Acceptance is what a caller says to accept an agent that the server refused.
type Acceptance struct {
	Refusal string `json:"refusal" maxLength:"64" doc:"ID of the refusal of the machine, as the list of machines has it. If the agent or the reason changed since, nothing is accepted"`
}

// AcceptedAgent is an agent that the server refused, and that can connect now.
type AcceptedAgent struct {
	Machine MachineName   `json:"machine" doc:"Name of the machine"`
	Reason  RefusalReason `json:"reason" doc:"Why the server had refused the agent"`
}

func machineOf(machine access.Machine) Machine {
	var refusal *Refusal
	if machine.Refusal != nil {
		refusal = &Refusal{ID: machine.Refusal.ID, Reason: RefusalReason(machine.Refusal.Reason), Operations: machine.Refusal.Without}
	}
	return Machine{
		Refusal:       refusal,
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
// it. A request that repeats the one that created it does not get the token.
type CreatedJoinToken struct {
	Secret    string    `json:"join_token,omitempty" doc:"The join token itself. The server does not keep it, so only the first answer to a request has it. If it was lost, create another. The lost one expires by itself"`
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

	registerChangeWithoutAnswer(r, huma.Operation{
		OperationID: "remove-machine",
		Method:      http.MethodDelete,
		Path:        MachinesPath + "/{name}",
		Summary:     "Remove a machine that no project uses, whose agent is disconnected and cannot connect again",
	}, []failure{permissionDenied, machineNotFound, machineInUse}, func(ctx context.Context, by access.Identity, request *struct {
		Name MachineName `path:"name" doc:"Name of the machine"`
	},
	) error {
		return r.projects.RemoveMachine(ctx, by, string(request.Name))
	})

	accepted := func(agent access.AcceptedAgent) AcceptedAgent {
		return AcceptedAgent{Machine: MachineName(agent.Machine), Reason: RefusalReason(agent.Reason)}
	}
	registerChange(r, huma.Operation{
		OperationID: "accept-machine",
		Method:      http.MethodPost,
		Path:        MachinesPath + "/{name}/accept",
		Summary:     "Accept the agent of a machine that the server refused, which then connects by itself",
	}, []failure{permissionDenied, machineNotFound, refusalChanged}, accepted, func(ctx context.Context, by access.Identity, request *struct {
		Name MachineName `path:"name" doc:"Name of the machine"`
		Body Acceptance
	},
	) (access.AcceptedAgent, error) {
		return r.projects.AcceptMachine(ctx, by, string(request.Name), request.Body.Refusal)
	})

	created := func(token access.NewJoinToken) CreatedJoinToken {
		return CreatedJoinToken{Secret: token.Secret, ExpiresAt: token.ExpiresAt, ListensOn: r.listensOn}
	}
	registerChange(r, huma.Operation{
		OperationID:   "create-join-token",
		Method:        http.MethodPost,
		Path:          JoinTokensPath,
		Summary:       "Create a join token, with which one machine can join",
		DefaultStatus: http.StatusCreated,
	}, []failure{permissionDenied}, created, func(ctx context.Context, by access.Identity, _ *struct{}) (access.NewJoinToken, error) {
		return r.control.CreateJoinToken(ctx, by)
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
