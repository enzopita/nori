package test

import (
	"fmt"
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
	if !plan.Importable {
		t.Fatalf("the stops are %+v, want none", plan.Stops)
	}
	if len(plan.Apps) != 1 || len(plan.Apps[0].Ports) != 1 {
		t.Fatalf("the plan has the apps %+v, want one with one port", plan.Apps)
	}
	return plan.Apps[0].Ports[0].Machine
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
			got := plannedPort(t, plan)
			if got <= port {
				t.Errorf("the plan has the port %d, want one after %d", got, port)
			}
			want := fmt.Sprintf("it is %d and not %d, because something on the machine has it already. To choose another one, change it in ports of the Compose file", got, port)
			if text := textAbout(plan.Choices, "site", "ports"); text != want {
				t.Errorf("the plan says about the port: %q, want %q", text, want)
			}
			// What the plan shows can be created.
			admin.createdApp("blog/site", "--port", fmt.Sprintf("%d:80", got))
		})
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
