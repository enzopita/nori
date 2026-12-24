package client_test

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/enzopita/nori/internal/api"
	"github.com/enzopita/nori/internal/app"
	"github.com/enzopita/nori/internal/client"
)

// names are what the tests put in the place of each name in brackets of a path.
var names = map[string]string{
	"project": "blog", "app": "web", "name": "primary", "secret": "PASSWORD", "volume": "data",
	"registry": "ghcr.io", "operation": "aaaaaaaaaaaa", "key": "key-1", "revision": "2",
}

// requests has a function for each request whose path has a name, which returns why the client
// did not make it.
func requests(ctx context.Context, c *client.Client, in map[string]string) map[string]func() error {
	change := c.Change("key-1", nil)
	revision, err := strconv.ParseInt(in["revision"], 10, 64)
	if err != nil {
		revision = 0 // which no revision has either
	}
	return map[string]func() error{
		"GET /api/v1/projects/{project}":                                                    func() error { return onlyError(c.Project(ctx, in["project"])) },
		"GET /api/v1/projects/{project}/contents":                                           func() error { return onlyError(c.ProjectContents(ctx, in["project"])) },
		"GET /api/v1/machines/{name}/contents":                                              func() error { return onlyError(c.MachineContents(ctx, in["name"])) },
		"GET /api/v1/projects/{project}/apps/{app}":                                         func() error { return onlyError(c.App(ctx, in["project"], in["app"])) },
		"GET /api/v1/projects/{project}/apps/{app}/revisions":                               func() error { return onlyError(c.Revisions(ctx, in["project"], in["app"])) },
		"GET /api/v1/projects/{project}/apps/{app}/revisions/{revision}":                    func() error { return onlyError(c.Revision(ctx, in["project"], in["app"], revision)) },
		"GET /api/v1/projects/{project}/apps/{app}/revisions/{revision}/differences?from=1": func() error { return onlyError(c.CompareRevisions(ctx, in["project"], in["app"], 1, revision)) },
		"GET /api/v1/projects/{project}/apps/{app}/logs?lines=5":                            func() error { return onlyError(c.Logs(ctx, in["project"], in["app"], client.LogQuery{Lines: 5})) },
		"GET /api/v1/projects/{project}/apps/{app}/logs/follow?after=x": func() error {
			return c.FollowLogs(ctx, in["project"], in["app"], client.LogSource{}, "x", func(api.LogLine, bool) error { return nil })
		},
		"GET /api/v1/projects/{project}/registry-credentials":          func() error { return onlyError(c.RegistryCredentials(ctx, in["project"])) },
		"GET /api/v1/projects/{project}/secrets":                       func() error { return onlyError(c.Secrets(ctx, in["project"])) },
		"GET /api/v1/projects/{project}/secrets/{secret}":              func() error { return onlyError(c.Secret(ctx, in["project"], api.SecretName(in["secret"]))) },
		"GET /api/v1/projects/{project}/secrets/{secret}/uses":         func() error { return onlyError(c.SecretUses(ctx, in["project"], api.SecretName(in["secret"]))) },
		"GET /api/v1/projects/{project}/volumes/{volume}":              func() error { return onlyError(c.Volume(ctx, in["project"], in["volume"])) },
		"GET /api/v1/operations/{operation}":                           func() error { return onlyError(c.Operation(ctx, in["operation"])) },
		"GET /api/v1/request-keys/{key}":                               func() error { return onlyError(c.Change(in["key"], nil).Did(ctx)) },
		"DELETE /api/v1/access-tokens/{name}":                          func() error { return change.RevokeToken(ctx, in["name"]) },
		"POST /api/v1/machines/{name}/accept":                          func() error { return onlyError(change.AcceptMachine(ctx, in["name"], "x")) },
		"DELETE /api/v1/machines/{name}":                               func() error { return change.RemoveMachine(ctx, in["name"]) },
		"POST /api/v1/machines/{name}/forget":                          func() error { return onlyError(change.ForgetMachine(ctx, in["name"], "x")) },
		"DELETE /api/v1/projects/{project}?delete_volumes=true&seen=x": func() error { return onlyError(change.RemoveProject(ctx, in["project"], "x", true)) },
		"POST /api/v1/projects/{project}/apps":                         func() error { return onlyError(change.CreateApp(ctx, in["project"], api.NewApp{})) },
		"PUT /api/v1/projects/{project}/apps/{app}":                    func() error { return onlyError(change.ChangeApp(ctx, in["project"], in["app"], api.ChangedApp{})) },
		"POST /api/v1/projects/{project}/apps/{app}/go-back":           func() error { return onlyError(change.GoBack(ctx, in["project"], in["app"], api.BackToRevision{})) },
		"POST /api/v1/projects/{project}/apps/{app}/update-image":      func() error { return onlyError(change.UpdateImage(ctx, in["project"], in["app"], api.SeenApp{})) },
		"POST /api/v1/projects/{project}/apps/{app}/restart":           func() error { return onlyError(change.StartOnApp(ctx, in["project"], in["app"], app.Restart)) },
		"DELETE /api/v1/projects/{project}/apps/{app}?id=x&revision=3": func() error {
			return onlyError(change.RemoveApp(ctx, in["project"], in["app"], api.SeenApp{ID: "x", Revision: 3}))
		},
		"DELETE /api/v1/projects/{project}/volumes/{volume}?id=x": func() error { return onlyError(change.DeleteVolume(ctx, in["project"], in["volume"], "x")) },
		"POST /api/v1/operations/{operation}/cancel":              func() error { return onlyError(change.CancelOperation(ctx, in["operation"])) },
		"POST /api/v1/projects/{project}/registry-credentials": func() error {
			return onlyError(change.AddRegistryCredential(ctx, in["project"], api.NewRegistryCredential{}))
		},
		"PUT /api/v1/projects/{project}/registry-credentials/{registry}": func() error {
			return onlyError(change.ReplaceRegistryCredential(ctx, in["project"], in["registry"], api.RegistryCredentialReplacement{}))
		},
		"DELETE /api/v1/projects/{project}/registry-credentials/{registry}": func() error { return change.RemoveRegistryCredential(ctx, in["project"], in["registry"]) },
		"POST /api/v1/projects/{project}/secrets":                           func() error { return onlyError(change.CreateSecret(ctx, in["project"], api.NewSecret{})) },
		"POST /api/v1/projects/{project}/secrets/{secret}/replace": func() error {
			return onlyError(change.ReplaceSecret(ctx, in["project"], api.SecretName(in["secret"]), api.SecretReplacement{}))
		},
		"DELETE /api/v1/projects/{project}/secrets/{secret}?id=x": func() error { return change.DeleteSecret(ctx, in["project"], api.SecretName(in["secret"]), "x") },
	}
}

