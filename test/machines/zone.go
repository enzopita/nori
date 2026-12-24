package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/enzopita/nori/test/machines/addresses"
)

// On Windows, the machines of Multipass are in the zones of Hyper-V networks,
// and a service of Windows, SharedAccess, gives them their addresses. Three
// things about it shape this file:
//
//   - Some seconds after a machine is created, Windows cuts the network of its
//     whole zone for a moment. So each run has a zone of its own.
//   - An address stays taken for 7 days, also after its machine is deleted or
//     gives it back. A zone has 253, so many runs can use them up.
//   - The service can stop giving addresses until it starts again. Both times that
//     it did, several machines had just asked at the same moment. So one machine at
//     a time asks, and a run can start the service again.

// onHyperV reports whether what this file says about Windows applies here.
func onHyperV() bool { return runtime.GOOS == "windows" || onWSL() }

// addressTime is how long a machine has to get an address after it is switched
// on, which takes some seconds.
const addressTime = 2 * time.Minute

// zonesVariable names the zones that a run may use, with commas between them.
// Without it, they are usualZones. The first zone is not one of them, because
// Multipass creates the machines of people there, and the cuts would reach them.
const (
	zonesVariable = "NORI_TEST_ZONES"
	usualZones    = "zone2,zone3"
)

// zone is a network of Multipass with machines in it.
type zone struct {
	name      string
	available bool // a person can make a zone unavailable
	subnet    netip.Prefix
	machines  []string
}

// beginRun begins a run that creates this many machines, once no other run creates
// any. Where a run needs no zone of its own, Multipass chooses it.
func beginRun(ctx context.Context, machines int) (*addresses.Run, error) {
	if !onHyperV() {
		return addresses.Begin(ctx, otherSystem{}, func(context.Context) (string, []string, error) { return "", nil, nil })
	}
	return addresses.Begin(ctx, hyperV{}, func(ctx context.Context) (string, []string, error) { return chooseZone(ctx, machines) })
}

// chooseZone returns the zone for a new run with this many machines: one that it
// may use, where no other run has any, and with the fewest machines of people. It
// also returns the other zones.
func chooseZone(ctx context.Context, machines int) (chosen string, others []string, err error) {
	zones, err := listZones(ctx)
	if err != nil {
		return "", nil, err
	}
	leases, err := readLeases()
	if err != nil {
		return "", nil, err
	}
	allowed := strings.Split(cmp.Or(os.Getenv(zonesVariable), usualZones), ",")
	var best zone
	var bestFree int
	var refused strings.Builder
	for _, z := range zones {
		if !slices.Contains(allowed, z.name) {
			fmt.Fprintf(&refused, "\n%s is not for runs, because people have machines there. %s can name it", z.name, zonesVariable)
			continue
		}
		free := z.size() - leases.in(z.subnet)
		if reason := z.refuses(machines, free); reason != "" {
			fmt.Fprintf(&refused, "\n%s %s", z.name, reason)
			continue
		}
		if best.name == "" || len(z.machines) < len(best.machines) || len(z.machines) == len(best.machines) && free > bestFree {
			best, bestFree = z, free
		}
	}
	if best.name == "" {
		return "", nil, fmt.Errorf("no zone of Multipass can take the machines of this run:%s", &refused)
	}
	fmt.Printf("Using %s, which has %d free addresses\n", best.name, bestFree)
	for _, z := range zones {
		if z.name != best.name {
			others = append(others, z.name)
		}
	}
	return best.name, others, nil
}

// refuses returns why a new run cannot use a zone with this many free
// addresses, or nothing if it can.
func (z zone) refuses(machines, free int) string {
	if !z.available {
		return "is unavailable: multipass enable-zones " + z.name
	}
	for _, name := range z.machines {
		if strings.HasPrefix(name, machinePrefix) {
			return "has " + name + ", of another run. Wait for that run or, if it was killed, delete its machines"
		}
	}
	if free < machines {
		return fmt.Sprintf("has %d free addresses, and this run needs %d. Each one is free again 7 days after Windows gave it", free, machines)
	}
	return ""
}

// size returns how many addresses the zone has for machines: all but the ones
// of the network, of Windows and for broadcasts.
func (z zone) size() int { return 1<<(z.subnet.Addr().BitLen()-z.subnet.Bits()) - 3 }

