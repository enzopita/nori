package store

import (
	"context"
	"crypto/sha256"
	"encoding/json"

	"github.com/enzopita/nori/internal/app"
)

// projectImporter is the ID of the import that creates a project, while its images are
// being downloaded, or NULL.
const projectImporter = `(SELECT operations.part_of FROM operations WHERE operations.project_id = projects.id
	AND operations.action = '` + string(app.Download) + `' AND operations.ended_at IS NULL)`

// StartImport starts the operation that creates a project, which this change created, on
// the machine whose certificate has a fingerprint. Its first part downloads the images. The
// function create gives the project what the import creates, and each app that it creates is
// another part.
func (c *InstallationChange) StartImport(
	ctx context.Context, project Project, machine [sha256.Size]byte, images []string, create func(*ProjectChange) error,
) (Operation, error) {
	const start = `INSERT INTO operations (id, part_of, project_id, machine_id, images, action, steps, result, reason, unrestored, created_at)
		VALUES (?, ?, ?, (SELECT id FROM machines WHERE fingerprint = ?), ?, ?, '[]', ?, '', FALSE, unixepoch())`
	toDownload := map[string]string{}
	for _, image := range images {
		toDownload[image] = ""
	}
	written, err := json.Marshal(toDownload)
	if err != nil {
		return Operation{}, err
	}
	whole := newID()
	if _, err := c.tx.ExecContext(ctx, start, whole, nil, project.ID, nil, nil, app.Import, app.Running); err != nil {
		return Operation{}, err
	}
	if _, err := c.tx.ExecContext(ctx, start, newID(), whole, project.ID, machine[:], string(written), app.Download, app.Running); err != nil {
		return Operation{}, err
	}
	if err := create(&ProjectChange{change: c.change, Project: project, partOf: whole}); err != nil {
		return Operation{}, err
	}
	return c.accept(ctx, whole)
}

// Mark returns a text that only this server makes of a content, and always the same one.
// Without the server, nobody can find out from it what the content was.
func (s *Store) Mark(content []byte) []byte { return s.sealer.digestOf(content) }

// KeepImages records the exact versions of the images that the operation downloaded, by
// their complete names.
func (c *OperationChange) KeepImages(ctx context.Context, exact map[string]string) error {
	written, err := json.Marshal(exact)
	if err != nil {
		return err
	}
	_, err = c.tx.ExecContext(ctx, `UPDATE operations SET images = ? WHERE id = ?`, string(written), c.Operation.ID)
	return err
}

// UndoImport removes the project of the import with all that the import gave it, of which
// no machine has anything. The parts that did not end are cancelled.
func (c *OperationChange) UndoImport(ctx context.Context) error {
	project := c.Operation.App.Project.ID
	for i := range c.Operation.Parts {
		part := &c.Operation.Parts[i]
		if !part.EndedAt.IsZero() {
			continue
		}
		if _, err := c.tx.ExecContext(ctx, `DELETE FROM job_runs WHERE operation_id = ?`, part.ID); err != nil {
			return err
		}
		if _, err := c.tx.ExecContext(ctx, `UPDATE operations SET result = ?, ended_at = unixepoch() WHERE id = ?`, app.Cancelled, part.ID); err != nil {
			return err
		}
		if err := c.removeApp(ctx, part.App.ID); err != nil {
			return err
		}
	}
	if _, err := c.tx.ExecContext(ctx, `UPDATE volumes SET removed_at = unixepoch() WHERE removed_at IS NULL AND project_id = ?`, project); err != nil {
		return err
	}
	return forgetProject(ctx, c.tx, project)
}
