package test

import (
	"context"
	"crypto/rand"
	"fmt"
	"slices"
	"strings"
	"testing"
)

// podmanImport is an import of a Compose file into the computer that runs the tests. It
// has a database, a job that needs it healthy, and an app that needs the job.
type podmanImport struct {
	*siteImport
	m        *podmanMachine
	registry *registry
	image    string // of every app
	file     string
}

// preparesPodmanImport starts a server that the machine joined, and a registry with the
// image. The test makes that many imports. The job runs until the test ends it.
func preparesPodmanImport(t *testing.T, imports int) *podmanImport {
	t.Helper()
	m := newPodmanMachine(t)
	s, admin, _ := m.startServerWithRanges(imports) // also one that creates nothing takes the next range
	i := &podmanImport{siteImport: &siteImport{interruption: &interruption{t: t, admin: admin, web: m.computer, server: s}}, m: m}
	i.agent = m.join(admin)
	i.registry = m.startRegistry()
	i.image = i.registry.push("1", appImage{command: []string{"serve", "hello"}, volume: "/image"})
	i.file = fmt.Sprintf(`
name: umami
services:
  db:
    image: %[1]s
    command: [count, /data]
    environment: {POSTGRES_PASSWORD: "${DB_PASSWORD}", POSTGRES_PASSWORD_FILE: /run/secrets/pw}
    secrets: [pw]
    volumes: ["data:/data", "./conf/app.conf:/etc/app.conf:ro"]
    healthcheck: {test: [CMD, /%[2]s, check], interval: 1s}
  migrate:
    image: %[1]s
    command: [serve, migrating]
    restart: "no"
    depends_on: {db: {condition: service_healthy}}
  web:
    image: %[1]s
    command: [need, "http://db:8080"]
    restart: always
    volumes: ["data:/data"]
    depends_on: {migrate: {condition: service_completed_successfully}}
volumes: {data: }
secrets: {pw: {environment: DB_PASSWORD}}
`, i.image, appProgram)
	return i
}

func besidePodmanImport() map[string]string {
	return map[string]string{".env": "DB_PASSWORD='" + secretValue + "'\n", "conf/app.conf": "hello from the file\n"}
}

// starts starts the import, whose project the machine then cleans.
func (i *podmanImport) starts() {
	i.t.Helper()
	i.id = i.admin.startsImport(i.file, besidePodmanImport()).ID
	i.m.projects = append(i.m.projects, i.admin.projectNamed("umami").ID)
}

// waitForJob waits until the job of the import runs, and returns it.
func (i *podmanImport) waitForJob() app {
	i.t.Helper()
	waitAtMost(i.t, operationPatience, "the job runs", func() bool {
		if now := i.admin.importNow(i.id); now.EndedAt != "" {
			i.t.Fatalf("the import has %s (%s) before its job runs", now.Result, now.Reason)
		}
		return slices.Contains(i.stepsOf("migrate"), "running")
	})
	job := i.app("migrate")
	waitUntil(i.t, "the job has a container", func() bool { return i.m.container(job) != "" })
	return job
}

func (i *podmanImport) ended() importOperation {
	i.t.Helper()
	waitAtMost(i.t, operationPatience, "the import ends", func() bool { return i.admin.importNow(i.id).EndedAt != "" })
	return i.admin.importNow(i.id)
}

func (c *computer) projectNamed(name string) project {
	c.t.Helper()
	projects := c.projects()
	found := slices.IndexFunc(projects, func(p project) bool { return p.Name == name })
	if found < 0 {
		c.t.Fatalf("the projects are %+v, want one with the name %s", projects, name)
	}
	return projects[found]
}

