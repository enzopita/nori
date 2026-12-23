package doctor

import (
	"bufio"
	"cmp"
	"fmt"
	"os"
	"os/user"
	"slices"
	"strconv"
	"strings"

	"github.com/enzopita/nori/internal/api"
)

const (
	neededIDs = 256 * 65536 // enough for 256 projects (ADR 0007)
	firstID   = 100_000     // where systems start to give ranges by default
)

// idRange is a line of /etc/subuid or /etc/subgid: IDs that an owner may give
// to its containers.
type idRange struct {
	owner        string // name or ID of a user
	first, count uint64
}

func (m machine) checkUserIDs() *api.Problem {
	problem := problemOf("user-ids")
	const allowReading = "sudo touch /etc/subuid /etc/subgid && sudo chmod a+r /etc/subuid /etc/subgid"
	uids, err := readRanges("/etc/subuid")
	if err != nil {
		return problem(err.Error(), allowReading)
	}
	gids, err := readRanges("/etc/subgid")
	if err != nil {
		return problem(err.Error(), allowReading)
	}
	ownUIDs, ownGIDs := countIDs(uids, m.user), countIDs(gids, m.user)
	if ownUIDs >= neededIDs && ownGIDs >= neededIDs {
		return nil
	}
	// Adding a range keeps the ones that containers use already. Replacing one
	// would leave them with files that belong to nobody.
	first := firstFreeID(slices.Concat(uids, gids))
	added := fmt.Sprintf("%d-%d", first, first+neededIDs-1)
	fix := "sudo usermod"
	if ownUIDs < neededIDs {
		fix += " --add-subuids " + added
	}
	if ownGIDs < neededIDs {
		fix += " --add-subgids " + added
	}
	return problem(fmt.Sprintf("%s has %s and %s, and Nori needs %d of each to keep projects apart. "+
		"The command stops the containers that %[1]s is running", m.user.Username, amountOf(ownUIDs, "user ID"), amountOf(ownGIDs, "group ID"), neededIDs),
		fmt.Sprintf("%s %s && sudo -iu %[2]s podman system migrate", fix, m.user.Username))
}

// amountOf says how many IDs there are of a kind, as in 1 user ID or 2 user IDs.
func amountOf(n uint64, kind string) string {
	if n == 1 {
		return "1 " + kind
	}
	return fmt.Sprintf("%d %ss", n, kind)
}

// readRanges reads the lines of a file that have a range.
func readRanges(path string) ([]idRange, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()

	var ranges []idRange
	lines := bufio.NewScanner(file)
	for lines.Scan() {
		fields := strings.Split(strings.TrimSpace(lines.Text()), ":")
		if len(fields) != 3 {
			continue
		}
		first, err := strconv.ParseUint(fields[1], 10, 32)
		if err != nil {
			continue // the system ignores the line as well
		}
		count, err := strconv.ParseUint(fields[2], 10, 32)
		if err != nil {
			continue
		}
		ranges = append(ranges, idRange{owner: fields[0], first: first, count: count})
	}
	if err := lines.Err(); err != nil {
		return nil, fmt.Errorf("cannot read %s: %w", path, err)
	}
	return ranges, nil
}

func countIDs(ranges []idRange, owner *user.User) uint64 {
	var count uint64
	for _, r := range ranges {
		if r.owner == owner.Username || r.owner == owner.Uid {
			count += r.count
		}
	}
	return count
}

// firstFreeID returns where the IDs that Nori needs fit without sharing any.
func firstFreeID(taken []idRange) uint64 {
	slices.SortFunc(taken, func(a, b idRange) int { return cmp.Compare(a.first, b.first) })
	first := uint64(firstID)
	for _, r := range taken {
		if first+neededIDs <= r.first {
			break
		}
		first = max(first, r.first+r.count)
	}
	return first
}
