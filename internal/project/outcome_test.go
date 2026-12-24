package project_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/enzopita/nori/internal/access"
	"github.com/enzopita/nori/internal/app"
	"github.com/enzopita/nori/internal/background"
	"github.com/enzopita/nori/internal/compose"
	"github.com/enzopita/nori/internal/project"
	"github.com/enzopita/nori/internal/store"
	"github.com/enzopita/nori/internal/trust"
)

// The tests that drive nori cover how operations end on a machine. These add what the server
// knows after each action ended in each way, also in ways that a machine rarely has.

// Images of the apps, and the exact versions that the machine says that they have.
const (
	oldImage, newImage = "docker.io/library/nginx:1", "docker.io/library/nginx:2"
	oldExact, newExact = "docker.io/library/nginx@sha256:old", "docker.io/library/nginx@sha256:new"
)

// machine is a machine whose agent does nothing, and says how each operation ended.
type machine struct {
	fingerprint trust.Fingerprint
	mu          sync.Mutex
	orders      map[string]app.Order // that it accepted, by the operation
	ends        func(app.Order) (app.Progress, error)
}

func (m *machine) says(ends func(app.Order) (app.Progress, error)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ends = ends
}

func (m *machine) Accept(_ context.Context, order app.Order) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.orders[order.Operation] = order
	return nil
}

func (m *machine) Progress(_ context.Context, operation string, _ int) (app.Progress, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.ends(m.orders[operation])
}

func (m *machine) Of(of trust.Fingerprint) (project.Agent, error) {
	if of != m.fingerprint {
		return nil, project.ErrMachineOffline
	}
	return m, nil
}

func (m *machine) LastSeen() map[trust.Fingerprint]time.Time {
	return map[trust.Fingerprint]time.Time{m.fingerprint: time.Now()}
}

func (*machine) Allow(context.Context, string, app.Confidential) error    { return nil }
func (*machine) Cancel(context.Context, string) error                     { return nil }
func (*machine) StopJob(context.Context, string) error                    { return nil }
func (*machine) CloseOperation(context.Context, string) error             { return nil }
func (*machine) UsedPorts(context.Context, []int) ([]app.UsedPort, error) { return nil, nil }
func (*machine) States(context.Context, app.Recorded) (app.Statuses, error) {
	return app.Statuses{}, nil
}

func (*machine) Logs(context.Context, app.LogQuery) (app.Logs, error) {
	return app.Logs{}, errors.ErrUnsupported
}
func (*machine) CheckAgain(error)             {}
func (*machine) Disconnect(trust.Fingerprint) {}
func (*machine) FollowLogs(context.Context, app.LogSource, app.LogPosition) (project.LogStream, error) {
	return nil, errors.ErrUnsupported
}

// server is a server with one machine and the project blog, which has the secret password.
type server struct {
	*project.Manager
	t       *testing.T
	control *access.Control
	by      access.Identity
	machine *machine
}