func onlyError(_ any, err error) error { return err }

func TestClientAsksForThePathOfEachRequest(t *testing.T) {
	t.Parallel()
	for request := range requests(t.Context(), nil, names) {
		t.Run(request, func(t *testing.T) {
			t.Parallel()
			asked := make(chan string, 1)
			c := clientOf(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				asked <- r.Method + " " + r.URL.String()
				w.WriteHeader(http.StatusNotFound)
			}))
			err := requests(t.Context(), c, names)[request]()
			want := request
			for name, value := range names {
				want = strings.ReplaceAll(want, "{"+name+"}", value)
			}
			select {
			case got := <-asked:
				if got != want {
					t.Errorf("the client asked for %s, want %s", got, want)
				}
			default:
				t.Errorf("the client asked for nothing: %v", err)
			}
		})
	}
}

// The server cleans a path before it can check what is in it, so blog/../shop would be another
// one there. The commands check most names before they ask, so none can show this for each.
func TestClientPutsNothingInAPathThatNoNameCanBe(t *testing.T) {
	t.Parallel()
	for request := range requests(t.Context(), nil, names) {
		for name := range names {
			if !strings.Contains(request, "{"+name+"}") {
				continue
			}
			t.Run(name+" of "+request, func(t *testing.T) {
				t.Parallel()
				var asked atomic.Bool
				c := clientOf(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { asked.Store(true) }))
				in := maps.Clone(names)
				in[name] = ".."
				err := requests(t.Context(), c, in)[request]()
				if asked.Load() {
					t.Error("the client asked the server")
				}
				refused, ok := errors.AsType[*api.Error](err)
				if !ok {
					t.Fatalf("the client returned %v, want why it cannot be", err)
				}
				if len(refused.Errors) != 1 {
					t.Fatalf("the client refused %+v, want one field", refused.Errors)
				}
				if got, want := refused.Errors[0].Location, "path."+name; got != want {
					t.Errorf("the client refused %s, want %s", got, want)
				}
			})
		}
	}
}
