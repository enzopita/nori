package test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
)

// runtimeArguments give an app every option about how it runs, runtimeOptions are the
// ones of its document, and runtimeShown is what a person reads.
var runtimeArguments = []string{
	"--user", "1000:1001", "--working-directory", "/data", "--memory", "256m", "--cpus", "1.5", "--processes", "100", "--shm-size", "1.5m",
	"--tmpfs", "/tmp:size=64m,mode=1777", "--tmpfs", "/cache", "--ulimit", "nofile=1024:2048", "--ulimit", "core=0", "--init", "--read-only",
	"--extra-host", "db.example:10.0.0.1", "--extra-host", "six:fd00::1", "--extra-host", "host.docker.internal:host-gateway",
	"--stop-signal", "SIGINT", "--stop-timeout", "1m30s",
}

const (
	runtimeOptions = `"user":"1000:1001","working_directory":"/data","memory":268435456,"cpus":1.5,"processes":100,"shm_size":1572864,` +
		`"tmpfs":[{"folder":"/tmp","size":67108864,"mode":"1777"},{"folder":"/cache"}],` +
		`"ulimits":[{"name":"nofile","soft":1024,"hard":2048},{"name":"core","soft":0,"hard":0}],"init":true,"read_only":true,` +
		`"extra_hosts":[{"name":"db.example","address":"10.0.0.1"},{"name":"six","address":"fd00::1"},{"name":"host.docker.internal","address":"host-gateway"}],` +
		`"stop_signal":"SIGINT","stop_timeout":"1m30s"`
	runtimeShown = `
Options:
  user: 1000:1001
  working_directory: /data
  memory: 256m
  cpus: 1.5
  processes: 100
  shm_size: 1536k
  tmpfs: /tmp:size=64m,mode=1777
  tmpfs: /cache
  ulimits: nofile=1024:2048
  ulimits: core=0:0
  init: true
  read_only: true
  extra_hosts: db.example:10.0.0.1
  extra_hosts: six:fd00::1
  extra_hosts: host.docker.internal:host-gateway
  stop_signal: SIGINT
  stop_timeout: 1m30s
`
)

func TestAppHasTheOptionsOfItsDocument(t *testing.T) {
	t.Parallel()
	s, admin, _ := startServerWithMachine(t)
	admin.createdApp("blog/web", runtimeArguments...)
	tool := newTool(t, s)
	if got, want := tool.document("web"), `{"image":"nginx:1.29",`+runtimeOptions+`}`; got != want {
		t.Errorf("the API shows the document %s, want %s", got, want)
	}
	if shown := admin.nori("", "app", "show", "blog/web").stdout; !strings.HasSuffix(shown, runtimeShown) {
		t.Errorf("app show printed %q, want it to end with %q", shown, runtimeShown)
	}

	response := tool.createWith("copy", tool.document("web"))
	answered := readAll(t, response)
	if response.StatusCode != http.StatusAccepted {
		t.Fatalf("the server answered %s: %s", response.Status, answered)
	}
	waitForSuccess(t, admin, answered)
	if got, want := tool.document("copy"), tool.document("web"); got != want {
		t.Errorf("the copy has the document %s, want %s", got, want)
	}
}

