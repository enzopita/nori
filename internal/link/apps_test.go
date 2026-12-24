package link_test

import (
	"context"
	"errors"
	"testing"

	"github.com/enzopita/nori/internal/app"
	"github.com/enzopita/nori/internal/link"
)

// If an agent answered app.ErrUnknownOperation here, the server would believe that the machine
// forgot the operation.
func TestAgentThatOnlyChecksWhetherItIsAcceptedDoesNothingElse(t *testing.T) {
	t.Parallel()
	const operation = "abcdefghijkl"
	agent := opensMachine(t, link.Machine{Kept: func() (app.Kept, error) {
		return app.Kept{operation: {Allowed: true, Steps: []app.Step{app.Downloading}}}, nil
	}})
	kept, err := agent.Kept(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !kept[operation].Allowed {
		t.Errorf("the agent kept %v, want its operation", kept)
	}
	for name, ask := range map[string]func(context.Context) error{
		"an order":           func(ctx context.Context) error { return agent.Accept(ctx, app.Order{Operation: operation}) },
		"a permission":       func(ctx context.Context) error { return agent.Allow(ctx, operation, app.Confidential{}) },
		"a cancellation":     func(ctx context.Context) error { return agent.Cancel(ctx, operation) },
		"to stop a job":      func(ctx context.Context) error { return agent.StopJob(ctx, operation) },
		"to forget a result": func(ctx context.Context) error { return agent.CloseOperation(ctx, operation) },
		"the progress":       func(ctx context.Context) error { _, err := agent.Progress(ctx, operation, 0); return err },
		"the used ports":     func(ctx context.Context) error { _, err := agent.UsedPorts(ctx, []int{8080}); return err },
		"the states":         func(ctx context.Context) error { _, err := agent.States(ctx, app.Recorded{}); return err },
		"a log": func(ctx context.Context) error {
			_, err := agent.Logs(ctx, app.LogQuery{App: operation, Lines: 1})
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			err := ask(t.Context())
			if err == nil {
				t.Error("the agent answered without an error")
			}
			if errors.Is(err, app.ErrUnknownOperation) {
				t.Errorf("the agent answered with the error %v, want one that says only that it failed", err)
			}
		})
	}
}
