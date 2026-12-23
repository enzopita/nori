package agent

import (
	"os"
	"strings"
	"testing"

	"github.com/enzopita/nori/internal/app"
	"github.com/enzopita/nori/internal/background"
	"github.com/enzopita/nori/internal/podman"
)

// A server of Nori never sends these orders. The agent refuses them because someone
// else can control the server.
func TestAgentRefusesAnOrderThatTheServerDoesNotSend(t *testing.T) {
	t.Parallel()
	valid := app.Order{
		Operation: "abcdefghijkl",
		Action:    app.Create,
		App:       app.App{ID: "mnopqrstuvwx", Name: "web", Project: app.Project{ID: "yz234567abcd", Name: "blog", IDRange: podman.LastIDRange}},
		Document:  app.Document{Image: "nginx:1.29"},
	}
	if err := check(valid); err != nil {
		t.Fatalf("refuses an order that the server sends: %v", err)
	}
	for name, change := range map[string]func(*app.Order){
		"for an unknown action":              func(o *app.Order) { o.Action = "destroy" },
		"for no action":                      func(o *app.Order) { o.Action = "" },
		"whose ID leaves the directory":      func(o *app.Order) { o.Operation = "../../../x" },
		"with an ID of an app with a line":   func(o *app.Order) { o.App.ID = "mnopqrstuvwx\n" },
		"with an ID of a project for a flag": func(o *app.Order) { o.App.Project.ID = "--privileged" },
		"with a range below the first":       func(o *app.Order) { o.App.Project.IDRange = -1 },
		"with a range after the last":        func(o *app.Order) { o.App.Project.IDRange = podman.LastIDRange + 1 },
		"with a line in the name of the app": func(o *app.Order) { o.App.Name = "web\nNetwork=host" },
		"with an app called localhost":       func(o *app.Order) { o.App.Name = "localhost" },
		"with a line in the project":         func(o *app.Order) { o.App.Project.Name = "blog\n[Service]" },
		"with an image that is a flag":       func(o *app.Order) { o.Document.Image = "--root=/" },
		"with a line in the name of a variable": func(o *app.Order) {
			o.Document.Variables = map[string]string{"A=\nNetwork": "host"}
		},
		"with an option in the name of a variable": func(o *app.Order) {
			o.Document.Variables = map[string]string{"A,uid=0": "x"}
		},
		"with a variable that has NUL": func(o *app.Order) {
			o.Document.Variables = map[string]string{"A": "x\x00B=y"}
		},
		"with a variable that is too large": func(o *app.Order) {
			o.Document.Variables = map[string]string{"A": strings.Repeat("x", 128<<10)}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			o, err := openOperations(t.TempDir(), background.NewGroup(t.Context()))
			if err != nil {
				t.Fatal(err)
			}
			order := valid
			change(&order)
			if err := o.Accept(order); err == nil {
				t.Errorf("accepted %+v", order)
			}
			if files, err := os.ReadDir(o.directory); err == nil && len(files) != 0 {
				t.Errorf("wrote %v down", files)
			}
		})
	}
}

func TestAgentKeepsTheFirstOrderOfAnOperation(t *testing.T) {
	t.Parallel()
	data := t.TempDir()
	o, err := openOperations(data, background.NewGroup(t.Context()))
	if err != nil {
		t.Fatal(err)
	}
	order := app.Order{
		Operation: "abcdefghijkl",
		Action:    app.Create,
		App:       app.App{ID: "mnopqrstuvwx", Name: "web", Project: app.Project{ID: "yz234567abcd", Name: "blog"}},
		Document:  app.Document{Image: "nginx:1.29"},
	}
	if err := o.Accept(order); err != nil {
		t.Fatal(err)
	}
	if err := o.Accept(order); err != nil {
		t.Errorf("refuses the same order again: %v", err)
	}
	reopened, err := openOperations(data, background.NewGroup(t.Context()))
	if err != nil {
		t.Fatal(err)
	}
	other := order
	other.Document.Image = "nginx:1.30"
	if err := reopened.Accept(other); err == nil || !strings.Contains(err.Error(), "another order") {
		t.Errorf("the answer to another order with the same ID is %v", err)
	}
}
