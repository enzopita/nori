package test

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// get returns what an address answers over HTTP to this computer, on one connection.
func get(ctx context.Context, address string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+address, http.NoBody)
	if err != nil {
		return "", err
	}
	request.Close = true
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return "", err
	}
	defer response.Body.Close()
	content, err := io.ReadAll(response.Body)
	return string(content), err
}

// otherAddresses returns every address of this computer besides 127.0.0.1.
func otherAddresses(t *testing.T) []string {
	t.Helper()
	found, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatal(err)
	}
	addresses := []string{"127.0.0.2"}
	for _, address := range found {
		ip, ok := address.(*net.IPNet)
		if ok && ip.IP.String() != "127.0.0.1" && !ip.IP.IsLinkLocalUnicast() { // those need the name of an interface
			addresses = append(addresses, ip.IP.String())
		}
	}
	return addresses
}

func TestPodmanPortAnswersOnlyAtTheLoopbackAddress(t *testing.T) {
	t.Parallel()
	m := newPodmanMachine(t)
	_, admin, _ := m.joinWithProjects("blog")
	image := m.startRegistry().push("1", appImage{command: []string{"serve", "hello"}})
	created := admin.createdApp("blog/web", "--image", image, "--port", "8080")
	address, port := created.Ports[0].Address, strconv.Itoa(created.Ports[0].Machine)

	if got, err := get(t.Context(), address); err != nil {
		t.Fatalf("%s does not answer: %v", address, err)
	} else if got != "hello" {
		t.Errorf("%s answers %q, want hello", address, got)
	}
	for _, other := range otherAddresses(t) {
		if got, err := get(t.Context(), net.JoinHostPort(other, port)); err == nil {
			t.Errorf("%s answers %q at the port %s, want nothing", other, got, port)
		}
	}
	m.run("systemctl", "--user", "restart", appPrefix+created.ID)
	waitUntil(t, "the app answers at the same address after a restart", func() bool {
		got, err := get(t.Context(), address)
		return err == nil && got == "hello"
	})
}

func TestPodmanPortIsOutOfReachOfOtherProjects(t *testing.T) {
	t.Parallel()
	m := newPodmanMachine(t)
	_, admin, _ := m.joinWithProjects("blog", "shop")
	image := m.startRegistry().push("1", appImage{command: []string{"serve", "hello"}})
	web := admin.createdApp("blog/web", "--image", image, "--port", "8080")
	outsider := admin.createdApp("shop/web", "--image", image)

	hosts := append(otherAddresses(t), "127.0.0.1", "host.containers.internal",
		m.inspect(outsider, "{{range .NetworkSettings.Networks}}{{.Gateway}}{{end}}"),
		m.inspect(web, "{{range .NetworkSettings.Networks}}{{.Gateway}}{{end}}"))
	for _, host := range hosts {
		address := net.JoinHostPort(host, strconv.Itoa(web.Ports[0].Machine))
		if got, err := m.fetch(outsider, "http://"+address); err == nil {
			t.Errorf("an app of another project reaches %s, which answers %q", address, got)
		}
	}
}

func TestPodmanPortOfAContainerIsRefusedWhileItRuns(t *testing.T) {
	t.Parallel()
	m := newPodmanMachine(t)
	_, admin, _ := m.joinWithProjects("blog")
	image := m.startRegistry().push("1", appImage{command: []string{"serve", "hello"}})
	port := freePort(t)
	m.run("podman", "run", "--detach", "--name", m.name, "--publish", fmt.Sprintf("%d:80", port), m.createImage(), "sleep", "infinity")
	asked := []string{"blog/web", "--image", image, "--port", fmt.Sprintf("%d:8080", port)}

	r := admin.createApp(asked...)
	if r.exitCode != exitConflict {
		t.Errorf("app create exited with %d, want %d", r.exitCode, exitConflict)
	}
	if want := "the container " + m.name + " has it"; !strings.Contains(r.stderr, want) {
		t.Errorf("app create printed %q, want it to say %q", r.stderr, want)
	}
	if found := m.traces(m.projects[0]); found != "" {
		t.Errorf("the machine has this, want nothing:\n%s", found)
	}
	m.run("podman", "stop", "--time", "0", m.name)
	if r := admin.createApp(asked...); r.exitCode != 0 {
		t.Errorf("once the container is stopped, app create exited with %d: %s", r.exitCode, r.stderr)
	}
}

