// Command server is the server of package silent as a program, for the tests that use Nori
// on virtual machines. It connects with agents and then stalls, until someone stops it.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/enzopita/nori/test/silent"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "silent:", err)
		os.Exit(1)
	}
}

func run() error {
	data := flag.String("data", "", "directory with the data of the server that it stands in for")
	address := flag.String("listen", "", "address of that server")
	number := flag.Bool("change-number", false, "give each agent the number of its connection before it stalls")
	flag.Parse()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	end, err := silent.Serve(ctx, *data, *address, func(ctx context.Context, agent *silent.Agent) {
		if *number {
			if err := agent.ChangeNumber(ctx); err != nil {
				fmt.Println("could not change the number of an agent:", err)
				return
			}
		}
		fmt.Println("stalls with an agent")
		agent.Wait(ctx)
	})
	if err != nil {
		return err
	}
	fmt.Println("listens")
	<-ctx.Done()
	return end()
}
