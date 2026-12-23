package store

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"slices"

	"github.com/enzopita/nori/internal/app"
)

// PortTakenError means that an app cannot have the port of the machine that its
// document asks for, because an app has it.
type PortTakenError struct {
	Index int    // of the port in the document
	Port  int    // of the machine
	App   string // full name of the app that has it, or empty if the access token does not cover it
	// ChosenFor is another port of the container, if Nori chose the port of the machine
	// for that one, and the document of the same app still has it. Otherwise it is 0.
	ChosenFor int
}

func (PortTakenError) Error() string { return "an app has the port of the machine" }

// ErrNoFreePort means that every port that was offered belongs to another app.
var ErrNoFreePort = errors.New("no port is free")

// PortsOfMachine returns the ports of the machine with this certificate that its apps
// have, whether they run or not. It leaves out the ones of projects that are not covered.
func (v View) PortsOfMachine(ctx context.Context, machine [sha256.Size]byte) ([]int, error) {
	rows, err := v.db.QueryContext(ctx, `SELECT ports.port FROM ports JOIN apps ON apps.id = ports.app_id
		JOIN projects ON projects.id = apps.project_id
		WHERE ports.machine_id = (SELECT id FROM machines WHERE fingerprint = ?2) AND `+coveredByToken, v.by, machine[:])
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ports []int
	for rows.Next() {
		var port int
		if err := rows.Scan(&port); err != nil {
			return nil, err
		}
		ports = append(ports, port)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return ports, nil
}

// ReservePorts gives the app of an operation that this change started the ports of its
// machine that the document of the operation has, and one of the free ones wherever the
// document leaves that to Nori. The app also keeps the ones that it has, until the
// operation ends with ReturnPorts or KeepPorts. No two apps of a machine ever have the
// same one, whether they run or not. It returns the operation with the ports, or a
// PortTakenError or ErrNoFreePort.
func (c *ProjectChange) ReservePorts(ctx context.Context, started Operation, free []int) (Operation, error) {
	reserve := func(port int, of app.Port) (bool, error) {
		return changesRow(ctx, c.tx, `INSERT INTO ports (machine_id, port, app_id, container_port, chosen_by_nori, operation_id)
			SELECT machine_id, ?, id, ?, ?, ? FROM apps WHERE id = ? ON CONFLICT (machine_id, port) DO NOTHING`,
			port, of.Container, of.Machine == 0, started.ID, started.App.ID)
	}
	// The ones that a person chose come first, so that Nori chooses none of them.
	for i, port := range started.Document.Ports {
		if port.Machine == 0 {
			continue
		}
		reserved, err := reserve(port.Machine, port)
		if err != nil {
			return Operation{}, err
		}
		if reserved {
			continue
		}
		if err := c.whoHasPort(ctx, started, i); err != nil {
			return Operation{}, err
		}
	}
	for _, port := range started.Document.Ports {
		_, reserved := started.App.ChosenPorts[port.Container]
		for reserved = reserved || port.Machine != 0; !reserved; {
			if len(free) == 0 {
				return Operation{}, ErrNoFreePort
			}
			var err error
			if reserved, err = reserve(free[0], port); err != nil {
				return Operation{}, err
			}
			free = free[1:]
		}
	}
	return c.again(ctx, started)
}

// whoHasPort returns a PortTakenError for a port of the document of an operation that
// an app has already, unless it is the same app and can use it like that.
func (c *ProjectChange) whoHasPort(ctx context.Context, started Operation, index int) error {
	port := started.Document.Ports[index].Machine
	for container, chosen := range started.App.ChosenPorts {
		leavesItToNori := func(p app.Port) bool { return p.Container == container && p.Machine == 0 }
		if chosen == port && slices.ContainsFunc(started.Document.Ports, leavesItToNori) {
			return PortTakenError{Index: index, Port: port, App: started.App.FullName(), ChosenFor: container}
		}
	}
	var id, project, name string
	var covered bool
	err := c.tx.QueryRowContext(ctx, `SELECT apps.id, projects.name, apps.name, `+coveredByToken+` FROM ports JOIN apps ON apps.id = ports.app_id
		JOIN projects ON projects.id = apps.project_id
		WHERE ports.port = ?2 AND ports.machine_id = (SELECT machine_id FROM apps WHERE id = ?3)`,
		c.by, port, started.App.ID).Scan(&id, &project, &name, &covered)
	switch {
	case err != nil:
		return err
	case id == started.App.ID:
		return nil
	case !covered:
		return PortTakenError{Index: index, Port: port}
	default:
		return PortTakenError{Index: index, Port: port, App: app.FullName(project, name)}
	}
}

// ReturnPorts frees the ports that the operation gave to the app. It is for one that
// left the app as it was.
func (c *OperationChange) ReturnPorts(ctx context.Context) error {
	_, err := c.tx.ExecContext(ctx, `DELETE FROM ports WHERE operation_id = ?`, c.Operation.ID)
	return err
}

// KeepPorts frees the ports of the app that a person chose, except the ones of the
// document that the operation gave it, which is the one that it had if the operation has
// none.
func (c *OperationChange) KeepPorts(ctx context.Context) error {
	document := c.Operation.Document
	if document == nil {
		document = &c.Operation.App.Document
	}
	kept := []int{}
	for _, port := range document.Ports {
		if port.Machine != 0 {
			kept = append(kept, port.Machine)
		}
	}
	list, err := json.Marshal(kept)
	if err != nil {
		return err
	}
	_, err = c.tx.ExecContext(ctx, `DELETE FROM ports WHERE app_id = ? AND NOT chosen_by_nori AND port NOT IN (SELECT value FROM json_each(?))`,
		c.Operation.App.ID, string(list))
	return err
}
