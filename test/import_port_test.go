package test

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/enzopita/nori/test/hostile"
)

// withPorts returns a Compose file with one service, which opens these ports.
func withPorts(ports string) string {
	return "services: {site: {image: nginx, ports: [" + ports + "]}}"
}

// plannedPort returns the port of the machine in a plan of withPorts with one port.
func plannedPort(t *testing.T, plan importPlan) int {
	t.Helper()
	if len(plan.Apps) != 1 {
		t.Fatalf("the plan has the apps %+v, want one, and the stops %+v", plan.Apps, plan.Stops)
	}
	if len(plan.Apps[0].Document.Ports) != 1 {
		t.Fatalf("the app has the ports %+v, want one", plan.Apps[0].Document.Ports)
	}
	return plan.Apps[0].Document.Ports[0].Machine
}

func TestPlanShowsAnotherPortIfTheMachineUsesTheOneOfTheFile(t *testing.T) {
	t.Parallel()
	for name, use := range map[string]func(admin *computer, port int){
		"for another program": func(admin *computer, port int) { takePort(admin.t, "127.0.0.1", port) },
		"for an app that is stopped": func(admin *computer, port int) {
			admin.createdApp("blog/web", "--port", fmt.Sprintf("%d:80", port))
			admin.changed("stop", "blog/web")
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin, _ := startServerWithMachine(t)
			port := freePort(t)
			path := admin.writeCompose(withPorts(fmt.Sprintf(`"%d:80"`, port)), nil)
			if got := plannedPort(t, admin.planOf(path)); got != port {
				t.Errorf("while the port is free, the plan has %d, want %d", got, port)
			}

			use(admin, port)
			plan := admin.planOf(path)
			if !plan.Importable {
				t.Errorf("the stops are %+v, want none", plan.Stops)
			}
			got := plannedPort(t, plan)
			if got <= port {
				t.Errorf("the plan has the port %d, want one after %d", got, port)
			}
			want := fmt.Sprintf("it is %d and not %d, because something on the machine has it already", got, port)
			if text := textAbout(plan.Choices, "site", "ports"); text != want {
				t.Errorf("the plan says about the port: %q, want %q", text, want)
			}
			// What the plan shows can be created.
			admin.createdApp("blog/site", "--port", fmt.Sprintf("%d:80", got))
		})
	}
}

func TestPlanStopsOnceAtEachEntryOverUDP(t *testing.T) {
	t.Parallel()
	_, admin, _ := startServerWithMachine(t)
	const (
		overUDP = "an app opens its ports only over TCP"
		file    = "services: {site: {image: nginx}, dns: {image: dns, ports: [%s]}}"
		ports   = `"10000-10100:10000-10100/udp", 80, "53:53/udp"`
	)
	path := admin.writeCompose(fmt.Sprintf(file, ports), nil)

	plan := admin.planOf(path)
	want := importFinding{Service: "dns", Option: "ports", Text: overUDP}
	if !reflect.DeepEqual(plan.Stops, []importFinding{want, want}) {
		t.Errorf("the stops are %+v, want %+v two times", plan.Stops, want)
	}
	if ports := plan.Apps[0].Document.Ports; len(ports) != 1 {
		t.Fatalf("dns has the ports %+v, want one", ports)
	} else if ports[0].Container != 80 {
		t.Errorf("dns has the port %+v, want 80, which is over TCP", ports[0])
	}
	r := admin.nori("", "import", path)
	if r.exitCode != exitFailure {
		t.Errorf("import exited with %d, want %d", r.exitCode, exitFailure)
	}
	if got := strings.Count(r.stdout, "  dns ports: "+overUDP+"\n"); got != 2 {
		t.Errorf("import printed the stop %d times, want 2:\n%s", got, r.stdout)
	}

	if without := admin.planOf(path, "--without", "dns"); !without.Importable {
		t.Errorf("without dns, the stops are %+v, want none", without.Stops)
	}
	admin.writeCompose(fmt.Sprintf(file, `80, "53:53/udp"`), nil)
	if plan := admin.planOf(path); len(plan.Stops) != 1 {
		t.Errorf("without the range, the stops are %+v, want the other entry", plan.Stops)
	}
}

func TestPlanPassesOverManyPortsThatAreNotFree(t *testing.T) {
	t.Parallel()
	const first, last = 8080, 8300
	var used []string
	for port := first; port <= last; port++ {
		used = append(used, fmt.Sprintf(`{"port":%d}`, port))
	}
	admin := hostileMachine(t, "", map[string]string{hostile.Ports: "[" + strings.Join(used, ",") + "]"})
	plan := admin.planOf(admin.writeCompose(withPorts(`"8080:80"`), nil))
	if !plan.Importable {
		t.Errorf("the stops are %+v, want none", plan.Stops)
	}
	if got, want := plannedPort(t, plan), last+1; got != want {
		t.Errorf("the plan has the port %d, want %d", got, want)
	}
}

func TestNoPlanIsMadeIfTheMachineDoesNotSayWhichPortsAreFree(t *testing.T) {
	t.Parallel()
	admin := hostileMachine(t, "", map[string]string{hostile.Ports: `<html>`})
	r := admin.nori("", "import", admin.writeCompose(withPorts(`"8080:80"`), nil), "--json")
	if r.exitCode != exitOffline {
		t.Errorf("import exited with %d, want %d", r.exitCode, exitOffline)
	}
	if want := "did not say which of its ports are free"; !strings.Contains(parseFailure(t, r.stderr).Error, want) {
		t.Errorf("printed %q, want it to say %q", r.stderr, want)
	}
	if r.stdout != "" {
		t.Errorf("import printed the plan %s", r.stdout)
	}
}
