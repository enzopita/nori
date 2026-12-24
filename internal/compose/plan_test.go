package compose_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/enzopita/nori/internal/compose"
)

// finding is what a test expects of a Finding: where it is, and a part of its text and
// of its options.
type finding struct{ service, key, text, option string }

func (f finding) isIn(findings []compose.Finding) bool {
	return slices.ContainsFunc(findings, func(found compose.Finding) bool {
		return found.Service == f.service && found.Key == f.key && strings.Contains(found.Text, f.text) &&
			(f.option == "" || slices.Contains(found.Options, f.option))
	})
}

// source returns a Compose file with other files beside it, by path.
func source(file string, beside map[string]string) compose.Source {
	found := map[string]compose.Found{}
	for path, content := range beside {
		found[path] = compose.Found{Kind: compose.FoundFile, Content: content}
	}
	return compose.Source{File: file, Found: found}
}

func TestStops(t *testing.T) {
	t.Parallel()
	growing := "" // each line has the one before 9 times, so the last one has millions of texts
	for _, name := range "bcdefgh" {
		growing += fmt.Sprintf("%c: &%c [%s]\n", name, name, strings.TrimSuffix(strings.Repeat(fmt.Sprintf("*%c,", name-1), 9), ","))
	}
	for name, test := range map[string]struct {
		file    string
		choices compose.Choices
		want    finding
	}{
		"an image to build": {
			file: "services: {web: {build: .}}",
			want: finding{"web", "build", "does not build", "--without web"},
		},
		"no image": {
			file: "services: {web: {command: run}}",
			want: finding{"web", "image", "no image", ""},
		},
		"the socket of Docker": {
			file: "services: {traefik: {image: traefik, volumes: ['/var/run/docker.sock:/var/run/docker.sock:ro']}}",
			want: finding{"traefik", "volumes", "/var/run/docker.sock", "--without traefik"},
		},
		"a folder of the machine": {
			file: "services: {web: {image: nginx, volumes: ['/etc/localtime:/etc/localtime:ro']}}",
			want: finding{"web", "volumes", "/etc/localtime", ""},
		},
		"a folder of the person": {
			file: "services: {web: {image: nginx, volumes: ['~/data:/data']}}",
			want: finding{"web", "volumes", "~/data", ""},
		},
		"a folder of Windows": {
			file: `services: {web: {image: nginx, volumes: ['C:\data:/data']}}`,
			want: finding{"web", "volumes", `C:\data`, ""},
		},
		"a file outside the folder": {
			file: "services: {web: {image: nginx, volumes: ['../files/nginx.conf:/etc/nginx/nginx.conf']}}",
			want: finding{"web", "volumes", "../files/nginx.conf: it is outside", ""},
		},
		"a file outside by a longer way": {
			file: "services: {web: {image: nginx, volumes: ['./a/../../nginx.conf:/etc/nginx/nginx.conf']}}",
			want: finding{"web", "volumes", "it is outside", ""},
		},
		"variables at an address": {
			file: "services: {web: {image: nginx, env_file: 'https://example.com/app.env'}}",
			want: finding{"web", "env_file", "https://example.com/app.env: it is at an address", ""},
		},
		"optional variables at an address": {
			file: "services: {web: {image: nginx, env_file: [{path: 'https://example.com/app.env', required: false}]}}",
			want: finding{"web", "env_file", "it is at an address", ""},
		},
		"a mount of an address": {
			file: "services: {web: {image: nginx, volumes: [{type: bind, source: 'https://example.com/nginx.conf', target: /etc/nginx/nginx.conf}]}}",
			want: finding{"web", "volumes", "it is at an address", ""},
		},
		"a configuration at an address": {
			file: "{services: {web: {image: nginx, configs: [site]}}, configs: {site: {file: 'https://example.com/site.conf'}}}",
			want: finding{"web", "configs.site.file", "it is at an address", ""},
		},
		"a secret at an address": {
			file: "{services: {web: {image: nginx, secrets: [key]}}, secrets: {key: {file: 'https://example.com/key'}}}",
			want: finding{"web", "secrets.key.file", "it is at an address", ""},
		},
		"the folder of the file itself": {
			file: "services: {web: {image: nginx, volumes: ['.:/app']}}",
			want: finding{"web", "volumes", "the folder of the Compose file itself", ""},
		},
		"privileged": {
			file: "services: {web: {image: nginx, privileged: true}}",
			want: finding{"web", "privileged", "control of the machine", ""},
		},
		"devices": {
			file: "services: {web: {image: nginx, devices: ['/dev/dri:/dev/dri']}}",
			want: finding{"web", "devices", "no device", ""},
		},
		"a GPU": {
			file: "services: {web: {image: nginx, deploy: {resources: {reservations: {devices: [{capabilities: [gpu]}]}}}}}",
			want: finding{"web", "deploy.resources.reservations", "no device", ""},
		},
		"the network of the machine": {
			file: "services: {web: {image: nginx, network_mode: host}}",
			want: finding{"web", "network_mode", "network of the machine", ""},
		},
		"the processes of the machine": {
			file: "services: {web: {image: nginx, pid: host}}",
			want: finding{"web", "pid", "does not share", ""},
		},
		"the shared memory of the machine": {
			file: "services: {web: {image: nginx, ipc: host}}",
			want: finding{"web", "ipc", "does not share", ""},
		},
		"the host name of the machine": {
			file: "services: {web: {image: nginx, uts: host}}",
			want: finding{"web", "uts", "does not share", ""},
		},
		"the users of the machine": {
			file: "services: {web: {image: nginx, userns_mode: host}}",
			want: finding{"web", "userns_mode", "does not share", ""},
		},
		"every GPU": {
			file: "services: {web: {image: nginx, gpus: all}}",
			want: finding{"web", "gpus", "no device", ""},
		},
		"a name that Nori refuses": {
			file: "services: {wazuh.manager: {image: nginx}}",
			want: finding{"wazuh.manager", "", "another name", ""},
		},
		"a name that is a number": {
			file: "services: {'123': {image: nginx}}",
			want: finding{"123", "", "address", ""},
		},
		"an option that Nori does not know": {
			file: "services: {web: {image: nginx, sysctls: {net.core.somaxconn: 1024}}}",
			want: finding{"web", "sysctls", "does not know", ""},
		},
		"an option that nobody knows": {
			file: "services: {web: {image: nginx, imagge: nginx}}",
			want: finding{"web", "imagge", "does not know", ""},
		},
		"an option inside another that Nori does not know": {
			file: "services: {web: {image: nginx, healthcheck: {test: x, start_interval: 1s}}}",
			want: finding{"web", "healthcheck.start_interval", "does not know", ""},
		},
		"a section that Nori does not know": {
			file: "{services: {web: {image: nginx}}, models: {llm: {model: x}}}",
			want: finding{"", "models", "does not know", ""},
		},
		"include": {
			file: "{include: [other.yaml], services: {web: {image: nginx}}}",
			want: finding{"", "include", "one Compose file", ""},
		},
		"a service that extends another file": {
			file: "services: {web: {image: nginx, extends: {file: common.yaml, service: web}}}",
			want: finding{"web", "extends", "another one", ""},
		},
		"a service that extends one that does not exist": {
			file: "services: {web: {image: nginx, extends: base}}",
			want: finding{"web", "extends", "does not have", ""},
		},
		"a service that extends itself": {
			file: "services: {a: {image: nginx, extends: a}}",
			want: finding{"a", "extends", "extending itself", ""},
		},
		"several copies of a service": {
			file: "services: {web: {image: nginx, deploy: {replicas: 3}}}",
			want: finding{"web", "deploy.replicas", "one container", ""},
		},
		"a volume with options": {
			file: "{services: {web: {image: nginx, volumes: ['data:/data']}}, volumes: {data: {driver_opts: {type: nfs}}}}",
			want: finding{"", "volumes.data.driver_opts", "no options", ""},
		},
		"a volume that the file does not have": {
			file: "services: {web: {image: nginx, volumes: ['data:/data']}}",
			want: finding{"web", "volumes", "the volume data", ""},
		},
		"another setting of security": {
			file: "services: {web: {image: nginx, security_opt: ['seccomp:unconfined']}}",
			want: finding{"web", "security_opt", "no-new-privileges", ""},
		},
		"a value that Compose does not accept": {
			file: "services: {web: {image: nginx, mem_limit: lots}}",
			want: finding{"web", "mem_limit", "not something that Compose accepts", ""},
		},
		"a variable that Compose does not understand": {
			file: "services: {web: {image: nginx, environment: {A: '${'}}}",
			want: finding{"web", "environment.A", "does not understand", ""},
		},
		"an image that is not one": {
			file: "services: {web: {image: 'NGINX latest'}}",
			want: finding{"web", "image", "not the name of an image", ""},
		},
		"a service that needs one that does not exist": {
			file: "services: {web: {image: nginx, depends_on: [db]}}",
			want: finding{"web", "depends_on", "no such service", ""},
		},
		"services that wait for each other": {
			file: "services: {a: {image: nginx, depends_on: [b]}, b: {image: nginx, depends_on: [a]}}",
			want: finding{"a", "depends_on", "a, b, a", ""},
		},
		"waiting for the health of a service without a check": {
			file: "services: {web: {image: nginx, depends_on: {db: {condition: service_healthy}}}, db: {image: postgres}}",
			want: finding{"web", "depends_on", "no healthcheck", ""},
		},
		"no services": {
			file: "services: {}",
			want: finding{"", "services", "no services", ""},
		},
		"no YAML": {
			file: "services:\n  web: {image: nginx\n",
			want: finding{"", "", "not valid YAML", ""},
		},
		"a key that is a number": {
			file: "services: {web: {image: nginx, environment: {1: a}}}",
			want: finding{"", "", "between quotes", ""},
		},
		"aliases that grow without end": {
			file: "a: &a [x,x,x,x,x,x,x,x,x]\n" + growing + "services: {web: {image: nginx, command: *h}}",
			want: finding{"", "", "not valid YAML", ""},
		},
		"two documents": {
			file: "services: {web: {image: nginx}}\n---\nservices: {db: {image: postgres}}\n",
			want: finding{"", "", "more than one YAML document", ""},
		},
		"every service left out": {
			file: "services: {web: {image: nginx}}", choices: compose.Choices{Without: []string{"web"}},
			want: finding{"", "services", "every service", ""},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			plan := convert(t, source(test.file, nil), test.choices)
			if !test.want.isIn(plan.Stops) {
				t.Errorf("the import is stopped by %+v, want %+v", plan.Stops, test.want)
			}
			if len(plan.Stops) != 1 {
				t.Errorf("%d things stop the import, want 1: %+v", len(plan.Stops), plan.Stops)
			}
		})
	}
}

