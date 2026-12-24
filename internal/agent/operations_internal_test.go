package agent

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/enzopita/nori/internal/app"
	"github.com/enzopita/nori/internal/background"
	"github.com/enzopita/nori/internal/podman"
)

// runningAnew makes an order the one that runs a job and gives it its secrets again, with a
// change.
func runningAnew(change func(*app.Order)) func(*app.Order) {
	return func(o *app.Order) {
		o.Action, o.Run, o.Revision, o.Document = app.Run, 1, o.Operation, &app.Document{Image: "nginx", Job: true}
		o.Recorded = &app.Unit{Digest: strings.Repeat("0", 64)}
		change(o)
	}
}

// A server of Nori never sends these orders. The agent refuses them because someone
// else can control the server.
func TestAgentRefusesAnOrderThatTheServerDoesNotSend(t *testing.T) {
	t.Parallel()
	valid := validOrder
	valid.App.Project.IDRange = podman.LastIDRange
	if err := check(valid); err != nil {
		t.Fatalf("refuses an order that the server sends: %v", err)
	}
	anew := valid
	runningAnew(func(*app.Order) {})(&anew)
	if err := check(anew); err != nil {
		t.Fatalf("refuses an order to run a job that gets its secrets again: %v", err)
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
		"with a port that nobody chose":      func(o *app.Order) { o.Document = withPort(app.Port{Container: 80}) },
		"with a port that root keeps":        func(o *app.Order) { o.Document = withPort(app.Port{Container: 80, Machine: 22}) },
		"with an image that is a flag":       func(o *app.Order) { o.Document = &app.Document{Image: "--root=/"} },
		"with a folder of the machine":       func(o *app.Order) { o.Volumes = []app.PlacedVolume{{Volume: "/etc", Folder: "/data"}} },
		"with an option for a volume":        func(o *app.Order) { o.Volumes = []app.PlacedVolume{{Volume: "abcdefghijkl", Folder: "/data:dev"}} },
		"with a volume over the whole app":   func(o *app.Order) { o.Volumes = []app.PlacedVolume{{Volume: "abcdefghijkl", Folder: "/"}} },
		"with two volumes in one folder": func(o *app.Order) {
			o.Volumes = []app.PlacedVolume{{Volume: "abcdefghijkl", Folder: "/data"}, {Volume: "mnopqrstuvwx", Folder: "/data"}}
		},
		"to delete a folder of the machine": func(o *app.Order) { o.Action, o.Document, o.Volume = app.DeleteVolume, nil, "/etc" },
		"to delete no volume":               func(o *app.Order) { o.Action, o.Document = app.DeleteVolume, nil },
		"without a volume of its document": func(o *app.Order) {
			o.Document = &app.Document{Image: "nginx", Volumes: []app.UsedVolume{{Name: "data", Folder: "/data"}}}
		},
		"that stops and has a volume": func(o *app.Order) {
			o.Action, o.Document, o.Volumes = app.Stop, nil, []app.PlacedVolume{{Volume: "abcdefghijkl", Folder: "/data"}}
		},
		"that creates nothing":      func(o *app.Order) { o.Document = nil },
		"that stops and configures": func(o *app.Order) { o.Action = app.Stop },
		"that changes nothing":      func(o *app.Order) { o.Action, o.Document = app.Change, nil },
		"that keeps an image that can move": func(o *app.Order) {
			o.Action, o.Image = app.Change, "docker.io/library/nginx:1.29"
		},
		"that keeps an image that is a flag": func(o *app.Order) { o.Action, o.Image = app.Change, "--root=/" },
		"that goes back to no image":         func(o *app.Order) { o.Action = app.GoBack },
		"that updates no image":              func(o *app.Order) { o.Action = app.UpdateImage },
		"that creates with a kept image": func(o *app.Order) {
			o.Image = "docker.io/library/nginx@sha256:" + strings.Repeat("0", 64)
		},
		"that creates a stopped app": func(o *app.Order) { o.Stopped = true },
		"that applies an app again without its configuration": func(o *app.Order) {
			o.Action, o.Document, o.Revision = app.Apply, nil, o.Operation
		},
		"that applies an app again with a folder of the machine": func(o *app.Order) {
			o.Action, o.Revision, o.Volumes = app.Apply, o.Operation, []app.PlacedVolume{{Volume: "/etc", Folder: "/data"}}
		},
		"that replaces a secret of an app without its configuration": func(o *app.Order) {
			o.Action, o.Document, o.Revision = app.ReplaceSecret, nil, o.Operation
		},
		"that replaces a secret of an app and does not say its revision":       func(o *app.Order) { o.Action = app.ReplaceSecret },
		"that runs a job with its configuration and does not say its revision": runningAnew(func(o *app.Order) { o.Revision = "" }),
		"that runs a job with a revision and without its configuration":        runningAnew(func(o *app.Order) { o.Document = nil }),
		"that runs a job without the number of the time":                       runningAnew(func(o *app.Order) { o.Run = 0 }),
		"that runs a job and starts nothing":                                   runningAnew(func(o *app.Order) { o.Stopped = true }),
		"that runs an app that is not a job": runningAnew(func(o *app.Order) {
			o.Document = &app.Document{Image: "nginx"}
		}),
		"that runs a job with a folder of the machine": runningAnew(func(o *app.Order) {
			o.Volumes = []app.PlacedVolume{{Volume: "/etc", Folder: "/data"}}
		}),
		"with a line in the name of a variable": func(o *app.Order) {
			o.Document = withVariables(map[string]string{"A=\nNetwork": "host"})
		},
		"with an option in the name of a variable": func(o *app.Order) {
			o.Document = withVariables(map[string]string{"A,uid=0": "x"})
		},
		"with a variable that has NUL": func(o *app.Order) {
			o.Document = withVariables(map[string]string{"A": "x\x00B=y"})
		},
		"that waits for an app with an ID for a flag": waitingFor(func(d *app.Awaited) { d.ID = "--all" }),
		"that waits for an app with a line in it":     waitingFor(func(d *app.Awaited) { d.Name = "db\nWants=x" }),
		"that waits for the app itself":               waitingFor(func(d *app.Awaited) { d.ID = validOrder.App.ID }),
		"that waits until something unknown":          waitingFor(func(d *app.Awaited) { d.Until = "happy" }),
		"that waits for too long": waitingFor(func(d *app.Awaited) {
			d.ReadyTimeout = "9000h"
		}),
		"that waits for an operation that leaves the directory": waitingFor(func(d *app.Awaited) { d.Operation = "../../../x" }),
		"that waits for an app that its document does not name": func(o *app.Order) {
			o.Dependencies = []app.Awaited{awaitedApp}
		},
		"that does not say which app its document names": func(o *app.Order) {
			o.Document = &app.Document{Image: "nginx:1.29", Dependencies: []app.Dependency{{App: "db", Until: app.UntilHealthy}}}
		},
		"that stops after another app": func(o *app.Order) {
			o.Action, o.Document, o.Dependencies = app.Stop, nil, []app.Awaited{awaitedApp}
		},
		"with a variable that is too large": func(o *app.Order) {
			o.Document = withVariables(map[string]string{"A": strings.Repeat("x", 128<<10)})
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			o, _ := openNew(t)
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

// awaitedApp is an app that another one can wait for.
var awaitedApp = app.Awaited{ID: "bcdefghijklm", Name: "db", Until: app.UntilHealthy}

// waitingFor makes an order wait for another app, with one thing about it that is not as
// a server sends it.
func waitingFor(change func(*app.Awaited)) func(*app.Order) {
	awaited := awaitedApp
	change(&awaited)
	return func(o *app.Order) {
		o.Document = &app.Document{Image: "nginx:1.29", Dependencies: []app.Dependency{{App: awaited.Name, Until: awaited.Until}}}
		o.Dependencies = []app.Awaited{awaited}
	}
}

func TestAgentAcceptsAnOrderThatWaitsForAnotherApp(t *testing.T) {
	t.Parallel()
	order := validOrder
	waitingFor(func(d *app.Awaited) { d.ReadyTimeout, d.Operation = "5m", "cdefghijklmn" })(&order)
	if err := check(order); err != nil {
		t.Errorf("refuses an order that the server sends: %v", err)
	}
}

func withPort(port app.Port) *app.Document {
	return &app.Document{Image: "nginx:1.29", Ports: []app.Port{port}}
}

// The server refuses these values when a person writes them.
func TestAgentRefusesAConfidentialValueThatTheServerDoesNotSend(t *testing.T) {
	t.Parallel()
	registry := func(user, password string) app.Confidential {
		return app.Confidential{Registry: &app.RegistryCredential{User: user, Password: app.Hidden(password)}}
	}
	secret := func(value string) app.Confidential {
		return app.Confidential{Secrets: map[string]app.Hidden{"PASSWORD": app.Hidden(value)}}
	}
	for name, confidential := range map[string]app.Confidential{
		"a credential without a user":                   registry("", "walrus"),
		"a credential with a colon in the user":         registry("walrus:octocat", "walrus"),
		"a credential with a line in the user":          registry("octocat\nwalrus", "walrus"),
		"a credential without a password":               registry("octocat", ""),
		"a credential with a password that is too long": registry("octocat", strings.Repeat("walrus", 2000)),
		"a secret without a value":                      secret(""),
		"a secret that is too long":                     secret(strings.Repeat("walrus", 256<<10)),
		"a secret that is not text":                     secret("walrus\x00"),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ended := background.NewGroup(t.Context())
			ended.Stop() // so that the operation could begin, and do nothing on this computer
			o, err := openOperations(t.TempDir(), nil, ended)
			if err != nil {
				t.Fatal(err)
			}
			if err := o.Accept(validOrder); err != nil {
				t.Fatal(err)
			}
			err = o.Allow(validOrder.Operation, confidential)
			if err == nil {
				t.Error("the agent accepts the value")
			}
			if errors.Is(err, background.ErrStopped) {
				t.Errorf("the answer to the value is %v, want why the agent refuses it", err)
			}
			if strings.Contains(fmt.Sprint(err), "walrus") {
				t.Errorf("the agent says %q, which has a part of the value", err)
			}
			kept, err := o.find(validOrder.Operation)
			if err != nil {
				t.Fatal(err)
			}
			if kept.Allowed {
				t.Error("the operation began")
			}
		})
	}
}

func withVariables(variables map[string]string) *app.Document {
	return &app.Document{Image: "nginx:1.29", Variables: variables}
}

// validOrder is one that a server sends.
var validOrder = app.Order{
	Operation: "abcdefghijkl",
	Action:    app.Create,
	App:       app.App{ID: "mnopqrstuvwx", Name: "web", Project: app.Project{ID: "yz234567abcd", Name: "blog"}},
	Document:  &app.Document{Image: "nginx:1.29"},
}

// openNew opens the operations of an agent that has none yet.
func openNew(t *testing.T) (o *operations, data string) {
	t.Helper()
	data = t.TempDir()
	return reopen(t, data), data
}

// reopen opens the operations that an agent kept, as after it started again.
func reopen(t *testing.T, data string) *operations {
	t.Helper()
	o, err := openOperations(data, nil, background.NewGroup(t.Context()))
	if err != nil {
		t.Fatal(err)
	}
	return o
}

func TestAgentKeepsTheFirstOrderOfAnOperation(t *testing.T) {
	t.Parallel()
	o, data := openNew(t)
	if err := o.Accept(validOrder); err != nil {
		t.Fatal(err)
	}
	if err := o.Accept(validOrder); err != nil {
		t.Errorf("refuses the same order again: %v", err)
	}
	other := validOrder
	other.Document = &app.Document{Image: "nginx:1.30"}
	if err := reopen(t, data).Accept(other); err == nil {
		t.Fatal("the agent accepts another order with the same ID")
	} else if want := "another order"; !strings.Contains(err.Error(), want) {
		t.Errorf("another order with the same ID is refused with %q, want it to say %q", err, want)
	}
}

func TestLateCopyOfAnOperationThatWasClosedDoesNothing(t *testing.T) {
	t.Parallel()
	for name, accepted := range map[string]bool{"after the agent accepted it": true, "before the agent heard of it": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			o, data := openNew(t)
			if accepted {
				if err := o.Accept(validOrder); err != nil {
					t.Fatal(err)
				}
			}
			if err := o.Close(validOrder.Operation); err != nil {
				t.Fatal(err)
			}
			o = reopen(t, data)
			if err := o.Accept(validOrder); err == nil {
				t.Error("the agent accepts the operation again")
			}
			if err := o.Allow(validOrder.Operation, app.Confidential{}); !errors.Is(err, app.ErrUnknownOperation) {
				t.Errorf("the answer to its permission is %v, want %v", err, app.ErrUnknownOperation)
			}
			kept, err := o.Kept()
			if err != nil {
				t.Fatal(err)
			}
			if len(kept) != 0 {
				t.Errorf("the agent still offers %v to the server", kept)
			}
		})
	}
}

