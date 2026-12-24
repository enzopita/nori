package test

import (
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/enzopita/nori/test/hostile"
)

// appPort is what nori says about a port of an app. In a document it has no address,
// and no port of the machine unless a person chose it.
type appPort struct {
	Container int    `json:"container"`
	Machine   int    `json:"machine"`
	Address   string `json:"address"`
}

// Nori chooses ports from these, which the guide says.
const (
	firstChosenPort = 20000
	lastChosenPort  = 29999
)

func TestNoriChoosesAPortThatItsDocumentDoesNotHave(t *testing.T) {
	t.Parallel()
	_, admin, _ := startServerWithMachine(t)

	created := admin.createdApp("blog/web", "--port", "80")
	if want := []appPort{{Container: 80}}; !slices.Equal(created.Document.Ports, want) {
		t.Errorf("the document has the ports %+v, want only what was written, %+v", created.Document.Ports, want)
	}
	if len(created.Ports) != 1 {
		t.Fatalf("the app has the ports %+v, want one", created.Ports)
	}
	port := created.Ports[0]
	if port.Container != 80 {
		t.Errorf("the port of the container is %d, want 80", port.Container)
	}
	if port.Machine < firstChosenPort {
		t.Errorf("the port of the machine is %d, want at least %d", port.Machine, firstChosenPort)
	}
	if port.Machine > lastChosenPort {
		t.Errorf("the port of the machine is %d, want at most %d", port.Machine, lastChosenPort)
	}
	if want := fmt.Sprintf("127.0.0.1:%d", port.Machine); port.Address != want {
		t.Errorf("the address is %q, want %q", port.Address, want)
	}
	if listed := admin.apps(); len(listed) != 1 {
		t.Fatalf("the list has %+v, want one app", listed)
	} else if !slices.Equal(listed[0].Ports, created.Ports) {
		t.Errorf("the list has the app with the ports %+v, want %+v", listed[0].Ports, created.Ports)
	}
	table := admin.nori("", "app", "list").stdout
	if want := fmt.Sprintf(" 127.0.0.1:%d->80\n", port.Machine); !strings.Contains(table, want) {
		t.Errorf("the list for a person does not have %q:\n%s", want, table)
	}
}

// freePort returns a port of this computer that nothing uses. Linux gives none of
// these to outgoing connections, and Nori does not choose them. It never listens on the
// port, because a process that another test starts at that moment would keep it.
func freePort(t *testing.T) int {
	t.Helper()
	for range 100 {
		port := 10000 + rand.IntN(10000)
		if isFree(t, port) {
			return port
		}
	}
	t.Fatal("this computer has no free port from 10000 to 19999")
	return 0
}