func TestAnOptionThatChangesNothingStops(t *testing.T) {
	t.Parallel()
	const wrong = "hunter2" // which a person can put in the wrong place
	folder := []compose.FolderChoice{{Path: "conf", Use: compose.FolderAsFiles}}
	for name, test := range map[string]struct {
		choices compose.Choices
		want    finding
	}{
		"--without":                 {compose.Choices{Without: []string{wrong, wrong + "2"}}, finding{text: "--without names a service that the file does not have"}},
		"--job":                     {compose.Choices{Jobs: []string{wrong}}, finding{text: "--job names a service that the plan does not have"}},
		"--not-job":                 {compose.Choices{NotJobs: []string{wrong}}, finding{text: "--not-job names a service that the plan does not have"}},
		"--not-job of an app":       {compose.Choices{NotJobs: []string{"web"}}, finding{service: "web", text: "--not-job changes nothing, because it would not become a job"}},
		"--secret":                  {compose.Choices{Secrets: []string{wrong, wrong + "2"}}, finding{text: "--secret names a variable that no service has or uses"}},
		"--not-secret":              {compose.Choices{NotSecrets: []string{wrong}}, finding{text: "--not-secret names a variable that no service has or uses"}},
		"--folder":                  {compose.Choices{Folders: []compose.FolderChoice{{Path: wrong, Use: compose.FolderAsFiles}}}, finding{text: "--folder names a folder that no service has"}},
		"--folder of a file":        {compose.Choices{Folders: folder}, finding{"web", "volumes", "--folder changes nothing, because ./conf is not a folder with something in it", ""}},
		"--port":                    {compose.Choices{Ports: []compose.PortChoice{{Service: wrong, Machine: 9000, Container: 80}}}, finding{key: "ports", text: "--port must match one TCP port of a service in the plan"}},
		"--port twice for the same": {compose.Choices{Ports: []compose.PortChoice{{Service: wrong, Machine: 9000, Container: 80}, {Service: wrong, Machine: 9000, Container: 80}}}, finding{key: "ports", text: "--port sets this container port more than once"}},
		"--registry":                {compose.Choices{Registries: map[string]string{"quay.io": wrong, "ghcr.io": wrong}}, finding{text: "--registry names a registry that no image is from"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			plan := convert(t, source("services: {web: {image: nginx, volumes: ['./conf:/conf']}}", map[string]string{"conf": "text"}), test.choices)
			if len(plan.Stops) != 1 {
				t.Fatalf("the import is stopped by %+v, want one reason", plan.Stops)
			}
			if !test.want.isIn(plan.Stops) {
				t.Errorf("the import is stopped by %+v, want %+v", plan.Stops, test.want)
			}
			if len(plan.Stops[0].Options) != 0 {
				t.Errorf("the plan names %q, which changes nothing", plan.Stops[0].Options)
			}
			if shown := fmt.Sprintf("%+v", plan); strings.Contains(shown, wrong) {
				t.Errorf("the plan repeats what the option got: %s", shown)
			}
		})
	}
}

