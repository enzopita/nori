package main

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// webImage is a small web server from Docker Hub, written as a person writes it.
const webImage = "nginx:1.29-alpine"

// notDone is how nori exits when an operation did not work.
const notDone = 7

// listedApp is what "nori app show" says about an app.
type listedApp struct {
	ID    string `json:"id"`
	State string `json:"state"`
	Image string `json:"image"`
	Ports []struct {
		Machine int `json:"machine"`
	} `json:"ports"`
}

// appsOf is what a test creates on one machine.
type appsOf struct {
	web, db   listedApp // of one project
	ended     listedApp // ended at once, and failed
	unmanaged string    // ID of a container that has the name of an app, and is none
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

// createApps creates two apps that work and one that does not.
func (m *machine) createApps(t *testing.T) appsOf {
	t.Helper()
	m.startContainer(t, m.system+"-web")
	m.must(t, m.create("web", webImage)+" --port 80")
	m.must(t, m.create("db", webImage))
	if r := m.run(t, m.create("ended", "busybox:1.37")); r.exitCode != notDone {
		t.Errorf("creating an app that ends at once exited with %d, want %d: %s", r.exitCode, notDone, r.stderr)
	}
	return appsOf{web: m.app(t, "web"), db: m.app(t, "db"), ended: m.app(t, "ended"), unmanaged: m.unmanaged(t)}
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
	waitUntil(t, "the apps of "+m.system+" reach each other by name", func() bool {
		r := m.run(t, "sudo -iu nori podman exec nori-app-"+apps.web.ID+" wget -q -T 2 -O - http://"+m.system+"-db")
		return strings.Contains(r.stdout, "Welcome to nginx")
	})
	waitUntil(t, "the app of "+m.system+" answers at the port that it had when it was created", func() bool {
		r := m.run(t, fmt.Sprintf("curl --silent --max-time 2 http://127.0.0.1:%d", apps.web.Ports[0].Machine))
		return strings.Contains(r.stdout, "Welcome to nginx")
	})
	if state := m.property(t, "nori-app-"+apps.ended.ID, "ActiveState"); state != "inactive" {
		t.Errorf("the app that failed is %s, want inactive", state)
	}
	if now := m.unmanaged(t); now != apps.unmanaged {
		t.Errorf("the container that Nori does not manage was %s, and is now %s", apps.unmanaged, now)
	}
}

// checkIsolation checks that an app of another project does not reach one of these,
// which answers on its own machine.
func (m *machine) checkIsolation(t *testing.T, apps appsOf) {
	t.Helper()
	m.must(t, strings.Replace(m.create("web", webImage), "blog/", "shop/", 1))
	outsider := answerOf[listedApp](t, m, "app show shop/"+m.system+"-web")
	// The network of a third project comes and goes with an app that ends at once.
	if r := m.run(t, strings.Replace(m.create("ended", "busybox:1.37"), "blog/", "docs/", 1)); r.exitCode != notDone {
		t.Errorf("creating an app that ends at once exited with %d, want %d: %s", r.exitCode, notDone, r.stderr)
	}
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

	step(t, "after a restart", func(t *testing.T, m *machine) {
		m.restart(t)
		m.checkApps(t, *apps[m])
	})
	for _, m := range machines {
		i.waitForMachine(t, m, true)
	}

	step(t, "after a restart with the server and the agents stopped", func(t *testing.T, m *machine) {
		m.must(t, userSystemctl+"disable --now nori-agent")
		if m == home {
			m.must(t, userSystemctl+"disable --now nori-server")
		}
		m.restart(t)
		m.checkApps(t, *apps[m])
		if state := m.property(t, "nori-agent", "ActiveState"); state != "inactive" {
			t.Errorf("the agent is %s, want it to be stopped", state)
		}
	})
	// The address of the machine appears late, and systemd would try again by itself.
	home.must(t, "sudo systemctl start private-network && "+userSystemctl+"enable --now nori-server")
	step(t, "and the server sees them again", func(t *testing.T, m *machine) {
		m.must(t, userSystemctl+"enable --now nori-agent")
		i.waitForMachine(t, m, true)
		for name, want := range map[string]string{"web": "running", "db": "running", "ended": "failed"} {
			if state := m.app(t, name).State; state != want {
				t.Errorf("the app %s is %s, want %s", name, state, want)
			}
		}
	})
}

func TestAppIsCreatedAcrossAConnectionThatFails(t *testing.T) {
	home, other := pair[0], pair[1]
	step(t, "prepare", func(t *testing.T, m *machine) { m.prepare(t) })
	i := install(t, home, pair...)
	i.join(t, other)
	home.must(t, "nori project create blog")
	type operation struct {
		ID     string `json:"id"`
		Result string `json:"result"`
		Reason string `json:"reason"`
		Steps  []struct {
			Step string `json:"step"`
		} `json:"steps"`
	}

	t.Run("the agent goes on while the network fails", func(t *testing.T) {
		started := answerOf[operation](t, home, strings.TrimPrefix(other.create("web", webImage), "nori ")+" --no-wait")
		waitUntil(t, "the agent begins", func() bool {
			return len(answerOf[operation](t, home, "operation show "+started.ID).Steps) > 0
		})
		other.must(t, "sudo ip route add blackhole "+home.private)
		i.waitForMachine(t, other, false)
		if now := answerOf[operation](t, home, "operation show "+started.ID); now.Result != "running" {
			t.Errorf("without the machine, the operation has %s (%s), want running", now.Result, now.Reason)
		}
		refused := home.run(t, other.create("late", webImage))
		const offline = 9 // how nori exits when a machine is offline
		if refused.exitCode != offline {
			t.Errorf("creating an app on a machine that is offline exited with %d, want %d: %s", refused.exitCode, offline, refused.stderr)
		}
		other.must(t, "sudo ip route delete blackhole "+home.private)
		began := time.Now()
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
