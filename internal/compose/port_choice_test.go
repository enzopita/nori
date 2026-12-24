package compose_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/enzopita/nori/internal/compose"
)

// convertChoosing returns the plan of a Compose file for a machine where these ports are
// not free, with the ports that a person chose.
func convertChoosing(source compose.Source, chosen []compose.PortChoice, taken ...int) compose.Plan {
	source.Folder = "blog"
	isFree := func(port int) bool { return !slices.Contains(taken, port) }
	return compose.Convert(source, compose.Choices{Ports: chosen}, compose.Machine{FreePort: isFree})
}

func TestAPersonChoosesThePortOfTheMachine(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		ports, env string
		taken      []int
		chosen     []compose.PortChoice
		want       string
	}{
		"over a free one of the file":    {ports: "'8080:80'", chosen: []compose.PortChoice{{Service: "web", Machine: 9000, Container: 80}}, want: "9000:80"},
		"over one that is not free":      {ports: "'5432:5432'", taken: []int{5432}, chosen: []compose.PortChoice{{Service: "web", Machine: 9000, Container: 5432}}, want: "9000:5432"},
		"where the file has none":        {ports: "'80'", chosen: []compose.PortChoice{{Service: "web", Machine: 9000, Container: 80}}, want: "9000:80"},
		"over one that the .env gives":   {ports: "'${PORT}:80'", env: "PORT=5432", chosen: []compose.PortChoice{{Service: "web", Machine: 9000, Container: 80}}, want: "9000:80"},
		"for one that the .env gives":    {ports: "'8080:${PORT}'", env: "PORT=5432", chosen: []compose.PortChoice{{Service: "web", Machine: 9000, Container: 5432}}, want: "9000:5432"},
		"for one of a range":             {ports: "'3000-3002:4000-4002'", chosen: []compose.PortChoice{{Service: "web", Machine: 9000, Container: 4001}}, want: "3000:4000 9000:4001 3002:4002"},
		"over a range to choose from":    {ports: "'3000-3005:80'", chosen: []compose.PortChoice{{Service: "web", Machine: 9000, Container: 80}}, want: "9000:80"},
		"for the long way":               {ports: "{target: 80, published: '8080'}", chosen: []compose.PortChoice{{Service: "web", Machine: 9000, Container: 80}}, want: "9000:80"},
		"the same as the file":           {ports: "'8080:80'", chosen: []compose.PortChoice{{Service: "web", Machine: 8080, Container: 80}}, want: "8080:80"},
		"the first and the last of both": {ports: "'8080:1', '8081:65535'", chosen: []compose.PortChoice{{Service: "web", Machine: 80, Container: 1}, {Service: "web", Machine: 65535, Container: 65535}}, want: "80:1 65535:65535"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			plan := convertChoosing(compose.Source{File: withKey("ports: [" + test.ports + "]"), Found: env(test.env)}, test.chosen, test.taken...)
			if len(plan.Stops) != 0 {
				t.Fatalf("the import is stopped by %+v, want nothing", plan.Stops)
			}
			if got := portsOf(t, plan, "web"); got != test.want {
				t.Errorf("the ports are %s, want %s", got, test.want)
			}
			var want []string
			for _, chosen := range test.chosen {
				want = append(want, fmt.Sprintf("the machine port is %d because --port says so", chosen.Machine))
			}
			checkFindings(t, "choices", plan.Choices, "ports", want...)
			for _, port := range appOf(t, plan, "web").Document.Ports {
				if len(port.Machine.Given) != 0 {
					t.Errorf("the plan hides the port %d of the machine, which a person chose or the file has", port.Machine.Value)
				}
			}
		})
	}
}

// What a person chooses comes first, then what the file asks for, and then what Nori
// chooses.
func TestAPortOfAPersonTakesThePlaceOfOthers(t *testing.T) {
	t.Parallel()
	const file = `
services:
  api: {image: api, ports: ["8000:80"]}
  cache: {image: cache, ports: [6379]}
  web: {image: nginx, ports: ["80"]}
  worker: {image: worker, ports: ["8080:80"]}
`
	plan := convertChoosing(source(file, nil), []compose.PortChoice{{Service: "web", Machine: 8000, Container: 80}, {Service: "cache", Machine: 8001, Container: 6379}})
	for name, want := range map[string]string{"web": "8000:80", "cache": "8001:6379", "api": "8002:80", "worker": "8080:80"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := portsOf(t, plan, name); got != want {
				t.Errorf("its ports are %s, want %s", got, want)
			}
		})
	}
	want := finding{"api", "ports", "it is 8002 and not 8000, because web has it already", "--port api=<machine-port>:80"}
	if !want.isIn(plan.Choices) {
		t.Errorf("the choices are %+v, want %+v", plan.Choices, want)
	}
	if len(plan.Stops) != 0 {
		t.Errorf("the import is stopped by %+v, want nothing", plan.Stops)
	}
}

