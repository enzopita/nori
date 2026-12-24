package podman

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/enzopita/nori/internal/app"
)

// variable is one that an app receives, and how it gets there: the unit says its
// value, or names the secret of Podman that has it. Podman reads a secret each time
// that the container starts, and passes on every byte of it.
type variable struct {
	name, value string
	hidden      bool   // whether the value has a secret of the project
	secret      string // empty if the unit has the value
}

// maxInUnit is how much of a unit the variables with a value can take. Quadlet joins
// them all in one line, and systemd ignores a unit with a line of 1 MiB. systemd also
// repeats that line in every answer about the app.
const maxInUnit = 64 << 10

// deliver decides how each variable of an order reaches the app, with the values of the
// secrets of the project that the order uses. No unit has one of these, because it would
// also be in what podman inspect shows. The smallest of the others have the unit first,
// so that as few as possible need a secret of Podman.
func deliver(order app.Order, secrets map[string]app.Hidden) ([]variable, error) {
	received, err := order.Document.Environment(secrets)
	if err != nil {
		return nil, err
	}
	variables := make([]variable, 0, len(received))
	for name, value := range received {
		variables = append(variables, variable{name: name, value: string(value.Text), hidden: value.HasSecret})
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
		case !v.hidden && holds(v.value) && envKeeps(v.value) && size <= left:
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

// secretFile is a file that an app receives, and the secret of Podman that has its
// content.
type secretFile struct {
	app.FilledFile
	secret string
}

// deliverFiles names the secret of Podman for each file of an order. Podman gives one
// secret a single owner and mode in a container, so two files never share one.
func deliverFiles(order app.Order, secrets map[string]app.Hidden) ([]secretFile, error) {
	received, err := order.Document.FilledFiles(secrets)
	if err != nil {
		return nil, err
	}
	files := make([]secretFile, 0, len(received))
	for i, file := range received {
		files = append(files, secretFile{file, fmt.Sprintf("%s%s-file-%d", secretsOf(order.App.ID), order.Operation, i+1)})
	}
	return files, nil
}

// createSecrets gives Podman the values that the unit of an app cannot have.
func (c configuration) createSecrets(ctx context.Context) error {
	for _, v := range c.variables {
		if v.secret == "" {
			continue
		}
		if err := createSecret(ctx, c.app, v.secret, v.value); err != nil {
			return fmt.Errorf("cannot keep the variable %s: %w", v.name, err)
		}
	}
	for _, file := range c.secretFiles {
		if err := createSecret(ctx, c.app, file.secret, string(file.Content)); err != nil {
			return fmt.Errorf("cannot keep the file %s: %w", file.Path, err)
		}
	}
	return nil
}

// createSecret gives Podman a secret for an app. The value is not an argument, because
// every user of the machine can read those.
func createSecret(ctx context.Context, of app.App, name, value string) error {
	// An agent that stopped in the middle of this operation can have left one.
	return writeSecrets(ctx, strings.NewReader(value), "create", "--replace",
		"--label", appLabel+"="+of.ID, "--label", projectLabel+"="+of.Project.ID,
		"--label", rangeLabel+"="+strconv.Itoa(of.Project.IDRange), name, "-")
}

// writeSecrets runs a command that changes the secrets of Podman. Podman keeps the ones of every
// app in one file, and writes it over the old one. If it is stopped meanwhile, it leaves only a
// part of the file, and from then on no app of the machine can start with a secret or get one.
// So once ctx ends, the command still has the checkLimit to end by itself.
func writeSecrets(ctx context.Context, input io.Reader, args ...string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	limit, err := time.ParseDuration(checkLimit)
	if err != nil {
		return err
	}
	longer, stop := context.WithCancel(context.WithoutCancel(ctx))
	defer stop()
	defer context.AfterFunc(ctx, func() { time.AfterFunc(limit, stop) })()
	return act(longer, input, append([]string{"secret"}, args...)...)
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
	var listed []byte
	err := answeredSoon(ctx, func(ctx context.Context) (err error) {
		listed, err = run(ctx, "secret", "ls", "--format", "{{.Name}}")
		return err
	})
	if err != nil {
		return err
	}
	command := []string{"rm", "--ignore"}
	nothing := len(command)
	for name := range strings.FieldsSeq(string(listed)) {
		if doomed(name) {
			command = append(command, name)
		}
	}
	if len(command) == nothing {
		return nil
	}
	return writeSecrets(ctx, nil, command...)
}
