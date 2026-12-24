package compose_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/enzopita/nori/internal/compose"
)

func TestOptionThatNoAppCanHaveStopsTheImport(t *testing.T) {
	t.Parallel()
	large := strings.Repeat("a", 128<<10)
	for name, test := range map[string]struct {
		service string // what the service web has besides an image
		want    finding
	}{
		"a user":                          {"user: 'a b'", finding{"web", "user", "not a user", ""}},
		"a user ID":                       {"user: '100000'", finding{"web", "user", "65535", ""}},
		"a folder that is not whole":      {"working_dir: app", finding{"web", "working_dir", "start with /", ""}},
		"a folder with a space":           {"working_dir: '/a b'", finding{"web", "working_dir", "spaces", ""}},
		"memory":                          {"mem_limit: 1m", finding{"web", "mem_limit", "6 MiB", ""}},
		"memory of deploy":                {"deploy: {resources: {limits: {memory: 1m}}}", finding{"web", "deploy.resources.limits.memory", "6 MiB", ""}},
		"CPUs":                            {"cpus: 0.001", finding{"web", "cpus", "0.01", ""}},
		"CPUs of deploy":                  {"deploy: {resources: {limits: {cpus: '0.001'}}}", finding{"web", "deploy.resources.limits.cpus", "0.01", ""}},
		"processes":                       {"pids_limit: 5000000", finding{"web", "pids_limit", "4194304", ""}},
		"processes of deploy":             {"deploy: {resources: {limits: {pids: 5000000}}}", finding{"web", "deploy.resources.limits.pids", "4194304", ""}},
		"a signal":                        {"stop_signal: SIGSTOP", finding{"web", "stop_signal", "not a signal", ""}},
		"a time to stop":                  {"stop_grace_period: 2h", finding{"web", "stop_grace_period", "one hour", ""}},
		"a limit that Linux has not":      {"ulimits: {files: 1}", finding{"web", "ulimits.files", "not a limit that Linux has", ""}},
		"a limit above the other":         {"ulimits: {nofile: {soft: 2, hard: 1}}", finding{"web", "ulimits.nofile", "more than the hard limit", ""}},
		"the address of a host":           {"extra_hosts: ['db:web']", finding{"web", "extra_hosts", "not an IP address", ""}},
		"a capability to add":             {"cap_add: [KILL, NET]", finding{"web", "cap_add", "not a capability that Linux has", ""}},
		"a capability to drop":            {"cap_drop: [NET]", finding{"web", "cap_drop", "not a capability that Linux has", ""}},
		"a capability added and dropped":  {"cap_add: [cap_kill], cap_drop: [KILL]", finding{"web", "cap_drop", "also adds this capability", ""}},
		"the folder of a volume":          {"volumes: ['data:/proc/x']", finding{"web", "volumes", "belong to Linux", ""}},
		"a folder in memory":              {"tmpfs: /proc/x", finding{"web", "tmpfs", "belong to Linux", ""}},
		"an option in memory":             {"tmpfs: '/x:uid=1000'", finding{"web", "tmpfs", "only size and mode", ""}},
		"a size in memory":                {"tmpfs: '/x:size=50%'", finding{"web", "tmpfs", "not a size", ""}},
		"a mode in memory":                {"tmpfs: '/x:mode=9'", finding{"web", "tmpfs", "not a mode", ""}},
		"an argument":                     {"command: [" + large + "]", finding{"web", "command", "more than 128 KiB", ""}},
		"an argument of the entrypoint":   {"entrypoint: [x, " + large + "]", finding{"web", "entrypoint", "more than 128 KiB", ""}},
		"a file where a folder has to be": {"configs: [{source: a, target: /x}], tmpfs: /x/y", finding{"web", "", "a file is not a folder", ""}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			plan := convert(t, source("{services: {web: {image: nginx, "+test.service+"}}, configs: {a: {content: a}}, volumes: {data: }}", nil), compose.Choices{})
			if len(plan.Stops) != 1 {
				t.Errorf("the import has %d stops, want one", len(plan.Stops))
			}
			if !test.want.isIn(plan.Stops) {
				t.Errorf("the import is stopped by %.300s, want %+v", fmt.Sprintf("%+v", plan.Stops), test.want)
			}
		})
	}
}

func TestOptionsThatDockerWritesInAnotherWay(t *testing.T) {
	t.Parallel()
	const file = `
services:
  web:
    image: nginx
    working_dir: /app/
    tmpfs: ["/run/:rw,noexec,nosuid,nodev,size=1g,mode=01777"]
    volumes: ["./a:/etc//a"]
    cap_add: [cap_net_admin, SYS_TIME]
    cap_drop: [all]
`
	document := appOf(t, planOf(t, source(file, map[string]string{"a": "a"}), compose.Choices{}), "web").Document
	for option, values := range map[string][2]any{
		"working directory": {document.WorkingDirectory, "/app"},
		"folder in memory":  {document.Tmpfs[0].Folder, "/run"},
		"size":              {document.Tmpfs[0].Size.Value, 1 << 30},
		"mode":              {document.Tmpfs[0].Mode, "1777"},
		"config file":       {document.Files[0].Path, "/etc/a"},
		"more capabilities": {document.AddCapabilities, "[NET_ADMIN SYS_TIME]"},
		"less capabilities": {document.DropCapabilities, "[ALL]"},
	} {
		t.Run(option, func(t *testing.T) {
			t.Parallel()
			if got, want := fmt.Sprint(values[0]), fmt.Sprint(values[1]); got != want {
				t.Errorf("it is %s, want %s", got, want)
			}
		})
	}
}

func TestSizeInMemoryFromTheEnvIsHidden(t *testing.T) {
	t.Parallel()
	const file = "services: {web: {image: nginx, tmpfs: '/run:size=${SIZE}'}}"
	document := appOf(t, planOf(t, compose.Source{File: file, Found: env("SIZE=64m")}, compose.Choices{}), "web").Document
	size := document.Tmpfs[0].Size
	if size.Value != 64<<20 {
		t.Errorf("the size is %d, want 64 MiB", size.Value)
	}
	if got := fmt.Sprint(size.Given); got != "[SIZE]" {
		t.Errorf("the size comes from %s, want [SIZE]", got)
	}
}

func TestNoLimitOfProcessesIsADifference(t *testing.T) {
	t.Parallel()
	plan := planOf(t, source("services: {web: {image: nginx, pids_limit: -1}}", nil), compose.Choices{})
	if want := (finding{"web", "pids_limit", "2048", ""}); !want.isIn(plan.Differences) {
		t.Errorf("the differences are %+v, want %+v", plan.Differences, want)
	}
}

func TestCommandWithoutAValueIsOnlyMissingIt(t *testing.T) {
	t.Parallel()
	plan := convert(t, source("services: {web: {image: nginx, entrypoint: ['${PROGRAM}']}}", nil), compose.Choices{})
	if len(plan.Stops) != 0 {
		t.Errorf("the import is stopped by %+v, want only the value that is missing", plan.Stops)
	}
}