func TestAgentForgetsTheOperationsThatWereClosedLongAgo(t *testing.T) {
	t.Parallel()
	o, _ := openNew(t)
	open := validOrder
	open.Operation = "bbbbbbbbbbbb"
	if err := o.Accept(open); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"cccccccccccc", "dddddddddddd"} {
		if err := o.Close(id); err != nil {
			t.Fatal(err)
		}
	}
	old := time.Now().Add(-closedTime - time.Hour)
	for _, id := range []string{"bbbbbbbbbbbb", "cccccccccccc"} {
		if err := os.Chtimes(filepath.Join(o.folder(id), recordName), old, old); err != nil {
			t.Fatal(err)
		}
	}
	if err := o.Close("eeeeeeeeeeee"); err != nil {
		t.Fatal(err)
	}
	folders, err := os.ReadDir(o.directory)
	if err != nil {
		t.Fatal(err)
	}
	var left []string
	for _, folder := range folders {
		left = append(left, folder.Name())
	}
	if want := []string{"bbbbbbbbbbbb", "dddddddddddd", "eeeeeeeeeeee"}; !slices.Equal(left, want) {
		t.Errorf("the agent has %v, want %v", left, want)
	}
}

func TestAgentWritesNoRecordOutsideItsFolder(t *testing.T) {
	t.Parallel()
	o, data := openNew(t)
	if err := o.write(record{Order: app.Order{Operation: "../../outside"}}); !errors.Is(err, errWrongID) {
		t.Errorf("the agent says %v, want %v", err, errWrongID)
	}
	if _, err := os.Stat(filepath.Join(data, "..", "outside")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the agent wrote outside of its folder: %v", err)
	}
}

func TestOperationWhoseRecordIsDamagedNeverBegins(t *testing.T) {
	t.Parallel()
	o, data := openNew(t)
	if err := o.Accept(validOrder); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(o.folder(validOrder.Operation), recordName), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	o = reopen(t, data)
	if err := o.Accept(validOrder); !errors.Is(err, errDamaged) {
		t.Errorf("the answer to a late copy of the order is %v, want %v", err, errDamaged)
	}
	if err := o.Allow(validOrder.Operation, app.Confidential{}); !errors.Is(err, app.ErrUnknownOperation) {
		t.Errorf("the answer to its permission is %v, want %v", err, app.ErrUnknownOperation)
	}
	kept, err := o.Kept()
	if err != nil {
		t.Fatal(err)
	}
	if own, found := kept[validOrder.Operation]; !found {
		t.Fatalf("the agent shows the server %+v, want the operation %s", kept, validOrder.Operation)
	} else if own.Allowed {
		t.Errorf("the agent shows the server the operation as %+v, want it without its permission", own)
	}
}
