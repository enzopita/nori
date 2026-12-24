package cli

import (
	"errors"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/enzopita/nori/internal/api"
)

// seenFlag is the option with the revision of an app that a person or a tool read before,
// for a command that acts only on that one.
type seenFlag struct {
	given []string
	app   api.SeenApp
}

var errNotSeen = errors.New("give --if-revision once as ID:NUMBER from nori app show --json")

func (f *seenFlag) String() string { return strings.Join(f.given, ",") }
func (f *seenFlag) Type() string   { return "ID:NUMBER" }

// Set takes any value, because pflag would answer to a wrong one with its own words. The
// command refuses it before it does anything.
func (f *seenFlag) Set(text string) error {
	f.given = append(f.given, text)
	return nil
}

func (f *seenFlag) addTo(command *cobra.Command) {
	command.Flags().Var(f, "if-revision", "Proceed only if the app still has the ID and revision you read, as ID:NUMBER from nori app show --json.")
	command.PreRunE = func(*cobra.Command, []string) error { return f.read() }
}

// read reads what was given, if the option was.
func (f *seenFlag) read() error {
	if len(f.given) == 0 {
		return nil
	}
	if len(f.given) > 1 {
		return usageError{errNotSeen}
	}
	id, text, _ := strings.Cut(f.given[0], ":")
	number, err := strconv.ParseUint(text, 10, 63)
	if err != nil {
		return usageError{errNotSeen}
	}
	f.app = api.SeenApp{ID: api.AppID(id), Revision: int64(number)}
	if f.app.ID.Check() != nil {
		return usageError{errNotSeen}
	}
	return nil
}

// isGiven reports whether the command acts only on the revision that someone read.
func (f *seenFlag) isGiven() bool { return len(f.given) > 0 }

// check fails as the server does if the app is not at the revision that someone read.
func (f *seenFlag) check(now api.SeenApp) error {
	if !f.isGiven() || now == f.app {
		return nil
	}
	return api.RevisionChanged(f.app, now)
}

// appAsSeen returns an app as it is now. It fails if that is not the revision that someone
// read.
func (r changeRun) appAsSeen(project, name string, seen seenFlag) (api.App, error) {
	found, err := r.client.App(r.command.Context(), project, name)
	if err != nil {
		return api.App{}, err
	}
	if err := seen.check(found.Seen()); err != nil {
		return api.App{}, err
	}
	return found, nil
}
