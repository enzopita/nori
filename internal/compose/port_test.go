package compose_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/enzopita/nori/internal/compose"
)

// convertWithPorts returns the plan of a Compose file for a machine where these ports
// are not free.
func convertWithPorts(source compose.Source, taken ...int) compose.Plan {
	source.Folder = "blog"
	return compose.Convert(source, compose.Choices{}, compose.Machine{FreePort: func(port int) bool { return !slices.Contains(taken, port) }})
}

// portsOf returns the ports of an app of a plan, each one with the machine's first.
func portsOf(t *testing.T, plan compose.Plan, name string) string {
	t.Helper()
	var ports []string
	for _, port := range appOf(t, plan, name).Document.Ports {
		ports = append(ports, fmt.Sprintf("%d:%d", port.Machine.Value, port.Container.Value))
	}
	return strings.Join(ports, " ")
}

func TestPorts(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		ports, env string
		taken      []int
		want       string // the port of the machine and of the container of each
		choice     string
	}{
		"a free port stays":              {ports: "'8080:80'", want: "8080:80"},
		"the ones of the web, if free":   {ports: "'80:80', '443:443'", want: "80:80 443:443"},
		"with its protocol":              {ports: "'8080:80/tcp'", want: "8080:80"},
		"a range":                        {ports: "'3000-3001:4000-4001'", want: "3000:4000 3001:4001"},
		"the long way":                   {ports: "{target: 80, published: '8080', host_ip: 127.0.0.1}", want: "8080:80"},
		"another one, if it is not free": {ports: "'5432:5432'", taken: []int{5432, 5433}, want: "5434:5432", choice: "it is 5434 and not 5432, because something on the machine has it already"},
		"one that nori cannot open":      {ports: "'22:22'", want: "8022:22", choice: "it is 8022 and not 22, because the user nori cannot open a port below 80"},
		"8080, if 80 is not free":        {ports: "'80:80'", taken: []int{80}, want: "8080:80", choice: "it is 8080 and not 80, because something on the machine has it already"},
		"one that Nori chooses":          {ports: "'80'", want: "8000:80", choice: "the file does not say which port of the machine to use, so it is 8000"},
		"the same one twice":             {ports: "'8080:80', '8080:81'", want: "8080:80 8081:81", choice: "it is 8081 and not 8080, because web has it already"},
		"asked for by the next service":  {ports: "'8000:80', '81'", want: "8000:80 8001:81", choice: "it is 8001"},
		"one of a range":                 {ports: "'3000-3005:80'", taken: []int{3000}, want: "3001:80"},
		"of the .env, if it is not free": {ports: "'${PORT}:80'", env: "PORT=5432", taken: []int{5432}, want: "8000:80", choice: "it is 8000, because the machine cannot open the port that PORT gives, or something has it already"},
		"a range without a free port":    {ports: "'3000-3001:80'", taken: []int{3000, 3001}, want: "3002:80", choice: "it is 3002 and not 3000-3001, because something on the machine has it already"},
		"a port that the .env has taken": {ports: "'${PORT}:80', '5432:81'", env: "PORT=5432", want: "5432:80 5433:81", choice: "it is 5433 and not 5432, because something has it already"},
		"a port of the machine, beside one of the .env": {
			ports: "'${PORT}:80', '5432:81'", env: "PORT=6000", taken: []int{5432}, want: "6000:80 5433:81", choice: "it is 5433 and not 5432, because something has it already",
		},
		"what the file wants has priority": {ports: "'80', '8000:81'", want: "8001:80 8000:81", choice: "it is 8001"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			plan := convertWithPorts(compose.Source{File: "services: {web: {image: nginx, ports: [" + test.ports + "]}}", Found: env(test.env)}, test.taken...)
			if got := portsOf(t, plan, "web"); got != test.want {
				t.Errorf("the ports are %s, want %s", got, test.want)
			}
			if want := (finding{"web", "ports", test.choice, ""}); test.choice != "" && !want.isIn(plan.Choices) {
				t.Errorf("the choices are %+v, want %q", plan.Choices, test.choice)
			}
			if choices := aboutKey(plan.Choices, "ports"); test.choice == "" && len(choices) != 0 {
				t.Errorf("the choices about ports are %+v, want none", choices)
			}
		})
	}
}

// Nori looks for a port after the one of the file, and there can be none after it.
func TestPortBeforeTheOneOfTheFile(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		ports string
		taken func(port int) bool
		want  string
	}{
		"after the last one":       {"'65535:80'", func(port int) bool { return port == 65535 }, "8000:80"},
		"after the last ones":      {"'65534:80', '65535:81'", func(port int) bool { return port >= 65534 }, "8000:80 8001:81"},
		"before the first of Nori": {"'80'", func(port int) bool { return port >= 8000 }, "80:80"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			file := source(withKey("ports: ["+test.ports+"]"), nil)
			file.Folder = "blog"
			plan := compose.Convert(file, compose.Choices{}, compose.Machine{FreePort: func(port int) bool { return !test.taken(port) }})
			if len(plan.Stops) != 0 {
				t.Errorf("the import is stopped by %+v, want nothing", plan.Stops)
			}
			if got := portsOf(t, plan, "web"); got != test.want {
				t.Errorf("the ports are %s, want %s", got, test.want)
			}
		})
	}
}