func TestPodmanImportRunsAProject(t *testing.T) {
	t.Parallel()
	i := preparesPodmanImport(t, 1)
	i.starts()
	job := i.waitForJob()
	if units := i.m.unitsOf(i.m.projects[0]); len(units) != 2 {
		t.Errorf("while the job runs, the machine has the units %v, want only the ones of the database and of the job", units)
	}
	i.m.signalsJob(job, "TERM")
	i.checkResults(i.ended(), "succeeded", map[string]string{"": "succeeded", "db": "succeeded", "migrate": "succeeded", "web": "succeeded"})

	db, web := i.app("db"), i.app("web")
	for name, want := range map[string]string{"db": "healthy", "migrate": "finished", "web": "running"} {
		if state := i.app(name).State; state != want {
			t.Errorf("%s is %s, want %s", name, state, want)
		}
	}
	if starts := i.m.starts(job); starts != 1 {
		t.Errorf("the job started %d times, want 1", starts)
	}
	i.m.checkGone("migrate", job)
	i.m.checkVolumes(db)
	i.m.checkVolumes(web)
	if _, content := i.m.fileOf(db, "/etc/app.conf"); content != "hello from the file\n" {
		t.Errorf("the database has the file with %q, want what is beside the Compose file", content)
	}
	i.m.checkEnvironment(db, map[string]string{"POSTGRES_PASSWORD": secretValue, "POSTGRES_PASSWORD_FILE": "/run/secrets/pw"})
	if _, content := i.m.fileOf(db, "/run/secrets/pw"); content != secretValue {
		t.Errorf("the file that POSTGRES_PASSWORD_FILE names has %d bytes, want the %d of the password", len(content), len(secretValue))
	}
	i.m.checkShowsNoSecret(db)
	part := i.admin.importNow(i.id).part("db")
	_, digest, _ := strings.Cut(part.Image, "@")
	if !i.registry.published(digest) {
		t.Errorf("the registry has no version %q, which the import says that the database has", part.Image)
	}
	if part.Image != db.Image {
		t.Errorf("the import has the image %s, want %s", part.Image, db.Image)
	}
	if !slices.ContainsFunc(part.Volumes, func(v placedVolume) bool { return v.FromImage && v.Folder == "/image" }) {
		t.Errorf("the import says that the database has the volumes %+v, want the one that the image declares too", part.Volumes)
	}
}

func TestPodmanImportGoesOnAfterItsAgentWasKilled(t *testing.T) {
	t.Parallel()
	for _, when := range []string{"during the downloads", "during the job"} {
		t.Run(when, func(t *testing.T) {
			t.Parallel()
			i := preparesPodmanImport(t, 1)
			if when == "during the downloads" {
				release := i.registry.hold()
				defer release()
				i.starts()
				waitUntil(t, "the machine downloads", i.registry.makesWait)
				i.m.restartAgent(i.agent)
				release()
			} else {
				i.starts()
				job := i.waitForJob()
				before := i.m.container(job)
				i.m.restartAgent(i.agent)
				i.admin.waitForMachine("web", true)
				if now := i.m.container(job); now != before {
					t.Errorf("after the agent came back, the job has the container %q, want still %q", now, before)
				}
			}

			job := i.waitForJob()
			i.m.signalsJob(job, "TERM")
			i.checkResults(i.ended(), "succeeded", map[string]string{"db": "succeeded", "migrate": "succeeded", "web": "succeeded"})
			if starts := i.m.starts(job); starts != 1 {
				t.Errorf("the job started %d times, want 1", starts)
			}
		})
	}
}

func TestPodmanImportStartsAnAppOnceThatStillStartsWhenItsAgentIsBack(t *testing.T) {
	t.Parallel()
	i := preparesPodmanImport(t, 1)
	releaseImage := i.registry.hold()
	defer releaseImage()
	i.starts()
	db := i.app("db")
	release := i.m.holdsStartOf(db.ID)
	releaseImage()

	if !i.m.restartAgentDuringStart(i.agent, db, release) {
		t.Error("systemd started the database again, and the first start had not ended")
	}
	i.m.signalsJob(i.waitForJob(), "TERM")
	if o := i.ended(); o.Result != "succeeded" {
		t.Errorf("the import has %s (%s), want succeeded", o.Result, o.Reason)
	}
	if got := i.m.counted(db); got != "1" {
		t.Errorf("the database started %s times, want 1", got)
	}
}

