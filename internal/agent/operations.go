package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"time"

	"github.com/enzopita/nori/internal/api"
	"github.com/enzopita/nori/internal/app"
	"github.com/enzopita/nori/internal/background"
	"github.com/enzopita/nori/internal/link"
	"github.com/enzopita/nori/internal/podman"
	"github.com/enzopita/nori/internal/private"
)

// operations are the ones that the server asked of this machine. Each one has a file
// of its own, written before anything that depends on it happens. The file stays
// after the operation, so that a late copy of it does nothing.
type operations struct {
	directory string
	apps      podman.Apps
	work      *background.Group

	mu      sync.Mutex
	records map[string]*record // the ones whose result the server does not have, by ID
}

// record is what the agent keeps of an operation.
type record struct {
	Order   app.Order    `json:"order"`
	Allowed bool         `json:"allowed"` // whether the server let it begin
	Steps   []app.Step   `json:"steps"`
	Outcome *app.Outcome `json:"outcome,omitempty"`
	// Confirmed says that the server has the result.
	Confirmed bool `json:"confirmed"`

	changed chan struct{} // closed when there is something new to tell
}

const operationsName = "operations"

// openOperations returns the operations that the agent with the data in a directory
// kept.
func openOperations(data string, work *background.Group) (*operations, error) {
	o := &operations{directory: filepath.Join(data, operationsName), work: work, records: map[string]*record{}}
	files, err := filepath.Glob(filepath.Join(o.directory, "*"+recordSuffix))
	if err != nil {
		return nil, err
	}
	for _, file := range files {
		id := strings.TrimSuffix(filepath.Base(file), recordSuffix)
		kept, err := o.read(id)
		if err != nil {
			return nil, err
		}
		if !kept.Confirmed {
			o.records[id] = kept
		}
	}
	return o, nil
}

const recordSuffix = ".json"

func (o *operations) path(id string) string { return filepath.Join(o.directory, id+recordSuffix) }

func (o *operations) read(id string) (*record, error) {
	content, err := os.ReadFile(o.path(id))
	if err != nil {
		return nil, err
	}
	kept := &record{changed: make(chan struct{})}
	if err := json.Unmarshal(content, kept); err != nil {
		return nil, fmt.Errorf("read %s: %w", o.path(id), err)
	}
	return kept, nil
}

// find returns the record of an operation, or link.ErrUnknownOperation. The caller
// holds the lock.
func (o *operations) find(id string) (*record, error) {
	if !app.IsID(id) { // it would be part of a path
		return nil, link.ErrUnknownOperation
	}
	if kept, found := o.records[id]; found {
		return kept, nil
	}
	kept, err := o.read(id)
	if errors.Is(err, os.ErrNotExist) {
		return nil, link.ErrUnknownOperation
	}
	return kept, err
}

// change writes a new version of a record down, and then uses it. The caller holds
// the lock.
func (o *operations) change(changed record) error {
	content, err := json.Marshal(changed)
	if err != nil {
		return err
	}
	id := changed.Order.Operation
	file, err := private.Create(o.path(id))
	if err != nil {
		return err
	}
	if err := file.Replace(content); err != nil {
		return err
	}
	if before, found := o.records[id]; found {
		close(before.changed)
	}
	if changed.Confirmed {
		delete(o.records, id) // its file is enough
		return nil
	}
	changed.changed = make(chan struct{})
	o.records[id] = &changed
	return nil
}

func (o *operations) Accept(order app.Order) error {
	if err := check(order); err != nil {
		return err
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	kept, err := o.find(order.Operation)
	if errors.Is(err, link.ErrUnknownOperation) {
		return o.change(record{Order: order})
	}
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(kept.Order, order) {
		return errors.New("the server sent another order with the ID of an operation that this machine has")
	}
	return nil
}

// check returns why an order is not one that this machine carries out. The agent
// trusts nothing that the server says.
func check(order app.Order) error {
	if !app.IsID(order.Operation) || !app.IsID(order.App.Project.ID) {
		return errWrongID
	}
	if order.App.Project.IDRange < 0 || order.App.Project.IDRange > podman.LastIDRange {
		return errors.New("the server sent an order with a range of user IDs that does not exist")
	}
	if err := api.ProjectName(order.App.Project.Name).Check(); err != nil {
		return err
	}
	switch order.Action {
	case app.Create:
		if !app.IsID(order.App.ID) {
			return errWrongID
		}
		if order.Document == nil {
			return errors.New("the server sent an order to create an app without its configuration")
		}
		return errors.Join(api.AppName(order.App.Name).Check(), order.Document.Check(), order.CheckMounts())
	case app.DeleteVolume:
		if !app.IsID(order.Volume) {
			return errWrongID
		}
		return nil
	default:
		return errors.New("the server sent an order for an action that this agent does not know")
	}
}

var errWrongID = errors.New("the server sent an order with an ID that it does not create")

// Allow begins an operation. What is confidential stays in memory, and only while the
// operation needs it: the record never has it.
func (o *operations) Allow(id string, confidential app.Confidential) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	kept, err := o.find(id)
	if err != nil {
		return err
	}
	if kept.Allowed {
		return nil
	}
	allowed := *kept
	allowed.Allowed = true
	if err := o.change(allowed); err != nil {
		return err
	}
	return o.work.Go(func(ctx context.Context) { o.carryOut(ctx, allowed.Order, confidential) })
}

// carryOut does what an order says, and keeps how it ends.
func (o *operations) carryOut(ctx context.Context, order app.Order, confidential app.Confidential) {
	id := order.Operation
	outcome := o.apps.CarryOut(ctx, order, confidential, func(step app.Step) error {
		return o.update(id, func(r *record) { r.Steps = append(r.Steps, step) })
	})
	if ctx.Err() != nil {
		// Stopping the agent interrupted it, which is not how the operation ended.
		slog.Warn("the agent stopped in the middle of an operation", "operation", id)
		return
	}
	if err := o.update(id, func(r *record) { r.Outcome = &outcome }); err != nil {
		slog.Error("could not keep the result of an operation", "operation", id, "error", err)
	}
}

func (o *operations) update(id string, do func(*record)) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	kept, err := o.find(id)
	if err != nil {
		return err
	}
	changed := *kept
	do(&changed)
	return o.change(changed)
}

// progressWait is how long Progress waits for something new. The server gives an
// answer a little longer.
const progressWait = 3 * time.Second

func (o *operations) Progress(ctx context.Context, id string, seen int) (app.Progress, error) {
	ctx, cancel := context.WithTimeout(ctx, progressWait)
	defer cancel()
	for {
		o.mu.Lock()
		kept, err := o.find(id)
		o.mu.Unlock()
		if err != nil {
			return app.Progress{}, err
		}
		if len(kept.Steps) > seen || kept.Outcome != nil || ctx.Err() != nil {
			return app.Progress{Steps: kept.Steps, Outcome: kept.Outcome}, nil
		}
		select {
		case <-kept.changed:
		case <-ctx.Done():
		}
	}
}

func (o *operations) Confirm(id string) error {
	o.mu.Lock()
	kept, err := o.find(id)
	o.mu.Unlock()
	if err != nil || kept.Confirmed {
		return err
	}
	if kept.Outcome == nil {
		return errors.New("the server confirmed the result of an operation that has none")
	}
	return o.update(id, func(r *record) { r.Confirmed = true })
}

func (o *operations) States(ctx context.Context) (app.States, error) { return podman.States(ctx) }