func TestEverythingThatStopsIsListedAtOnce(t *testing.T) {
	t.Parallel()
	const file = `
services:
  traefik:
    image: traefik:v3
    network_mode: host
    volumes: [/var/run/docker.sock:/var/run/docker.sock]
  web:
    build: .
    mem_limit: lots
    cpus: many
`
	plan := convert(t, source(file, nil), compose.Choices{})
	for _, want := range []finding{
		{"traefik", "network_mode", "", ""},
		{"traefik", "volumes", "", ""},
		{"web", "build", "", ""},
		{"web", "mem_limit", "", ""},
		{"web", "cpus", "", ""},
	} {
		if !want.isIn(plan.Stops) {
			t.Errorf("%s of %s does not stop the import: %+v", want.key, want.service, plan.Stops)
		}
	}
}

// A key without a value says that a service has nothing there, so it changes nothing if Nori
// knows it. It is still a key that Nori does not know, or one that no app can have.
func TestKeysWithoutAValue(t *testing.T) {
	t.Parallel()
	for key, test := range map[string]struct{ value, stop string }{
		"mystery":     {"null", "Nori does not know this option"},
		"hostname":    {"null", "Nori cannot set the host name"},
		"devices":     {"", "an app has no device of the machine"},
		"pid":         {"~", "an app does not share this with the machine"},
		"environment": {"null", ""},
		"ports":       {"", ""},
		"x-note":      {"null", ""},
		"labels":      {"null", ""},
	} {
		t.Run(key, func(t *testing.T) {
			t.Parallel()
			plan := convert(t, source(withKey(key+": "+test.value), nil), compose.Choices{})
			if test.stop == "" {
				if len(plan.Stops) != 0 {
					t.Errorf("the import is stopped by %+v, want nothing", plan.Stops)
				}
				return
			}
			if want := (finding{"web", key, test.stop, ""}); !want.isIn(plan.Stops) {
				t.Errorf("the import is stopped by %+v, want %+v", plan.Stops, want)
			}
		})
	}
}