func newServer(t *testing.T) *server {
	t.Helper()
	data, err := store.Open(t.Context(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { data.Close() })
	authority, err := trust.OpenAuthority(t.Context(), data)
	if err != nil {
		t.Fatal(err)
	}
	m := &machine{orders: map[string]app.Order{}}
	s := &server{t: t, control: access.New(data, authority, m), machine: m}
	var token string
	if _, err := s.control.CreateFirstToken(t.Context(), func(created string) error { token = created; return nil }); err != nil {
		t.Fatal(err)
	}
	if s.by, err = s.control.Authenticate(t.Context(), token); err != nil {
		t.Fatal(err)
	}
	s.join()
	work := background.NewGroup(context.WithoutCancel(t.Context()))
	t.Cleanup(work.Stop) // before the store closes
	s.Manager = project.New(s.control, m, work)
	if _, err := s.Create(t.Context(), s.by, "blog"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateSecret(t.Context(), s.by, "blog", "password", "hunter2"); err != nil {
		t.Fatal(err)
	}
	return s
}

func (s *server) join() {
	s.t.Helper()
	created, err := s.control.CreateJoinToken(s.t.Context(), s.by)
	if err != nil {
		s.t.Fatal(err)
	}
	joining, err := s.control.AuthenticateJoinToken(s.t.Context(), created.Secret)
	if err != nil {
		s.t.Fatal(err)
	}
	_, request, err := trust.NewAgentKey()
	if err != nil {
		s.t.Fatal(err)
	}
	var primary access.Machine
	primary.Name, primary.Architecture, primary.PodmanVersion = "primary", "amd64", "5.4.2"
	if _, err := s.control.Join(s.t.Context(), joining, primary, request); err != nil {
		s.t.Fatal(err)
	}
	machines, err := s.control.Machines(s.t.Context())
	if err != nil {
		s.t.Fatal(err)
	}
	s.machine.fingerprint = machines[0].Fingerprint
}

// ended waits until an operation that started ends, and returns it.
func (s *server) ended(started project.Operation, err error) project.Operation {
	s.t.Helper()
	if err != nil {
		s.t.Fatal(err)
	}
	return s.waitFor(started, "to end", func(now project.Operation) bool { return !now.EndedAt.IsZero() })
}

// waitFor waits until an operation is as the test needs it, and returns it.
func (s *server) waitFor(started project.Operation, what string, isSo func(now project.Operation) bool) project.Operation {
	s.t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		now, err := s.Operation(s.t.Context(), s.by, started.ID)
		if err != nil {
			s.t.Fatal(err)
		}
		if isSo(now) {
			return now
		}
	}
	s.t.Fatalf("gave up waiting for the operation %s %s", started.Action, what)
	return project.Operation{}
}

// documentFor returns the document of an app, or of a job, that has a port, a volume and the
// secret.
func documentFor(job bool, image string, port int, volume string) app.Document {
	return app.Document{
		Image: image, Ports: []app.Port{{Container: 80, Machine: port}}, Volumes: []app.UsedVolume{{Name: volume, Folder: "/data"}},
		SecretFiles: []app.SecretFile{{Secret: "password", Path: "/run/password"}}, Job: job,
	}
}

// seen returns the app web as whoever changes it knows it.
func (s *server) seen() project.Seen {
	s.t.Helper()
	web, err := s.App(s.t.Context(), s.by, "blog", "web")
	if err != nil {
		s.t.Fatal(err)
	}
	return project.Seen{App: web.ID, Revision: web.Revision.Number}
}

// unit is how the machine says that it left the unit of an app.
func unit(of string) *app.Unit { return &app.Unit{Digest: strings.Repeat(of, 64), Starts: true} }

// ending is how the machine says that an operation ended.
type ending = func(app.Order) (app.Progress, error)

// with returns the ending with an outcome, after the app was replaced.
func with(outcome app.Outcome) ending {
	return func(order app.Order) (app.Progress, error) {
		outcome := outcome
		if order.Action == app.Download {
			outcome.Images = map[string]string{}
			for _, image := range order.Images {
				outcome.Images[image] = newExact
			}
		}
		return app.Progress{Steps: []app.Step{app.Starting}, Outcome: &outcome}, nil
	}
}

func works(image string) ending {
	return with(app.Outcome{Result: app.Succeeded, Applied: true, Image: image, Unit: unit("a"), DataFolders: []string{"/cache"}, ImageHasCheck: true})
}

// These are the other ways to end, without what a machine does not say of some actions.
var (
	// The app is as the operation wanted it, and does not work.
	doesNotWork    = with(app.Outcome{Result: app.Failed, Reason: "it is not ready", Applied: true, Image: newExact, Unit: unit("a")})
	changedNothing = with(app.Outcome{Result: app.Failed, Reason: "it could not begin"})
	wentBack       = with(app.Outcome{Result: app.Undone, Reason: "it is not ready", KeepsVolumes: true, DataFolders: []string{"/cache"}, Unit: unit("b")})
	couldNotGoBack = with(app.Outcome{Result: app.Failed, Reason: "it is not ready", KeepsVolumes: true, Unrestored: true, Unit: unit("b")})
	// The app is there, and what it needs did not get ready.
	isNotStarted = func(app.Order) (app.Progress, error) {
		return app.Progress{Outcome: &app.Outcome{Result: app.Failed, Reason: "another app is not ready", Applied: true, Image: newExact, Unit: unit("a")}}, nil
	}
	nobodyKnows = func(app.Order) (app.Progress, error) { return app.Progress{}, app.ErrWrongOutcome }
)

// endings are the ways to end by the names that the tables have.
var endings = map[string]ending{
	"works": works(newExact), "finds nothing newer": works(oldExact), "does not work": doesNotWork, "is not started": isNotStarted, "changed nothing": changedNothing,
	"went back": wentBack, "could not go back": couldNotGoBack, "nobody knows": nobodyKnows,
}

// left describes how an operation ended, and what the server has of its project since.
func (s *server) left(o project.Operation, name string) string {
	s.t.Helper()
	ended := string(o.Result) + ": "
	if o.Unrestored {
		ended = string(o.Result) + ", unrestored: "
	}
	contents, err := s.ContentsOf(s.t.Context(), s.by, name)
	if errors.Is(err, access.ErrProjectNotFound) {
		return ended + "no project"
	}
	if err != nil {
		s.t.Fatal(err)
	}
	said := []string{}
	for i := range contents.Apps {
		said = append(said, s.describe(contents.Apps[i]))
	}
	if len(said) == 0 {
		said = append(said, "no app")
	}
	ports, err := s.control.View(s.by).PortsOfMachine(s.t.Context(), s.machine.fingerprint)
	if err != nil {
		s.t.Fatal(err)
	}
	slices.Sort(ports)
	said = append(said, fmt.Sprintf("ports %v", ports))
	names := []string{}
	for i := range contents.Volumes {
		names = append(names, contents.Volumes[i].Name)
	}
	return ended + strings.Join(append(said, fmt.Sprintf("volumes %v", names)), ", ")
}

func (s *server) describe(web store.App) string {
	s.t.Helper()
	said := []string{"revision none"}
	if r := web.Revision; r != nil {
		said = []string{fmt.Sprintf("revision %d of %s", r.Number, map[string]string{oldExact: "old", newExact: "new", "": "nobody knows"}[r.Image])}
		switch {
		case r.Ready:
			said = append(said, "ready")
		case r.Tried:
			said = append(said, "tried")
		default:
			said = append(said, "not tried")
		}
		if r.ImageLacksCheck {
			said = append(said, "no check")
		}
	}
	if !web.ShouldRun {
		said = append(said, "stopped")
	}
	if web.LastRun != nil {
		said = append(said, "ran "+string(web.LastRun.Result))
	}
	if len(web.Outdated) > 0 {
		said = append(said, "outdated")
	}
	unit, err := s.control.UnitOf(web)
	if err != nil {
		s.t.Fatal(err)
	}
	if unit.Digest == "" {
		return strings.Join(append(said, "no unit"), ", ")
	}
	return strings.Join(append(said, "unit "+unit.Digest[:1]), ", ")
}

// begins starts an operation on the project of a server.
type begins = func(*server) (project.Operation, error)

// changes returns what starts a change of the app web, which is one of these.
func changes(change func(s *server) (project.StartedChange, error)) begins {
	return func(s *server) (project.Operation, error) {
		started, err := change(s)
		return started.Operation, err
	}
}

// creates returns what creates the app web with a document.
func creates(document app.Document) begins {
	return func(s *server) (project.Operation, error) {
		return s.CreateApp(s.t.Context(), s.by, "blog", project.NewApp{Name: "web", Document: document})
	}
}

// gives returns what gives the app web, or a job, another document.
func gives(job, runs bool) begins {
	return changes(func(s *server) (project.StartedChange, error) {
		return s.ChangeApp(s.t.Context(), s.by, "blog", "web", s.seen(), documentFor(job, newImage, 8002, "more"), runs)
	})
}

// These start the other operations.
var (
	stops    = changes(func(s *server) (project.StartedChange, error) { return s.StopApp(s.t.Context(), s.by, "blog", "web") })
	starts   = changes(func(s *server) (project.StartedChange, error) { return s.StartApp(s.t.Context(), s.by, "blog", "web") })
	restarts = changes(func(s *server) (project.StartedChange, error) {
		return s.RestartApp(s.t.Context(), s.by, "blog", "web")
	})
	runs    = changes(func(s *server) (project.StartedChange, error) { return s.RunApp(s.t.Context(), s.by, "blog", "web") })
	applies = changes(func(s *server) (project.StartedChange, error) { return s.ApplyApp(s.t.Context(), s.by, "blog", "web") })
	updates = changes(func(s *server) (project.StartedChange, error) {
		return s.UpdateImage(s.t.Context(), s.by, "blog", "web", s.seen())
	})
	goesBack = changes(func(s *server) (project.StartedChange, error) {
		return s.GoBack(s.t.Context(), s.by, "blog", "web", s.seen(), 1)
	})
	removes = changes(func(s *server) (project.StartedChange, error) {
		return s.RemoveApp(s.t.Context(), s.by, "blog", "web", s.seen())
	})
)

func replaces(s *server) (project.Operation, error) {
	s.t.Helper()
	uses, err := s.SecretUses(s.t.Context(), s.by, "blog", "password")
	if err != nil {
		s.t.Fatal(err)
	}
	started, err := s.ReplaceSecret(s.t.Context(), s.by, "blog", "password", project.Replacement{Value: "hunter3", Seen: uses.Seen()})
	return started.Operation, err
}

// runsWhileReplaced runs a job, and replaces its secret meanwhile, so the machine keeps the
// older value until the job runs again.
func runsWhileReplaced(s *server) (project.Operation, error) {
	s.t.Helper()
	s.machine.says(func(app.Order) (app.Progress, error) { return app.Progress{Steps: []app.Step{app.RunningJob}}, nil })
	started, err := runs(s)
	if err != nil {
		return project.Operation{}, err
	}
	s.waitFor(started, "to run the job", func(now project.Operation) bool { return len(now.Steps) > 0 })
	s.ended(replaces(s))
	s.machine.says(works(""))
	return started, nil
}

func deletesVolume(s *server) (project.Operation, error) {
	s.t.Helper()
	volume, err := s.Volume(s.t.Context(), s.by, "blog", "data")
	if err != nil {
		s.t.Fatal(err)
	}
	return s.DeleteVolume(s.t.Context(), s.by, "blog", "data", volume.ID)
}

func removesProject(s *server) (project.Operation, error) {
	s.t.Helper()
	contents, err := s.ContentsOf(s.t.Context(), s.by, "blog")
	if err != nil {
		s.t.Fatal(err)
	}
	return s.Remove(s.t.Context(), s.by, "blog", project.Confirmed{Seen: contents.Seen(), DeleteVolumes: true})
}

// did is an operation that ended before the one of the test.
type did struct {
	begins begins
	ends   ending
}

// These are what a project can have before an operation.
var (
	hasApp   = did{creates(documentFor(false, oldImage, 8001, "data")), works(oldExact)}
	hasJob   = did{creates(documentFor(true, oldImage, 8001, "data")), works(oldExact)}
	lostApp  = did{hasApp.begins, nobodyKnows}
	lostJob  = did{hasJob.begins, nobodyKnows}
	stopped  = did{stops, works("")}
	outdated = did{replaces, changedNothing}
)

// operations are the ones of which the tests know how the server is after each ending.
var operations = map[string]struct {
	before []did
	begins begins
	leaves map[string]string // by the name of the ending
}{
	"create an app": {nil, creates(documentFor(false, newImage, 8002, "more")), map[string]string{
		"works":           "succeeded: revision 1 of new, ready, unit a, ports [8002], volumes [more web-cache]",
		"does not work":   "failed: revision 1 of new, tried, no check, unit a, ports [8002], volumes [more]",
		"changed nothing": "failed: no app, ports [], volumes []",
		"nobody knows":    "abandoned: revision 1 of nobody knows, tried, no unit, ports [8002], volumes [more]",
	}},
	"create a job": {nil, creates(documentFor(true, newImage, 8002, "more")), map[string]string{
		"works":           "succeeded: revision 1 of new, ready, stopped, ran succeeded, unit a, ports [8002], volumes [more web-cache]",
		"does not work":   "failed: revision 1 of new, tried, no check, stopped, ran failed, unit a, ports [8002], volumes [more]",
		"changed nothing": "failed: no app, ports [], volumes []",
		"nobody knows":    "abandoned: revision 1 of nobody knows, tried, stopped, ran abandoned, no unit, ports [8002], volumes [more]",
	}},
	"change an app": {[]did{hasApp}, gives(false, false), map[string]string{
		"works":             "succeeded: revision 2 of new, ready, unit a, ports [8002], volumes [data more web-cache]",
		"does not work":     "failed: revision 2 of new, tried, no check, unit a, ports [8002], volumes [data more web-cache]",
		"changed nothing":   "failed: revision 1 of old, ready, unit a, ports [8001], volumes [data web-cache]",
		"nobody knows":      "abandoned: revision 1 of old, ready, unit a, ports [8001 8002], volumes [data more web-cache]",
		"went back":         "undone: revision 1 of old, ready, unit b, ports [8001], volumes [data more web-cache]",
		"could not go back": "failed, unrestored: revision 1 of old, ready, unit b, ports [8001], volumes [data more web-cache]",
	}},
	"change a stopped app": {[]did{hasApp, stopped}, gives(false, false), map[string]string{
		"works":             "succeeded: revision 2 of new, not tried, stopped, unit a, ports [8002], volumes [data more web-cache]",
		"does not work":     "failed: revision 2 of new, not tried, no check, stopped, unit a, ports [8002], volumes [data more web-cache]",
		"changed nothing":   "failed: revision 1 of old, ready, stopped, unit a, ports [8001], volumes [data web-cache]",
		"nobody knows":      "abandoned: revision 1 of old, ready, stopped, unit a, ports [8001 8002], volumes [data more web-cache]",
		"went back":         "undone: revision 1 of old, ready, stopped, unit b, ports [8001], volumes [data more web-cache]",
		"could not go back": "failed, unrestored: revision 1 of old, ready, stopped, unit b, ports [8001], volumes [data more web-cache]",
	}},
	"change a job": {[]did{hasJob}, gives(true, false), map[string]string{
		"works":             "succeeded: revision 2 of new, not tried, stopped, ran succeeded, unit a, ports [8002], volumes [data more web-cache]",
		"does not work":     "failed: revision 2 of new, not tried, no check, stopped, ran succeeded, unit a, ports [8002], volumes [data more web-cache]",
		"changed nothing":   "failed: revision 1 of old, ready, stopped, ran succeeded, unit a, ports [8001], volumes [data web-cache]",
		"nobody knows":      "abandoned: revision 1 of old, ready, stopped, ran succeeded, unit a, ports [8001 8002], volumes [data more web-cache]",
		"went back":         "undone: revision 1 of old, ready, stopped, ran succeeded, unit b, ports [8001], volumes [data more web-cache]",
		"could not go back": "failed, unrestored: revision 1 of old, ready, stopped, ran succeeded, unit b, ports [8001], volumes [data more web-cache]",
	}},
	"change a job and run it": {[]did{hasJob}, gives(true, true), map[string]string{
		"works":             "succeeded: revision 2 of new, ready, stopped, ran succeeded, unit a, ports [8002], volumes [data more web-cache]",
		"does not work":     "failed: revision 2 of new, tried, no check, stopped, ran failed, unit a, ports [8002], volumes [data more web-cache]",
		"changed nothing":   "failed: revision 1 of old, ready, stopped, ran succeeded, unit a, ports [8001], volumes [data web-cache]",
		"nobody knows":      "abandoned: revision 1 of old, ready, stopped, ran abandoned, unit a, ports [8001 8002], volumes [data more web-cache]",
		"went back":         "undone: revision 1 of old, ready, stopped, ran succeeded, unit b, ports [8001], volumes [data more web-cache]",
		"could not go back": "failed, unrestored: revision 1 of old, ready, stopped, ran succeeded, unit b, ports [8001], volumes [data more web-cache]",
	}},
	"go back": {[]did{hasApp, {gives(false, false), works(newExact)}}, goesBack, map[string]string{
		"works":             "succeeded: revision 3 of new, ready, unit a, ports [8001], volumes [data more web-cache]",
		"does not work":     "failed: revision 3 of new, tried, no check, unit a, ports [8001], volumes [data more web-cache]",
		"changed nothing":   "failed: revision 2 of new, ready, unit a, ports [8002], volumes [data more web-cache]",
		"nobody knows":      "abandoned: revision 2 of new, ready, unit a, ports [8001 8002], volumes [data more web-cache]",
		"went back":         "undone: revision 2 of new, ready, unit b, ports [8002], volumes [data more web-cache]",
		"could not go back": "failed, unrestored: revision 2 of new, ready, unit b, ports [8002], volumes [data more web-cache]",
	}},
	"update the image": {[]did{hasApp}, updates, map[string]string{
		"works":               "succeeded: revision 2 of new, ready, unit a, ports [8001], volumes [data web-cache]",
		"does not work":       "failed: revision 2 of new, tried, no check, unit a, ports [8001], volumes [data web-cache]",
		"changed nothing":     "failed: revision 1 of old, ready, unit a, ports [8001], volumes [data web-cache]",
		"nobody knows":        "abandoned: revision 1 of old, ready, unit a, ports [8001], volumes [data web-cache]",
		"went back":           "undone: revision 1 of old, ready, unit b, ports [8001], volumes [data web-cache]",
		"could not go back":   "failed, unrestored: revision 1 of old, ready, unit b, ports [8001], volumes [data web-cache]",
		"finds nothing newer": "succeeded: revision 1 of old, ready, unit a, ports [8001], volumes [data web-cache]",
	}},
	"start an app that never ran": {[]did{hasApp, stopped, {gives(false, false), works(newExact)}}, starts, map[string]string{
		"works":           "succeeded: revision 2 of new, ready, unit a, ports [8002], volumes [data more web-cache]",
		"does not work":   "failed: revision 2 of new, tried, unit a, ports [8002], volumes [data more web-cache]",
		"changed nothing": "failed: revision 2 of new, not tried, stopped, unit a, ports [8002], volumes [data more web-cache]",
		"nobody knows":    "abandoned: revision 2 of new, tried, unit a, ports [8002], volumes [data more web-cache]",
	}},
	"stop": {[]did{hasApp}, stops, map[string]string{
		"works":           "succeeded: revision 1 of old, ready, stopped, unit a, ports [8001], volumes [data web-cache]",
		"does not work":   "failed: revision 1 of old, ready, stopped, unit a, ports [8001], volumes [data web-cache]",
		"changed nothing": "failed: revision 1 of old, ready, unit a, ports [8001], volumes [data web-cache]",
		"nobody knows":    "abandoned: revision 1 of old, ready, stopped, unit a, ports [8001], volumes [data web-cache]",
	}},
	"restart an app that does not work": {[]did{hasApp, {gives(false, false), doesNotWork}}, restarts, map[string]string{
		"works":           "succeeded: revision 2 of new, ready, no check, unit a, ports [8002], volumes [data more web-cache]",
		"does not work":   "failed: revision 2 of new, tried, no check, unit a, ports [8002], volumes [data more web-cache]",
		"changed nothing": "failed: revision 2 of new, tried, no check, unit a, ports [8002], volumes [data more web-cache]",
		"nobody knows":    "abandoned: revision 2 of new, tried, no check, unit a, ports [8002], volumes [data more web-cache]",
	}},
	"run a job": {[]did{hasJob}, runs, map[string]string{
		"works":           "succeeded: revision 1 of old, ready, stopped, ran succeeded, unit a, ports [8001], volumes [data web-cache]",
		"does not work":   "failed: revision 1 of old, ready, stopped, ran failed, unit a, ports [8001], volumes [data web-cache]",
		"changed nothing": "failed: revision 1 of old, ready, stopped, ran succeeded, unit a, ports [8001], volumes [data web-cache]",
		"nobody knows":    "abandoned: revision 1 of old, ready, stopped, ran abandoned, unit a, ports [8001], volumes [data web-cache]",
	}},
	"run a job with another secret": {[]did{lostJob, {runsWhileReplaced, works("")}}, runs, map[string]string{
		"works":           "succeeded: revision 1 of new, ready, stopped, ran succeeded, unit a, ports [8001], volumes [data web-cache]",
		"does not work":   "failed: revision 1 of new, ready, no check, stopped, ran failed, unit a, ports [8001], volumes [data]",
		"changed nothing": "failed: revision 1 of nobody knows, ready, stopped, ran succeeded, unit a, ports [8001], volumes [data]",
		"nobody knows":    "abandoned: revision 1 of nobody knows, ready, stopped, ran abandoned, unit a, ports [8001], volumes [data]",
	}},
	"apply an app with an older secret": {[]did{hasApp, outdated}, applies, map[string]string{
		"works":           "succeeded: revision 1 of old, ready, unit a, ports [8001], volumes [data web-cache]",
		"does not work":   "failed: revision 1 of old, ready, unit a, ports [8001], volumes [data web-cache]",
		"changed nothing": "failed: revision 1 of old, ready, outdated, unit a, ports [8001], volumes [data web-cache]",
		"nobody knows":    "abandoned: revision 1 of old, ready, outdated, unit a, ports [8001], volumes [data web-cache]",
	}},
	"apply an app that nobody knows": {[]did{lostApp}, applies, map[string]string{
		"works":           "succeeded: revision 1 of new, ready, unit a, ports [8001], volumes [data web-cache]",
		"does not work":   "failed: revision 1 of new, tried, no check, unit a, ports [8001], volumes [data]",
		"changed nothing": "failed: revision 1 of nobody knows, tried, no unit, ports [8001], volumes [data]",
		"nobody knows":    "abandoned: revision 1 of nobody knows, tried, no unit, ports [8001], volumes [data]",
	}},
	"apply a stopped app": {[]did{lostApp, stopped}, applies, map[string]string{
		"works":           "succeeded: revision 1 of new, tried, stopped, unit a, ports [8001], volumes [data web-cache]",
		"does not work":   "failed: revision 1 of new, tried, no check, stopped, unit a, ports [8001], volumes [data]",
		"changed nothing": "failed: revision 1 of nobody knows, tried, stopped, unit a, ports [8001], volumes [data]",
		"nobody knows":    "abandoned: revision 1 of nobody knows, tried, stopped, unit a, ports [8001], volumes [data]",
	}},
	"replace a secret": {[]did{hasApp}, replaces, map[string]string{
		"works":             "succeeded: revision 1 of old, ready, unit a, ports [8001], volumes [data web-cache]",
		"does not work":     "failed: revision 1 of old, ready, unit a, ports [8001], volumes [data web-cache]",
		"changed nothing":   "failed: revision 1 of old, ready, outdated, unit a, ports [8001], volumes [data web-cache]",
		"nobody knows":      "abandoned: revision 1 of old, ready, outdated, unit a, ports [8001], volumes [data web-cache]",
		"could not go back": "failed: revision 1 of old, ready, outdated, unit b, ports [8001], volumes [data web-cache]",
	}},
	"remove an app": {[]did{hasApp}, removes, map[string]string{
		"works":           "succeeded: no app, ports [], volumes [data web-cache]",
		"does not work":   "failed: no app, ports [], volumes [data web-cache]",
		"changed nothing": "failed: revision 1 of old, ready, unit a, ports [8001], volumes [data web-cache]",
		"nobody knows":    "abandoned: revision 1 of old, ready, unit a, ports [8001], volumes [data web-cache]",
	}},
	"delete a volume": {[]did{hasApp, {removes, works("")}}, deletesVolume, map[string]string{
		"works":           "succeeded: no app, ports [], volumes [web-cache]",
		"does not work":   "failed: no app, ports [], volumes [web-cache]",
		"changed nothing": "failed: no app, ports [], volumes [data web-cache]",
		"nobody knows":    "abandoned: no app, ports [], volumes [data web-cache]",
	}},
	"remove the project": {[]did{hasApp}, removesProject, map[string]string{
		"works":           "succeeded: no project",
		"does not work":   "failed: revision 1 of old, ready, unit a, ports [8001], volumes [data web-cache]",
		"changed nothing": "failed: revision 1 of old, ready, unit a, ports [8001], volumes [data web-cache]",
		"nobody knows":    "abandoned: revision 1 of old, ready, unit a, ports [8001], volumes [data web-cache]",
	}},
}

// does begins an operation, waits until it ended as the machine then says, and returns it.
func (s *server) does(o did) project.Operation {
	s.t.Helper()
	s.machine.says(o.ends)
	return s.ended(o.begins(s))
}

func TestServerKnowsWhatEachOperationLeft(t *testing.T) {
	t.Parallel()
	for name, operation := range operations {
		for how, want := range operation.leaves {
			t.Run(name+", "+how, func(t *testing.T) {
				t.Parallel()
				s := newServer(t)
				for _, before := range operation.before {
					s.does(before)
				}
				o := s.does(did{operation.begins, endings[how]})
				if got := s.left(o, "blog"); got != want {
					t.Errorf("it left\n%q, want\n%q", got, want)
				}
			})
		}
	}
}

// imports starts the import of the project shop, whose app is the same as in the other tests.
func imports(s *server) (project.Operation, error) {
	s.t.Helper()
	const file = "services: {web: {image: 'nginx:2', ports: ['8002:80'], volumes: ['more:/data']}}\nvolumes: {more: {}}"
	wanted := project.NewImport{Source: compose.Source{File: file}, Choices: compose.Choices{Project: "shop"}}
	plan, err := s.PlanImport(s.t.Context(), s.by, wanted)
	if err != nil {
		s.t.Fatal(err)
	}
	return s.Import(s.t.Context(), s.by, wanted, plan.Mark)
}

func TestServerKnowsWhatEachPartOfAnImportLeft(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct{ download, create, want string }{
		"it works":                      {"works", "works", "succeeded: revision 1 of new, ready, unit a, ports [8002], volumes [more web-cache]"},
		"the app does not work":         {"works", "does not work", "failed: revision 1 of new, tried, no check, unit a, ports [8002], volumes [more]"},
		"the app is not started":        {"works", "is not started", "failed: revision 1 of new, not tried, no check, stopped, unit a, ports [8002], volumes [more]"},
		"the app is not there":          {"works", "changed nothing", "failed: no app, ports [], volumes []"},
		"nobody knows about the app":    {"works", "nobody knows", "abandoned: revision 1 of nobody knows, tried, no unit, ports [8002], volumes [more]"},
		"the images are not downloaded": {"changed nothing", "works", "failed: no project"},
		"nobody knows about the images": {"nobody knows", "works", "abandoned: no project"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newServer(t)
			o := s.does(did{imports, func(order app.Order) (app.Progress, error) {
				if order.Action == app.Download {
					return endings[test.download](order)
				}
				return endings[test.create](order)
			}})
			if got := s.left(o, "shop"); got != test.want {
				t.Errorf("it left\n%q, want\n%q", got, test.want)
			}
		})
	}
}
