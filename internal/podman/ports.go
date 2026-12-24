package podman

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"golang.org/x/sys/unix"

	"github.com/enzopita/nori/internal/app"
)

// publishedPort is what Podman says of a port of a container that is open on the
// machine. Range counts the ports from this one on.
type publishedPort struct {
	HostIP   string `json:"host_ip"`
	HostPort int    `json:"host_port"`
	Range    int    `json:"range"`
	Protocol string `json:"protocol"`
}

// conflictsWith reports whether the container has a port of app.Loopback.
func (p publishedPort) conflictsWith(port int) bool {
	onLoopback := slices.Contains([]string{"", "0.0.0.0", "::", app.Loopback}, p.HostIP)
	return onLoopback && p.Protocol == "tcp" && port >= p.HostPort && port < p.HostPort+max(p.Range, 1)
}

// UsedPorts returns which of these ports of app.Loopback something of the machine has
// now, with the container and the app, if one of this user does.
func UsedPorts(ctx context.Context, ports []int) ([]app.UsedPort, error) {
	used := []app.UsedPort{}
	for _, port := range ports {
		if errors.Is(tryPort(port), unix.EADDRINUSE) { // another error is for whoever opens the port to solve
			used = append(used, app.UsedPort{Port: port})
		}
	}
	if len(used) == 0 {
		return used, nil
	}
	containers, err := listContainers(ctx)
	if err != nil {
		return nil, err
	}
	for i := range used {
		for _, c := range containers {
			has := func(p publishedPort) bool { return p.conflictsWith(used[i].Port) }
			if c.State == "running" && slices.ContainsFunc(c.Ports, has) {
				used[i].Container, used[i].App = app.Printable(c.name()), c.appID()
				break
			}
		}
	}
	return used, nil
}

// checkPorts returns why an app cannot open its ports now, if it cannot. The ones that
// its own container has open are no reason.
func checkPorts(ctx context.Context, appID string, ports []app.Port) error {
	var taken []int
	for _, port := range ports {
		err := tryPort(port.Machine)
		switch {
		case err == nil:
		case errors.Is(err, unix.EADDRINUSE):
			taken = append(taken, port.Machine)
		default:
			return fmt.Errorf("the machine does not let Nori open the port %d: %w. Run nori doctor on it as the user nori, which says how to solve that", port.Machine, err)
		}
	}
	used, err := UsedPorts(ctx, taken)
	if err != nil {
		return err
	}
	for _, port := range used {
		if port.App != appID {
			return fmt.Errorf("the port %d of the machine is not free anymore: something else took it", port.Port)
		}
	}
	return nil
}

// tryPort returns why nobody can listen on a port of app.Loopback now, or nothing if
// someone can. It never listens itself, so it takes the port from nobody who opens it
// at the same moment.
func tryPort(port int) (err error) {
	socket, err := unix.Socket(unix.AF_INET, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, unix.Close(socket)) }()
	// As every program that listens does. Without it, a connection that ended a moment
	// ago keeps the port.
	if err := unix.SetsockoptInt(socket, unix.SOL_SOCKET, unix.SO_REUSEADDR, 1); err != nil {
		return err
	}
	return unix.Bind(socket, &unix.SockaddrInet4{Port: port, Addr: [4]byte{127, 0, 0, 1}})
}