// listZones returns the zones of Multipass, with all their machines.
func listZones(ctx context.Context) ([]zone, error) {
	var answer map[string]struct {
		Available bool         `json:"available"`
		Subnet    netip.Prefix `json:"subnet"`
	}
	if err := askMultipass(ctx, &answer, "zones"); err != nil {
		return nil, err
	}
	machines, err := listMachines(ctx)
	if err != nil {
		return nil, err
	}
	var zones []zone
	for name, z := range answer {
		zones = append(zones, zone{name, z.Available, z.Subnet, machines[name]})
	}
	return zones, nil
}

// listMachines returns the names of all machines of Multipass, by zone. A
// machine is there once Multipass switches it on.
func listMachines(ctx context.Context) (map[string][]string, error) {
	var answer struct {
		List []struct {
			Name string `json:"name"`
			Zone struct {
				Name string `json:"name"`
			} `json:"zone"`
		} `json:"list"`
	}
	if err := askMultipass(ctx, &answer, "list"); err != nil {
		return nil, err
	}
	machines := map[string][]string{}
	for _, m := range answer.List {
		machines[m.Zone.Name] = append(machines[m.Zone.Name], m.Name)
	}
	return machines, nil
}

// askMultipass runs a command of Multipass that answers in JSON.
func askMultipass(ctx context.Context, answer any, command string) error {
	output, err := multipass(ctx, command, "--format", "json").Output()
	if err != nil {
		return fmt.Errorf("multipass %s: %w", command, err)
	}
	if err := json.Unmarshal(output, answer); err != nil {
		return fmt.Errorf("multipass %s: %w", command, err)
	}
	return nil
}

// leases has the names of the machines that have an address, or had one in the
// last 7 days.
type leases map[netip.Addr]string

// readLeases reads the file where Windows keeps the addresses that it gave.
func readLeases() (leases, error) {
	path := "/mnt/c/Windows/System32/drivers/etc/hosts.ics"
	if runtime.GOOS == "windows" {
		path = filepath.Join(os.Getenv("SystemRoot"), "System32", "drivers", "etc", "hosts.ics")
	}
	content, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return leases{}, nil // it never gave one
	}
	if err != nil {
		return nil, err
	}
	found := leases{}
	for line := range bytes.Lines(content) {
		// 10.97.1.8 name.mshome.net # 2026 12 3 30 9 31 34 83
		fields := strings.Fields(string(line))
		if len(fields) != 11 {
			continue // a comment, or the rest of a line of a longer file from before
		}
		address, err := netip.ParseAddr(fields[0])
		if err != nil || !leaseEnd(fields[3:]).After(time.Now()) {
			continue
		}
		found[address], _, _ = strings.Cut(fields[1], ".")
	}
	return found, nil
}

// leaseEnd reads a time as Windows writes it in that file: year, month, day of
// the week, day, hour, minute, second and millisecond, in UTC. It returns the
// zero time, which has passed, if the text is not one.
func leaseEnd(fields []string) time.Time {
	var n [8]int
	for i := range n {
		var err error
		if n[i], err = strconv.Atoi(fields[i]); err != nil {
			return time.Time{}
		}
	}
	return time.Date(n[0], time.Month(n[1]), n[3], n[4], n[5], n[6], 0, time.UTC)
}

// in returns how many of the addresses are of a network.
func (l leases) in(subnet netip.Prefix) int {
	count := 0
	for address := range l {
		if subnet.Contains(address) {
			count++
		}
	}
	return count
}

// has reports whether a machine has an address.
func (l leases) has(machine string) bool {
	return slices.Contains(slices.Collect(maps.Values(l)), machine)
}

// awaitAddress waits until Windows gives an address to a machine that is being
// created. It returns addresses.ErrNone if that takes too long.
func awaitAddress(ctx context.Context, name string) error {
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	// Multipass can answer many seconds late while it creates a machine, so nothing else
	// waits for this. The time begins here, because preparing a machine can include a download.
	listed := make(chan struct{})
	go func() {
		defer close(listed)
		for ctx.Err() == nil && !isListed(ctx, name) {
			time.Sleep(time.Second)
		}
	}()
	var gaveUp <-chan time.Time
	for {
		// The file can be busy, because Windows writes it for every machine.
		if leases, err := readLeases(); err == nil && leases.has(name) {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-listed:
			listed = nil
			gaveUp = time.After(addressTime)
		case <-gaveUp:
			return addresses.ErrNone
		case <-time.After(time.Second):
		}
	}
}

// isListed reports whether Multipass says that it has a machine.
func isListed(ctx context.Context, name string) bool {
	machines, err := listMachines(ctx)
	return err == nil && slices.Contains(slices.Concat(slices.Collect(maps.Values(machines))...), name)
}