func TestKeysWithoutAValueOutsideOfAService(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		service, rest string
		stop          finding // or none
	}{
		"a volume, unknown": {"volumes: ['data:/data']", "volumes: {data: {mystery: null}}", finding{key: "volumes.data.mystery", text: "has no options"}},
		"a volume":          {"volumes: ['data:/data']", "volumes: {data: {driver: null, driver_opts: null, external: null, labels: null, name: null}}", finding{}},
		"a config, unknown": {"configs: [a]", "configs: {a: {content: b, mystery: null}}", finding{service: "web", key: "configs.a.mystery", text: "does not know"}},
		"a config":          {"configs: [a]", "configs: {a: {content: b, file: null, environment: null, external: null, labels: null, name: null}}", finding{}},
		"a secret, unknown": {"secrets: [a]", "secrets: {a: {content: b, mystery: null}}", finding{service: "web", key: "secrets.a.mystery", text: "does not know"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			plan := convert(t, source("{services: {web: {image: nginx, "+test.service+"}}, "+test.rest+"}", nil), compose.Choices{})
			if test.stop == (finding{}) {
				if len(plan.Stops) != 0 {
					t.Errorf("the import is stopped by %+v, want nothing", plan.Stops)
				}
				return
			}
			if !test.stop.isIn(plan.Stops) {
				t.Errorf("the import is stopped by %+v, want %+v", plan.Stops, test.stop)
			}
		})
	}
}

func TestServicesThatExtendEachOther(t *testing.T) {
	t.Parallel()
	const file = "services: {a: {image: nginx, extends: b}, b: {image: nginx, extends: a}, c: {image: nginx, extends: a}}"
	plan := convert(t, source(file, nil), compose.Choices{})
	for _, name := range []string{"a", "b"} {
		if want := (finding{name, "extends", "extending itself", ""}); !want.isIn(plan.Stops) {
			t.Errorf("the import is stopped by %+v, want %+v", plan.Stops, want)
		}
	}
	if len(plan.Stops) != 2 {
		t.Errorf("%d things stop the import, want 2", len(plan.Stops))
	}
}

