package test

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
)

const (
	portSyntax    = "--port needs a service and two ports, as in web=8080:80. The machine port must be 80 to 65535 and the container port 1 to 65535"
	noPortToMatch = "--port must match one TCP port of a service in the plan"
	portRepeated  = "--port sets this container port more than once"
	portShared    = "--port gives the same machine port to two mappings"
	portInUse     = "the machine port chosen with --port is already in use"
)

// portsOfPlan returns the ports of each app of a plan, each one with the machine's first.
func portsOfPlan(plan importPlan) map[string][]string {
	ports := map[string][]string{}
	for i := range plan.Apps {
		for _, port := range plan.Apps[i].Ports {
			ports[plan.Apps[i].Name] = append(ports[plan.Apps[i].Name], fmt.Sprintf("%d:%d", port.Machine, port.Container))
		}
	}
	return ports
}

func TestImportOpensThePortThatAPersonChose(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	web.checksAppsWith("true")
	inFile := freePort(t)
	path := admin.writeCompose(fmt.Sprintf(`
services:
  api: {image: api, ports: [80]}
  site: {image: nginx, ports: ["%d:80", "%d:443"]}
`, inFile, inFile+1), nil)

	// The plan names the option, and a person fills in the port.
	before := admin.planOf(path)
	automatic := textAbout(before.Choices, "api", "ports")
	if want := "the file does not say which port of the machine to use, so it is "; !strings.HasPrefix(automatic, want) {
		t.Errorf("the plan says %q, want it to begin with %q", automatic, want)
	}
	if want := "Compose file"; strings.Contains(automatic, want) {
		t.Errorf("the plan says %q, want it not to say %q", automatic, want)
	}
	const option = "--port api=<machine-port>:80"
	if shown := admin.nori("", "import", path).stdout; !strings.Contains(shown, "  api ports: "+automatic+"\n      "+option+"\n") {
		t.Errorf("import printed:\n%s\nwant it to name %q", shown, option)
	}
	var fixes []string
	for _, choice := range before.Choices {
		if choice.Service == "api" && choice.Option == "ports" {
			fixes = choice.Fixes
		}
	}
	if !slices.Equal(fixes, []string{option}) {
		t.Fatalf("the plan names %q, want %q", fixes, option)
	}
	ofAPI, ofSite := freePort(t), freePort(t)
	chosen := append([]string{path}, strings.Fields(strings.Replace(fixes[0], "<machine-port>", fmt.Sprint(ofAPI), 1))...)
	chosen = append(chosen, "--port", fmt.Sprintf("site=%d:80", ofSite))

	plan := admin.planOf(chosen...)
	want := map[string][]string{"api": {fmt.Sprintf("%d:80", ofAPI)}, "site": {fmt.Sprintf("%d:80", ofSite), fmt.Sprintf("%d:443", inFile+1)}}
	for name, ports := range want {
		if got := portsOfPlan(plan)[name]; !slices.Equal(got, ports) {
			t.Errorf("the ports of %s are %q, want %q", name, got, ports)
		}
	}
	shown := admin.nori("", append([]string{"import"}, chosen...)...).stdout
	for service, port := range map[string]int{"api": ofAPI, "site": ofSite} {
		t.Run(service, func(t *testing.T) {
			t.Parallel()
			says := fmt.Sprintf("the machine port is %d because --port says so", port)
			if got := textAbout(plan.Choices, service, "ports"); got != says {
				t.Errorf("the plan says about its port %q, want %q", got, says)
			}
			if want := "  " + service + " ports: " + says + "\n"; !strings.Contains(shown, want) {
				t.Errorf("import printed:\n%s\nwant it to have %q", shown, want)
			}
		})
	}

	if r := admin.operate(append([]string{"import", "--plan", plan.Mark}, chosen...)...); r.exitCode != 0 {
		t.Fatalf("import exited with %d: %s", r.exitCode, r.stderr)
	}
	if got, want := readJSON[app](admin, "app", "show", "umami/api").Ports, ofAPI; len(got) != 1 {
		t.Fatalf("the app has the ports %+v, want one", got)
	} else if got[0].Machine != want {
		t.Errorf("the app has the port %d of the machine, want %d", got[0].Machine, want)
	}
}