func TestOptionThatDoesNotMakeSenseIsRefused(t *testing.T) {
	t.Parallel()
	s, admin, web := startServerWithMachine(t)
	for name, test := range map[string]struct{ options, location, reason string }{
		"a user with a space":               {`"user":"hunter2 x"`, "user", "such as 1000"},
		"a user that is empty":              {`"user":""`, "user", "expected length >= 1"},
		"a user without an ID":              {`"user":"65536"`, "user", "0 to 65535"},
		"a group without an ID":             {`"user":"0:70000"`, "user", "0 to 65535"},
		"a folder that is relative":         {`"working_directory":"hunter2"`, "working_directory", "start with /"},
		"a folder that goes up":             {`"working_directory":"/a/../hunter2"`, "working_directory", "start with /"},
		"too little memory":                 {`"memory":6291455`, "memory", "6 MiB"},
		"no memory":                         {`"memory":0`, "memory", "expected number >= 1"},
		"memory that is a text":             {`"memory":"hunter2"`, "memory", "expected integer"},
		"too much memory":                   {`"memory":1125899906842625`, "memory", "1 PiB"},
		"too little of a CPU":               {`"cpus":0.009`, "cpus", "0.01"},
		"a CPU in too small parts":          {`"cpus":0.0125}`[:len(`"cpus":0.0125`)], "cpus", "three decimals"},
		"too many CPUs":                     {`"cpus":10001`, "cpus", "10000"},
		"no process":                        {`"processes":0`, "processes", "expected number >= 1"},
		"too many processes":                {`"processes":4194305`, "processes", "4194304"},
		"a negative shm_size":               {`"shm_size":-1`, "shm_size", "expected number >= 1"},
		"tmpfs in a folder that is not one": {`"tmpfs":[{"folder":"/"}]`, "tmpfs[0].folder", "start with /"},
		"tmpfs in a folder of the kernel":   {`"tmpfs":[{"folder":"/proc/x"}]`, "tmpfs[0].folder", "/proc"},
		"tmpfs with an unknown option":      {`"tmpfs":[{"folder":"/tmp","uid":1}]`, "tmpfs[0].uid", "does not know"},
		"tmpfs with a wrong mode":           {`"tmpfs":[{"folder":"/tmp","mode":"0999"}]`, "tmpfs[0].mode", "such as 1777"},
		"tmpfs twice in a folder":           {`"tmpfs":[{"folder":"/tmp"},{"folder":"/tmp"}]`, "tmpfs[1].folder", "something else"},
		"tmpfs in the place of a volume":    {`"tmpfs":[{"folder":"/hunter2"}],"volumes":[{"name":"data","folder":"/hunter2"}]`, "tmpfs[0].folder", "something else"},
		"an unknown limit":                  {`"ulimits":[{"name":"hunter2","soft":1,"hard":1}]`, "ulimits[0].name", "nofile"},
		"a limit twice":                     {`"ulimits":[{"name":"core","soft":1,"hard":1},{"name":"core","soft":1,"hard":1}]`, "ulimits[1].name", "twice"},
		"a limit above its maximum":         {`"ulimits":[{"name":"core","soft":2,"hard":1}]`, "ulimits[0].soft", "hard"},
		"a limit without end above one":     {`"ulimits":[{"name":"core","soft":-1,"hard":1}]`, "ulimits[0].soft", "hard"},
		"a negative limit":                  {`"ulimits":[{"name":"core","soft":-2,"hard":1}]`, "ulimits[0].soft", "expected number >= -1"},
		"a limit with half of it":           {`"ulimits":[{"name":"core","soft":1}]`, "ulimits[0]", "expected required property hard"},
		"a host with a wrong name":          {`"extra_hosts":[{"name":"hunter2 x","address":"10.0.0.1"}]`, "extra_hosts[0].name", "name of a host"},
		"a host at a name":                  {`"extra_hosts":[{"name":"db","address":"hunter2"}]`, "extra_hosts[0].address", "host-gateway"},
		"a host in a zone":                  {`"extra_hosts":[{"name":"db","address":"fe80::1%eth0"}]`, "extra_hosts[0].address", "host-gateway"},
		"a signal that does not exist":      {`"stop_signal":"SIGHUNTER2"`, "stop_signal", "such as SIGINT"},
		"a signal that stops nothing":       {`"stop_signal":"SIGSTOP"`, "stop_signal", "such as SIGINT"},
		"a time without a unit":             {`"stop_timeout":"30"`, "stop_timeout", "such as 1m30s"},
		"a time that is too short":          {`"stop_timeout":"500ms"`, "stop_timeout", "whole seconds"},
		"a time that is too long":           {`"stop_timeout":"1h1s"`, "stop_timeout", "one hour"},
		"one that Nori does not know":       {`"privileged":true`, "privileged", "does not know"},
		"init that is a text":               {`"init":"yes"`, "init", "expected boolean"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			response := newTool(t, s).createWith("web", `{"image":"nginx:1.29",`+test.options+`}`)
			checkRefusedOption(t, response, "body.document."+test.location, test.reason, "hunter2")
			if apps := admin.in(t).apps(); len(apps) != 0 {
				t.Errorf("the server has the apps %+v, want none", apps)
			}
			if traces := web.in(t).traces(); len(traces) != 0 {
				t.Errorf("the machine has %v, want nothing", traces)
			}
		})
	}
}

