package app

import (
	"fmt"
	"io"
	"log/slog"
)

// Hidden is a value that nobody may see, such as a password. Whatever prints it,
// such as an error or a log, says only that it is there. JSON has the value itself,
// because that is how it goes from one process to the next: a type that Nori writes
// down, or answers with, never has a field like this.
type Hidden string

const hidden = "[hidden]"

// Format prints that there is a value, whatever the format asks for.
func (Hidden) Format(state fmt.State, _ rune) {
	_, _ = io.WriteString(state, hidden) //nolint:errcheck // whoever prints it learns that it failed
}

// LogValue is what a log has of the value.
func (Hidden) LogValue() slog.Value { return slog.StringValue(hidden) }