// The option that the plan names cannot say a port that the plan hides.
func TestPlanHidesAPortOfTheEnvAlsoWithAChosenOne(t *testing.T) {
	t.Parallel()
	_, admin, _ := startServerWithMachine(t)
	const hidden = "54321"
	chosen := freePort(t)
	path := admin.writeCompose(withPorts(`"22:${CONSOLE}"`), map[string]string{".env": "CONSOLE=" + hidden + "\n"})
	for name, test := range map[string]struct {
		args []string
		says string
	}{
		"without a choice":  {nil, "      --port site=<machine-port>:<container-port>\n"},
		"with a choice":     {[]string{"--port", fmt.Sprintf("site=%d:%s", chosen, hidden)}, fmt.Sprintf("127.0.0.1:%d to ${CONSOLE} of the app\n", chosen)},
		"with a wrong port": {[]string{"--port", fmt.Sprintf("site=%d:54322", chosen)}, "site ports: " + noPortToMatch + "\n"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			args := append([]string{"import", path}, test.args...)
			shown := admin.in(t).nori("", args...).stdout
			if !strings.Contains(shown, test.says) {
				t.Errorf("import printed:\n%s\nwant it to have %q", shown, test.says)
			}
			for _, printed := range []string{shown, admin.in(t).nori("", append(args, "--json")...).stdout} {
				if strings.Contains(printed, hidden) {
					t.Errorf("import printed the hidden port:\n%s", printed)
				}
			}
		})
	}
}

func TestImportRefusesAPortThatIsNotWrittenAsOne(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	path := admin.writeCompose(withPorts("80"), nil)
	for name, port := range map[string]string{
		"nothing":                  "",
		"no service":               "8080:80",
		"an empty service":         "=8080:80",
		"only one port":            "site=80",
		"no port of the machine":   "site=:80",
		"no port of the container": "site=8080:",
		"an address":               "site=127.0.0.1:8080:80",
		"a range":                  "site=8080-8081:80-81",
		"a protocol":               "site=8080:80/tcp",
		"a sign":                   "site=+8080:80",
		"a space":                  "site=8080: 80",
		"another base":             "site=0x1f90:80",
		"79 of the machine":        "site=79:80",
		"65536 of the machine":     "site=65536:80",
		"0 of the container":       "site=8080:0",
		"65536 of the container":   "site=8080:65536",
		"a number without end":     "site=" + strings.Repeat("9", 40) + ":80",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := admin.in(t).nori("", "import", path, "--json", "--port", port)
			if r.exitCode != exitFailure {
				t.Errorf("import exited with %d, want %d", r.exitCode, exitFailure)
			}
			refused := parseFailure(t, r.stderr)
			if want := "invalid-command"; refused.Code != want {
				t.Errorf("the code is %q, want %q", refused.Code, want)
			}
			if refused.Error != portSyntax {
				t.Errorf("printed %q, want %q", refused.Error, portSyntax)
			}
		})
	}
}

func TestServerRefusesAPortChoiceThatNoPersonCanWrite(t *testing.T) {
	t.Parallel()
	s, _, _ := startServerWithMachine(t)
	for name, test := range map[string]struct {
		choice map[string]any
		blames string // or nothing if the choice is fine
	}{
		"the first ports":        {map[string]any{"service": "site", "machine": 80, "container": 1}, ""},
		"the last ports":         {map[string]any{"service": "site", "machine": 65535, "container": 65535}, ""},
		"79 of the machine":      {map[string]any{"service": "site", "machine": 79, "container": 80}, "body.choices.ports[0].machine"},
		"65536 of the machine":   {map[string]any{"service": "site", "machine": 65536, "container": 80}, "body.choices.ports[0].machine"},
		"0 of the container":     {map[string]any{"service": "site", "machine": 8080, "container": 0}, "body.choices.ports[0].container"},
		"65536 of the container": {map[string]any{"service": "site", "machine": 8080, "container": 65536}, "body.choices.ports[0].container"},
		"text":                   {map[string]any{"service": "site", "machine": "8080", "container": 80}, "body.choices.ports[0].machine"},
		"no machine":             {map[string]any{"service": "site", "container": 80}, "body.choices.ports[0]"},
		"no container":           {map[string]any{"service": "site", "machine": 8080}, "body.choices.ports[0]"},
		"no service":             {map[string]any{"machine": 8080, "container": 80}, "body.choices.ports[0]"},
		"an empty service":       {map[string]any{"service": "", "machine": 8080, "container": 80}, "body.choices.ports[0].service"},
		"an address":             {map[string]any{"service": "site", "machine": 8080, "container": 80, "address": "0.0.0.0"}, "body.choices.ports[0].address"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			response := planRequest(t, s, map[string]any{"file": withPorts("80"), "folder": "umami", "choices": map[string]any{"ports": []any{test.choice}}})
			if test.blames == "" {
				if response.StatusCode != http.StatusOK {
					t.Errorf("the status is %d, want %d: %s", response.StatusCode, http.StatusOK, readAll(t, response))
				}
				return
			}
			if got, want := response.StatusCode, http.StatusUnprocessableEntity; got != want {
				t.Fatalf("the status is %d, want %d", got, want)
			}
			if got, want := locationsOf(parseFailure(t, readAll(t, response))), []string{test.blames}; !slices.Equal(got, want) {
				t.Errorf("blames %q, want %q", got, want)
			}
		})
	}
}

