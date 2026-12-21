// Command nori is the server, the agent and the command line client of Nori.
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/enzopita/nori/internal/cli"
)

func main() {
	os.Exit(run())
}

// run is apart from main because os.Exit skips what main defers.
func run() int {
	// Writing to a pipe that nobody reads would end the command at once. It
	// fails instead, so that the command can undo what it has started.
	signal.Ignore(syscall.SIGPIPE)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return cli.Run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr)
}