func TestAPortThatAPersonCannotChooseStopsTheImport(t *testing.T) {
	t.Parallel()
	const (
		noMatch  = "--port must match one TCP port of a service in the plan"
		repeated = "--port sets this container port more than once"
		same     = "--port gives the same machine port to two mappings"
		inUse    = "the machine port chosen with --port is already in use"
		file     = `
services:
  api: {image: api, ports: ["8081:80"]}
  dns: {image: dns, ports: ["53:53/udp"]}
  web: {image: nginx, ports: ["8080:80", "8443:443"]}
`
	)
	for name, test := range map[string]struct {
		file   string // or the one above
		chosen []compose.PortChoice
		taken  []int
		want   []finding
		shown  string // the ports of web
	}{
		"of a service that the file does not have": {
			chosen: []compose.PortChoice{{Service: "wed", Machine: 9000, Container: 80}},
			want:   []finding{{"", "ports", noMatch, ""}}, shown: "8080:80 8443:443",
		},
		"of a service that is left out": {
			chosen: []compose.PortChoice{{Service: "dns", Machine: 9000, Container: 53}},
			want:   []finding{{"dns", "ports", noMatch, ""}}, shown: "8080:80 8443:443",
		},
		"that the service does not open": {
			chosen: []compose.PortChoice{{Service: "web", Machine: 9000, Container: 81}},
			want:   []finding{{"web", "ports", noMatch, ""}}, shown: "8080:80 8443:443",
		},
		"that the service opens twice": {
			file:   "services: {web: {image: nginx, ports: ['8080:80', '8081:80']}}",
			chosen: []compose.PortChoice{{Service: "web", Machine: 9000, Container: 80}},
			want:   []finding{{"web", "ports", noMatch, ""}, {"web", "ports", "the app has this port twice", ""}}, shown: "0:80 0:80",
		},
		"twice for one port of the app": {
			chosen: []compose.PortChoice{{Service: "web", Machine: 9000, Container: 80}, {Service: "web", Machine: 9001, Container: 80}},
			want:   []finding{{"web", "ports", repeated, ""}}, shown: "0:80 8443:443",
		},
		"twice, and the same": {
			chosen: []compose.PortChoice{{Service: "web", Machine: 9000, Container: 80}, {Service: "web", Machine: 9000, Container: 80}},
			want:   []finding{{"web", "ports", repeated, ""}}, shown: "0:80 8443:443",
		},
		"that another app gets too": {
			chosen: []compose.PortChoice{{Service: "api", Machine: 9000, Container: 80}, {Service: "web", Machine: 9000, Container: 80}},
			want:   []finding{{"web", "ports", same, ""}}, shown: "0:80 8443:443",
		},
		"that another port of the app gets too": {
			chosen: []compose.PortChoice{{Service: "web", Machine: 9000, Container: 80}, {Service: "web", Machine: 9000, Container: 443}},
			want:   []finding{{"web", "ports", same, ""}}, shown: "9000:80 0:443",
		},
		"that something on the machine has": {
			chosen: []compose.PortChoice{{Service: "web", Machine: 9000, Container: 80}}, taken: []int{9000},
			want: []finding{{"web", "ports", inUse, ""}}, shown: "9000:80 8443:443",
		},
		"several of these, at once": {
			chosen: []compose.PortChoice{{Service: "api", Machine: 9000, Container: 80}, {Service: "wed", Machine: 9001, Container: 80}, {Service: "web", Machine: 9000, Container: 443}},
			taken:  []int{9000},
			want:   []finding{{"api", "ports", inUse, ""}, {"", "ports", noMatch, ""}, {"web", "ports", same, ""}}, shown: "8080:80 0:443",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			choices := compose.Choices{Ports: test.chosen, Without: []string{"dns"}}
			given := source(file, nil)
			if test.file != "" {
				given, choices.Without = source(test.file, nil), nil
			}
			given.Folder = "blog"
			plan := compose.Convert(given, choices, compose.Machine{FreePort: func(port int) bool { return !slices.Contains(test.taken, port) }})
			for _, want := range test.want {
				if !want.isIn(plan.Stops) {
					t.Errorf("the import is stopped by %+v, want %+v", plan.Stops, want)
				}
			}
			if len(plan.Stops) != len(test.want) {
				t.Errorf("%d things stop the import, want %d: %+v", len(plan.Stops), len(test.want), plan.Stops)
			}
			// Nori never gives another number instead of the one that a person chose.
			if got := portsOf(t, plan, "web"); got != test.shown {
				t.Errorf("the ports of web are %s, want %s", got, test.shown)
			}
		})
	}
}

