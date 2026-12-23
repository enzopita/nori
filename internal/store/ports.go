package store

import (
	"context"
	"database/sql"
	"errors"

	"github.com/enzopita/nori/internal/app"
)

// PortTakenError means that an app cannot have the port of the machine that its
// document asks for, because another app has it.
type PortTakenError struct {
	Index int    // of the port in the document
	App   string // full name of the other app, or empty if the access token does not cover it
}

func (PortTakenError) Error() string { return "another app has the port of the machine" }

// ErrNoFreePort means that every port that was offered belongs to another app.
var ErrNoFreePort = errors.New("no port is free")

// reservePorts gives an app the ports of its machine that a document has, and one of
// the free ones wherever the document leaves that to Nori. No two apps of a machine
// ever have the same one, whether they run or not. It returns a PortTakenError or
// ErrNoFreePort.
func (c *ProjectChange) reservePorts(ctx context.Context, appID string, machine int64, document app.Document, free []int) error {
	reserve := func(port int, of app.Port) (bool, error) {
		return changesRow(ctx, c.tx, `INSERT INTO ports (machine_id, port, app_id, container_port, chosen_by_nori) VALUES (?, ?, ?, ?, ?)
			ON CONFLICT (machine_id, port) DO NOTHING`, machine, port, appID, of.Container, of.Machine == 0)
	}
	// The ones that a person chose come first, so that Nori chooses none of them.
	for i, port := range document.Ports {
		if port.Machine == 0 {
			continue
		}
		reserved, err := reserve(port.Machine, port)
		if err != nil {
			return err
		}
		if !reserved {
			taken := PortTakenError{Index: i}
			if taken.App, err = c.appWithPort(ctx, machine, port.Machine); err != nil {
				return err
			}
			return taken
		}
	}
	for _, port := range document.Ports {
		for reserved := port.Machine != 0; !reserved; {
			if len(free) == 0 {
				return ErrNoFreePort
			}
			var err error
			if reserved, err = reserve(free[0], port); err != nil {
				return err
			}
			free = free[1:]
		}
	}
	return nil
}

// appWithPort returns the full name of the app that has a port of a machine, or
// nothing if the access token does not cover it.
func (c *ProjectChange) appWithPort(ctx context.Context, machine int64, port int) (string, error) {
	var project, name string
	err := c.tx.QueryRowContext(ctx, `SELECT projects.name, apps.name FROM ports JOIN apps ON apps.id = ports.app_id
		JOIN projects ON projects.id = apps.project_id WHERE ports.machine_id = ?2 AND ports.port = ?3 AND `+coveredByToken,
		c.by, machine, port).Scan(&project, &name)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return app.FullName(project, name), nil
}