// isFree reports whether nothing listens on a port of any address of this computer.
func isFree(t *testing.T, port int) bool {
	t.Helper()
	socket, err := unix.Socket(unix.AF_INET, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(socket)
	if err := unix.SetsockoptInt(socket, unix.SOL_SOCKET, unix.SO_REUSEADDR, 1); err != nil {
		t.Fatal(err)
	}
	return unix.Bind(socket, &unix.SockaddrInet4{Port: port}) == nil
}

func TestAnswerShowsHowToOpenTheAppFromAnotherComputer(t *testing.T) {
	t.Parallel()
	_, admin, _ := startServerWithMachine(t)
	first, second := freePort(t), freePort(t)

	r := admin.createApp("blog/web", "--image", "nginx:1.29", "--port", fmt.Sprintf("%d:80", first), "-p", fmt.Sprintf("%d:443", second))
	if r.exitCode != 0 {
		t.Fatalf("app create exited with %d: %s", r.exitCode, r.stderr)
	}
	tunnel := fmt.Sprintf("ssh -N -L %d:127.0.0.1:%[1]d -L %d:127.0.0.1:%[2]d web", first, second)
	want := fmt.Sprintf(`Created the app blog/web on web, and it is running
Port 80 of the app answers at 127.0.0.1:%d, only on web itself
Port 443 of the app answers at 127.0.0.1:%d, only on web itself
To open it on another computer, keep this running there, and use 127.0.0.1:%[1]d and 127.0.0.1:%[2]d:
  %[3]s
Instead of web, ssh can need your user and the address of that machine, such as you@192.0.2.10
`, first, second, tunnel)
	if r.stdout != want {
		t.Errorf("app create printed:\n%s\nwant:\n%s", r.stdout, want)
	}
	shown := admin.nori("", "app", "show", "blog/web").stdout
	for _, want := range []string{
		fmt.Sprintf("\nPorts:    127.0.0.1:%d->80, 127.0.0.1:%d->443\n", first, second),
		"\nTunnel:   " + tunnel + "\n",
	} {
		if !strings.Contains(shown, want) {
			t.Errorf("app show does not have %q:\n%s", want, shown)
		}
	}
}

func TestTunnelNeedsNoPortThatAComputerKeepsForRoot(t *testing.T) {
	t.Parallel()
	c := newComputer(t)
	const shownApp = `{"id":"abcdefghijkl","project":"blog","name":"web","machine":"web","state":"running","document":{"image":"nginx"},"ports":[
			{"container":80,"machine":80,"address":"127.0.0.1:80"},
			{"container":8080,"machine":8080,"address":"127.0.0.1:8080"},
			{"container":443,"machine":443,"address":"127.0.0.1:443"}]}`
	c.signInToStandIn(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, shownApp) //nolint:errcheck // the command fails without it
	})
	shown := c.nori("", "app", "show", "blog/web").stdout
	if want := "\nTunnel:   ssh -N -L 8081:127.0.0.1:80 -L 8080:127.0.0.1:8080 -L 8443:127.0.0.1:443 web\n"; !strings.Contains(shown, want) {
		t.Errorf("app show does not have %q:\n%s", want, shown)
	}
}

func TestPortIsRefusedUnlessItIsOneOfTheLoopbackAddress(t *testing.T) {
	t.Parallel()
	_, admin, _ := startServerWithMachine(t)
	for name, test := range map[string]struct {
		ports          []string
		code, location string
	}{
		"on every address":              {[]string{"0.0.0.0:8080:80"}, "invalid-command", ""},
		"on another address":            {[]string{"192.0.2.1:8080:80"}, "invalid-command", ""},
		"on an address of IPv6":         {[]string{"[::]:8080:80"}, "invalid-command", ""},
		"over UDP":                      {[]string{"8080:80/udp"}, "invalid-command", ""},
		"of no number":                  {[]string{"http"}, "invalid-command", ""},
		"of a whole range":              {[]string{"8000-8010:80"}, "invalid-command", ""},
		"that is empty":                 {[]string{""}, "invalid-command", ""},
		"without the one of the app":    {[]string{"8080:"}, "invalid-command", ""},
		"with a zero for the machine":   {[]string{"0:80"}, "invalid-command", ""},
		"with a zero for the app":       {[]string{"0"}, "invalid-request", "body.document.ports[0].container"},
		"after the last one of the app": {[]string{"80", "65536"}, "invalid-request", "body.document.ports[1].container"},
		"after the last one":            {[]string{"65536:80"}, "invalid-request", "body.document.ports[0].machine"},
		"that root keeps":               {[]string{"79:80"}, "invalid-request", "body.document.ports[0].machine"},
		"of the app twice":              {[]string{"80", "443", "80"}, "invalid-request", "body.document.ports[2].container"},
		"of the machine twice":          {[]string{"8080:80", "8080:443"}, "invalid-request", "body.document.ports[1].machine"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			args := []string{"blog/web", "--image", "nginx:1.29", "--json"}
			for _, port := range test.ports {
				args = append(args, "--port", port)
			}
			refused := parseFailure(t, admin.in(t).createApp(args...).stderr)
			if refused.Code != test.code {
				t.Errorf("the code is %q, want %q", refused.Code, test.code)
			}
			if got := strings.Join(locationsOf(refused), " "); got != test.location {
				t.Errorf("blames %q, want %q", got, test.location)
			}
		})
	}
}