func TestDifferences(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		service string // what the service web has besides an image
		want    finding
	}{
		"restart":                    {"restart: unless-stopped", finding{"web", "restart", "always, unless someone stops it", ""}},
		"container_name":             {"container_name: blog", finding{"web", "container_name", "name of the service", ""}},
		"labels":                     {"labels: ['traefik.enable=true']", finding{"web", "labels", "Traefik", ""}},
		"a file of labels":           {"label_file: ./labels", finding{"web", "label_file", "Traefik", ""}},
		"logging":                    {"logging: {driver: json-file}", finding{"web", "logging", "journal", ""}},
		"expose":                     {"expose: ['3000']", finding{"web", "expose", "every port", ""}},
		"networks":                   {"networks: [front]", finding{"web", "networks", "one private network", ""}},
		"the names in a network":     {"networks: {front: {aliases: [site, web]}}", finding{"web", "networks", "not as site", ""}},
		"build beside an image":      {"build: .", finding{"web", "build", "uses the image", ""}},
		"a port open to the network": {"ports: ['8080:80']", finding{"web", "ports", "only on 127.0.0.1", ""}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			plan := planOf(t, source("services: {web: {image: nginx, "+test.service+"}}", nil), compose.Choices{})
			if !test.want.isIn(plan.Differences) {
				t.Errorf("the differences are %+v, want %+v", plan.Differences, test.want)
			}
			if len(plan.Differences) != 1 {
				t.Errorf("there are %d differences, want 1: %+v", len(plan.Differences), plan.Differences)
			}
		})
	}
}

// The first services of most templates have nothing that a person has to read about.
func TestWhatIsTheSameIsNotADifference(t *testing.T) {
	t.Parallel()
	const file = `
version: "3.8"
x-common: &common {init: true}
services:
  web:
    <<: *common
    image: nginx
    privileged: false
    x-note: hello
    ports: ["127.0.0.1:8080:80"]
    security_opt: ["no-new-privileges:true"]
    deploy: {replicas: 1}
`
	plan := planOf(t, source(file, nil), compose.Choices{})
	if len(plan.Differences) != 0 {
		t.Errorf("the differences are %+v, want none", plan.Differences)
	}
	if !appOf(t, plan, "web").Document.Init.Value {
		t.Errorf("the app does not have what an anchor of YAML gives it")
	}
}

func TestIgnoredOptionsAskForNoValue(t *testing.T) {
	t.Parallel()
	const file = "services: {web: {image: nginx, container_name: '${NAME}', labels: ['host=${DOMAIN}']}}"
	if plan := convert(t, source(file, nil), compose.Choices{}); len(plan.Missing) != 0 {
		t.Errorf("the plan asks for %+v, which nothing would use", plan.Missing)
	}
}

func TestOptions(t *testing.T) {
	t.Parallel()
	const file = `
services:
  web:
    image: ghcr.io/owner/site:2
    user: "1000:1000"
    working_dir: /app
    stop_signal: SIGINT
    stop_grace_period: 1m30s
    init: true
    read_only: true
    mem_limit: 512m
    cpus: 0.1
    pids_limit: 200
    shm_size: 1gb
    ulimits: {nofile: {soft: 1024, hard: 2048}, nproc: 100}
    extra_hosts: ["host.docker.internal:host-gateway"]
    cap_add: [NET_ADMIN]
    cap_drop: [ALL]
    tmpfs: ["/tmp:size=64m,mode=1777", /run]
    entrypoint: ["/entry", "a b"]
    command: serve --name "two words"
    healthcheck: {test: "curl -f http://localhost || exit 1", interval: 10s, timeout: 5s, retries: 5, start_period: 1m}
`
	document := appOf(t, planOf(t, source(file, nil), compose.Choices{}), "web").Document
	for option, values := range map[string][2]any{
		"image":             {document.Image, "ghcr.io/owner/site:2"},
		"user":              {document.User, "1000:1000"},
		"working directory": {document.WorkingDirectory, "/app"},
		"stop signal":       {document.StopSignal, "SIGINT"},
		"stop timeout":      {document.StopTimeout.Value, "1m30s"},
		"init":              {document.Init.Value, true},
		"read only":         {document.ReadOnly.Value, true},
		"memory":            {document.Memory.Value, 512 << 20},
		"CPUs":              {document.CPUs.Value, 0.1},
		"processes":         {document.Processes.Value, 200},
		"shm_size":          {document.ShmSize.Value, 1 << 30},
		"files":             {document.Ulimits[0].Name, "nofile"},
		"soft limit":        {document.Ulimits[0].Soft.Value, 1024},
		"hard limit":        {document.Ulimits[0].Hard.Value, 2048},
		"single limit":      {document.Ulimits[1].Hard.Value, 100},
		"extra hosts":       {document.ExtraHosts, "[{host.docker.internal host-gateway}]"},
		"more capabilities": {document.AddCapabilities, "[NET_ADMIN]"},
		"less capabilities": {document.DropCapabilities, "[ALL]"},
		"tmpfs":             {document.Tmpfs, "[{/tmp 67108864 1777} {/run 0 }]"},
		"entrypoint":        {fmt.Sprintf("%q", document.Entrypoint), `["/entry" "a b"]`},
		"command":           {fmt.Sprintf("%q", document.Command), `["serve" "--name" "two words"]`},
		"health check":      {fmt.Sprintf("%q", document.HealthCheck.Test), `["CMD-SHELL" "curl -f http://localhost || exit 1"]`},
		"interval":          {document.HealthCheck.Interval.Value, "10s"},
		"timeout":           {document.HealthCheck.Timeout.Value, "5s"},
		"retries":           {document.HealthCheck.Retries.Value, 5},
		"start period":      {document.HealthCheck.StartPeriod.Value, "1m0s"},
	} {
		t.Run(option, func(t *testing.T) {
			t.Parallel()
			if got, want := fmt.Sprint(values[0]), fmt.Sprint(values[1]); got != want {
				t.Errorf("it is %s, want %s", got, want)
			}
		})
	}
}

