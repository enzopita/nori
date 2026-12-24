package test

import (
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/enzopita/nori/test/hostile"
)

// joinHostileMachine joins a machine that someone else controls, whose agent
// gives these answers to what the server asks, by path.
func (c *computer) joinHostileMachine(s *server, name string, answers map[string]string) {
	c.t.Helper()
	c.t.Cleanup(connectHostile(c.t, s, &hostile.Machine{Certificate: c.joinByHand(s, name), Answers: answers}))
}

// connectHostile connects a machine that someone else controls, until the caller
// calls stop.
func connectHostile(t *testing.T, s *server, m *hostile.Machine) (stop func()) {
	t.Helper()
	conn, err := net.Dial("tcp", s.address)
	if err != nil {
		t.Fatal(err)
	}
	return m.Connect(conn)
}

func TestHostileMachineDoesNotHideTheContainersOfOthers(t *testing.T) {
	t.Parallel()
	for name, createdAt := range map[string]string{
		"with a time zone that does not exist": "2026-01-01T00:00:00+24:00",
		"with a time that is not one":          "yesterday",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, admin := startServerAndSignIn(t)
			web := newMachine(t, "5.4.2")
			web.hasContainers(podmanContainer{"site", "nginx", "running", 2 * time.Hour})
			web.join(admin, "web")
			admin.joinHostileMachine(s, "db", map[string]string{
				hostile.Description: hostile.HonestMachine,
				hostile.Containers:  `[{"name":"site","image":"nginx","state":"running","created_at":"` + createdAt + `"}]`,
			})
			admin.waitForMachine("db", true)

			r := admin.nori("", "container", "list")
			if r.exitCode != 0 {
				t.Errorf("container list exited with %d", r.exitCode)
			}
			checkLines(t, r.stdout, `^MACHINE `, `^web +site +nginx +running +2h +unmanaged$`)
			if want := "missing the containers of db"; !strings.Contains(r.stderr, want) {
				t.Errorf("printed %q, want it to say %q", r.stderr, want)
			}
		})
	}
}

func TestHostileMachineDoesNotFillTheLog(t *testing.T) {
	t.Parallel()
	const container = `[{"name":"site","image":"nginx","state":"running","created_at":"2026-01-01T00:00:00Z"}]`
	long := strings.Repeat("n", 1_000_000)
	for name, test := range map[string]struct{ description, containers, reason string }{
		"with the name of a container": {
			hostile.HonestMachine, strings.Replace(container, "site", long, 1), "cannot be the name of a container",
		},
		"with the time of a container": {
			hostile.HonestMachine, strings.Replace(container, "2026-01-01T00:00:00Z", long, 1), "cannot read",
		},
		"with its architecture": {
			strings.Replace(hostile.HonestMachine, "amd64", long, 1), container, "is not an architecture",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, admin := startServerAndSignIn(t)
			admin.joinHostileMachine(s, "db", map[string]string{hostile.Description: test.description, hostile.Containers: test.containers})
			waitUntil(t, "the log says why the machine was refused", func() bool {
				admin.containers()
				return strings.Contains(s.stderr.String(), test.reason)
			})

			line, _, _ := strings.Cut(s.stderr.String(), "\n")
			if len(line) > 2000 {
				t.Errorf("a line of the log has %d characters, and starts with %s", len(line), line[:200])
			}
		})
	}
}

func TestLogDoesNotRepeatWhatAMachineSaysWrongly(t *testing.T) {
	t.Parallel()
	const said = "48151623420815162342" // too large for a number of Go
	for name, machine := range map[string]hostile.Machine{
		"instead of a time": {Answers: map[string]string{
			hostile.Description: hostile.HonestMachine,
			hostile.Containers:  `[{"name":"site","image":"nginx","state":"running","created_at":"` + said + `"}]`,
		}},
		"instead of the number of its last connection": {LastConnection: `{"number":` + said + `}`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, admin := startServerAndSignIn(t)
			machine.Certificate = admin.joinByHand(s, "db")
			t.Cleanup(connectHostile(t, s, &machine))
			waitUntil(t, "the log has an error", func() bool {
				admin.containers()
				return strings.Contains(s.stderr.String(), "ERROR")
			})

			if log := s.stderr.String(); strings.Contains(log, said) {
				t.Errorf("the log repeats what the machine said:\n%s", log)
			}
		})
	}
}

func TestLogOfTheServerDoesNotRepeatAWrongLineOfAnApp(t *testing.T) {
	t.Parallel()
	const said = "correct horse battery"
	s, admin := machineThatWritesLog(t, func(server io.Writer) {
		io.WriteString(server, `{"at":"`+said+`"}`+"\n") //nolint:errcheck // the test finds that it is missing
	})

	admin.followsLogs("--lines", "0")
	waitUntil(t, "the log has an error", func() bool { return strings.Contains(s.stderr.String(), "ERROR") })
	if log := s.stderr.String(); strings.Contains(log, said) {
		t.Errorf("the log repeats what the machine said:\n%s", log)
	}
}
