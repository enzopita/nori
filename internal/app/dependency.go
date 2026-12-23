package app

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// Dependency is what an app waits for before it starts: another app of its project, on
// the same machine, has to get somewhere.
type Dependency struct {
	App   string    `json:"app" minLength:"1" maxLength:"63" doc:"Name of the other app"`
	Until Condition `json:"until" enum:"started,healthy,ended-well" doc:"Where the other app has to get. With started, its container runs, and did not just end by itself. With healthy, its health check passes, so it needs one. With ended-well, it is a job, and it ended well the last time that it ran, whichever revision it had. A job takes only that one"`
}

// Condition is where an app has to get before the ones that depend on it start.
type Condition string

// The conditions. A new one is a constant here, with its name in the enum of Dependency
// and in Check, and a case in the podman package, which waits for it.
const (
	UntilStarted Condition = "started"
	UntilHealthy Condition = "healthy"
	// UntilEndedWell is about the last time that a job ran. If the job is running, that is
	// this time.
	UntilEndedWell Condition = "ended-well"
)

// Check returns why an app cannot wait for the condition, if it cannot.
func (c Condition) Check() error {
	switch c {
	case UntilStarted, UntilHealthy, UntilEndedWell:
		return nil
	default:
		return errors.New("an app can wait until another one is started or healthy, or until a job ended well, and for nothing else")
	}
}

// MaxDependencies is on how many others an app can depend. That is far more than one needs,
// and as many as a machine looks at in a moment.
const MaxDependencies = 100

var (
	errDependencyTwice     = errors.New("the app is there twice, and another one can wait only for one thing of it")
	errTooManyDependencies = errors.New("an app can depend on at most 100 others")
)

// checkDependencies returns an InvalidError if no app can have the dependencies. Only the
// server knows whether the other apps exist, and which ones they depend on.
func checkDependencies(dependencies []Dependency) error {
	if len(dependencies) > MaxDependencies {
		return InvalidError{"dependencies", errTooManyDependencies}
	}
	seen := map[string]bool{}
	for i, d := range dependencies {
		if seen[d.App] {
			return InvalidError{fmt.Sprintf("dependencies[%d].app", i), errDependencyTwice}
		}
		seen[d.App] = true
		if err := d.Until.Check(); err != nil {
			return InvalidError{fmt.Sprintf("dependencies[%d].until", i), err}
		}
	}
	return nil
}

// Awaited is what a machine has to know of an app that another one waits for.
type Awaited struct {
	ID    string    `json:"id"`
	Name  string    `json:"name"`
	Until Condition `json:"until"`
	// ReadyTimeout is how long the app has to become ready, as its document has it.
	ReadyTimeout string `json:"ready_timeout,omitempty"`
	// Operation is the ID of the one that the app had when the server accepted the order,
	// or empty if it had none. The machine can hear of that one later.
	Operation string `json:"operation,omitempty"`
	// Run is the number of the last time that the job had ended when the server accepted
	// the order, or 0 if there was none, and EndedWell says how it did. They are only for
	// UntilEndedWell. The machine knows about the times after that one.
	Run       int64 `json:"run,omitempty"`
	EndedWell bool  `json:"ended_well,omitempty"`
}

// CircleError means that apps depend on each other, so that none of them could be the
// first one to start.
type CircleError struct {
	// Apps are the names, each one before an app that it depends on. The last one is the
	// first one again.
	Apps []string
}

func (e CircleError) Error() string {
	return "these apps would wait for each other: " + strings.Join(e.Apps, ", ")
}

// InOrder returns the names of apps, each one after all the ones that it depends on, or
// a CircleError. It gets what each app depends on, by its name. A dependency that is not
// one of the apps does not count. The same apps always have the same order.
func InOrder(needs map[string][]string) ([]string, error) {
	order, done := make([]string, 0, len(needs)), map[string]bool{}
	var trail []string // from an app to the one that is visited, through what each one needs
	var visit func(name string) error
	visit = func(name string) error {
		if start := slices.Index(trail, name); start >= 0 {
			return CircleError{append(slices.Clone(trail[start:]), name)}
		}
		needed, exists := needs[name]
		if done[name] || !exists {
			return nil
		}
		trail = append(trail, name)
		for _, other := range slices.Sorted(slices.Values(needed)) {
			if err := visit(other); err != nil {
				return err
			}
		}
		trail = trail[:len(trail)-1]
		done[name] = true
		order = append(order, name)
		return nil
	}
	for _, name := range slices.Sorted(maps.Keys(needs)) {
		if err := visit(name); err != nil {
			return nil, err
		}
	}
	return order, nil
}
