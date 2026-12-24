package compose_test

import (
	"encoding/json"
	"maps"
	"reflect"
	"strings"
	"testing"

	"github.com/enzopita/nori/internal/app"
	"github.com/enzopita/nori/internal/compose"
)

// checkDocument fails unless an app of a plan is created with a document.
func checkDocument(t *testing.T, plan compose.Plan, name string, want app.Document) {
	t.Helper()
	got := appOf(t, plan, name).Created
	if got.Is(want) {
		return
	}
	gotText, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	wantText, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	t.Errorf("%s is created with\n%s\nwant\n%s", name, gotText, wantText)
}

// everyOption is a Compose file whose app web has every option that an app can have.
func everyOption() compose.Source {
	const file = `
services:
  web:
    image: ghcr.io/owner/site:${TAG}
    entrypoint: ["/entry", "a b"]
    command: serve --key ${API_KEY} --name "$${NAME}"
    environment: {HOST: "${HOST}", DATABASE_URL: "postgres://app:${DB_PASSWORD}@db/app", TEMPLATE: "$${HOST}"}
    secrets: [{source: tls_key, target: /etc/tls.key, uid: "70", gid: "71", mode: 0400}]
    ports: ["8080:80"]
    user: "1000:1000"
    working_dir: /app
    mem_limit: 512m
    cpus: 0.1
    pids_limit: 200
    shm_size: 1gb
    tmpfs: ["/run:size=64m,mode=1777"]
    ulimits: {nofile: {soft: 1024, hard: 2048}}
    init: true
    read_only: true
    extra_hosts: ["host.docker.internal:host-gateway"]
    stop_signal: SIGINT
    stop_grace_period: 1m30s
    volumes: ["data:/data", "./app.conf:/etc/app.conf:ro"]
    healthcheck: {test: [CMD, check, "${API_KEY}"], interval: 10s, timeout: 5s, retries: 5, start_period: 1m}
    depends_on: {db: {condition: service_healthy}, cache: {condition: service_started}}
  db: {image: postgres, healthcheck: {test: pg_isready}}
  cache: {image: redis, healthcheck: {disable: true}}
volumes: {data: }
secrets: {tls_key: {file: ./tls.key}}
`
	src := source(file, map[string]string{"app.conf": "a=${TEXT}", "tls.key": "the key"})
	src.Found[".env"] = envFile("TAG=2\nHOST=blog\nAPI_KEY=hunter2hunter2\nDB_PASSWORD=correcthorse")
	return src
}

func TestAppsAreCreatedWithTheirWholeDocument(t *testing.T) {
	t.Parallel()
	plan := planOf(t, everyOption(), compose.Choices{})

	checkDocument(t, plan, "web", app.Document{
		Image:            "ghcr.io/owner/site:2",
		Entrypoint:       []string{"/entry", "a b"},
		Command:          []string{"serve", "--key", "${API_KEY}", "--name", "$${NAME}"},
		Variables:        map[string]string{"HOST": "blog", "DATABASE_URL": "postgres://app:${DB_PASSWORD}@db/app", "TEMPLATE": "$${HOST}"},
		SecretFiles:      []app.SecretFile{{Secret: "tls_key", Path: "/etc/tls.key", User: 70, Group: 71, Mode: "0400"}},
		Ports:            []app.Port{{Container: 80, Machine: 8080}},
		User:             "1000:1000",
		WorkingDirectory: "/app",
		Memory:           512 << 20,
		CPUs:             0.1,
		Processes:        200,
		ShmSize:          1 << 30,
		Tmpfs:            []app.Tmpfs{{Folder: "/run", Size: 64 << 20, Mode: "1777"}},
		Ulimits:          []app.Ulimit{{Name: "nofile", Soft: 1024, Hard: 2048}},
		Init:             true,
		ReadOnly:         true,
		ExtraHosts:       []app.ExtraHost{{Name: "host.docker.internal", Address: "host-gateway"}},
		StopSignal:       "SIGINT",
		StopTimeout:      "1m30s",
		Files:            []app.File{{Path: "/etc/app.conf", Content: "a=${TEXT}"}},
		Volumes:          []app.UsedVolume{{Name: "data", Folder: "/data"}},
		HealthCheck: &app.HealthCheck{
			Test: []string{"CMD", "check", "${API_KEY}"}, Interval: "10s", Timeout: "5s", StartPeriod: "1m0s", Retries: 5,
		},
		Dependencies: []app.Dependency{{App: "cache", Until: app.UntilStarted}, {App: "db", Until: app.UntilHealthy}},
	})
	checkDocument(t, plan, "db", app.Document{Image: "postgres", HealthCheck: &app.HealthCheck{Test: []string{"CMD-SHELL", "pg_isready"}}})
	checkDocument(t, plan, "cache", app.Document{Image: "redis", HealthCheck: &app.HealthCheck{Disabled: true}})
}