func TestOptionThatTheCommandDoesNotUnderstandIsRefused(t *testing.T) {
	t.Parallel()
	_, admin, _ := startServerWithMachine(t)
	for name, test := range map[string]struct {
		args             []string
		location, reason string
	}{
		"a size with a wrong unit":          {[]string{"--memory", "hunter2"}, "memory", "such as 512m"},
		"no size":                           {[]string{"--shm-size", "0"}, "shm_size", "such as 512m"},
		"a size with half of a byte":        {[]string{"--memory", "0.3k"}, "memory", "such as 512m"},
		"no CPU":                            {[]string{"--cpus", "0"}, "cpus", "0.01"},
		"no process":                        {[]string{"--processes", "0"}, "processes", "at least 1"},
		"an empty user":                     {[]string{"--user", ""}, "user", "empty"},
		"an empty time":                     {[]string{"--stop-timeout", ""}, "stop_timeout", "empty"},
		"tmpfs with an unknown option":      {[]string{"--tmpfs", "/tmp", "--tmpfs", "/x:hunter2=1"}, "tmpfs[1]", "size=64m"},
		"tmpfs with no size":                {[]string{"--tmpfs", "/tmp:size=0"}, "tmpfs[0]", "size=64m"},
		"a limit without a value":           {[]string{"--ulimit", "hunter2"}, "ulimits[0]", "nofile=1024:2048"},
		"a limit that is a text":            {[]string{"--ulimit", "nofile=hunter2"}, "ulimits[0]", "nofile=1024:2048"},
		"a host without an address":         {[]string{"--extra-host", "hunter2"}, "extra_hosts[0]", "name:address"},
		"what the API would refuse as well": {[]string{"--stop-signal", "hunter2"}, "stop_signal", "such as SIGINT"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := admin.in(t).createApp(append([]string{"blog/web", "--image", "nginx:1.29", "--json"}, test.args...)...)
			refused := parseFailure(t, r.stderr)
			if want := "invalid-request"; refused.Code != want {
				t.Errorf("the code is %q, want %q", refused.Code, want)
			}
			if got, want := locationsOf(refused), []string{"body.document." + test.location}; !slices.Equal(got, want) {
				t.Errorf("blames %q, want %q", got, want)
			}
			if !strings.Contains(refused.Error, test.reason) {
				t.Errorf("printed %q, want it to say %q", refused.Error, test.reason)
			}
			if strings.Contains(r.stderr, "hunter2") {
				t.Errorf("repeats the value: %s", r.stderr)
			}
		})
	}
}

// Podman would ignore each of these limits, or give the app a lower one, and say nothing.
func TestLimitThatTheMachineCannotApplyIsRefused(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		info   string // what Podman says of the machine
		args   []string
		reason string
	}{
		"of memory":                {`{"host":{"cgroupManager":"systemd","cgroupControllers":["cpu","pids"]}}`, []string{"--memory", "256m"}, "cannot limit the memory of an app"},
		"of CPU":                   {`{"host":{"cgroupManager":"systemd","cgroupControllers":["memory","pids"]}}`, []string{"--cpus", "1"}, "cannot limit the CPUs of an app"},
		"of processes":             {`{"host":{"cgroupManager":"systemd","cgroupControllers":["cpu","memory"]}}`, []string{"--processes", "9"}, "cannot limit the processes of an app"},
		"without the message bus":  {`{"host":{"cgroupManager":"cgroupfs","cgroupControllers":["cpu","memory","pids"]}}`, []string{"--memory", "256m"}, "cannot limit the memory of an app"},
		"above the one of systemd": {"", []string{"--ulimit", "nofile=1024:524289"}, "nofile above 524288"},
		"without end":              {"", []string{"--ulimit", "memlock=-1"}, "memlock above 8388608"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin, web := startServerWithMachine(t)
			if test.info != "" {
				web.write(web.home+"/info.json", test.info, 0o600)
			}
			r := admin.createApp(append([]string{"blog/web", "--image", "nginx:1.29"}, test.args...)...)
			if r.exitCode != exitNotDone {
				t.Errorf("app create exited with %d, want %d", r.exitCode, exitNotDone)
			}
			if !strings.Contains(r.stderr, test.reason) {
				t.Errorf("app create printed %q, want it to say %q", r.stderr, test.reason)
			}
			if strings.Contains(r.stderr, "Downloading") {
				t.Errorf("app create printed %q, want it to download nothing", r.stderr)
			}
			if traces := web.traces(); len(traces) != 0 {
				t.Errorf("the machine has %v, want nothing", traces)
			}
		})
	}
}