func TestDocumentHasNoOtherAddressForAPort(t *testing.T) {
	t.Parallel()
	s, admin, _ := startServerWithMachine(t)
	body := `{"name":"web","document":{"image":"nginx","ports":[{"container":80,"address":"0.0.0.0"}]}}`
	response := newTool(t, s).send(http.MethodPost, "/api/v1/projects/blog/apps", "Bearer "+s.token(), strings.NewReader(body))
	refused := parseFailure(t, readAll(t, response))
	if got, want := locationsOf(refused), []string{"body.document.ports[0].address"}; !slices.Equal(got, want) {
		t.Errorf("blames %q, want %q", got, want)
	}
	if apps := admin.apps(); len(apps) != 0 {
		t.Errorf("the server has the apps %+v, want none", apps)
	}
}

func TestPortOfAnotherAppIsRefused(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		covers string // the whole installation, if it is empty
		says   string
	}{
		"with its name, for whoever sees it":   {"", "the app shop/web has it"},
		"without a hint, for whoever does not": {"blog", "something else on the machine has it"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, admin, web := startServerWithMachine(t)
			admin.createProject("shop")
			port := fmt.Sprintf("%d:80", freePort(t))
			admin.createdApp("shop/web", "--port", port)
			token := admin.createToken("other", "admin")
			if test.covers != "" {
				token = admin.createProjectToken("client", "admin", test.covers)
			}
			left, start := web.traces(), len(admin.auditLog())

			r := signedInWith(t, token, s).createApp("blog/web", "--image", "nginx:1.29", "--port", "443", "--port", port, "--json")
			if r.exitCode != exitConflict {
				t.Errorf("app create exited with %d, want %d", r.exitCode, exitConflict)
			}
			refused := parseFailure(t, r.stderr)
			if want := "in-use"; refused.Code != want {
				t.Errorf("the code is %q, want %q", refused.Code, want)
			}
			if got, want := locationsOf(refused), []string{"body.document.ports[1].machine"}; !slices.Equal(got, want) {
				t.Errorf("blames %q, want %q", got, want)
			}
			if !strings.Contains(refused.Error, test.says) {
				t.Errorf("it printed %q, want it to say %q", refused.Error, test.says)
			}
			if test.covers != "" && strings.Contains(r.stderr, "shop") {
				t.Errorf("it tells of a project that the access token does not cover: %s", r.stderr)
			}
			if apps := admin.apps(); len(apps) != 1 {
				t.Errorf("the server has the apps %+v, want only the first one", apps)
			}
			if now := web.traces(); !slices.Equal(now, left) {
				t.Errorf("the machine has %q, want what it had, %q", now, left)
			}
			entries := admin.auditLog()[start:]
			if len(entries) != 1 {
				t.Fatalf("the audit log has %+v, want one", entries)
			}
			if entries[0].Action != "create-app" {
				t.Errorf("the entry has the action %q, want create-app", entries[0].Action)
			}
			if entries[0].Result != "denied" {
				t.Errorf("the entry has %s, want denied", entries[0].Result)
			}
		})
	}
}

func TestTwoAppsNeverGetTheSamePort(t *testing.T) {
	t.Parallel()
	_, admin, _ := startServerWithMachine(t)
	port := fmt.Sprintf("%d:80", freePort(t))
	const people = 8
	codes := make([]int, people)
	var asking sync.WaitGroup
	for i := range people {
		asking.Go(func() {
			codes[i] = admin.createApp(fmt.Sprintf("blog/web-%d", i), "--image", "nginx:1.29", "--port", port).exitCode
		})
	}
	asking.Wait()

	slices.Sort(codes)
	if want := append([]int{0}, slices.Repeat([]int{exitConflict}, people-1)...); !slices.Equal(codes, want) {
		t.Errorf("the commands exited with %d, want %d", codes, want)
	}
	if apps := admin.apps(); len(apps) != 1 {
		t.Errorf("the server has %d apps, want 1: %+v", len(apps), apps)
	}
}

// usesPort takes a free port of this computer, as takePort does.
func usesPort(t *testing.T, address string) (port int, stop func()) {
	t.Helper()
	port = freePort(t)
	return port, takePort(t, address, port)
}