func TestPlanShowsEveryOptionThatAnAppIsCreatedWith(t *testing.T) {
	t.Parallel()
	plan := planOf(t, everyOption(), compose.Choices{})

	web := appOf(t, plan, "web")
	want := web.Created.Document
	want.Image = "ghcr.io/owner/site:${TAG}"
	want.Variables = maps.Clone(want.Variables)
	want.Variables["HOST"] = "${HOST}"
	want.Files = []app.File{{Path: "/etc/app.conf"}}
	if !reflect.DeepEqual(web.Shown, want) {
		t.Errorf("the plan shows\n%+v\nwant\n%+v", web.Shown, want)
	}
}

// Whoever approves a plan has to see which port opens, and whoever can read the project sees
// these numbers in the app. The text of the .env stays hidden, as it can be a password.
func TestPlanShowsTheNumbersOfTheEnv(t *testing.T) {
	t.Parallel()
	const file = `
services:
  web:
    image: nginx
    ports: ["${N}:${N}"]
    mem_limit: ${N}m
    cpus: ${N}
    pids_limit: ${N}
    shm_size: ${N}m
    tmpfs: ["/run:size=${N}m"]
    ulimits: {nofile: {soft: "${N}", hard: "${N}"}}
    init: ${YES}
    read_only: ${YES}
    security_opt: ["no-new-privileges=${NO}"]
    stop_grace_period: ${N}s
    healthcheck: {test: check, interval: "${N}s", timeout: "${N}s", retries: "${N}", start_period: "${N}s"}
    configs: [{source: conf, target: /conf, mode: "${MODE}"}]
    secrets: [{source: key, target: /key, uid: "${N}", gid: "${N}", mode: "${MODE}"}]
configs: {conf: {content: a}}
secrets: {key: {content: hunter2hunter2}}
`
	plan := planOf(t, compose.Source{File: file, Found: env("N=90\nYES=true\nNO=false\nMODE=0500")}, compose.Choices{})

	want := app.Document{
		Image:             "nginx",
		Ports:             []app.Port{{Container: 90, Machine: 90}},
		Memory:            90 << 20,
		CPUs:              90,
		Processes:         90,
		ShmSize:           90 << 20,
		Tmpfs:             []app.Tmpfs{{Folder: "/run", Size: 90 << 20}},
		Ulimits:           []app.Ulimit{{Name: "nofile", Soft: 90, Hard: 90}},
		Init:              true,
		ReadOnly:          true,
		GainNewPrivileges: true,
		StopTimeout:       "1m30s",
		HealthCheck: &app.HealthCheck{
			Test: []string{"CMD-SHELL", "check"}, Interval: "1m30s", Timeout: "1m30s", StartPeriod: "1m30s", Retries: 90,
		},
		Files:       []app.File{{Path: "/conf", Executable: true}},
		SecretFiles: []app.SecretFile{{Secret: "key", Path: "/key", User: 90, Group: 90, Mode: "0500"}},
	}
	if shown := appOf(t, plan, "web").Shown; !reflect.DeepEqual(shown, want) {
		t.Errorf("the plan shows\n%+v\nwant\n%+v", shown, want)
	}
}

// The plan says that a file without a mode has the usual one, with which everyone can read it.
func TestPlanShowsThatNobodyCanReadASecret(t *testing.T) {
	t.Parallel()
	const file = "{services: {web: {image: nginx, secrets: [{source: a, mode: 0}]}}, secrets: {a: {file: ./a}}}"
	plan := planOf(t, source(file, map[string]string{"a": "a"}), compose.Choices{})
	files := appOf(t, plan, "web").Shown.SecretFiles
	if len(files) != 1 {
		t.Fatalf("the plan shows the files %+v, want one", files)
	}
	if got, want := files[0].Mode, "0000"; got != want {
		t.Errorf("the plan shows the mode %q, want %q", got, want)
	}
}

