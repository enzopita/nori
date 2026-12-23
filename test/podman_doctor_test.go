package test

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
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

// ownStore is what makes Podman keep everything in a new folder, apart from what the
// user has, by the name of the variable.
func (m *podmanMachine) ownStore() (folder string, environment []string) {
	m.t.Helper()
	folder = m.t.TempDir()
	storage, engine := filepath.Join(folder, "storage.conf"), filepath.Join(folder, "containers.conf")
	m.write(storage, fmt.Sprintf("[storage]\ndriver = \"overlay\"\ngraphroot = %q\nrunroot = %q\n",
		filepath.Join(folder, "data"), filepath.Join(folder, "run")), 0o600)
	m.write(engine, fmt.Sprintf("[engine]\ntmp_dir = %q\n", filepath.Join(folder, "tmp")), 0o600)
	return folder, []string{"CONTAINERS_STORAGE_CONF=" + storage, "CONTAINERS_CONF=" + engine}
}

func TestPodmanDoctorSaysWhyPodmanCannotListContainers(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		breaks func(m *podmanMachine, folder string)
		want   problem
	}{
		"the database is damaged": {
			func(m *podmanMachine, folder string) {
				database := filepath.Join(folder, "data", "db.sql")
				content, err := os.ReadFile(database)
				if err != nil {
					m.t.Fatal(err)
				}
				const page = 4096
				m.write(database, string(content[:page])+strings.Repeat("U", len(content)-page), 0o600)
			}, damagedStore,
		},
		"the user cannot read the database": {
			func(m *podmanMachine, folder string) {
				database := filepath.Join(folder, "data", "db.sql")
				if err := os.Remove(database); err != nil {
					m.t.Fatal(err)
				}
				if err := os.Symlink("/etc/shadow", database); err != nil { // which only root reads
					m.t.Fatal(err)
				}
			}, deniedStore,
		},
		"the configuration is not valid": {
			func(m *podmanMachine, folder string) {
				m.write(filepath.Join(folder, "storage.conf"), "this is not a setting\n", 0o600)
			}, badConfiguration,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := newPodmanMachine(t)
			folder, environment := m.ownStore()
			ctx, cancel := context.WithTimeout(t.Context(), 3*patience)
			defer cancel()
			examine := func() result {
				nori := m.command(ctx, "doctor", "--json")
				nori.Env = append(nori.Env, environment...)
				return runToEnd(ctx, t, nori)
			}
			if r := examine(); r.exitCode != 0 {
				t.Fatalf("with an empty store, doctor exited with %d: %s%s", r.exitCode, r.stdout, r.stderr)
			}
			test.breaks(m, folder)
			r := examine()
			if r.exitCode != 6 {
				t.Errorf("exited with %d, want 6: %s", r.exitCode, r.stderr)
			}
			want := test.want
			current, err := user.Current()
			if err != nil {
				t.Fatal(err)
			}
			want.Fix = strings.ReplaceAll(want.Fix, " as nori ", " as "+current.Username+" ")
			if found := parseProblems(t, r.stdout); !slices.Equal(found, []problem{want}) {
				t.Errorf("found %+v, want only %+v", found, want)
			}
		})
	}
}
