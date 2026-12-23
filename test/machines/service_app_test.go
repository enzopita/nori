package main

import (
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"
)

// webImage is a small web server from Docker Hub, written as a person writes it.
const webImage = "nginx:1.29-alpine"

// The variables of an app as a person writes them in Bash, and as the app prints them.
// A unit cannot have the text of the second one, so it is a secret of Podman.
const (
	writtenVariables  = ` -e $'IN_UNIT=50% "$HOME"\n[Service]\\' -e $'IN_SECRET=a\r\n\xef\xbf\xbf'`
	receivedVariables = "50% \"$HOME\"\n[Service]\\\n" + "a\r\n\uffff\n"
)

// listedApp is what "nori app show" says about an app.
type listedApp struct {
	ID    string `json:"id"`
	State string `json:"state"`
	Image string `json:"image"`
	Ports []struct {
		Machine int `json:"machine"`
	} `json:"ports"`
}

// listedOperation is what "nori operation show" says about an operation.
type listedOperation struct {
	ID     string `json:"id"`
	AppID  string `json:"app_id"`
	Result string `json:"result"`
	Reason string `json:"reason"`
	Steps  []struct {
		Step string `json:"step"`
	} `json:"steps"`
	EndedAt string `json:"ended_at"`
}

// How nori exits when it does not accept what it was asked, when it does not know who asks,
// when they may not do it, when the machine is not ready, when an operation did not work,
// when something is in the way or it is too late to cancel, when a machine is offline, and
// when nobody knows how an operation goes.
const (
	notAccepted         = 1
	exitUnauthenticated = 3
	exitDenied          = 5
	notReady            = 6
	notDone             = 7
	conflict            = 8
	offline             = 9
	notKnown            = 10
)

// appsOf is what a test creates on one machine.
type appsOf struct {
	web, db   listedApp // of one project, and web starts only after db and stopped
	log       []logLine // of web
	stopped   listedApp // someone stopped it
	failing   listedApp // someone wants it to run, and it ends at once each time
	ended     listedApp // ended at once when it was created, so it stays stopped
	unmanaged string    // ID of a container that has the name of an app, and is none
}

// endsAtOnce is an image whose container has nothing to do.
const endsAtOnce = "busybox:1.37"

// startedOperation is what a command says with --no-wait.
type startedOperation struct {
	ID string `json:"id"`
}

// fails waits until an operation ends, which has to fail.
func (m *machine) fails(t *testing.T, o startedOperation) {
	t.Helper()
	if r := m.run(t, "nori operation watch "+o.ID); r.exitCode != notDone {
		t.Errorf("the operation on an app that ends at once exited with %d, want %d: %s", r.exitCode, notDone, r.stderr)
	}
}

// create returns the command that creates an app of the project blog on a machine.
func (m *machine) create(name, image string) string {
	return fmt.Sprintf("nori app create blog/%s-%s --image %s --machine %[1]s", m.system, name, image)
}

func (m *machine) app(t *testing.T, name string) listedApp {
	t.Helper()
	return answerOf[listedApp](t, m, "app show blog/"+m.system+"-"+name)
}

// unmanaged returns the ID of the container that has the name of an app.
func (m *machine) unmanaged(t *testing.T) string {
	t.Helper()
	return strings.TrimSpace(m.must(t, "sudo -iu nori podman container inspect --format {{.Id}} "+m.system+"-web"))
}

// createApps creates the apps of a machine. Nori waits 2 minutes for one that ends at
// once, so the others are created meanwhile.
func (m *machine) createApps(t *testing.T) appsOf {
	t.Helper()
	m.startContainer(t, m.system+"-web")
	start := func(command string) startedOperation {
		return answerOf[startedOperation](t, m, strings.TrimPrefix(command, "nori ")+" --no-wait")
	}
	ended, failing := start(m.create("ended", endsAtOnce)), start(m.create("failing", endsAtOnce))
	m.must(t, m.create("db", webImage)+writtenVariables)
	m.must(t, m.create("stopped", webImage))
	m.must(t, fmt.Sprintf("%s --port 80 --depends-on %s-db --depends-on %[2]s-stopped", m.create("web", webImage), m.system))
	m.must(t, "nori app stop blog/"+m.system+"-stopped")
	m.fails(t, ended)
	m.fails(t, failing)
	m.fails(t, start("nori app start blog/"+m.system+"-failing"))
	return appsOf{
		web: m.app(t, "web"), db: m.app(t, "db"), stopped: m.app(t, "stopped"),
		failing: m.app(t, "failing"), ended: m.app(t, "ended"), unmanaged: m.unmanaged(t),
	}
}

