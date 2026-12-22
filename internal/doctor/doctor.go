// Package doctor checks whether a machine is ready to run Nori. It never
// changes anything.
package doctor

import (
	"context"
	"errors"
	"fmt"
	"os/user"

	"github.com/enzopita/nori/internal/api"
)

// Examination is what the doctor found on a machine.
type Examination struct {
	User     string // the user that would run Nori
	Problems []api.Problem
}

var errRoot = errors.New("nori never runs as root. Check the user that will run it: sudo -iu nori nori doctor")

// Examine looks for what keeps the current user from running Nori on this
// machine, in the order in which to solve it.
func Examine(ctx context.Context) (Examination, error) {
	current, err := user.Current()
	if err != nil {
		return Examination{}, fmt.Errorf("cannot tell who the current user is: %w", err)
	}
	if current.Uid == "0" {
		return Examination{}, errRoot
	}
	problems := []api.Problem{} // a tool expects a list, although it is empty
	for _, check := range []struct {
		name string
		run  func(context.Context, *user.User) (reason, fix string)
	}{
		{"clock", checkClock}, // first, because a wrong one makes installing Podman fail
		{"podman", checkPodman},
		{"user-ids", checkUserIDs},
		{"first-port", checkFirstPort},
		{"lingering", checkLingering},
		{"resource-limits", checkResourceLimits},
	} {
		if reason, fix := check.run(ctx, current); reason != "" {
			problems = append(problems, api.Problem{Check: check.name, Reason: reason, Fix: fix})
		}
	}
	return Examination{User: current.Username, Problems: problems}, nil
}
