package cli

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/spf13/cobra"

	"github.com/enzopita/nori/internal/app"
)

// optionFlags are the flags for how an app runs. Each one gives an option of its
// document, and has the name of that option.
type optionFlags struct {
	entrypoint []string
}

func (o *optionFlags) addTo(command *cobra.Command) {
	flags := command.Flags()
	flags.StringArrayVar(&o.entrypoint, "entrypoint", nil, `program to run instead of the entrypoint of the image (repeat it for each of its arguments, or give "" for none)`)
}

// apply changes the options of a document whose flags a person gave, and its command if
// there is a -- with words after it, which are the arguments of the command.
func (o *optionFlags) apply(command *cobra.Command, words []string, document *app.Document) error {
	given := command.Flags().Changed
	if given("entrypoint") {
		document.Entrypoint = o.entrypoint
		if slices.Equal(o.entrypoint, []string{""}) { // as in Docker
			document.Entrypoint = []string{}
		}
	}
	if command.ArgsLenAtDash() >= 0 {
		document.Command = append([]string{}, words...)
	}
	return nil
}

// nameAndCommand takes the name of an app, and the command of the app after --.
func nameAndCommand(command *cobra.Command, args []string) error {
	names := len(args)
	if dash := command.ArgsLenAtDash(); dash >= 0 {
		names = dash
	}
	if names > 1 {
		return errors.New("only the name of the app goes there. The command of the app goes after --, as in: nori app create blog/web --image nginx -- nginx -g 'daemon off;'")
	}
	return cobra.ExactArgs(1)(command, args[:names])
}

// shownOptions is how a person reads the options of an app that have flags here, one in
// each line, as its document names them.
func shownOptions(d app.Document) string {
	var text strings.Builder
	show := func(option, value string) { fmt.Fprintf(&text, "  %s: %s\n", option, value) }
	if d.Entrypoint != nil {
		show("entrypoint", shownWords(d.Entrypoint))
	}
	if d.Command != nil {
		show("command", shownWords(d.Command))
	}
	if text.Len() == 0 {
		return ""
	}
	return "Options:\n" + text.String()
}

// shownWords is how a person reads the arguments of a program, and where each one ends.
func shownWords(arguments []string) string {
	if len(arguments) == 0 {
		return "none"
	}
	words := make([]string, 0, len(arguments))
	for _, argument := range arguments {
		word := shownText(argument)
		if word == "" || word == argument && strings.ContainsFunc(argument, unicode.IsSpace) {
			word = strconv.Quote(argument)
		}
		words = append(words, word)
	}
	return strings.Join(words, " ")
}