func TestAPortOverUDPIsNotTheOneThatAPersonChooses(t *testing.T) {
	t.Parallel()
	chosen := []compose.PortChoice{{Service: "web", Machine: 5353, Container: 53}}
	both := convertChoosing(source(withKey("ports: ['53:53/udp', '53:53/tcp']"), nil), chosen)
	if got, want := portsOf(t, both, "web"), "5353:53"; got != want {
		t.Errorf("the ports are %s, want %s", got, want)
	}
	if len(both.Stops) != 1 {
		t.Errorf("the import is stopped by %+v, want only the port over UDP", both.Stops)
	}
	onlyUDP := convertChoosing(source(withKey("ports: ['53:53/udp']"), nil), chosen)
	if want := (finding{"web", "ports", "--port must match one TCP port of a service in the plan", ""}); !want.isIn(onlyUDP.Stops) {
		t.Errorf("the import is stopped by %+v, want %+v", onlyUDP.Stops, want)
	}
}

// In a terminal, nori asks for a value only if nothing stops the import.
func TestAPortWithoutAValueIsAskedForBeforeAPersonChoosesAnother(t *testing.T) {
	t.Parallel()
	plan := convertChoosing(source(withKey("ports: ['${PORT}:80']"), nil), []compose.PortChoice{{Service: "web", Machine: 9000, Container: 80}})
	if len(plan.Missing) != 1 {
		t.Fatalf("the plan asks for %+v, want one value", plan.Missing)
	}
	if got, want := plan.Missing[0].Name, "PORT"; got != want {
		t.Errorf("the plan asks for %s, want %s", got, want)
	}
	if len(plan.Stops) != 0 {
		t.Errorf("the import is stopped by %+v, want nothing before there is a value", plan.Stops)
	}
}

func TestThePlanNamesTheOptionThatChoosesAPort(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		ports, env   string
		text, option string
	}{
		"without one in the file": {"'80'", "", "the file does not say which port of the machine to use, so it is 8000", "--port web=<machine-port>:80"},
		"one that is not free":    {"'5432:5432'", "", "it is 5433 and not 5432, because something on the machine has it already", "--port web=<machine-port>:5432"},
		"one that nori cannot open": {
			"'22:22'", "", "it is 8022 and not 22, because the user nori cannot open a port below 80", "--port web=<machine-port>:22",
		},
		"one of the .env": {
			"'${PORT}:80'", "PORT=5432", "it is 8000, because the machine cannot open the port that PORT gives, or something has it already", "--port web=<machine-port>:80",
		},
		"for a port of the app that the .env gives": {
			"'22:${PORT}'", "PORT=5432", "it is 8022 and not 22, because the user nori cannot open a port below 80", "--port web=<machine-port>:<container-port>",
		},
		"for both of the .env": {
			"'${PORT}:${PORT}'", "PORT=5432", "it is 8000, because the machine cannot open the port that PORT gives, or something has it already", "--port web=<machine-port>:<container-port>",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			plan := convertChoosing(compose.Source{File: withKey("ports: [" + test.ports + "]"), Found: env(test.env)}, nil, 5432)
			checkFindings(t, "choices", plan.Choices, "ports", test.text)
			for _, choice := range aboutKey(plan.Choices, "ports") {
				if want := []string{test.option}; !slices.Equal(choice.Options, want) {
					t.Errorf("the plan names %q, want %q", choice.Options, want)
				}
				if test.env != "" && strings.Contains(fmt.Sprint(choice), "5432") {
					t.Errorf("the plan shows the port of the .env: %+v", choice)
				}
			}
		})
	}
}
