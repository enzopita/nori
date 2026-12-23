package podman

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/enzopita/nori/internal/app"
)

// variable is one that an app receives, and how it gets there: the unit says its
// value, or names the secret of Podman that has it. Podman reads a secret each time
// that the container starts, and passes on every byte of it.
type variable struct {
	name, value string
	secret      string // empty if the unit has the value
}

// maxInUnit is how much of a unit the variables with a value can take. Quadlet joins
// them all in one line, and systemd ignores a unit with a line of 1 MiB. systemd also
// repeats that line in every answer about the app.
const maxInUnit = 64 << 10

// deliver decides how each variable of an order reaches the app. The smallest ones
// have the unit first, so that as few as possible need a secret.
func deliver(order app.Order) ([]variable, error) {
	received, err := order.Document.Environment()
	if err != nil {
		return nil, err
	}
	variables := make([]variable, 0, len(received))
	for name, value := range received {
		variables = append(variables, variable{name: name, value: value})
	}
	slices.SortFunc(variables, func(a, b variable) int {
		return cmp.Or(cmp.Compare(a.sizeInUnit(), b.sizeInUnit()), strings.Compare(a.name, b.name))
	})
	left := maxInUnit
	for i := range variables {
		v := &variables[i]
		size := v.sizeInUnit()
		switch {
		case v.value == "": // Podman has no empty secret, and all of these fit
		case holds(v.value) && envKeeps(v.value) && size <= left:
			left -= size
		default:
			// Nobody uses the ID of the operation again, so the secrets of a new
			// revision never replace the ones of the revision that still runs.
			v.secret = fmt.Sprintf("%s%s-%d", secretsOf(order.App.ID), order.Operation, i+1)
		}
	}
	slices.SortFunc(variables, func(a, b variable) int { return strings.Compare(a.name, b.name) })
	return variables, nil
}

// envKeeps reports whether Podman passes on a value of --env exactly: it takes
// out each carriage return before a new line. A label or an argument keeps it.
func envKeeps(value string) bool { return !strings.Contains(value, "\r\n") }

// sizeInUnit is how much the variable takes in the line that Quadlet writes, which
// turns each space into four characters.
func (v variable) sizeInUnit() int {
	quoted := quote(v.name + "=" + v.value)
	return len(quoted) + 3*strings.Count(quoted, " ")
}

// createSecrets gives Podman the values that the unit of an app cannot have.
func createSecrets(ctx context.Context, of app.App, variables []variable) error {
	for _, v := range variables {
		if v.secret == "" {
			continue
		}
		// An agent that stopped in the middle of this operation can have left one. The
		// value is not an argument, because every user of the machine can read those.
		_, err := runWith(ctx, given{input: strings.NewReader(v.value)}, "secret", "create", "--replace",
			"--label", appLabel+"="+of.ID, "--label", projectLabel+"="+of.Project.ID,
			"--label", rangeLabel+"="+strconv.Itoa(of.Project.IDRange), v.secret, "-")
		if err != nil {
			return fmt.Errorf("cannot keep the variable %s: %w", v.name, err)
		}
	}
	return nil
}

// secretsOf is how the names of the secrets of an app begin.
func secretsOf(appID string) string { return containerName(appID) + "-" }

// ofApp and ofOperation report whether a secret with a name is of an app, or of what
// one operation gave to its app. Podman lists secrets without their labels, and nobody
// else gives them a name with the ID of an app.
func ofApp(appID string) func(name string) bool {
	return func(name string) bool { return strings.HasPrefix(name, secretsOf(appID)) }
}

func ofOperation(order app.Order) func(name string) bool {
	return func(name string) bool { return strings.HasPrefix(name, secretsOf(order.App.ID)+order.Operation+"-") }
}

// removeSecrets removes the secrets whose names are doomed.
func removeSecrets(ctx context.Context, doomed func(name string) bool) error {
	listed, err := run(ctx, "secret", "ls", "--format", "{{.Name}}")
	if err != nil {
		return err
	}
	command := []string{"secret", "rm", "--ignore"}
	nothing := len(command)
	for name := range strings.FieldsSeq(string(listed)) {
		if doomed(name) {
			command = append(command, name)
		}
	}
	if len(command) == nothing {
		return nil
	}
	_, err = run(ctx, command...)
	return err
}