func TestPortThatCannotBeChosenStopsTheImport(t *testing.T) {
	t.Parallel()
	_, admin, _ := startServerWithMachine(t)
	free, used := freePort(t), freePort(t)
	takePort(t, "127.0.0.1", used)
	ofApp := admin.createdApp("blog/web", "--port", "80").Ports[0].Machine
	admin.changed("stop", "blog/web") // so that nothing listens there
	path := admin.writeCompose(`
services:
  api: {image: api, ports: [80]}
  dns: {image: dns, ports: ["5353:53/udp"]}
  site: {image: nginx, ports: [80]}
`, nil)
	choice := func(service string, machine, container int) []string {
		return []string{"--port", fmt.Sprintf("%s=%d:%d", service, machine, container)}
	}
	for name, test := range map[string]struct {
		args          []string
		service, want string
	}{
		"of a service that is not there":    {choice("wed", free, 80), "", noPortToMatch}, // which can be a password in the wrong place
		"of a service that is left out":     {choice("dns", free, 53), "dns", noPortToMatch},
		"that the service does not open":    {choice("site", free, 81), "site", noPortToMatch},
		"twice for one port":                {append(choice("site", free, 80), choice("site", free+1, 80)...), "site", portRepeated},
		"twice, and the same":               {append(choice("site", free, 80), choice("site", free, 80)...), "site", portRepeated},
		"for two apps":                      {append(choice("api", free, 80), choice("site", free, 80)...), "site", portShared},
		"that something on the machine has": {choice("site", used, 80), "site", portInUse},
		"that an app has, which is stopped": {choice("site", ofApp, 80), "site", portInUse},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			admin := admin.in(t)
			args := append([]string{path, "--without", "dns"}, test.args...)
			plan := admin.planOf(args...)
			if len(plan.Stops) != 1 {
				t.Fatalf("the stops are %+v, want one", plan.Stops)
			}
			stop := plan.Stops[0]
			if stop.Service != test.service {
				t.Errorf("the import is stopped by the service %q, want %q", stop.Service, test.service)
			}
			if stop.Option != "ports" {
				t.Errorf("the import is stopped by the option %q, want ports", stop.Option)
			}
			if stop.Text != test.want {
				t.Errorf("the import is stopped because of %q, want %q", stop.Text, test.want)
			}
			if plan.Mark != "" {
				t.Errorf("a plan that is not possible has the mark %q", plan.Mark)
			}
			r := admin.nori("", append([]string{"import"}, args...)...)
			if r.exitCode != exitFailure {
				t.Errorf("import exited with %d, want %d", r.exitCode, exitFailure)
			}
			_, stops, _ := strings.Cut(r.stdout, "This stops the import\n")
			if want := "  " + strings.TrimSpace(test.service+" ports") + ": " + test.want + "\n"; !strings.HasPrefix(stops, want) {
				t.Errorf("import printed:\n%s\nwant it to have %q", r.stdout, want)
			}
			if strings.Contains(r.stdout, "127.0.0.1:0 ") {
				t.Errorf("import printed:\n%s\nwhich has a port that does not exist", r.stdout)
			}
		})
	}
}

func TestImportRefusesAChosenPortThatSomethingTook(t *testing.T) {
	t.Parallel()
	i := plansImport(t)
	port := freePort(t)
	i.args = []string{"--port", fmt.Sprintf("umami=%d:3000", port)}
	i.mark = i.admin.planOf(append([]string{i.path}, i.args...)...).Mark
	if i.mark == "" {
		t.Fatal("the plan has no mark")
	}
	takePort(t, "127.0.0.1", port)

	r := i.admin.nori("", append([]string{"import", i.path, "--plan", i.mark, "--json"}, i.args...)...)
	if r.exitCode != exitConflict {
		t.Errorf("import exited with %d, want %d", r.exitCode, exitConflict)
	}
	checkFailureSays(t, r, "plan-changed", "Ask for a new plan")
	i.admin.checkNothingImported(i.web)
}
