package test

import (
	"context"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// hideJournal is a script that runs a command as the user with an ID and a group,
// where the journal is as on a machine that keeps it only in memory: it belongs to
// root. What the command writes still reaches the journal of the machine.
const hideJournal = `
user=$1 group=$2
shift 2
mount -t tmpfs none /var/log
mount -t tmpfs none /run/log
journal=/run/log/journal/$(cat /etc/machine-id)
mkdir -p "$journal"
install -m 0 /dev/null "$journal/system.journal"
exec unshare --user --map-user="$user" --map-group="$group" "$@"`

func TestPodmanDoctorReadsWhatItWritesInTheJournal(t *testing.T) {
	t.Parallel()
	m := newPodmanMachine(t)
	since := "--since=@" + strconv.FormatInt(time.Now().Unix(), 10)
	if r := m.nori("", "doctor"); r.exitCode != 0 {
		t.Errorf("doctor exited with %d: %s%s", r.exitCode, r.stdout, r.stderr)
	}
	written := m.run("journalctl", "--user", "--identifier=nori", since, "--output=cat", "--no-pager")
	if want := "nori checks that it can read what it writes here: "; !strings.Contains(written, want) {
		t.Errorf("the journal has %q of nori, want %q", written, want)
	}
}

func TestPodmanDoctorFindsAJournalThatTheUserCannotRead(t *testing.T) {
	t.Parallel()
	needNamespaces(t)
	m := newPodmanMachine(t)
	ctx, cancel := context.WithTimeout(t.Context(), patience)
	defer cancel()
	nori := m.command(ctx, "doctor", "--json")
	cmd := exec.CommandContext(ctx, "unshare", slices.Concat(
		[]string{"--map-root-user", "--mount", "sh", "-ec", hideJournal, "sh", strconv.Itoa(os.Getuid()), strconv.Itoa(os.Getgid())}, nori.Args)...)
	cmd.Env = nori.Env

	r := runToEnd(ctx, t, cmd)
	found := parseProblems(t, r.stdout)
	if len(found) != 1 || found[0].Check != "journal" {
		t.Fatalf("doctor found %+v, want only that the user cannot read the journal: %s", found, r.stderr)
	}
	if want := "cannot read what it writes in the journal"; !strings.Contains(found[0].Reason, want) {
		t.Errorf("the reason is %q, want %q", found[0].Reason, want)
	}
	if want := "Storage=persistent"; !strings.Contains(found[0].Fix, want) {
		t.Errorf("the fix is %q, want it to have %q", found[0].Fix, want)
	}
}
