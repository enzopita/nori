package cli

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/enzopita/nori/internal/api"
	"github.com/enzopita/nori/internal/client"
)

const requestKeyFlag = "request-key"

// flagsBesideTheChange are the ones that change how a command asks or answers, and not
// what it does. A command can be repeated with others.
var flagsBesideTheChange = []string{"json", "no-wait", "yes", requestKeyFlag}

// changeRun is one run of a command that changes something: the command, the server that it
// asks, and the change with its key.
type changeRun struct {
	command *cobra.Command
	client  *client.Client
	change  *client.Change
}

// changes makes a command one that changes something, in two parts. The first one
// makes the change, and returns what the server answered. The second one shows that.
//
// The change has a key, which the person learns if the answer is lost. With
// --request-key, the command first asks what the key did. If it did something, nothing
// is changed now, and the second part shows what the server answered then. That does
// not have what the server shows only once.
func changes[T any](
	command *cobra.Command,
	change func(r changeRun, args []string) (T, error),
	show func(command *cobra.Command, c *client.Client, args []string, changed T) error,
) *cobra.Command {
	return changesWith(command,
		func(*cobra.Command, []string) (struct{}, error) { return struct{}{}, nil },
		func(r changeRun, args []string, _ struct{}) (T, error) { return change(r, args) }, show)
}

// changesWith is changes for a command that also reads something that its arguments do
// not have, such as a password, which the person gives again to repeat the command. With
// another one, it is another command, and its key is refused.
func changesWith[I, T any](
	command *cobra.Command,
	read func(command *cobra.Command, args []string) (I, error),
	change func(r changeRun, args []string, input I) (T, error),
	show func(command *cobra.Command, c *client.Client, args []string, changed T) error,
) *cobra.Command {
	var key string
	command.Flags().StringVar(&key, requestKeyFlag, "",
		"key of the same command, whose answer was lost: show what that one did, or do it now if it did nothing")
	command.RunE = signedIn(func(command *cobra.Command, c *client.Client, args []string) error {
		repeats := command.Flags().Changed(requestKeyFlag)
		if !repeats {
			key = newRequestKey()
		}
		input, err := read(command, args)
		if err != nil {
			return err
		}
		intent, err := intentOf(command, args, input)
		if err != nil {
			return err
		}
		r := changeRun{command, c, c.Change(key, intent)}
		if repeats {
			used, err := r.change.Did(command.Context())
			if err == nil {
				return showUsed(command, c, args, used, show)
			}
			if refused, ok := errors.AsType[*api.Error](err); !ok || refused.Code != "request-key-not-found" {
				return err
			}
		}
		changed, err := change(r, args, input)
		if errors.Is(err, client.ErrAnswerLost) {
			return lostAnswerError{err, command.CommandPath(), key}
		}
		if err != nil {
			return err
		}
		return show(command, c, args, changed)
	})
	return command
}

// showUsed shows what a command with the same key did.
func showUsed[T any](
	command *cobra.Command, c *client.Client, args []string, used api.UsedRequestKey,
	show func(*cobra.Command, *client.Client, []string, T) error,
) error {
	var changed T
	if len(used.Answer) > 0 {
		if err := json.Unmarshal(used.Answer, &changed); err != nil {
			return fmt.Errorf("%w: %s sent it about the request key", client.ErrUnexpectedAnswer, c.Address())
		}
	}
	report(command, fmt.Sprintf("The command with this key did it at %s, so nothing changes now.", used.UsedAt.UTC().Format(time.RFC3339)))
	return show(command, c, args, changed)
}

// newRequestKey returns a key that no other change has.
func newRequestKey() string { return strings.ToLower(rand.Text()[:16]) }

// intentOf says what a person wanted: the command, its arguments, where a -- is among
// them, its flags, whatever their order, and what it read. It can have a password, and the
// client sends only what stands for it.
func intentOf(command *cobra.Command, args []string, input any) ([]byte, error) {
	flags := map[string]string{}
	command.Flags().Visit(func(flag *pflag.Flag) {
		if !slices.Contains(flagsBesideTheChange, flag.Name) {
			flags[flag.Name] = flag.Value.String()
		}
	})
	return json.Marshal([]any{command.CommandPath(), args, command.ArgsLenAtDash(), flags, input})
}

// lostAnswerError says that the answer to a change was lost, and how to find out what
// happened. It does not repeat the arguments, because one can be a secret in the wrong
// place.
type lostAnswerError struct {
	why     error
	command string
	key     string
}

func (e lostAnswerError) Error() string {
	return fmt.Sprintf("%s. To find out, repeat the command with its key, which never does the same twice: %s ... --%s %s", e.why, e.command, requestKeyFlag, e.key)
}

func (e lostAnswerError) Unwrap() error { return e.why }

// errTokenLost means that a token was created, and that nobody has it.
var errTokenLost = errors.New("it was created, but the server shows it only once, and that answer was lost")