// Linux gives the variables and the arguments a quarter of the stack.
func TestSmallStackLeavesLessRoomForVariables(t *testing.T) {
	t.Parallel()
	s, admin, _ := startServerWithMachine(t)
	document := func(stack, together int) string {
		return encode(t, map[string]any{
			"image": "nginx:1.29", "variables": largeVariables("x", together),
			"ulimits": []map[string]any{{"name": "stack", "soft": stack, "hard": -1}},
		})
	}
	const mebibyte = 1 << 20
	for name, test := range map[string]struct {
		document string
		accepted bool
	}{
		"as many as fit":                 {document(4*mebibyte, mebibyte/2), true},
		"one byte more":                  {document(4*mebibyte, mebibyte/2+1), false},
		"as many as fit in the smallest": {document(65536, 65536), true},
		"one byte more in the smallest":  {document(65536, 65537), false},
		"a stack without end":            {document(-1, mebibyte), true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			response := newTool(t, s).createWith(strings.ReplaceAll(name, " ", "-"), test.document)
			if !test.accepted {
				checkRefusedOption(t, response, "body.document.variables", "the limit of the stack", "")
				return
			}
			answered := readAll(t, response)
			if response.StatusCode != http.StatusAccepted {
				t.Fatalf("the server answered %s: %s", response.Status, answered)
			}
			waitForSuccess(t, admin.in(t), answered)
		})
	}
}

// Each part is within its own limit, and systemd would ignore the line that has them all.
func TestAppThatIsTooLargeForSystemdIsNotCreated(t *testing.T) {
	t.Parallel()
	s, admin, web := startServerWithMachine(t)
	variables := map[string]string{}
	for i := range 1000 {
		variables[fmt.Sprintf("V%0254d", i)] = "a\r\nb" // which needs a secret of Podman
	}
	var files []configurationFile
	var tmpfs []map[string]string
	for i := range 100 {
		files = append(files, configurationFile{Path: fmt.Sprintf("/f%01022d", i)})
		tmpfs = append(tmpfs, map[string]string{"folder": fmt.Sprintf("/t%01022d", i)})
	}
	response := newTool(t, s).createWith("web", encode(t, map[string]any{
		"image": "nginx:1.29", "command": []string{argumentOf(growsInJSON, largestCommand)}, "variables": variables, "files": files, "tmpfs": tmpfs,
	}))
	answered := readAll(t, response)
	if response.StatusCode != http.StatusAccepted {
		t.Fatalf("the server answered %s: %.300s", response.Status, answered)
	}
	var started appOperation
	if err := json.Unmarshal([]byte(answered), &started); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the operation ends", func() bool { return admin.operation(started.ID).Result != "running" })
	ended := admin.operation(started.ID)
	if ended.Result != "failed" {
		t.Errorf("the operation has %s, want failed", ended.Result)
	}
	if want := "too large together for systemd"; !strings.Contains(ended.Reason, want) {
		t.Errorf("the operation failed because %q, want it to say %q", ended.Reason, want)
	}
	if traces := web.traces(); len(traces) != 0 {
		t.Errorf("the machine has %v, want nothing", traces)
	}
}
