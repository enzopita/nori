package compose_test

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/enzopita/nori/internal/compose"
)

// with returns the choices of a person who also gives an option, as nori import does.
func with(t *testing.T, choices compose.Choices, option string) compose.Choices {
	t.Helper()
	flag, value, _ := strings.Cut(option, " ")
	switch flag {
	case "--project":
		choices.Project = value
	case "--without":
		choices.Without = append(slices.Clone(choices.Without), value)
	case "--secret":
		choices.Secrets = append(slices.Clone(choices.Secrets), value)
	case "--not-secret":
		choices.NotSecrets = append(slices.Clone(choices.NotSecrets), value)
	case "--job":
		choices.Jobs = append(slices.Clone(choices.Jobs), value)
	case "--not-job":
		choices.NotJobs = append(slices.Clone(choices.NotJobs), value)
	case "--folder":
		folder, use, _ := strings.Cut(value, "=")
		choices.Folders = []compose.FolderChoice{{Path: folder, Use: compose.FolderUse(use)}}
	case "--port":
		service, ports, _ := strings.Cut(value, "=")
		chosen := compose.PortChoice{Service: service}
		if _, err := fmt.Sscanf(ports, "%d:%d", &chosen.Machine, &chosen.Container); err != nil {
			t.Fatalf("%s does not say two ports: %v", option, err)
		}
		choices.Ports = append(slices.Clone(choices.Ports), chosen)
	default:
		t.Fatalf("nori import has no option %s", option)
	}
	return choices
}

// isOfPerson reports whether a choice is in the plan of a file because of an option that a
// person gave: it is not there without that one.
func isOfPerson(t *testing.T, source compose.Source, given compose.Choices, choice compose.Finding) bool {
	t.Helper()
	var others []compose.Choices // each one without one of the options
	for i := range given.Secrets {
		other := given
		other.Secrets = slices.Concat(given.Secrets[:i], given.Secrets[i+1:])
		others = append(others, other)
	}
	for i := range given.Jobs {
		other := given
		other.Jobs = slices.Concat(given.Jobs[:i], given.Jobs[i+1:])
		others = append(others, other)
	}
	for i := range given.Ports {
		other := given
		other.Ports = slices.Concat(given.Ports[:i], given.Ports[i+1:])
		others = append(others, other)
	}
	return slices.ContainsFunc(others, func(other compose.Choices) bool {
		return !hasFinding(planOf(t, source, other).Choices, choice)
	})
}

func hasFinding(findings []compose.Finding, wanted compose.Finding) bool {
	return slices.ContainsFunc(findings, func(found compose.Finding) bool { return reflect.DeepEqual(found, wanted) })
}

// A person runs the command again with an option that the plan names, and expects that
// choice to be another one. Only a choice of that person can name none.
func TestEveryOptionOfAChoiceChangesIt(t *testing.T) {
	t.Parallel()
	source := compose.Source{
		File: `
services:
  init: {image: init, restart: "no"}
  migrate: {image: migrate}
  web:
    image: nginx
    restart: always
    ports: [80, "22:22", "22:${CONSOLE}"]
    environment: {PIN: "1234", API_KEY: abc, CODE: "${CODE}", URL: "${DB_URL}", COPY: "is ${DB_PASSWORD}", DB_PASSWORD: hunter2hunter2, SAME: "a hunter2hunter2", PRICE: "$$${DB_PASSWORD}"}
    volumes: ["./conf:/conf", "./none:/none", "./empty:/empty"]
    secrets: [CERT]
secrets: {CERT: {content: certificate}}
`,
		Folder: "blog",
		Found: map[string]compose.Found{
			".env": envFile("CONSOLE=5000\nCODE=5678\nDB_URL=postgres://blog:abc@db/blog\nDB_PASSWORD=hunter2hunter2"),
			"conf": {Kind: compose.FoundFolder}, "conf/a.conf": {Kind: compose.FoundFile},
			"none": {Kind: compose.FoundNothing}, "empty": {Kind: compose.FoundEmptyFolder},
		},
	}
	fill := strings.NewReplacer("<name>", "shop", "<variable>", "PIN", "<machine-port>", "9000", "<container-port>", "5000") // what a person puts there
	isSame := func(plan compose.Plan, choice compose.Finding) bool {
		if slices.Contains(choice.Options, "--secret <variable>") { // which is about every variable
			return !slices.Contains(secretsOf(plan), "PIN")
		}
		return hasFinding(plan.Choices, choice)
	}
	for name, choices := range map[string]compose.Choices{
		"of Nori": {Folders: []compose.FolderChoice{{Path: "conf", Use: compose.FolderAsFiles}}},
		"of a person": {
			Secrets: []string{"CODE"}, NotSecrets: []string{"API_KEY"}, Jobs: []string{"migrate"}, NotJobs: []string{"init"},
			Folders: []compose.FolderChoice{{Path: "conf", Use: compose.FolderAsVolume}}, Ports: []compose.PortChoice{{Service: "web", Machine: 9100, Container: 80}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for _, choice := range planOf(t, source, choices).Choices {
				if len(choice.Options) == 0 && !isOfPerson(t, source, choices, choice) {
					t.Errorf("the plan names no option for %+v, which nobody asked for", choice)
				}
				for _, option := range choice.Options {
					if changed := planOf(t, source, with(t, choices, fill.Replace(option))); isSame(changed, choice) {
						t.Errorf("with %s, the plan is still as in %+v", option, choice)
					}
				}
			}
		})
	}
}