func TestAPortOfTheEnvIsHidden(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct{ port, wantApp, wantMachine string }{
		"of the machine":            {"'${PORT}:80'", "[]", "[PORT]"},
		"of the app":                {"'80:${PORT}'", "[PORT]", "[]"},
		"of the app alone":          {"'${PORT}'", "[PORT]", "[]"},
		"of an address too":         {"'127.0.0.1:${PORT}:${PORT}/tcp'", "[PORT]", "[PORT]"},
		"of the machine, long way":  {"{target: 80, published: '${PORT}'}", "[]", "[PORT]"},
		"of the app, in a long way": {"{target: '${PORT}', published: '80'}", "[PORT]", "[]"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			source := compose.Source{File: "services: {web: {image: nginx, ports: [" + test.port + "]}}", Found: env("PORT=5432")}
			port := appOf(t, planOf(t, source, compose.Choices{}), "web").Document.Ports[0]
			if got := fmt.Sprint(port.Container.Given); got != test.wantApp {
				t.Errorf("the port of the app is given by %s, want %s", got, test.wantApp)
			}
			// Nori chose the one of the machine if the file does not say it.
			if got := fmt.Sprint(port.Machine.Given); got != test.wantMachine {
				t.Errorf("the port of the machine is given by %s, want %s", got, test.wantMachine)
			}
		})
	}
}

func TestAPortOverUDPStopsTheImport(t *testing.T) {
	t.Parallel()
	const overUDP = "an app opens its ports only over TCP"
	for name, test := range map[string]struct{ ports, want string }{
		"alone":                   {"'53:53/udp'", ""},
		"the long way":            {"{target: 53, published: '53', protocol: udp}", ""},
		"in capital letters":      {"'53:53/UDP'", ""},
		"without one of the host": {"'53/udp'", ""},
		"beside the same over TCP": {
			"'5353:53/tcp', '5353:53/udp'", "5353:53",
		},
		"beside the same over TCP, the long way": {
			"{target: 53, published: '5353', protocol: udp}, {target: 53, published: '5353', protocol: tcp}", "5353:53",
		},
		"a range": {"'10000-10100:10000-10100/udp'", ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			file := source("services: {dns: {image: dns, ports: ["+test.ports+"]}, web: {image: nginx, ports: ['8080:80']}}", nil)
			plan := convert(t, file, compose.Choices{})
			if len(plan.Stops) != 1 {
				t.Fatalf("%d things stop the import, want 1: %.500v", len(plan.Stops), plan.Stops)
			}
			stop := plan.Stops[0]
			if stop.Service != "dns" {
				t.Errorf("the import is stopped by the service %q, want dns", stop.Service)
			}
			if stop.Key != "ports" {
				t.Errorf("the import is stopped by the key %q, want ports", stop.Key)
			}
			if stop.Text != overUDP {
				t.Errorf("the import is stopped because of %q, want %q", stop.Text, overUDP)
			}
			if got := portsOf(t, plan, "dns"); got != test.want {
				t.Errorf("the ports of dns are %q, want only the ones over TCP, %q", got, test.want)
			}
			if got, want := portsOf(t, plan, "web"), "8080:80"; got != want {
				t.Errorf("the ports of web are %q, want %q", got, want)
			}
			without := planOf(t, file, compose.Choices{Without: []string{"dns"}})
			if got, want := portsOf(t, without, "web"), "8080:80"; got != want {
				t.Errorf("without dns, the ports of web are %q, want %q", got, want)
			}
		})
	}
}

// One edit corrects a range, which has one protocol, and another entry needs its own.
func TestEachEntryOverUDPIsOneStop(t *testing.T) {
	t.Parallel()
	const overUDP = "an app opens its ports only over TCP"
	plan := convert(t, source(withKey("ports: ['10000-10100:10000-10100/udp', '8080:80', '53:53/udp']"), nil), compose.Choices{})
	checkFindings(t, "stops", plan.Stops, "ports", overUDP, overUDP)
	if got, want := portsOf(t, plan, "web"), "8080:80"; got != want {
		t.Errorf("the ports are %q, want the one over TCP, %q", got, want)
	}
}

func TestPortsThatNoAppCanHaveStopTheImport(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct{ ports, want string }{
		"the same one of the app":   {"'8080:80', '8081:80'", "twice"},
		"more than an app can have": {"'8000-8100:8000-8100'", "at most 100 ports"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			plan := convert(t, source("services: {web: {image: nginx, ports: ["+test.ports+"]}}", nil), compose.Choices{})
			if want := (finding{"web", "ports", test.want, ""}); !want.isIn(plan.Stops) {
				t.Errorf("the import is stopped by %+v, want %+v", plan.Stops, want)
			}
		})
	}
}