func TestPodmanImportIsCancelled(t *testing.T) {
	t.Parallel()
	i := preparesPodmanImport(t, 2)
	release := i.registry.hold()
	defer release()
	i.starts()
	waitUntil(t, "the machine downloads", i.registry.makesWait)
	if r := i.admin.cancel(i.id); r.exitCode != 0 {
		t.Fatalf("during the downloads, operation cancel exited with %d: %s", r.exitCode, r.stderr)
	}
	if traces := i.m.traces(i.m.projects[0]); traces != "" {
		t.Errorf("after the import was cancelled during the downloads, the machine has:\n%s", traces)
	}
	release()

	i.starts()
	job := i.waitForJob()
	if r := i.admin.cancel(i.id); r.exitCode != 0 {
		t.Fatalf("during the job, operation cancel exited with %d: %s", r.exitCode, r.stderr)
	}
	i.m.checkGone("migrate", job)
	web := i.app("web")
	if state := i.m.property(web, "ActiveState"); state != "inactive" {
		t.Errorf("the service of the app is %s, want inactive", state)
	}
	if web.State != "stopped" {
		t.Errorf("the app is %s, want stopped", web.State)
	}
	if state := i.app("db").State; state != "healthy" {
		t.Errorf("the database is %s, want it to go on", state)
	}

	finishing := readJSON[appOperation](i.admin, "app", "run", "umami/migrate", "--no-wait")
	i.admin.waitForJob(finishing.ID)
	i.m.signalsJob(job, "TERM")
	if r := i.admin.operate("operation", "watch", finishing.ID); r.exitCode != 0 {
		t.Errorf("running the job later exited with %d: %s", r.exitCode, r.stderr)
	}
	i.admin.changed("start", "umami/web")
	if state := i.app("web").State; state != "running" {
		t.Errorf("the app that a person started is %s, want running", state)
	}
}

func TestPodmanImportWithoutAnImageLeavesNothing(t *testing.T) {
	t.Parallel()
	i := preparesPodmanImport(t, 1)
	i.file = strings.Replace(i.file, "command: [need", "image: "+strings.TrimSuffix(i.image, "1")+"absent\n    command: [need", 1)
	i.file = strings.Replace(i.file, "  web:\n    image: "+i.image+"\n", "  web:\n", 1)
	release := i.registry.hold()
	defer release()
	i.starts()
	release()
	o := i.ended()
	if o.Result != "failed" {
		t.Errorf("the import has %s (%s), want failed", o.Result, o.Reason)
	}
	if want := "absent"; !strings.Contains(o.Reason, want) {
		t.Errorf("the import has the reason %q, want it to say %q", o.Reason, want)
	}
	if traces := i.m.traces(i.m.projects[0]); traces != "" {
		t.Errorf("the machine has:\n%s", traces)
	}
	if projects := i.admin.projects(); len(projects) != 0 {
		t.Errorf("the server has the projects %+v, want none", projects)
	}
}

func TestPodmanImportDownloadsPrivateImages(t *testing.T) { //nolint:tparallel // as below
	t.Parallel()
	m := newPodmanMachine(t)
	_, admin, _ := m.startServerWithRanges(3) // one for each import
	m.join(admin)
	asks := login{password: rand.Text()}
	registry := m.startPrivateRegistry(asks)
	image := registry.push("1", appImage{command: []string{"serve", "hello"}})
	path := admin.writeCompose("name: umami\nservices: {web: {image: "+image+", restart: always}}\n", nil)
	option := "--registry " + registry.host() + "="

	for name, test := range map[string]struct { //nolint:paralleltest // the cases share a server
		password string
		args     []string
	}{
		"without a credential": {"", nil},
		"with a wrong one":     {rand.Text(), []string{"--registry", registry.host() + "=octocat"}},
	} {
		t.Run(name, func(t *testing.T) {
			admin := admin.in(t)
			r := admin.importWith(test.password, append([]string{path, "--yes"}, test.args...)...)
			if r.exitCode != exitNotDone {
				t.Errorf("import exited with %d, want %d", r.exitCode, exitNotDone)
			}
			if !strings.Contains(r.stderr, option) {
				t.Errorf("import printed %q, want the option %q", r.stderr, option)
			}
			if projects := admin.projects(); len(projects) != 0 {
				t.Errorf("the server has the projects %+v, want none", projects)
			}
		})
	}

	r := admin.importWith(asks.password, path, "--yes", "--registry", registry.host()+"=octocat")
	m.projects = append(m.projects, admin.projectNamed("umami").ID)
	if r.exitCode != 0 {
		t.Fatalf("with the credential, import exited with %d: %s", r.exitCode, r.stderr)
	}
	if state := readJSON[app](admin, "app", "show", "umami/web").State; state != "running" {
		t.Errorf("the app is %s, want running", state)
	}
	m.checkKeepsNothing(asks.password)
}

// importWith imports with something in the standard input, and waits as long as an
// operation can take.
func (c *computer) importWith(stdin string, args ...string) result {
	c.t.Helper()
	ctx, cancel := context.WithTimeout(c.t.Context(), operationPatience)
	defer cancel()
	cmd := c.command(ctx, append([]string{"import"}, args...)...)
	cmd.Stdin = strings.NewReader(stdin)
	return runToEnd(ctx, c.t, cmd)
}