// checkApps checks, without asking Nori, that the apps of the machine are as
// createApps left them. They can still be starting.
func (m *machine) checkApps(t *testing.T, apps appsOf) {
	t.Helper()
	for _, app := range []listedApp{apps.web, apps.db} {
		waitUntil(t, "the app "+app.ID+" runs on "+m.system, func() bool {
			return m.property(t, "nori-app-"+app.ID, "ActiveState") == "active"
		})
	}
	reachable := func() bool {
		r := m.run(t, "sudo -iu nori podman exec nori-app-"+apps.web.ID+" wget -q -T 2 -O - http://"+m.system+"-db")
		return strings.Contains(r.stdout, "Welcome to nginx")
	}
	waitUntil(t, "the apps of "+m.system+" reach each other by name", reachable)
	waitUntil(t, "the app of "+m.system+" answers at the port that it had when it was created", func() bool {
		r := m.run(t, fmt.Sprintf("curl --silent --max-time 2 http://127.0.0.1:%d", apps.web.Ports[0].Machine))
		return strings.Contains(r.stdout, "Welcome to nginx")
	})
	if got := m.must(t, "sudo -iu nori podman exec nori-app-"+apps.db.ID+" printenv IN_UNIT IN_SECRET"); got != receivedVariables {
		t.Errorf("the app received the variables %q, want %q", got, receivedVariables)
	}
	for what, app := range map[string]listedApp{"failed when it was created": apps.ended, "someone stopped": apps.stopped} {
		if state := m.property(t, "nori-app-"+app.ID, "ActiveState"); state != "inactive" {
			t.Errorf("the app that %s is %s, want inactive", what, state)
		}
	}
	attempts := func() string { return m.property(t, "nori-app-"+apps.failing.ID, "NRestarts") }
	before := attempts()
	waitUntil(t, "the app that keeps failing is started again on "+m.system, func() bool { return attempts() != before })
	waitUntil(t, "the apps of "+m.system+" still reach each other after another one ended", reachable)
	if state := m.property(t, "nori-shared-network", "ActiveState"); state != "active" {
		t.Errorf("the service that holds the network of the apps is %s", state)
	}
	if now := m.unmanaged(t); now != apps.unmanaged {
		t.Errorf("the container that Nori does not manage was %s, and is now %s", apps.unmanaged, now)
	}
}

