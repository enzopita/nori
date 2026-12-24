// Package doctor checks whether a machine is ready to run Nori. It asks Podman for the
// containers, for which Podman may initialize its storage on first use, and writes a line
// in the journal, to check that it can read it back.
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
	m, err := thisMachine()
	if err != nil {
		return Examination{}, err
	}
	if m.user.Uid == "0" {
		return Examination{}, errRoot
	}
	lingering := m.checkLingering()
	controllers, limits := m.controllers()
	noSession := lingering != nil || limits != nil
	if limits == nil {
		limits = m.checkResourceLimits(controllers)
	}
	problems := []api.Problem{} // a tool expects a list, although it is empty
	for _, problem := range []*api.Problem{
		m.checkClock(ctx), // first, because a wrong one makes installing Podman fail
		m.checkPodman(ctx, noSession),
		m.checkSystemd(ctx),
		m.checkUserIDs(),
		m.checkFirstPort(),
		lingering,
		limits,
		m.checkJournal(ctx),
	} {
		if problem != nil {
			problems = append(problems, *problem)
		}
	}
	return Examination{User: m.user.Username, Problems: problems}, nil
}

// Lingering returns why the services of the current user do not run all the
// time, or nil if they do.
func Lingering() (*api.Problem, error) {
	m, err := thisMachine()
	if err != nil {
		return nil, err
	}
	return m.checkLingering(), nil
}

// machine is what the checks need to know of the one that nori runs on. Each
// check returns the problem that it finds, or nil.
type machine struct {
	user   *user.User // who would run Nori
	system commands
}

func thisMachine() (machine, error) {
	current, err := user.Current()
	if err != nil {
		return machine{}, fmt.Errorf("cannot tell who the current user is: %w", err)
	}
	return machine{user: current, system: systemCommands()}, nil
}

// problemOf returns what describes a problem that a check finds.
func problemOf(check string) func(reason, fix string) *api.Problem {
	return func(reason, fix string) *api.Problem {
		return &api.Problem{Check: check, Reason: reason, Fix: fix}
	}
}
