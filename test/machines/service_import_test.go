package main

import (
	"crypto/rand"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// listedImport is what "nori operation show" says about an import.
type listedImport struct {
	listedOperation
	Parts []importedPart `json:"parts"`
}

// importedPart is the download of an import, or the creation of one app.
type importedPart struct {
	listedPart
	App    string `json:"app"`
	Reason string `json:"reason"`
}

// heldProject has a job that runs until the test ends it.
const heldProject = `services:
  db:
    image: ` + webImage + `
    restart: always
    healthcheck: {test: [CMD, wget, -q, -O, /dev/null, "http://127.0.0.1"], interval: 2s}
  migrate:
    image: ` + endsAtOnce + `
    command: [sh, -c, "until [ -e /state/end ]; do sleep 1; done"]
    volumes: ["state:/state"]
    depends_on: {db: {condition: service_healthy}}
  web:
    image: ` + webImage + `
    restart: always
    depends_on: {migrate: {condition: service_completed_successfully}}
volumes: {state: }
`

// imported is a project that the person at a machine imports into that machine.
type imported struct {
	*machine
	name      string // of the project
	operation string // ID of the import
	starts    int    // of the job, until now
}

// writeCompose writes a folder with a Compose file and a .env, and returns the command
// that imports it into the machine.
func (m *machine) writeCompose(t *testing.T, project, file, env string) string {
	t.Helper()
	m.must(t, "mkdir -p "+project)
	m.cleanUp(t, "rm -r "+project)
	for name, content := range map[string]string{"docker-compose.yml": file, ".env": env} {
		if r := m.runWith(t, "cat >"+project+"/"+name, strings.NewReader(content), nil); r.exitCode != 0 {
			t.Fatal(r.stderr)
		}
	}
	return "nori import " + project + "/docker-compose.yml --yes --project " + project + " --machine " + m.system
}

// writeKanbn is writeCompose for a real template, with the values that Dokploy gives it.
func (m *machine) writeKanbn(t *testing.T, project string) string {
	t.Helper()
	template, err := os.ReadFile(filepath.Join("testdata", "kanbn.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	password := rand.Text()
	return m.writeCompose(t, project, string(template), strings.Join([]string{
		"NEXT_PUBLIC_BASE_URL=https://kan.example.com",
		"BETTER_AUTH_SECRET=" + rand.Text(),
		"POSTGRES_PASSWORD=" + password,
		"POSTGRES_URL=postgresql://kan:" + password + "@postgres:5432/kan_db",
	}, "\n")+"\n")
}

// startImport runs the command that writeCompose returns, and does not wait for the import.
func (m *machine) startImport(t *testing.T, command, project string) *imported {
	t.Helper()
	started := answerOf[startedOperation](t, m, strings.TrimPrefix(command, "nori ")+" --no-wait")
	return &imported{machine: m, name: project, operation: started.ID}
}

func (p *imported) now(t *testing.T) listedImport {
	t.Helper()
	return answerOf[listedImport](t, p.machine, "operation show "+p.operation)
}

// part returns the part that creates an app.
func (p *imported) part(t *testing.T, app string) importedPart {
	t.Helper()
	parts := p.now(t).Parts
	at := slices.IndexFunc(parts, func(part importedPart) bool { return part.App == app })
	if at < 0 {
		t.Fatalf("the import has the parts %+v, want one of %s", parts, app)
	}
	return parts[at]
}

func (p *imported) app(t *testing.T, name string) listedApp {
	t.Helper()
	return answerOf[listedApp](t, p.machine, "app show "+p.name+"/"+name)
}

// wantEnd waits until the import ends, and checks how the command that follows it exits.
func (p *imported) wantEnd(t *testing.T, exitCode int) {
	t.Helper()
	waitAtMost(t, 5*patience, "the import of "+p.name+" ends", func() bool { return p.now(t).EndedAt != "" }) // the downloads take their time
	r := p.run(t, "nori operation watch "+p.operation)
	t.Logf("following the import of %s printed:\n%s%s", p.name, r.stderr, r.stdout)
	if r.exitCode != exitCode {
		t.Errorf("following the import of %s exited with %d, want %d", p.name, r.exitCode, exitCode)
	}
}

// waitForJob waits until the job of heldProject runs.
func (p *imported) waitForJob(t *testing.T) {
	t.Helper()
	waitUntil(t, "the job of "+p.name+" runs", func() bool {
		steps := p.part(t, "migrate").Steps
		return len(steps) > 0 && steps[len(steps)-1].Step == "running"
	})
	p.must(t, "sudo journalctl --sync") // or a loss of power would take the last lines
	p.starts = p.machine.starts(t, p.app(t, "migrate"))
}

// endJob lets the job of heldProject end well.
func (p *imported) endJob(t *testing.T) {
	t.Helper()
	p.must(t, "sudo -iu nori podman exec nori-app-"+p.app(t, "migrate").ID+" touch /state/end")
}

// checkStarts checks how many times the job of an import started.
func (p *imported) checkStarts(t *testing.T, job string, want int) {
	t.Helper()
	if starts := p.machine.starts(t, p.app(t, job)); starts != want {
		t.Errorf("the job of %s started %d times, want %d", p.name, starts, want)
	}
}

// checkKanbn checks that the template works: its app answers, and has the tables that its
// job created once in its database.
func (p *imported) checkKanbn(t *testing.T) {
	t.Helper()
	database, web := p.app(t, "postgres"), p.app(t, "kanbn")
	var said result
	defer func() {
		t.Logf("the app of %s answers with the status and the length %s%s", p.name, said.stdout, said.stderr)
	}()
	waitUntil(t, "the app of "+p.name+" answers", func() bool {
		// The image has no other program, and its PATH does not have this one.
		said = p.run(t, "sudo -iu nori podman exec nori-app-"+web.ID+
			` /nodejs/bin/node -e 'fetch("http://kanbn:3000/login").then(async r => console.log(r.status, (await r.text()).length))'`)
		return strings.HasPrefix(said.stdout, "200 ")
	})
	tables := strings.TrimSpace(p.must(t, "sudo -iu nori podman exec nori-app-"+database.ID+
		` psql -U kan -d kan_db -Atc "SELECT count(*) FROM information_schema.tables WHERE table_schema = 'public'"`))
	t.Logf("the database of %s has %s tables", p.name, tables)
	if count, err := strconv.Atoi(tables); err != nil {
		t.Fatalf("the database of %s has %q tables, want a number: %v", p.name, tables, err)
	} else if count == 0 {
		t.Errorf("the database of %s has no tables, want the ones that the job creates", p.name)
	}
	if state := p.app(t, "migrate").State; state != "finished" {
		t.Errorf("the job of %s is %s, want finished", p.name, state)
	}
	p.checkStarts(t, "migrate", 1)
}

// remove removes the project with its volumes, and checks that the server does not have it
// anymore, and that nothing of it is left on the machine.
func (p *imported) remove(t *testing.T) {
	t.Helper()
	id := answerOf[struct {
		ID string `json:"id"`
	}](t, p.machine, "project show "+p.name).ID
	p.checkHasProject(t, id)
	p.must(t, "nori project remove --yes --delete-volumes "+p.name)
	if shown := p.run(t, "nori project show "+p.name); shown.exitCode == 0 {
		t.Errorf("the server still has the project %s:\n%s", p.name, shown.stdout)
	}
	if left := p.partsOf(t, id); left != "" {
		t.Errorf("%s still has this of the project %s:\n%s", p.system, p.name, left)
	}
}

// holdDownloads makes every download from a registry wait, until the test ends or the
// machine starts again.
func (m *machine) holdDownloads(t *testing.T, registry string) {
	t.Helper()
	m.startStuckRegistry(t)
	const file = "/etc/containers/registries.conf.d/99-stuck.conf"
	address, _, _ := strings.Cut(stuckImage, "/")
	if r := m.runWith(t, "sudo tee "+file+" >/dev/null", strings.NewReader(`[[registry]]
location = "`+registry+`"
[[registry.mirror]]
location = "`+address+`"
insecure = true
`), nil); r.exitCode != 0 {
		t.Fatal(r.stderr)
	}
	m.cleanUp(t, "sudo rm "+file)
}

// waitForDownload waits until the machine downloads an image of a registry.
func (m *machine) waitForDownload(t *testing.T, registry string) {
	t.Helper()
	waitUntil(t, m.system+" downloads from "+registry, func() bool {
		return m.run(t, "pgrep --uid nori --full 'podman .*pull .*"+registry+"'").exitCode == 0
	})
}

// installEverywhere installs a server on the first machine, and joins all of them.
func installEverywhere(t *testing.T) *installation {
	t.Helper()
	stepOnEach(t, "prepare", func(t *testing.T, m *machine) { m.prepare(t) })
	i := install(t, machines[0], machines...)
	for _, m := range machines {
		i.join(t, m)
	}
	return i
}

// stepOnEach is step for all the machines.
func stepOnEach(t *testing.T, name string, do func(*testing.T, *machine)) {
	t.Helper()
	if !t.Run(name, func(t *testing.T) { onEach(t, do) }) {
		t.FailNow()
	}
}

// restarted restarts every machine at the same time in a way, and waits for them.
func (i *installation) restarted(t *testing.T, name string, restart func(*machine, *testing.T)) {
	t.Helper()
	stepOnEach(t, name, func(t *testing.T, m *machine) { restart(m, t) })
	for _, m := range machines {
		i.waitForMachine(t, m, true)
	}
}

// Every system imports a real template: a database, a job that prepares it, and an app that
// needs the job.
func TestImportedTemplateRunsAfterARestart(t *testing.T) {
	const registry = "ghcr.io" // which has the images of the job and of the app
	i := installEverywhere(t)
	nameOf := func(m *machine) string { return "kan-" + m.system }
	commands, projects := map[*machine]string{}, map[*machine]*imported{}
	for _, m := range machines {
		commands[m], projects[m] = m.writeKanbn(t, nameOf(m)), &imported{}
	}
	for _, m := range machines {
		m.holdDownloads(t, registry)
	}

	stepOnEach(t, "cancel during the downloads", func(t *testing.T, m *machine) {
		p := m.startImport(t, commands[m], nameOf(m))
		m.waitForDownload(t, registry)
		m.must(t, "nori operation cancel "+p.operation)
		m.checkNothingWasCreated(t, listedOperation{ID: p.operation})
		if r := m.run(t, "nori project show "+p.name); r.exitCode == 0 {
			t.Errorf("the project of the import that was cancelled is there: %s", r.stdout)
		}
	})
	stepOnEach(t, "import again", func(t *testing.T, m *machine) {
		*projects[m] = *m.startImport(t, commands[m], nameOf(m))
		m.waitForDownload(t, registry)
	})
	i.restarted(t, "loss of power during the downloads", (*machine).losePower)
	stepOnEach(t, "the import goes on", func(t *testing.T, m *machine) {
		projects[m].wantEnd(t, 0)
		projects[m].checkKanbn(t)
		projects[m].remove(t)
	})
	stepOnEach(t, "import without interruption", func(t *testing.T, m *machine) {
		t.Logf("the import printed:\n%s", m.must(t, commands[m]+" 2>&1"))
		projects[m].checkKanbn(t)
		m.must(t, "sudo journalctl --sync")
	})
	i.restarted(t, "restart", (*machine).restart)
	stepOnEach(t, "after the restart", func(t *testing.T, m *machine) { projects[m].checkKanbn(t) })
	stepOnEach(t, "remove", func(t *testing.T, m *machine) { projects[m].remove(t) })
}

// Every system interrupts an import while its job runs.
func TestInterruptedImportRunsItsJobOnce(t *testing.T) {
	i := installEverywhere(t)
	projects := map[*machine]*imported{}
	start := func(t *testing.T, name string) {
		t.Helper()
		for _, m := range machines {
			projects[m] = &imported{}
		}
		stepOnEach(t, "import before "+name, func(t *testing.T, m *machine) {
			project := name + "-" + m.system
			*projects[m] = *m.startImport(t, m.writeCompose(t, project, heldProject, ""), project)
			projects[m].waitForJob(t)
		})
	}

	start(t, "kill")
	stepOnEach(t, "kill Nori", func(t *testing.T, m *machine) {
		m.must(t, "sudo kill -KILL "+m.property(t, "nori-agent", "MainPID"))
	})
	i.home.must(t, "sudo kill -KILL "+i.home.property(t, "nori-server", "MainPID"))
	waitUntil(t, "the server answers", func() bool { return i.home.run(t, "nori whoami").exitCode == 0 })
	for _, m := range machines {
		i.waitForMachine(t, m, true)
	}
	stepOnEach(t, "the job ends and the app starts", func(t *testing.T, m *machine) {
		p := projects[m]
		for _, step := range p.part(t, "web").Steps {
			if step.Step == "starting" {
				t.Error("the app that needs the job starts while the job runs")
			}
		}
		p.endJob(t)
		p.wantEnd(t, 0)
		if state := m.property(t, "nori-app-"+p.app(t, "web").ID, "ActiveState"); state != "active" {
			t.Errorf("the service of the app that needs the job is %s, want active", state)
		}
		p.checkStarts(t, "migrate", 1)
	})

	start(t, "power")
	i.restarted(t, "loss of power during the job", (*machine).losePowerExceptOnFedora)
	stepOnEach(t, "the import ends without running the job again", func(t *testing.T, m *machine) {
		p := projects[m]
		p.wantEnd(t, notDone)
		job := p.part(t, "migrate")
		if job.Result != "failed" {
			t.Errorf("the job has %s (%s), want failed", job.Result, job.Reason)
		}
		if want := "its machine started again while it ran"; !strings.Contains(job.Reason, want) {
			t.Errorf("the job has the reason %q, want it to say %q", job.Reason, want)
		}
		web := p.app(t, "web")
		if web.State != "stopped" {
			t.Errorf("the app that needs the job is %s, want stopped", web.State)
		}
		if state := m.property(t, "nori-app-"+web.ID, "ActiveState"); state != "inactive" {
			t.Errorf("the service of the app that needs the job is %s, want inactive", state)
		}
		waitUntil(t, "the database is healthy", func() bool { return p.app(t, "db").State == "healthy" })
		p.checkStarts(t, "migrate", p.starts)
	})
	stepOnEach(t, "a person finishes it", func(t *testing.T, m *machine) {
		p := projects[m]
		again := &imported{machine: m, name: p.name, operation: answerOf[startedOperation](t, m, "app run "+p.name+"/migrate --no-wait").ID}
		waitUntil(t, "the job runs", func() bool {
			return p.machine.starts(t, p.app(t, "migrate")) == p.starts+1
		})
		waitUntil(t, "the job can end", func() bool {
			return m.run(t, "sudo -iu nori podman exec nori-app-"+p.app(t, "migrate").ID+" touch /state/end").exitCode == 0
		})
		again.wantEnd(t, 0)
		m.must(t, "nori app start "+p.name+"/web")
		if state := p.app(t, "web").State; state != "running" {
			t.Errorf("the app that a person started is %s, want running", state)
		}
	})
}