// A file can say each limit in two places. As in Compose, 0 is no limit, and two limits that
// are not the same are a mistake.
func TestLimitsInTwoPlaces(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		own, ofDeploy string
		want          string // the CPUs, the bytes and the processes of the app
		stop          string // key that stops the import, if any
	}{
		"the same":               {"cpus: 0.5, mem_limit: 1g, pids_limit: 50", "cpus: '0.5', memory: 1G, pids: 50", "0.5 1073741824 50", ""},
		"other CPUs":             {"cpus: 1", "cpus: '2'", "", "cpus"},
		"other memory":           {"mem_limit: 1g", "memory: 2g", "", "mem_limit"},
		"other processes":        {"pids_limit: 50", "pids: 60", "", "pids_limit"},
		"no limit and one":       {"cpus: 0, mem_limit: 0, pids_limit: 0", "cpus: '0.5', memory: 1G, pids: 50", "0.5 1073741824 50", ""},
		"one and no limit":       {"cpus: 0.5, mem_limit: 1g, pids_limit: 50", "cpus: '0', memory: '0', pids: 0", "0.5 1073741824 50", ""},
		"no limit of the kernel": {"pids_limit: 50", "pids: -1", "", "pids_limit"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			plan := convert(t, source(withKey(test.own+", deploy: {resources: {limits: {"+test.ofDeploy+"}}}"), nil), compose.Choices{})
			if test.stop != "" {
				if want := (finding{"web", test.stop, "it is not the same as deploy.resources.limits", ""}); !want.isIn(plan.Stops) {
					t.Errorf("the import is stopped by %+v, want %+v", plan.Stops, want)
				}
				return
			}
			if len(plan.Stops) != 0 {
				t.Errorf("the import is stopped by %+v, want nothing", plan.Stops)
			}
			if d := appOf(t, plan, "web").Document; fmt.Sprint(d.CPUs, d.Memory, d.Processes) != test.want {
				t.Errorf("the app has the limits %v %v %v, want %s", d.CPUs, d.Memory, d.Processes, test.want)
			}
		})
	}
}

func TestAnAppAlwaysHasALimitOfProcesses(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct{ service, key string }{
		"none":                      {"pids_limit: 0", "pids_limit"},
		"none of the kernel":        {"pids_limit: -1", "pids_limit"},
		"none of deploy":            {"deploy: {resources: {limits: {pids: 0}}}", "deploy.resources.limits.pids"},
		"none of the kernel, there": {"deploy: {resources: {limits: {pids: -1}}}", "deploy.resources.limits.pids"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			plan := planOf(t, source(withKey(test.service), nil), compose.Choices{})
			if want := (finding{"web", test.key, "2048", ""}); !want.isIn(plan.Differences) {
				t.Errorf("the differences are %+v, want %+v", plan.Differences, want)
			}
			if got := appOf(t, plan, "web").Document.Processes.Value; got != 0 {
				t.Errorf("the app can have %d processes, want the limit of every app", got)
			}
		})
	}
	t.Run("and a file that says nothing is no difference", func(t *testing.T) {
		t.Parallel()
		plan := planOf(t, source(withKey("deploy: {resources: {limits: {cpus: '1'}}}"), nil), compose.Choices{})
		if len(plan.Differences) != 0 {
			t.Errorf("the differences are %+v, want none", plan.Differences)
		}
	})
}