func TestPodmanPortStaysWithTheAppUntilItIsRemoved(t *testing.T) {
	t.Parallel()
	m := newPodmanMachine(t)
	_, admin, _ := m.joinWithProjects("blog")
	registry := m.startRegistry()
	created := admin.createdApp("blog/web", "--image", registry.push("1", appImage{command: []string{"serve", "hello"}}), "--port", "8080")
	port := created.Ports[0]

	admin.changed("stop", "blog/web")
	if got, err := get(t.Context(), port.Address); err == nil {
		t.Errorf("the app that is stopped answers %q at %s", got, port.Address)
	}
	for _, action := range []string{"start", "restart", "apply"} {
		admin.changed(action, "blog/web")
		if got, err := get(t.Context(), port.Address); err != nil {
			t.Fatalf("after app %s, %s does not answer: %v", action, port.Address, err)
		} else if got != "hello" {
			t.Errorf("after app %s, %s answers %q, want hello", action, port.Address, got)
		}
	}

	admin.changed("remove", "blog/web")
	// At once, because Podman has to have closed the port by now.
	admin.createdApp("blog/next", "--image", registry.push("2", appImage{command: []string{"serve", "next"}}), "--port", fmt.Sprintf("%d:8080", port.Machine))
	if got, err := get(t.Context(), port.Address); err != nil {
		t.Fatalf("the next app with the port does not answer at %s: %v", port.Address, err)
	} else if got != "next" {
		t.Errorf("the next app with the port answers %q at %s, want next", got, port.Address)
	}
}

func TestPodmanAppComesBackOnceItsPortIsFree(t *testing.T) {
	t.Parallel()
	m := newPodmanMachine(t)
	_, admin, _ := m.joinWithProjects("blog")
	image := m.startRegistry().push("1", appImage{command: []string{"serve", "hello"}})
	address := admin.createdApp("blog/web", "--image", image, "--port", "8080").Ports[0].Address
	admin.changed("stop", "blog/web")
	other, err := net.Listen("tcp", address)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()

	started := readJSON[appOperation](admin, "app", "start", "blog/web", "--no-wait")
	waitAtMost(t, time.Minute, "the app does not start", func() bool { return admin.appNow().Failures > 0 })
	other.Close()
	waitAtMost(t, operationPatience, "the operation ends", func() bool { return admin.operation(started.ID).EndedAt != "" })
	if o := admin.operation(started.ID); o.Result != "succeeded" {
		t.Errorf("the operation has %s (%s), want succeeded", o.Result, o.Reason)
	}
	if got, err := get(t.Context(), address); err != nil {
		t.Fatalf("%s does not answer: %v", address, err)
	} else if got != "hello" {
		t.Errorf("%s answers %q, want hello", address, got)
	}
}

func TestPodmanPortsChangeWithTheApp(t *testing.T) {
	t.Parallel()
	m := newPodmanMachine(t)
	_, admin, _ := m.joinWithProjects("blog")
	registry := m.startRegistry()
	first := admin.createdApp("blog/web", "--image", registry.push("1", appImage{command: []string{"serve", "hello"}}), "--port", "8080").Ports[0]
	second := openPort(freePort(t), 8080)
	check := func(after string, open appPort, closed ...appPort) {
		t.Helper()
		if now := admin.appNow().Ports; !slices.Equal(now, []appPort{open}) {
			t.Errorf("after %s, the app has the ports %+v, want %+v", after, now, open)
		}
		if got, err := get(t.Context(), open.Address); err != nil {
			t.Fatalf("after %s, %s does not answer: %v", after, open.Address, err)
		} else if got != "hello" {
			t.Errorf("after %s, %s answers %q, want hello", after, open.Address, got)
		}
		for _, port := range closed {
			if got, err := get(t.Context(), port.Address); err == nil {
				t.Errorf("after %s, %s answers %q, want nothing", after, port.Address, got)
			}
		}
	}

	admin.changed("change", "blog/web", "--variable", "A=1") // while its own container has the port
	check("a change of something else", first)
	admin.changed("change", "blog/web", "--port", fmt.Sprintf("%d:8080", second.Machine))
	check("moving the port", second, first)

	third := openPort(freePort(t), 8080)
	r := admin.change("change", "blog/web", "--image", registry.push("2", appImage{command: []string{"fail", "no such file"}}),
		"--port", fmt.Sprintf("%d:8080", third.Machine), "--ready-timeout", "15s", "--json")
	checkFailure(t, r, "undone")
	check("going back", second, first, third)

	admin.changed("change", "blog/web", "--port", "8080")
	check("leaving the choice to Nori again", first, second)
	admin.changed("change", "blog/web", "--remove-port", "8080")
	if got, err := get(t.Context(), first.Address); err == nil {
		t.Errorf("without ports, the app answers %q at %s", got, first.Address)
	}

	admin.changed("go-back", "blog/web", "3")
	check("going back to an older revision", second, first)
}