// takePort takes a port of this computer, as another program of the machine would, until
// the test ends or calls stop.
func takePort(t *testing.T, address string, port int) (stop func()) {
	t.Helper()
	listener, err := net.Listen("tcp", fmt.Sprintf("%s:%d", address, port))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	return func() {
		listener.Close()
		waitUntil(t, "nothing has the port anymore", func() bool { return isFree(t, port) })
	}
}

func TestPortOfAnotherProgramIsRefused(t *testing.T) {
	t.Parallel()
	postgres := func(port, ports int) string {
		return fmt.Sprintf(`[{"Names":["postgres"],"Image":"postgres","State":"running","Created":1,"Ports":[
			{"host_ip":"127.0.0.1","container_port":5432,"host_port":%d,"range":%d,"protocol":"tcp"}]}]`, port, ports)
	}
	for name, test := range map[string]struct {
		address    string                // where the program listens
		containers func(port int) string // what Podman says, or nil for nothing
		covers     string                // the whole installation, if it is empty
		says       string
	}{
		"on the same address":   {"127.0.0.1", nil, "", "another program of the machine has it"},
		"on every address":      {"0.0.0.0", nil, "", "another program of the machine has it"},
		"on every one, in IPv6": {"[::]", nil, "", "another program of the machine has it"},
		"in a container": {
			"127.0.0.1", func(port int) string { return postgres(port, 1) }, "", "the container postgres has it",
		},
		"in a container with many ports": {
			"127.0.0.1", func(port int) string { return postgres(port-9, 10) }, "", "the container postgres has it",
		},
		"in a container with a longer name than anyone reads": {
			"127.0.0.1", func(port int) string {
				return strings.Replace(postgres(port, 1), "postgres", strings.Repeat("p", 2000), 1)
			}, "", "the container " + strings.Repeat("p", 999) + "… has it",
		},
		"beside the ones of a container": {
			"127.0.0.1", func(port int) string { return postgres(port-10, 10) }, "", "another program of the machine has it",
		},
		"in a container that the caller does not see": {
			"127.0.0.1", func(port int) string { return postgres(port, 1) }, "blog", "something else on the machine has it",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, admin, web := startServerWithMachine(t)
			port, stop := usesPort(t, test.address)
			if test.containers != nil {
				web.podmanLists([]byte(test.containers(port)))
			}
			person := admin
			if test.covers != "" {
				person = signedInWith(t, admin.createProjectToken("client", "admin", test.covers), s)
			}
			asked := []string{"blog/web", "--image", "nginx:1.29", "--volume", "data:/data", "--port", fmt.Sprintf("%d:80", port)}

			r := person.createApp(append(asked, "--json")...)
			if r.exitCode != exitConflict {
				t.Errorf("app create exited with %d, want %d", r.exitCode, exitConflict)
			}
			refused := parseFailure(t, r.stderr)
			if want := "in-use"; refused.Code != want {
				t.Errorf("the code is %q, want %q", refused.Code, want)
			}
			if volumes := admin.volumes(); len(volumes) != 0 {
				t.Errorf("the project has the volumes %+v, want none", volumes)
			}
			if !strings.Contains(refused.Error, test.says) {
				t.Errorf("it printed %q, want it to say %q", refused.Error, test.says)
			}
			if apps := admin.apps(); len(apps) != 0 {
				t.Errorf("the server has the apps %+v, want none", apps)
			}
			if left := web.traces(); len(left) != 0 {
				t.Errorf("the machine has %q, want nothing", left)
			}
			stop()
			if r := person.createApp(asked...); r.exitCode != 0 {
				t.Errorf("once the port is free, app create exited with %d: %s", r.exitCode, r.stderr)
			}
		})
	}
}

func TestPortOfAnotherAddressIsFree(t *testing.T) {
	t.Parallel()
	_, admin, _ := startServerWithMachine(t)
	port, _ := usesPort(t, "127.0.0.2")
	admin.createdApp("blog/web", "--port", fmt.Sprintf("%d:80", port))
}