func TestLimitsOfDeploy(t *testing.T) {
	t.Parallel()
	const file = "services: {web: {image: nginx, deploy: {resources: {limits: {cpus: '0.5', memory: 1G, pids: 50}}}}}"
	document := appOf(t, planOf(t, source(file, nil), compose.Choices{}), "web").Document
	if document.CPUs.Value != 0.5 {
		t.Errorf("the app can use %v CPUs, want 0.5", document.CPUs.Value)
	}
	if document.Memory.Value != 1<<30 {
		t.Errorf("the app can use %d bytes, want 1 GiB", document.Memory.Value)
	}
	if document.Processes.Value != 50 {
		t.Errorf("the app can have %d processes, want 50", document.Processes.Value)
	}
}

func TestExtendsOfTheSameFile(t *testing.T) {
	t.Parallel()
	const file = `
services:
  base: {image: "nginx:1", environment: {A: one, B: one}}
  web: {extends: {service: base}, image: "nginx:2", environment: {B: two}}
`
	plan := planOf(t, source(file, nil), compose.Choices{Without: []string{"base"}})
	if len(plan.Apps) != 1 {
		t.Errorf("the plan has %d apps, want 1", len(plan.Apps))
	}
	if got := appOf(t, plan, "web").Document.Image.Value(); got != "nginx:2" {
		t.Errorf("the image is %s, want nginx:2", got)
	}
	if got := variable(t, plan, "web", "A").Value(); got != "one" {
		t.Errorf("A is %q, want the one of the service that it extends", got)
	}
	if got := variable(t, plan, "web", "B").Value(); got != "two" {
		t.Errorf("B is %q, want the one of the service itself", got)
	}
}

func TestProtectionsThatAFileRelaxesAreWarnings(t *testing.T) {
	t.Parallel()
	for key, service := range map[string]string{
		"cap_add":      "cap_add: [CHOWN, NET_ADMIN]",
		"security_opt": "security_opt: ['no-new-privileges:false']",
	} {
		t.Run(key, func(t *testing.T) {
			t.Parallel()
			plan := planOf(t, source("services: {web: {image: nginx, "+service+"}}", nil), compose.Choices{})
			if want := (finding{"web", key, "needs admin permission over the whole installation", ""}); !want.isIn(plan.Warnings) {
				t.Errorf("the warnings are %+v, want %+v", plan.Warnings, want)
			}
		})
	}
}

func TestProtectionsThatTheEnvCanRelaxAreWarnings(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct{ key, service, value string }{
		"a capability of every app": {"cap_add", "cap_add: ['${V}']", "CHOWN"},
		"a capability of no app":    {"cap_add", "cap_add: ['${V}']", "NET_ADMIN"},
		"no new privileges":         {"security_opt", "security_opt: ['no-new-privileges:${V}']", "true"},
		"new privileges":            {"security_opt", "security_opt: ['no-new-privileges:${V}']", "false"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			plan := planOf(t, compose.Source{File: "services: {web: {image: nginx, " + test.service + "}}", Found: env("V=" + test.value)}, compose.Choices{})
			if want := (finding{"web", test.key, "depending on the value of V, it relaxes a protection", ""}); !want.isIn(plan.Warnings) {
				t.Errorf("the warnings are %+v, want %+v", plan.Warnings, want)
			}
		})
	}
}

func TestCapabilitiesOfEveryAppRelaxNoProtection(t *testing.T) {
	t.Parallel()
	plan := planOf(t, source("services: {web: {image: nginx, cap_drop: [ALL], cap_add: [chown, SETUID]}}", nil), compose.Choices{})
	for _, warning := range plan.Warnings {
		if warning.Service != "" {
			t.Errorf("the plan warns of %+v", warning)
		}
	}
}

