package test

import (
	"context"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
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
	// Only Podman is not the real one. It cannot give anyone IDs in this namespace, and it would
	// delete the file that leads the Podman of whoever runs the tests to its own namespace.
	programs := t.TempDir()
	m.write(filepath.Join(programs, "podman"), "#!/bin/sh\ncase \"$*\" in *--version) echo podman version 5.4.0 ;; esac\n", 0o700)
	cmd.Env = slices.Concat(nori.Env, []string{"PATH=" + programs + ":" + m.path})

	r := runToEnd(ctx, t, cmd)
	found := parseProblems(t, r.stdout)
	if len(found) != 1 {
		t.Fatalf("doctor found %+v, want one problem: %s", found, r.stderr)
	}
	if got, want := found[0].Check, "journal"; got != want {
		t.Fatalf("doctor found a problem with %s, want one with the %s: %s", got, want, r.stderr)
	}
	if want := "cannot read what it writes in the journal"; !strings.Contains(found[0].Reason, want) {
		t.Errorf("the reason is %q, want %q", found[0].Reason, want)
	}
	if want := "Storage=persistent"; !strings.Contains(found[0].Fix, want) {
		t.Errorf("the fix is %q, want it to have %q", found[0].Fix, want)
	}
}

// podmanStore is where Podman keeps everything with an environment.
type podmanStore struct {
	database, configuration string
	environment             []string
}

// ownStore returns a store in a new folder, apart from what the user has, so that a test can
// damage it. It stops the test if Podman uses anything else.
func (m *podmanMachine) ownStore() podmanStore {
	m.t.Helper()
	folder := m.t.TempDir()
	data, settings, runtime := filepath.Join(folder, "data"), filepath.Join(folder, "config"), filepath.Join(folder, "run")
	if err := os.Mkdir(runtime, 0o700); err != nil {
		m.t.Fatal(err)
	}
	store, running := filepath.Join(data, "containers", "storage"), filepath.Join(runtime, "containers")
	own := podmanStore{
		database:      filepath.Join(store, "db.sql"),
		configuration: filepath.Join(settings, "containers", "storage.conf"),
		// Not CONTAINERS_STORAGE_CONF, because Podman 5.4 then goes on using the store of the user.
		environment: []string{"XDG_DATA_HOME=" + data, "XDG_CONFIG_HOME=" + settings, "XDG_RUNTIME_DIR=" + runtime},
	}

	ctx, cancel := context.WithTimeout(m.t.Context(), 3*patience)
	defer cancel()
	info := exec.CommandContext(ctx, "podman", "info", "--format", "{{.Store.GraphRoot}} {{.Store.RunRoot}}")
	info.Env = append(os.Environ(), own.environment...)
	r := runToEnd(ctx, m.t, info)
	m.t.Cleanup(func() { // the process that keeps the namespaces of this store goes on after each command
		content, err := os.ReadFile(filepath.Join(runtime, "libpod", "tmp", "pause.pid"))
		if err != nil {
			m.t.Error(err)
			return
		}
		pid, err := strconv.Atoi(strings.TrimSpace(string(content)))
		if err == nil {
			err = syscall.Kill(pid, syscall.SIGTERM)
		}
		if err != nil {
			m.t.Error(err)
		}
	})
	if got, want := strings.TrimSpace(r.stdout), store+" "+running; got != want {
		m.t.Fatalf("Podman uses %q, want only the new folder, %q: %s", got, want, r.stderr)
	}
	if _, err := os.Stat(own.database); err != nil {
		m.t.Fatalf("Podman does not keep its database in the new folder: %v", err)
	}
	return own
}

func TestPodmanDoctorSaysWhyPodmanCannotListContainers(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		breaks func(m *podmanMachine, store podmanStore)
		want   problem
	}{
		"the database is damaged": {
			func(m *podmanMachine, store podmanStore) {
				content, err := os.ReadFile(store.database)
				if err != nil {
					m.t.Fatal(err)
				}
				const page = 4096
				m.write(store.database, string(content[:page])+strings.Repeat("U", len(content)-page), 0o600)
			}, damagedStore,
		},
		"the user cannot read the database": {
			func(m *podmanMachine, store podmanStore) {
				if err := os.Remove(store.database); err != nil {
					m.t.Fatal(err)
				}
				if err := os.Symlink("/etc/shadow", store.database); err != nil { // which only root reads
					m.t.Fatal(err)
				}
			}, deniedStore,
		},
		"the configuration is not valid": {
			func(m *podmanMachine, store podmanStore) {
				m.write(store.configuration, "this is not a setting\n", 0o600)
			}, badConfiguration,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := newPodmanMachine(t)
			store := m.ownStore()
			ctx, cancel := context.WithTimeout(t.Context(), 3*patience)
			defer cancel()
			examine := func() result {
				nori := m.command(ctx, "doctor", "--json")
				nori.Env = append(nori.Env, store.environment...)
				return runToEnd(ctx, t, nori)
			}
			if r := examine(); r.exitCode != 0 {
				t.Fatalf("with an empty store, doctor exited with %d: %s%s", r.exitCode, r.stdout, r.stderr)
			}
			test.breaks(m, store)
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
