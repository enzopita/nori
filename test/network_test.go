package test

import (
	"encoding/hex"
	"fmt"
	"net/netip"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// needNamespaces skips a test where an ordinary user cannot give a program a
// network and files of its own: some distributions do not allow it, and some
// lack the tools to do it.
func needNamespaces(t *testing.T) {
	t.Helper()
	if said, err := exec.Command("unshare", "--map-root-user", "--net", "--mount", "ip", "link", "set", "lo", "up").CombinedOutput(); err != nil {
		if os.Getenv("CI") != "" {
			t.Fatalf("this computer cannot create namespaces: %v: %s", err, said)
		}
		t.Skipf("this computer cannot create namespaces: %v: %s", err, said)
	}
}

// network is a network of its own. It exists while the process that created it
// runs, which is until the test ends.
type network struct{ *process }

// startNetwork creates a network that has these addresses besides 127.0.0.1 and
// ::1, and that reaches no other.
func startNetwork(t *testing.T, addresses []string) *network {
	t.Helper()
	needNamespaces(t)
	script := "ip link set lo up\n"
	for _, address := range addresses {
		script += fmt.Sprintf("ip address add %s dev lo\n", address)
	}
	n := &network{start(t, exec.Command("unshare", "--map-root-user", "--net", "sh", "-ec", script+"echo ready\nexec sleep infinity"))}
	n.waitFor(regexp.MustCompile("ready\n"))
	return n
}

// inside returns a command that runs another one in the network, as root there.
func (n *network) inside(command ...string) []string {
	return append([]string{
		"nsenter", "--target", strconv.Itoa(n.cmd.Process.Pid), "--user", "--net", "--preserve-credentials",
	}, command...)
}

// change runs a command, such as "ip address add", in the network.
func (n *network) change(command ...string) {
	n.t.Helper()
	inside := n.inside(command...)
	if out, err := exec.Command(inside[0], inside[1:]...).CombinedOutput(); err != nil {
		n.t.Fatalf("%s: %v\n%s", strings.Join(command, " "), err, out)
	}
}

// ordinaryUser is the ID that nori gets where a test needs to be root to prepare
// what surrounds it.
const ordinaryUser = "4242"

// asOrdinaryUser starts a command that root gives, and that runs as an ordinary
// user.
func asOrdinaryUser() []string {
	return []string{"unshare", "--user", "--map-user=" + ordinaryUser, "--map-group=" + ordinaryUser}
}

// startServerInNetwork starts a server on a computer that has these addresses
// besides 127.0.0.1 and ::1, and no other network.
func (c *computer) startServerInNetwork(addresses []string, args ...string) *server {
	c.t.Helper()
	connected := *c
	connected.network = startNetwork(c.t, addresses)
	return connected.startServerWith(append([]string{"server"}, args...)...)
}

// socket is a line of the tables in which the kernel lists sockets.
type socket struct{ address, peer, state, inode string }

// file is what a socket is among the files of the process that has it.
func (s socket) file() string { return "socket:[" + s.inode + "]" }

// States of a socket, as the kernel writes them.
const (
	connected   = "01" // is one side of a TCP connection
	listens     = "0A" // accepts TCP connections
	unconnected = "07" // receives UDP from anyone
)

// sockets returns what the tables with these names list in the network of the
// process.
func (p *process) sockets(tables ...string) []socket {
	p.t.Helper()
	var sockets []socket
	for _, table := range tables {
		content, err := os.ReadFile(fmt.Sprintf("/proc/%d/net/%s", p.cmd.Process.Pid, table))
		if err != nil {
			p.t.Fatal(err)
		}
		for line := range strings.Lines(string(content)) {
			if fields := strings.Fields(line); fields[0] != "sl" { // the line with the names of the columns
				sockets = append(sockets, socket{
					address: parseKernelAddress(p.t, fields[1]), peer: parseKernelAddress(p.t, fields[2]), state: fields[3], inode: fields[9],
				})
			}
		}
	}
	return sockets
}

// listening returns every address on which something accepts connections in the
// network of the server.
func (s *server) listening() []string {
	s.t.Helper()
	var addresses []string
	for _, socket := range s.sockets("tcp", "tcp6") {
		if socket.state == listens {
			addresses = append(addresses, socket.address)
		}
	}
	return addresses
}

// parseKernelAddress reads an address such as 0100007F:1A12, in which each
// group of four bytes is reversed.
func parseKernelAddress(t *testing.T, text string) string {
	t.Helper()
	var port uint16
	address, portText, _ := strings.Cut(text, ":")
	ip, err := hex.DecodeString(address)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fmt.Sscanf(portText, "%X", &port); err != nil {
		t.Fatal(err)
	}
	for group := range slices.Chunk(ip, 4) {
		slices.Reverse(group)
	}
	parsed, _ := netip.AddrFromSlice(ip)
	return netip.AddrPortFrom(parsed, port).String()
}

func TestServerListensOnlyOn127001ByDefault(t *testing.T) {
	t.Parallel()
	s := newComputer(t).startServerInNetwork([]string{"10.0.0.1/32", "8.8.4.4/32"})
	if got, want := s.listening(), []string{"127.0.0.1:6674"}; !slices.Equal(got, want) {
		t.Errorf("the server listens on %v, want %v", got, want)
	}
}

func TestServerListensOnlyOnTheChosenAddress(t *testing.T) {
	t.Parallel()
	for _, address := range []string{"10.0.0.1:7000", "0.0.0.0:7000", "[::1]:7000"} {
		t.Run(address, func(t *testing.T) {
			t.Parallel()
			s := newComputer(t).startServerInNetwork([]string{"10.0.0.1/32"}, "--listen", address)
			if got, want := s.listening(), []string{address}; !slices.Equal(got, want) {
				t.Errorf("the server listens on %v, want %v", got, want)
			}
		})
	}
}

func TestServerRefusesAnEmptyAddress(t *testing.T) {
	t.Parallel()
	r := newComputer(t).nori("", "server", "--listen", "")
	if r.exitCode == 0 {
		t.Error("exited with 0")
	}
	if !strings.Contains(r.stderr, "--listen") {
		t.Errorf("printed %q, want it to mention --listen", r.stderr)
	}
}

func TestServerWarnsWhenItsAddressIsPublic(t *testing.T) {
	t.Parallel()
	for address, public := range map[string]bool{
		"127.0.0.1":            false,
		"::1":                  false,
		"10.0.0.1":             false,
		"192.168.1.10":         false,
		"fd00::1":              false,
		"100.64.0.1":           false, // Tailscale, the recommended way (ADR 0005)
		"8.8.4.4":              true,
		"2001:4860:4860::8888": true,
		"0.0.0.0":              true,
		"::":                   true,
	} {
		t.Run(address, func(t *testing.T) {
			t.Parallel()
			ip := netip.MustParseAddr(address)
			var addresses []string
			if !ip.IsLoopback() && !ip.IsUnspecified() {
				addresses = []string{address}
			}
			s := newComputer(t).startServerInNetwork(addresses, "--listen", netip.AddrPortFrom(ip, 6674).String())
			s.stop()
			if warned := strings.Contains(s.stderr.String(), "Warning: "); warned != public {
				t.Errorf("warned: %v, want %v\n%s", warned, public, s.stderr.String())
			}
		})
	}
}