func TestPortThatWasTakenMeanwhileLeavesNoApp(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	release := web.holdsDownloads()
	port := freePort(t)
	started := readJSON[appOperation](admin, "app", "create", "blog/web", "--image", "nginx:1.29", "--port", fmt.Sprintf("%d:80", port), "--no-wait")
	if want := []appPort{{80, port, fmt.Sprintf("127.0.0.1:%d", port)}}; !slices.Equal(started.Ports, want) {
		t.Errorf("the operation has the ports %+v, want %+v", started.Ports, want)
	}
	takePort(t, "127.0.0.1", port)

	release()
	waitUntil(t, "the operation ends", func() bool { return admin.operation(started.ID).Result != "running" })
	ended := admin.operation(started.ID)
	if want := "failed"; ended.Result != want {
		t.Errorf("the operation has %s, want %s", ended.Result, want)
	}
	if want := fmt.Sprintf("the port %d of the machine is not free anymore", port); !strings.Contains(ended.Reason, want) {
		t.Errorf("the reason is %q, want it to say %q", ended.Reason, want)
	}
	if apps := admin.apps(); len(apps) != 0 {
		t.Errorf("the server has the apps %+v, want none", apps)
	}
	if left := web.traces(); len(left) != 0 {
		t.Errorf("the machine has %q, want nothing", left)
	}
}

func TestPortOfAnAppThatWasNotCreatedIsFreeForAnother(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	port := fmt.Sprintf("%d:80", freePort(t))
	web.pullsWith("echo 'manifest unknown' >&2; exit 125")
	if r := admin.createApp("blog/web", "--image", "nginx:1.29", "--port", port); r.exitCode != exitNotDone {
		t.Fatalf("app create exited with %d, want %d: %s", r.exitCode, exitNotDone, r.stderr)
	}
	web.pullsWith("")
	admin.createdApp("blog/db", "--port", port)
}

func TestSamePortOnTwoMachines(t *testing.T) {
	t.Parallel()
	_, admin, _ := startServerWithMachine(t)
	newMachine(t, "5.4.2").join(admin, "db")
	port := fmt.Sprintf("%d:80", freePort(t))
	admin.createdApp("blog/web", "--machine", "web", "--port", port)
	admin.createdApp("blog/db", "--machine", "db", "--port", port)
}

func TestMachineThatDoesNotSayWhichPortsAreFreeGetsNoApp(t *testing.T) {
	t.Parallel()
	for name, answer := range map[string]string{
		"because it is not JSON":                    `<html>`,
		"because a container controls the terminal": `[{"port":8080,"container":"\u001b[2Jhidden"}]`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			admin := hostileMachine(t, "", map[string]string{hostile.Ports: answer})
			r := admin.createApp("blog/web", "--image", "nginx:1.29", "--port", "8080:80", "--json")
			if r.exitCode != exitOffline {
				t.Errorf("app create exited with %d, want %d", r.exitCode, exitOffline)
			}
			if want := "did not say which of its ports are free"; !strings.Contains(parseFailure(t, r.stderr).Error, want) {
				t.Errorf("printed %q, want it to say %q", r.stderr, want)
			}
			if strings.Contains(r.stderr, "hidden") {
				t.Errorf("printed what the machine said: %q", r.stderr)
			}
		})
	}
}

func TestPortThatNoriChoosesHasToBeFree(t *testing.T) {
	t.Parallel()
	var used []string
	for port := firstChosenPort; port <= lastChosenPort; port++ {
		used = append(used, fmt.Sprintf(`{"port":%d}`, port))
	}
	admin := hostileMachine(t, "", map[string]string{hostile.Ports: "[" + strings.Join(used, ",") + "]"})
	r := admin.createApp("blog/web", "--image", "nginx:1.29", "--port", "80", "--json")
	if r.exitCode != exitConflict {
		t.Errorf("app create exited with %d, want %d", r.exitCode, exitConflict)
	}
	if want := "nothing that Nori tried from 20000 to 29999 is free, so choose one"; !strings.Contains(parseFailure(t, r.stderr).Error, want) {
		t.Errorf("printed %q, want it to say %q", r.stderr, want)
	}
}