// checkOrder checks that systemd started the apps after the ones that they depend on,
// without Nori, when the machine started.
func (m *machine) checkOrder(t *testing.T, apps appsOf) {
	t.Helper()
	moment := func(of listedApp, property string) int64 {
		at, err := strconv.ParseInt(m.property(t, "nori-app-"+of.ID, property), 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		return at
	}
	if ready, began := moment(apps.db, "ActiveEnterTimestampMonotonic"), moment(apps.web, "InactiveExitTimestampMonotonic"); began < ready {
		t.Errorf("the app web of %s began at %d µs, before the app db ran at %d µs", m.system, began, ready)
	}
}

// checkIsolation checks that an app of another project does not reach one of these,
// which answers on its own machine.
func (m *machine) checkIsolation(t *testing.T, apps appsOf) {
	t.Helper()
	m.must(t, strings.Replace(m.create("web", webImage), "blog/", "shop/", 1))
	outsider := answerOf[listedApp](t, m, "app show shop/"+m.system+"-web")
	// The network of a third project comes and goes with its only app.
	m.must(t, strings.Replace(m.create("web", webImage), "blog/", "docs/", 1)+" && nori app stop docs/"+m.system+"-web")
	address := strings.TrimSpace(m.must(t, "sudo -iu nori podman container inspect"+
		" --format '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' nori-app-"+apps.db.ID))
	fetch := func(from listedApp, host string) result {
		return m.run(t, "sudo -iu nori podman exec nori-app-"+from.ID+" wget -q -T 2 -O - http://"+host)
	}
	if r := fetch(apps.web, address); r.exitCode != 0 {
		t.Errorf("an app does not reach another one of its project at %s: %s", address, r.stderr)
	}
	hosts := []string{m.system + "-db", address}
	gateway := strings.TrimSpace(m.must(t, "sudo -iu nori podman container inspect"+
		" --format '{{range .NetworkSettings.Networks}}{{.Gateway}}{{end}}' nori-app-"+outsider.ID))
	// The port of an app is open on the machine, which each version of Podman lets its
	// containers reach in its own way.
	for _, host := range []string{"127.0.0.1", "host.containers.internal", gateway, m.private} {
		hosts = append(hosts, fmt.Sprintf("%s:%d", host, apps.web.Ports[0].Machine))
	}
	for _, host := range hosts {
		if r := fetch(outsider, host); r.exitCode == 0 {
			t.Errorf("an app reaches one of another project at %s", host)
		}
	}
}

// changeApps starts the app that was stopped, stops the one that keeps failing, and
// removes all of them.
func (m *machine) changeApps(t *testing.T, apps appsOf) {
	t.Helper()
	change := func(action, name string) { m.must(t, "nori app "+action+" blog/"+m.system+"-"+name) }
	change("start", "stopped")
	change("stop", "failing")
	for name, want := range map[string]string{"stopped": "running", "failing": "stopped"} {
		if state := m.app(t, name).State; state != want {
			t.Errorf("the app %s is %s, want %s", name, state, want)
		}
	}
	for _, name := range []string{"web", "db", "stopped", "failing", "ended"} {
		change("remove --yes", name)
	}
	const ofBlog = `sudo -iu nori sh -c 'cd .config/containers/systemd && grep --files-with-matches "Nori app blog/" *.container
podman ps --all --format "{{.Names}}"; podman network ls --format "{{.Name}}"'`
	left := m.run(t, ofBlog).stdout
	for _, app := range []listedApp{apps.web, apps.db, apps.stopped, apps.failing, apps.ended} {
		if strings.Contains(left, app.ID) {
			t.Errorf("the machine still has something of the app %s:\n%s", app.ID, left)
		}
	}
	if networks := strings.Count(left, "nori-project-"); networks != 2 {
		t.Errorf("the machine has %d networks of projects, want only the ones of shop and docs:\n%s", networks, left)
	}
	if now := m.unmanaged(t); now != apps.unmanaged {
		t.Errorf("the container that Nori does not manage was %s, and is now %s", apps.unmanaged, now)
	}
}

func TestAppsComeBack(t *testing.T) {
	home := machines[0]
	// Every system starts the apps with a systemd and a Podman of its own.
	step := func(t *testing.T, name string, do func(*testing.T, *machine)) {
		t.Helper()
		if !t.Run(name, func(t *testing.T) { onEach(t, do) }) {
			t.FailNow()
		}
	}
	step(t, "prepare", func(t *testing.T, m *machine) {
		m.prepare(t)
		m.createImage(t)
		// People who also have Docker are told to do this, and it must not open the projects.
		m.must(t, `sudo mkdir -p /etc/containers/containers.conf.d &&
printf '[network]\nfirewall_driver = "iptables"\n' | sudo tee /etc/containers/containers.conf.d/99-fix-firewall.conf`)
	})
	i := install(t, home, machines...)
	apps := map[*machine]*appsOf{}
	for _, m := range machines {
		i.join(t, m)
		apps[m] = &appsOf{}
	}
	home.must(t, "nori project create blog && nori project create shop && nori project create docs")
	step(t, "create", func(t *testing.T, m *machine) {
		*apps[m] = m.createApps(t)
		m.checkApps(t, *apps[m])
		if image := apps[m].web.Image; !strings.HasPrefix(image, "docker.io/library/nginx@sha256:") {
			t.Errorf("the app has the image %q, want an exact version of nginx", image)
		}
	})
	step(t, "apart from other projects", func(t *testing.T, m *machine) { m.checkIsolation(t, *apps[m]) })
	step(t, "with a log", func(t *testing.T, m *machine) { apps[m].log = m.logOfWeb(t) })

	step(t, "after a restart", func(t *testing.T, m *machine) {
		m.restart(t)
		m.checkApps(t, *apps[m])
		m.checkOrder(t, *apps[m])
	})
	for _, m := range machines {
		i.waitForMachine(t, m, true)
	}
	step(t, "and their logs go on", func(t *testing.T, m *machine) { m.checkLogOfWeb(t, apps[m].log) })

	step(t, "after a restart with the server and the agents stopped", func(t *testing.T, m *machine) {
		m.must(t, userSystemctl+"disable --now nori-agent")
		if m == home {
			m.must(t, userSystemctl+"disable --now nori-server")
		}
		m.restart(t)
		m.checkApps(t, *apps[m])
		m.checkOrder(t, *apps[m])
		if state := m.property(t, "nori-agent", "ActiveState"); state != "inactive" {
			t.Errorf("the agent is %s, want it to be stopped", state)
		}
	})
	// The address of the machine appears late, and systemd would try again by itself.
	home.must(t, "sudo systemctl start private-network && "+userSystemctl+"enable --now nori-server")
	step(t, "and the server sees them again", func(t *testing.T, m *machine) {
		m.must(t, userSystemctl+"enable --now nori-agent")
		i.waitForMachine(t, m, true)
		for name, want := range map[string]string{
			"web": "running", "db": "running", "stopped": "stopped", "failing": "restarting", "ended": "failed",
		} {
			if state := m.app(t, name).State; state != want {
				t.Errorf("the app %s is %s, want %s", name, state, want)
			}
		}
	})
	step(t, "and they are started, stopped and removed", func(t *testing.T, m *machine) { m.changeApps(t, *apps[m]) })
}

func TestAppIsCreatedAcrossAConnectionThatFails(t *testing.T) {
	home, other := pair[0], pair[1]
	step(t, "prepare", func(t *testing.T, m *machine) { m.prepare(t) })
	i := install(t, home, pair...)
	i.join(t, other)
	home.must(t, "nori project create blog")
	t.Run("the agent goes on while the network fails", func(t *testing.T) {
		started := answerOf[listedOperation](t, home, strings.TrimPrefix(other.create("web", webImage), "nori ")+" --no-wait")
		waitUntil(t, "the agent begins", func() bool {
			return len(answerOf[listedOperation](t, home, "operation show "+started.ID).Steps) > 0
		})
		other.must(t, "sudo ip route add blackhole "+home.private)
		i.waitForMachine(t, other, false)
		if now := answerOf[listedOperation](t, home, "operation show "+started.ID); now.Result != "unknown" {
			t.Errorf("without the machine, the operation has %s (%s), want unknown", now.Result, now.Reason)
		}
		watched := home.run(t, "nori operation watch "+started.ID)
		t.Logf("following it printed:\n%s", watched.stderr)
		if watched.exitCode != notKnown {
			t.Errorf("following it exited with %d, want %d", watched.exitCode, notKnown)
		}
		refused := home.run(t, other.create("late", webImage))
		if refused.exitCode != offline {
			t.Errorf("creating an app on a machine that is offline exited with %d, want %d: %s", refused.exitCode, offline, refused.stderr)
		}
		other.must(t, "sudo ip route delete blackhole "+home.private)
		began := time.Now()
		i.waitForMachine(t, other, true)
		if said := home.must(t, "nori operation watch "+started.ID); !strings.Contains(said, "Created the app") {
			t.Errorf("following the operation printed %q", said)
		}
		t.Logf("the server had the result %v after the network came back", time.Since(began).Round(time.Second))
		if state := other.app(t, "web").State; state != "running" {
			t.Errorf("the app is %s, want running", state)
		}
		if late := home.run(t, "nori app show blog/"+other.system+"-late"); late.exitCode == 0 {
			t.Errorf("the app that was refused exists: %s", late.stdout)
		}
	})
}