func TestAppsAreCreatedWithWhatTheEnvDecides(t *testing.T) {
	t.Parallel()
	off := &app.HealthCheck{Disabled: true}
	for name, test := range map[string]struct {
		service, value string // what web has besides its image, and V
		want           app.Document
	}{
		"a check that is on":                 {"healthcheck: {test: ping, interval: 5s, disable: '${V}'}", "false", app.Document{HealthCheck: &app.HealthCheck{Test: []string{"CMD-SHELL", "ping"}, Interval: "5s"}}},
		"a check that is off":                {"healthcheck: {test: ping, interval: 5s, disable: '${V}'}", "true", app.Document{HealthCheck: off}},
		"a check that is off without a test": {"healthcheck: {interval: 5s, disable: '${V}'}", "true", app.Document{HealthCheck: off}},
		"the check of the image":             {"healthcheck: {disable: '${V}'}", "false", app.Document{}},
		"no check of the image":              {"healthcheck: {disable: '${V}'}", "true", app.Document{HealthCheck: off}},
		"a test that is NONE":                {"healthcheck: {test: ['${V}']}", "NONE", app.Document{HealthCheck: off}},
		"a test without a shell":             {"healthcheck: {test: ['${V}', ping, a]}", "CMD", app.Document{HealthCheck: &app.HealthCheck{Test: []string{"CMD", "ping", "a"}}}},
		"a test with a shell":                {"healthcheck: {test: ['${V}', ping, a]}", "CMD-SHELL", app.Document{HealthCheck: &app.HealthCheck{Test: []string{"CMD", "/bin/sh", "-c", "ping", "a"}}}},
		"a job with a check that is on":      {"restart: 'no', healthcheck: {test: ping, disable: '${V}'}", "false", app.Document{Job: true}},
		"a job with a check that is off":     {"restart: 'no', healthcheck: {test: ping, disable: '${V}'}", "true", app.Document{Job: true}},
		"new privileges":                     {"security_opt: ['no-new-privileges:${V}']", "false", app.Document{GainNewPrivileges: true}},
		"no new privileges":                  {"security_opt: ['no-new-privileges:${V}']", "true", app.Document{}},
		"memory without a size":              {"volumes: [{type: tmpfs, target: /run, tmpfs: {size: '${V}'}}]", "0", app.Document{Tmpfs: []app.Tmpfs{{Folder: "/run"}}}},
		"memory with a size":                 {"volumes: [{type: tmpfs, target: /run, tmpfs: {size: '${V}'}}]", "1048576", app.Document{Tmpfs: []app.Tmpfs{{Folder: "/run", Size: 1 << 20}}}},
		"memory without a mode":              {"volumes: [{type: tmpfs, target: /run, tmpfs: {mode: '${V}'}}]", "0", app.Document{Tmpfs: []app.Tmpfs{{Folder: "/run"}}}},
		"memory with an option of Podman":    {"tmpfs: '/run:${V}'", "rw", app.Document{Tmpfs: []app.Tmpfs{{Folder: "/run"}}}},
		"memory with a mode as an option":    {"tmpfs: '/run:${V}'", "mode=700", app.Document{Tmpfs: []app.Tmpfs{{Folder: "/run", Mode: "700"}}}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			plan := planOf(t, compose.Source{File: "services: {web: {image: nginx, " + test.service + "}}", Found: env("V=" + test.value)}, compose.Choices{})
			test.want.Image = "nginx"
			checkDocument(t, plan, "web", test.want)
		})
	}
}

func TestSecretsOfACheckThatTheEnvTurnsOffAreNotOfTheProject(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]string{
		"where one can be":           "'ping ${PASSWORD}'",
		"in the name of the program": "[CMD, '${PASSWORD}']",
		"right after a $":            "'ping $$${PASSWORD}'",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			file := "services: {web: {image: nginx, healthcheck: {test: " + test + ", disable: '${V}'}}}"
			plan := planOf(t, compose.Source{File: file, Found: env("PASSWORD=correct-horse\nV=true")}, compose.Choices{})
			checkDocument(t, plan, "web", app.Document{Image: "nginx", HealthCheck: &app.HealthCheck{Disabled: true}})
			if len(plan.Secrets) != 0 {
				t.Errorf("the project would have the secrets %+v, want none", plan.Secrets)
			}
		})
	}
}

func TestWhatNoDocumentCanHaveStopsTheImport(t *testing.T) {
	t.Parallel()
	large := strings.Repeat("a", 128<<10)
	for name, test := range map[string]struct {
		service string // what the service web has besides an image
		want    finding
	}{
		"a time of a check":           {"healthcheck: {test: check, interval: 500ms}", finding{"web", "healthcheck.interval", "whole seconds", ""}},
		"a time to start":             {"healthcheck: {test: check, start_period: 48h}", finding{"web", "healthcheck.start_period", "1 day", ""}},
		"attempts of a check":         {"healthcheck: {test: check, retries: 2000}", finding{"web", "healthcheck.retries", "1000", ""}},
		"a check without a program":   {"healthcheck: {test: [CMD]}", finding{"web", "healthcheck.test", "CMD with a program", ""}},
		"the owner of a secret":       {"secrets: [{source: a, uid: nobody}]", finding{"web", "secrets", "number of a user", ""}},
		"the mode of a secret":        {"secrets: [{source: a, mode: 04755}]", finding{"web", "secrets", "not a mode", ""}},
		"the path of a secret":        {"secrets: [{source: a, target: '/a b'}]", finding{"web", "secrets", "cannot have spaces", ""}},
		"a large secret in a command": {"command: ['${A_KEY:-" + large + "}']", finding{"web", "command", "more than 128 KiB", ""}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			file := "{services: {web: {image: nginx, " + test.service + "}}, secrets: {a: {file: ./a}}}"
			plan := convert(t, source(file, map[string]string{"a": "a"}), compose.Choices{})
			if !test.want.isIn(plan.Stops) {
				t.Errorf("the import is stopped by %.300s, want %+v", plan.Stops, test.want)
			}
		})
	}
}