func TestNameOfTheProject(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		source  compose.Source
		choices compose.Choices
		want    string
	}{
		"of the folder":    {compose.Source{File: "services: {web: {image: nginx}}", Folder: "My Blog"}, compose.Choices{}, "myblog"},
		"of the file":      {compose.Source{File: "{name: site, services: {web: {image: nginx}}}", Folder: "blog"}, compose.Choices{}, "site"},
		"that was chosen":  {compose.Source{File: "{name: site, services: {web: {image: nginx}}}", Folder: "blog"}, compose.Choices{Project: "other"}, "other"},
		"by default":       {compose.Source{File: "{name: '${NAME:-site}', services: {web: {image: nginx}}}"}, compose.Choices{}, "site"},
		"chosen over .env": {compose.Source{File: "{name: '${NAME}', services: {web: {image: nginx}}}", Found: env("NAME=x")}, compose.Choices{Project: "other"}, "other"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := planOf(t, test.source, test.choices).Project; got != test.want {
				t.Errorf("the project is %q, want %q", got, test.want)
			}
		})
	}
}

func TestThePlanNamesTheOptionThatNamesTheProject(t *testing.T) {
	t.Parallel()
	const service = "services: {web: {image: nginx}}"
	for name, test := range map[string]struct {
		file    string
		choices compose.Choices
		want    string // or empty if there was nothing to decide
	}{
		"of the folder":                       {file: service, want: "the file does not name the project, so it is myblog, as its folder"},
		"of the file, but not as it is there": {file: "{name: My Site, " + service + "}", want: "no project can have the name that the file gives, so it is mysite"},
		"of the file":                         {file: "{name: site, " + service + "}"},
		"that a person chose":                 {file: service, choices: compose.Choices{Project: "shop"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var got string
			for _, choice := range aboutKey(planOf(t, compose.Source{File: test.file, Folder: "My Blog"}, test.choices).Choices, "name") {
				got += fmt.Sprintf("%s: %s", choice.Text, choice.Options)
			}
			want := ""
			if test.want != "" {
				want = test.want + ": [--project <name>]"
			}
			if got != want {
				t.Errorf("the plan says %q, want %q", got, want)
			}
		})
	}
}

func TestNameOfTheProjectIsAVariable(t *testing.T) {
	t.Parallel()
	const file = "services: {web: {image: nginx, environment: {NAME: '${COMPOSE_PROJECT_NAME}'}}}"
	if got := variable(t, planOf(t, source(file, nil), compose.Choices{}), "web", "NAME").Shown(); got != "blog" {
		t.Errorf("the variable is %q, want blog", got)
	}
}

func TestNameOfTheProjectFromTheEnvHasToBeChosen(t *testing.T) {
	t.Parallel()
	plan := convert(t, compose.Source{File: "{name: '${NAME}', services: {web: {image: nginx}}}", Folder: "My Blog", Found: env("NAME=hidden-name")}, compose.Choices{})
	if want := (finding{"", "name", "", "--project <name>"}); !want.isIn(plan.Stops) {
		t.Errorf("the import is stopped by %+v, want %+v", plan.Stops, want)
	}
	if shown := fmt.Sprintf("%+v", plan); strings.Contains(shown, "hidden-name") {
		t.Errorf("the plan shows the name: %s", shown)
	}
	if choices := aboutKey(plan.Choices, "name"); len(choices) != 0 {
		t.Errorf("the plan also says %+v, and the name is still to be chosen", choices)
	}
}

func TestErrorsNeverHaveAValue(t *testing.T) {
	t.Parallel()
	const value = "hunter2hunter2"
	for name, source := range map[string]compose.Source{
		"an option that is not valid": {File: "services: {web: {image: nginx, mem_limit: '${LIMIT}'}}", Found: env("LIMIT=" + value)},
		"an image":                    {File: "services: {web: {image: 'NOT ${IMAGE}'}}", Found: env("IMAGE=" + value)},
		"a path":                      {File: "services: {web: {image: nginx, volumes: ['/${FOLDER}:/data']}}", Found: env("FOLDER=" + value)},
		"a port":                      {File: "services: {web: {image: nginx, ports: ['${PORT}:80']}}", Found: env("PORT=" + value)},
		"an .env that is not valid":   {File: "services: {web: {image: nginx}}", Found: env("A=1\nB=\"" + value + "\nC")},
		"a Compose file":              {File: "services: {web: {image: nginx, environment: {A: \"" + value + "}}}"},
		"a command":                   {File: "services: {web: {image: nginx, command: 'run \"${WORD}'}}", Found: env("WORD=" + value)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			plan := convert(t, source, compose.Choices{})
			if len(plan.Stops) == 0 {
				t.Errorf("nothing stops the import")
			}
			if shown := fmt.Sprintf("%+v", plan); strings.Contains(shown, value) {
				t.Errorf("the plan shows the value: %s", shown)
			}
		})
	}
}
