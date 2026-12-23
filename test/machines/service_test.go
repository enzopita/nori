package main

import (
	"bytes"
	"context"
	"crypto/mldsa"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/enzopita/nori/test/hostile"
)

const (
	serverData = "/home/nori/.local/share/nori"
	agentData  = "/home/nori/.local/share/nori-agent"
)

var tokenPattern = regexp.MustCompile(`nori_[0-9a-f]{64}_[A-Z2-7]+`)

// installation is a server that runs as a service on one of the machines.
type installation struct {
	home  *machine // where the server runs
	token string   // the first access token
}

// install installs a server on a machine that is ready for Nori, and signs in
// the person at each of these machines. That person is not the user nori, so
// what goes on running does not need nori to be logged in. The test leaves
// nothing of Nori on the machines.
func install(t *testing.T, home *machine, people ...*machine) *installation {
	t.Helper()
	t.Cleanup(func() {
		if err := atOnce(people, (*machine).clean); err != nil {
			t.Error(err)
		}
	})
	r := home.nori(t, "server install --listen", home.serverAddress())
	if r.exitCode != 0 {
		t.Fatalf("server install exited with %d: %s", r.exitCode, r.stderr)
	}
	i := &installation{home: home, token: tokenPattern.FindString(r.stdout)}
	for _, m := range people {
		m.signIn(t, home, i.token)
	}
	return i
}

// serverAddress is where a server on the machine listens in these tests.
func (m *machine) serverAddress() string { return m.private + ":6674" }

// clean leaves the machine without services, containers, networks, volumes and data of
// Nori.
func (m *machine) clean() error {
	ctx, cancel := context.WithTimeout(context.Background(), patience)
	defer cancel()
	r, err := m.execute(ctx, `
sudo -iu nori nori agent uninstall
sudo -iu nori nori server uninstall
sudo -iu nori find .config/containers/systemd -name 'nori-app-*' -delete
`+userSystemctl+`stop 'nori-app-*'
`+userSystemctl+`daemon-reload
`+userSystemctl+`reset-failed 'nori-app-*'
sudo -iu nori podman rm --all --force --time 0
sudo -iu nori podman network prune --force
sudo -iu nori sh -c 'podman volume ls --quiet | xargs --no-run-if-empty podman volume rm >/dev/null'
sudo rm -rf `+serverData+" "+agentData+` .config/nori nori-ca.pem nori-ca-mldsa.pem
`+userSystemctl+`list-units --all --plain --no-legend 'nori*'
sudo -iu nori podman volume ls --noheading`, nil, nil)
	if err != nil {
		return err
	}
	if strings.Contains(r.stdout, ".service") || strings.Contains(r.stdout, "nori-volume-") {
		return fmt.Errorf("the test left services or volumes behind:\n%s%s", r.stdout, r.stderr)
	}
	return nil
}

// signIn signs in the person at the machine to a server.
func (m *machine) signIn(t *testing.T, home *machine, token string) {
	t.Helper()
	if r := m.runWith(t, "nori login "+home.serverAddress(), strings.NewReader(token), nil); r.exitCode != 0 {
		t.Fatalf("login exited with %d: %s", r.exitCode, r.stderr)
	}
}

// answerOf runs a command of nori as the person at the machine, and reads its
// answer.
func answerOf[T any](t *testing.T, m *machine, command string) T {
	t.Helper()
	var answer T
	output := m.must(t, "nori "+command+" --json")
	if err := json.Unmarshal([]byte(output), &answer); err != nil {
		t.Fatalf("nori %s printed %q: %v", command, output, err)
	}
	return answer
}

// addMachine returns the command that joins a new machine.
func (i *installation) addMachine(t *testing.T) string {
	t.Helper()
	return answerOf[struct {
		Command string `json:"command"`
	}](t, i.home, "machine add").Command
}

// join joins a machine with the name of its system, and returns the command that
// did it.
func (i *installation) join(t *testing.T, m *machine) string {
	t.Helper()
	command := i.addMachine(t) + " --name " + m.system
	m.must(t, "sudo -iu nori "+command)
	i.waitForMachine(t, m, true)
	return command
}

// listedMachine is what "nori machine list" says about a machine.
type listedMachine struct {
	Name          string    `json:"name"`
	PodmanVersion string    `json:"podman_version"`
	Online        bool      `json:"online"`
	LastSeen      time.Time `json:"last_seen"`
	Refusal       *struct {
		Reason string `json:"reason"`
	} `json:"refusal"`
}

func (i *installation) machines(t *testing.T) []listedMachine {
	t.Helper()
	return answerOf[struct {
		Machines []listedMachine `json:"machines"`
	}](t, i.home, "machine list").Machines
}

// isListed reports whether the list says that a machine is online, or that it is
// offline.
func (i *installation) isListed(t *testing.T, m *machine, online bool) bool {
	t.Helper()
	return slices.ContainsFunc(i.machines(t), func(listed listedMachine) bool {
		return listed.Name == m.system && listed.Online == online
	})
}

// isRefused reports whether the list says that a machine is offline because its
// agent does not have the number of the last connection.
func (i *installation) isRefused(t *testing.T, m *machine) bool {
	t.Helper()
	return i.refusal(t, m) == "old-number"
}

// refusal returns why the list says that the agent of a machine is refused, or nothing
// if it is not.
func (i *installation) refusal(t *testing.T, m *machine) string {
	t.Helper()
	for _, listed := range i.machines(t) {
		if listed.Name == m.system && !listed.Online && listed.Refusal != nil {
			return listed.Refusal.Reason
		}
	}
	return ""
}

func (i *installation) waitForMachine(t *testing.T, m *machine, online bool) {
	t.Helper()
	waitUntil(t, fmt.Sprintf("the list says that %s has online: %v", m.system, online), func() bool {
		return i.isListed(t, m, online)
	})
}

// userSystemctl starts a command for the systemd of the user nori, which the
// person at the machine gives without being nori.
const userSystemctl = "sudo systemctl --user --machine nori@.host "

// property returns what systemd says of a service of the user nori.
func (m *machine) property(t *testing.T, service, name string) string {
	t.Helper()
	return strings.TrimSpace(m.must(t, userSystemctl+"show --value --property="+name+" "+service))
}

// logOf returns what a service of the user nori wrote to the journal.
func (m *machine) logOf(t *testing.T, service string) string {
	t.Helper()
	return m.must(t, "sudo journalctl --output cat --no-pager _SYSTEMD_USER_UNIT="+service+".service")
}

// startContainer starts a container of the user nori that runs until something
// stops it.
func (m *machine) startContainer(t *testing.T, name string) {
	t.Helper()
	m.must(t, "sudo -iu nori podman run --detach --interactive --name "+name+" probe cat")
}

// inspect returns everything that Podman knows of a container of the user nori,
// with the process that it runs and when it started.
func (m *machine) inspect(t *testing.T, name string) string {
	t.Helper()
	return m.must(t, "sudo -iu nori podman inspect "+name)
}

// checkLog checks that nothing that nori wrote to the journal since the machine
// exists has a secret.
func (m *machine) checkLog(t *testing.T) {
	t.Helper()
	log := m.must(t, "sudo journalctl --output cat --no-pager _UID=$(id -u nori)")
	if !strings.Contains(log, "is connected to") {
		t.Errorf("the log does not say what nori did:\n%s", log)
	}
	if strings.Contains(log, "nori_") {
		t.Errorf("the log has a token:\n%s", log)
	}
	if strings.Contains(log, "PRIVATE KEY") {
		t.Errorf("the log has a private key:\n%s", log)
	}
	for _, path := range []string{agentData + "/agent.json", serverData + "/nori.key"} {
		content := m.run(t, "sudo cat "+path)
		if content.exitCode != 0 {
			continue // this machine has no server, or no agent
		}
		key := []byte(content.stdout)
		var membership struct {
			Key []byte `json:"key"`
		}
		if json.Unmarshal(key, &membership) == nil {
			key = membership.Key
		}
		if len(key) == 0 {
			t.Fatalf("%s has no key", path)
		}
		for _, written := range []string{string(key), hex.EncodeToString(key), base64.StdEncoding.EncodeToString(key)} {
			if strings.Contains(log, written) {
				t.Errorf("the log has the key of %s:\n%s", path, log)
			}
		}
	}
}

func TestInstalledServices(t *testing.T) {
	onEach(t, func(t *testing.T, m *machine) {
		m.prepare(t)
		i := install(t, m, m)
		i.join(t, m)
		services := []string{"nori-server", "nori-agent"}

		t.Run("run without root", func(t *testing.T) {
			for _, service := range services {
				if user := strings.TrimSpace(m.must(t, "ps -o user= -p "+m.property(t, service, "MainPID"))); user != "nori" {
					t.Errorf("%s runs as %s", service, user)
				}
			}
		})
		t.Run("start again after a crash", func(t *testing.T) {
			for _, service := range services {
				before := m.property(t, service, "MainPID")
				m.must(t, "sudo kill -KILL "+before)
				waitUntil(t, service+" runs again", func() bool {
					now := m.property(t, service, "MainPID")
					return now != "0" && now != before && m.property(t, service, "ActiveState") == "active"
				})
				i.waitForMachine(t, m, true)
			}
		})
		t.Run("show their log to nori", func(t *testing.T) {
			for service, want := range map[string]string{"nori-server": "Listening on", "nori-agent": "is connected to"} {
				t.Run(service, func(t *testing.T) {
					// This is the command that nori prints when it installs a service.
					if log := m.must(t, "sudo -iu nori journalctl --user --unit "+service); !strings.Contains(log, want) {
						t.Errorf("the log does not say %q:\n%s", want, log)
					}
				})
			}
		})
		t.Run("write no secret to the journal", m.checkLog)
	})
}

// curl asks the server at an address who is behind an access token, with the curl
// of the system and the certificate authority in the file nori-ca.pem, unless an
// option names another file.
func (m *machine) curl(t *testing.T, address, token string, options ...string) result {
	t.Helper()
	command := "curl --silent --show-error --cacert nori-ca.pem --header @- https://" + address + "/api/v1/whoami " + strings.Join(options, " ")
	return m.runWith(t, command, strings.NewReader("Authorization: Bearer "+token), nil)
}

func TestCurlVerifiesTheServerFromEveryMachine(t *testing.T) {
	home := pair[0]
	home.prepare(t)
	i := install(t, home, machines...)

	t.Run("and shows who has the access token", func(t *testing.T) {
		onEach(t, func(t *testing.T, m *machine) {
			m.must(t, "nori ca > nori-ca.pem")
			r := m.curl(t, home.serverAddress(), i.token)
			if r.exitCode != 0 {
				t.Errorf("curl exited with %d: %s", r.exitCode, r.stderr)
			}
			if !strings.Contains(r.stdout, `"user":"admin"`) {
				t.Errorf("curl printed %q, want it to show who has the access token", r.stdout)
			}
		})
	})
	for name, options := range map[string]string{
		"with only the certificate with ML-DSA": "--cacert nori-ca-mldsa.pem",
		"without ML-DSA":                        "--sigalgs ECDSA+SHA256",
	} {
		t.Run(name, func(t *testing.T) {
			onEach(t, func(t *testing.T, m *machine) {
				m.must(t, "sed '/END CERTIFICATE/q' nori-ca.pem > nori-ca-mldsa.pem")
				if r := m.curl(t, home.serverAddress(), i.token, options); r.exitCode != 0 {
					t.Errorf("curl exited with %d: %s", r.exitCode, r.stderr)
				}
			})
		})
	}
	t.Run("also by a name", func(t *testing.T) {
		if r := home.nori(t, "server install --host nori.example.com"); r.exitCode != 0 {
			t.Fatalf("server install exited with %d: %s", r.exitCode, r.stderr)
		}
		onEach(t, func(t *testing.T, m *machine) {
			r := m.curl(t, "nori.example.com:6674", i.token, "--resolve", "nori.example.com:6674:"+home.private)
			if r.exitCode != 0 {
				t.Errorf("curl exited with %d: %s", r.exitCode, r.stderr)
			}
		})
	})
	t.Run("and refuses another one at the same address", func(t *testing.T) {
		home.must(t, "sudo -iu nori nori server uninstall && sudo rm -rf "+serverData)
		if r := home.nori(t, "server install --listen", home.serverAddress()); r.exitCode != 0 {
			t.Fatalf("server install exited with %d: %s", r.exitCode, r.stderr)
		}
		onEach(t, func(t *testing.T, m *machine) {
			const refuses = 60 // how curl exits when it does not trust a server
			if r := m.curl(t, home.serverAddress(), i.token); r.exitCode != refuses {
				t.Errorf("curl exited with %d, want %d: %s", r.exitCode, refuses, r.stderr)
			}
		})
	})
}

func TestContainersDoNotNoticeNori(t *testing.T) {
	onEach(t, func(t *testing.T, m *machine) {
		m.prepare(t)
		m.createImage(t)
		m.startContainer(t, "before")
		containers := map[string]string{"before": m.inspect(t, "before")}
		check := func(t *testing.T) {
			t.Helper()
			for name, was := range containers {
				if now := m.inspect(t, name); now != was {
					t.Errorf("the container %s was\n%s\nand is now\n%s", name, was, now)
				}
			}
		}

		i := install(t, m, m)
		i.join(t, m)
		m.startContainer(t, "after") // the agent has used Podman by now
		containers["after"] = m.inspect(t, "after")
		for _, action := range []struct{ name, command string }{
			{"when the services stop", userSystemctl + "stop nori-agent nori-server"},
			{"when the services start", userSystemctl + "start nori-server nori-agent"},
			{"when nori is updated", installNori + " && " + userSystemctl + "restart nori-server nori-agent"},
			{"when the services are uninstalled", "sudo -iu nori nori agent uninstall && sudo -iu nori nori server uninstall"},
		} {
			t.Run(action.name, func(t *testing.T) {
				m.must(t, action.command)
				check(t)
			})
		}
	})
}

func TestUninstallingTheServicesKeepsTheirData(t *testing.T) {
	onEach(t, func(t *testing.T, m *machine) {
		m.prepare(t)
		i := install(t, m, m)
		i.join(t, m)

		// Unlike sudo -i, this gives the arguments to no shell, which would change
		// the name of the directory below.
		const nori = "sudo -H -u nori nori "

		// reinstall uninstalls the service of a program, whose data is in a
		// directory, and installs it again.
		reinstall := func(t *testing.T, program, data, flags string) {
			t.Helper()
			if said := m.must(t, nori+program+" uninstall"); !strings.Contains(said, data) {
				t.Errorf("printed %q, want it to say that the data is in %s", said, data)
			}
			if left := m.must(t, userSystemctl+"list-units --all --plain --no-legend nori-"+program+".service"); left != "" {
				t.Errorf("systemd still knows the service: %s", left)
			}
			if again := m.must(t, nori+program+" install "+flags); tokenPattern.MatchString(again) {
				t.Error("installing it again created an access token, as if there was no data")
			}
		}
		t.Run("of the agent", func(t *testing.T) {
			reinstall(t, "agent", agentData, "")
			i.waitForMachine(t, m, true)
		})
		t.Run("of the server", func(t *testing.T) {
			// Without the right quotes, systemd would change this name.
			const data = serverData + `/50% "$HOME" \data`
			flags := "--listen " + m.serverAddress() + " --data '" + data + "'"
			moved := m.must(t, nori+"server install "+flags)
			reinstall(t, "server", data, flags)
			m.signIn(t, m, tokenPattern.FindString(moved))
		})
	})
}

// listedContainer is what "nori container list" says about a container.
type listedContainer struct {
	Machine string `json:"machine"`
	Name    string `json:"name"`
	Image   string `json:"image"`
	State   string `json:"state"`
	Kind    string `json:"kind"`
}

type containerList struct {
	Containers      []listedContainer `json:"containers"`
	MissingMachines []string          `json:"missing_machines"`
}

// podmanContainers returns what the list should say of the containers of a
// machine, according to its Podman.
func (m *machine) podmanContainers(t *testing.T) []listedContainer {
	t.Helper()
	var listed []struct {
		Names []string `json:"Names"`
		Image string   `json:"Image"`
		State string   `json:"State"`
	}
	output := m.must(t, "sudo -iu nori podman ps --all --format json")
	if err := json.Unmarshal([]byte(output), &listed); err != nil {
		t.Fatalf("podman printed %q: %v", output, err)
	}
	var containers []listedContainer
	for _, c := range listed {
		containers = append(containers, listedContainer{m.system, c.Names[0], c.Image, c.State, "unmanaged"})
	}
	slices.SortFunc(containers, func(a, b listedContainer) int { return strings.Compare(a.Name, b.Name) })
	return containers
}

func TestOneServerShowsTheContainersOfBothMachines(t *testing.T) {
	home, other := pair[0], pair[1]
	step(t, "containers that nori did not create", func(t *testing.T, m *machine) {
		m.prepare(t)
		m.createImage(t)
		m.startContainer(t, "web")
		m.startContainer(t, "frozen")
		m.must(t, `sudo -iu nori podman pause frozen
sudo -iu nori podman create --name never-started probe cat
sudo -iu nori podman run --name ended probe cat /dev/null
sudo -iu nori mkdir -p files && sudo -iu nori podman create --name from-directory --rootfs files cat`)
	})
	i := install(t, home, pair...)
	i.join(t, home)
	i.join(t, other)

	var ofHome, ofOther []listedContainer
	t.Run("as Podman does", func(t *testing.T) {
		ofHome, ofOther = home.podmanContainers(t), other.podmanContainers(t)
		for _, containers := range [][]listedContainer{ofHome, ofOther} {
			if len(containers) != 5 {
				t.Fatalf("a machine has %d containers, want 5: %v", len(containers), containers)
			}
		}
		list := answerOf[containerList](t, home, "container list")
		if want := slices.Concat(ofHome, ofOther); !slices.Equal(list.Containers, want) {
			t.Errorf("container list has:\n%v\nwant:\n%v", list.Containers, want)
		}
		if len(list.MissingMachines) != 0 {
			t.Errorf("the list is missing the containers of %v", list.MissingMachines)
		}
	})
	t.Run("to a person at another computer", func(t *testing.T) {
		if got := answerOf[containerList](t, other, "container list").Containers; len(got) != 10 {
			t.Errorf("container list has %d containers, want 10", len(got))
		}
	})
	t.Run("or those of one machine", func(t *testing.T) {
		if got := answerOf[containerList](t, home, "container list --machine "+other.system).Containers; !slices.Equal(got, ofOther) {
			t.Errorf("container list has:\n%v\nwant:\n%v", got, ofOther)
		}
	})
	t.Run("but not those of root", func(t *testing.T) {
		m := other
		m.must(t, "tar --create --files-from /dev/null | sudo podman import --quiet - of-root && sudo podman create --name of-root of-root cat")
		got := answerOf[containerList](t, home, "container list").Containers
		m.must(t, "sudo podman rm of-root && sudo podman rmi of-root")
		if slices.ContainsFunc(got, func(c listedContainer) bool { return c.Name == "of-root" }) {
			t.Error("container list has a container of root")
		}
	})

	checkMissing := func(t *testing.T) {
		t.Helper()
		list := answerOf[containerList](t, home, "container list")
		if !slices.Equal(list.Containers, ofHome) {
			t.Errorf("container list has:\n%v\nwant:\n%v", list.Containers, ofHome)
		}
		if !slices.Equal(list.MissingMachines, []string{other.system}) {
			t.Errorf("the list is missing the containers of %v, want %s", list.MissingMachines, other.system)
		}
	}
	t.Run("and names the machine whose agent hangs", func(t *testing.T) {
		other.must(t, userSystemctl+"kill --signal STOP nori-agent")
		checkMissing(t)
		other.must(t, userSystemctl+"kill --signal CONT nori-agent")
		waitUntil(t, other.system+" answers again", func() bool {
			return len(answerOf[containerList](t, home, "container list").MissingMachines) == 0
		})
	})
	t.Run("and names the machine whose agent is stopped", func(t *testing.T) {
		other.must(t, userSystemctl+"stop nori-agent")
		i.waitForMachine(t, other, false)
		checkMissing(t)
		other.must(t, userSystemctl+"start nori-agent")
		i.waitForMachine(t, other, true)
	})
	t.Run("and changes none of them", func(t *testing.T) {
		if now := home.podmanContainers(t); !slices.Equal(now, ofHome) {
			t.Errorf("the containers of %s were\n%v\nand are now\n%v", home.system, ofHome, now)
		}
		if now := other.podmanContainers(t); !slices.Equal(now, ofOther) {
			t.Errorf("the containers of %s were\n%v\nand are now\n%v", other.system, ofOther, now)
		}
	})
}

func TestMachinesComeBack(t *testing.T) {
	home, other := pair[0], pair[1]
	step(t, "prepare", func(t *testing.T, m *machine) { m.prepare(t); m.createImage(t) })
	i := install(t, home, pair...)
	i.join(t, home)
	i.join(t, other)

	t.Run("after the network fails", func(t *testing.T) {
		// Nothing goes from one machine to the other, and nobody tells them.
		other.must(t, "sudo ip route add blackhole "+home.private)
		began := time.Now()
		waitAtMost(t, 30*time.Second, "the list says that "+other.system+" is offline", func() bool { return i.isListed(t, other, false) })
		t.Logf("offline after %v", time.Since(began).Round(time.Second))
		if !i.isListed(t, home, true) {
			t.Errorf("%s is offline too", home.system)
		}

		other.must(t, "sudo ip route delete blackhole "+home.private)
		began = time.Now()
		i.waitForMachine(t, other, true)
		t.Logf("online after %v", time.Since(began).Round(time.Second))
	})
	t.Run("after the server stops for a while", func(t *testing.T) {
		home.must(t, userSystemctl+"stop nori-server")
		for _, m := range pair {
			waitUntil(t, "the agent of "+m.system+" notices", func() bool {
				return strings.Contains(m.must(t, "sudo journalctl --output cat --no-pager --since -30s _SYSTEMD_USER_UNIT=nori-agent.service"), "not connected to the server")
			})
		}
		home.must(t, userSystemctl+"start nori-server")
		for _, m := range pair {
			i.waitForMachine(t, m, true)
		}
	})
	t.Run("and show the Podman that was updated while they stay connected", func(t *testing.T) {
		// The machine already has the newest Podman of its system, so a stand-in
		// says that there is a newer one.
		const updated = "/usr/local/bin/podman"
		other.must(t, `printf '#!/bin/sh\n[ "$1" != --version ] && exec /usr/bin/podman "$@"\necho podman version 99.0.0\n' | `+
			"sudo tee "+updated+" && sudo chmod 755 "+updated)
		defer other.must(t, "sudo rm "+updated)
		waitUntil(t, "the list shows the new version", func() bool {
			return slices.ContainsFunc(i.machines(t), func(listed listedMachine) bool {
				return listed.Name == other.system && listed.PodmanVersion == "99.0.0"
			})
		})
	})
	t.Run("after both restart, with nobody logged in", func(t *testing.T) {
		step(t, "restart", func(t *testing.T, m *machine) { m.restart(t) })
		began := time.Now()
		for _, m := range pair {
			// The server can take a moment to start.
			waitUntil(t, m.system+" is online", func() bool {
				return home.run(t, "nori machine list").exitCode == 0 && i.isListed(t, m, true)
			})
		}
		t.Logf("online %v after both let someone sign in", time.Since(began).Round(time.Second))
		for _, m := range pair {
			if state := strings.TrimSpace(m.must(t, "loginctl show-user nori --property=State --value")); state != "lingering" {
				t.Errorf("nori is %s on %s, want nobody logged in", state, m.system)
			}
		}
	})
	t.Run("and the first to use Podman after that can stop", func(t *testing.T) {
		answerOf[containerList](t, home, "container list") // the agents ask Podman
		other.startContainer(t, "web")
		web := other.inspect(t, "web")
		other.must(t, userSystemctl+"stop nori-agent")
		if now := other.inspect(t, "web"); now != web {
			t.Errorf("the container was\n%s\nand is now\n%s", web, now)
		}
	})
}

// callersOf returns the address and port of everyone who is connected to the
// server on the machine.
func (m *machine) callersOf(t *testing.T) []string {
	t.Helper()
	return strings.Fields(m.must(t, "ss --no-header --tcp --numeric state established '( sport = :6674 )' | awk '{print $4}'"))
}

// call opens a connection from the machine to the server on another one, sends
// exactly this text over it, and reads nothing. It returns the address and port
// that the server sees.
func (m *machine) call(t *testing.T, home *machine, text string) string {
	t.Helper()
	before := home.callersOf(t)
	conn, err := m.connection.Dial("tcp", home.serverAddress()) // from the machine, and not from this computer
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	if _, err := io.WriteString(tls.Client(conn, &tls.Config{InsecureSkipVerify: true}), text); err != nil {
		t.Fatal(err)
	}
	for _, caller := range home.callersOf(t) {
		if !slices.Contains(before, caller) {
			return caller
		}
	}
	t.Fatal("the server does not have the connection")
	return ""
}

func TestServerGivesUpOnlyOnCallersThatStall(t *testing.T) {
	home, other := pair[0], pair[1]
	step(t, "prepare", func(t *testing.T, m *machine) { m.prepare(t); m.createImage(t) })
	other.startContainer(t, "web")
	i := install(t, home, pair...)
	i.join(t, home)
	i.join(t, other)
	agents := home.callersOf(t)
	if len(agents) != len(pair) {
		t.Fatalf("the server has the connections %v, want one for each agent", agents)
	}

	authorization := "Authorization: Bearer " + i.token + "\r\n"
	const create = "POST /api/v1/access-tokens HTTP/1.1\r\nHost: nori\r\nContent-Length: 100\r\n"
	began := time.Now()
	for _, caller := range []struct{ name, text string }{
		{"that stops halfway without an access token", create + "\r\n{"},
		{"that stops halfway with an access token", create + authorization + "\r\n{"},
		// These are far more answers than what the two machines keep for the caller.
		{"that does not read the answers", strings.Repeat("GET /api/openapi.json HTTP/1.1\r\nHost: nori\r\n"+authorization+"\r\n", 1000)},
	} {
		t.Run(caller.name, func(t *testing.T) {
			address, began := other.call(t, home, caller.text), time.Now()
			waitAtMost(t, time.Minute, "the server gives up on it", func() bool { return !slices.Contains(home.callersOf(t), address) })
			t.Logf("closed after %v", time.Since(began).Round(time.Second))
		})
	}
	t.Run("and not on an agent", func(t *testing.T) {
		if now := home.callersOf(t); !slices.Equal(slices.Sorted(slices.Values(now)), slices.Sorted(slices.Values(agents))) {
			t.Errorf("the server has the connections %v, want the ones of the agents from before: %v", now, agents)
		}
		list := answerOf[containerList](t, home, "container list")
		if want := other.podmanContainers(t); !slices.Equal(list.Containers, want) {
			t.Errorf("container list has:\n%v\nwant:\n%v", list.Containers, want)
		}
		if len(list.MissingMachines) != 0 {
			t.Errorf("the list is missing the containers of %v", list.MissingMachines)
		}
		t.Logf("the same connections as %v before: %v", time.Since(began).Round(time.Second), agents)
	})
}

func TestServerIsInstalledAfterAFirstStartThatWasCutShort(t *testing.T) {
	onEach(t, func(t *testing.T, m *machine) {
		m.prepare(t)
		// This is what is left of a start that ended while it wrote the key.
		m.must(t, "sudo -iu nori mkdir -p -m 700 "+serverData+" && printf short | sudo -iu nori tee "+serverData+"/nori.key")
		install(t, m, m)
		m.must(t, userSystemctl+"restart nori-server")
		waitUntil(t, "the server answers after it starts again", func() bool { return m.run(t, "nori whoami").exitCode == 0 })
	})
}

func TestInstalledServerWarnsWhenOthersCanReadItsKey(t *testing.T) {
	onEach(t, func(t *testing.T, m *machine) {
		m.prepare(t)
		const data = "/srv/nori" // other users can enter it, unlike the home of nori
		const key = data + "/nori.key"
		m.must(t, "sudo install --directory --owner nori --group nori --mode 755 "+data)
		defer m.must(t, "sudo rm -rf "+data)
		defer func() {
			if err := m.clean(); err != nil {
				t.Error(err)
			}
		}()
		r := m.nori(t, "server install --listen", m.serverAddress(), "--data", data)
		if r.exitCode != 0 {
			t.Fatalf("server install exited with %d: %s", r.exitCode, r.stderr)
		}
		m.signIn(t, m, tokenPattern.FindString(r.stdout))

		// restart starts the server again, and returns what this start wrote.
		restart := func(t *testing.T) string {
			t.Helper()
			m.must(t, userSystemctl+"restart nori-server")
			waitUntil(t, "the server answers", func() bool { return m.run(t, "nori whoami").exitCode == 0 })
			return m.must(t, "sudo journalctl --output cat --no-pager _SYSTEMD_INVOCATION_ID="+m.property(t, "nori-server", "InvocationID"))
		}
		for _, owner := range []struct{ name, runs, fix string }{
			{"nori", "sudo -iu nori sh -c", "chmod 600 '" + key + "'"},
			{"root", "sh -c", "sudo chown " + strings.TrimSpace(m.must(t, "id -u nori")) + " '" + key + "' && sudo chmod 600 '" + key + "'"},
		} {
			t.Run("and says how to change that if it is of "+owner.name, func(t *testing.T) {
				m.must(t, "sudo chown "+owner.name+" "+key+" && sudo chmod 644 "+key)
				if log, want := restart(t), "To change that: "+owner.fix+" ("; !strings.Contains(log, want) {
					t.Errorf("the log does not say %q:\n%s", want, log)
				}
				m.must(t, owner.runs+` "`+owner.fix+`"`)
				if log := restart(t); strings.Contains(log, "Warning") {
					t.Errorf("the log still warns after %s:\n%s", owner.fix, log)
				}
			})
		}
	})
}

// auditEntry is what the audit log says about an action.
type auditEntry struct {
	User        string `json:"user"`
	AccessToken string `json:"access_token_name"`
	Action      string `json:"action"`
	Target      string `json:"target"`
	Result      string `json:"result"`
	Repeats     int    `json:"repeats"`
}

func (i *installation) auditLog(t *testing.T) []auditEntry {
	t.Helper()
	return answerOf[struct {
		Entries []auditEntry `json:"entries"`
	}](t, i.home, "audit list").Entries
}

// Exit codes of nori.
const (
	exitUnauthenticated = 3
	exitDenied          = 5
)

// forgedCertificate returns a certificate that says that a server issued it, as
// the one of an agent does, and its key.
func forgedCertificate(t *testing.T) (key, certificate []byte) {
	t.Helper()
	private, err := mldsa.GenerateKey(mldsa.MLDSA65())
	if err != nil {
		t.Fatal(err)
	}
	if key, err = x509.MarshalPKCS8PrivateKey(private); err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		Subject:     pkix.Name{CommonName: "Nori certificate authority"},
		NotBefore:   time.Now().Add(-24 * time.Hour),
		NotAfter:    time.Now().Add(24 * time.Hour),
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	if certificate, err = x509.CreateCertificate(rand.Reader, template, template, private.Public(), private); err != nil {
		t.Fatal(err)
	}
	return key, certificate
}

func TestRemovedMachineLosesAccess(t *testing.T) {
	// The other way around from the tests before.
	home, other := pair[1], pair[0]
	step(t, "prepare", func(t *testing.T, m *machine) { m.prepare(t); m.createImage(t) })
	other.startContainer(t, "web")
	web := other.inspect(t, "web")
	i := install(t, home, pair...)
	i.join(t, home)
	command := i.join(t, other)

	t.Run("a person who can only read does not remove it", func(t *testing.T) {
		assistant := answerOf[struct {
			Token string `json:"access_token"`
		}](t, home, "token create assistant --permission read").Token
		other.signIn(t, home, assistant)
		if r := other.run(t, "nori machine remove "+other.system); r.exitCode != exitDenied {
			t.Errorf("machine remove exited with %d, want %d: %s", r.exitCode, exitDenied, r.stderr)
		}
		i.waitForMachine(t, other, true)
	})
	t.Run("its agent stops, and so does one with a copy of its key", func(t *testing.T) {
		key := other.must(t, "sudo cat "+agentData+"/agent.json")
		const stolen = serverData + "/stolen"
		home.runWith(t, "sudo -iu nori mkdir "+stolen+" && sudo -iu nori tee "+stolen+"/agent.json >/dev/null", strings.NewReader(key), nil)
		home.must(t, "sudo systemd-run --quiet --user --machine nori@.host --unit nori-stolen nori agent --data "+stolen)
		waitUntil(t, "the copy is refused while the agent is connected", func() bool {
			return strings.Contains(home.logOf(t, "nori-stolen"), "another agent of this machine is connected")
		})

		home.must(t, "nori machine remove "+other.system)
		for service, m := range map[string]*machine{"nori-agent": other, "nori-stolen": home} {
			// Systemd would say "activating" if it was about to start it again.
			waitUntil(t, service+" ends", func() bool { return m.property(t, service, "ActiveState") == "failed" })
			if code := m.property(t, service, "ExecMainStatus"); code != fmt.Sprint(exitUnauthenticated) {
				t.Errorf("%s exited with %s, want %d", service, code, exitUnauthenticated)
			}
		}
		home.must(t, userSystemctl+"reset-failed nori-stolen")
		left := i.machines(t)
		if len(left) != 1 {
			t.Fatalf("the server has %d machines, want 1: %v", len(left), left)
		}
		if left[0].Name != home.system {
			t.Errorf("the server has the machine %s, want %s", left[0].Name, home.system)
		}
	})
	t.Run("its containers go on", func(t *testing.T) {
		if now := other.inspect(t, "web"); now != web {
			t.Errorf("the container was\n%s\nand is now\n%s", web, now)
		}
	})
	t.Run("it does not come back on its own", func(t *testing.T) {
		if r := other.nori(t, "agent install"); r.exitCode != exitUnauthenticated {
			t.Errorf("agent install exited with %d, want %d: %s", r.exitCode, exitUnauthenticated, r.stderr)
		}
	})
	t.Run("nor with the join token that it used", func(t *testing.T) {
		if r := other.run(t, "sudo -iu nori "+command); r.exitCode != exitUnauthenticated {
			t.Errorf("the command exited with %d, want %d: %s", r.exitCode, exitUnauthenticated, r.stderr)
		}
	})
	t.Run("nor with a certificate that the server did not issue", func(t *testing.T) {
		var membership map[string]any
		if err := json.Unmarshal([]byte(other.must(t, "sudo cat "+agentData+"/agent.json")), &membership); err != nil {
			t.Fatal(err)
		}
		membership["key"], membership["certificate"] = forgedCertificate(t)
		forged, err := json.Marshal(membership)
		if err != nil {
			t.Fatal(err)
		}
		const data = agentData + "/forged"
		other.runWith(t, "sudo -iu nori mkdir "+data+" && sudo -iu nori tee "+data+"/agent.json >/dev/null", bytes.NewReader(forged), nil)
		start := len(i.auditLog(t))
		other.must(t, "sudo systemd-run --quiet --user --machine nori@.host --unit nori-forged nori agent --data "+data)
		waitUntil(t, "the audit log has the attempt", func() bool { return len(i.auditLog(t)) > start })
		other.must(t, userSystemctl+"stop nori-forged")
	})
	t.Run("but with a new one", func(t *testing.T) { i.join(t, other) })
	t.Run("the audit log says all of it", func(t *testing.T) {
		admin := auditEntry{User: "admin", AccessToken: "first", Result: "success"}
		did := func(action, target string) auditEntry {
			entry := admin
			entry.Action, entry.Target = action, target
			return entry
		}
		want := []auditEntry{
			{Action: "create-access-token", Target: "first", Result: "success"},
			did("add-machine", ""),
			did("join-machine", home.system),
			did("add-machine", ""),
			did("join-machine", other.system),
			did("create-access-token", "assistant"),
			{User: "admin", AccessToken: "assistant", Action: "remove-machine", Target: other.system, Result: "denied"},
			{Action: "connect-machine", Target: other.system, Result: "denied"}, // the copy, while the agent is connected
			did("remove-machine", other.system),
			{Action: "connect-machine", Target: other.system, Result: "denied"},
			{User: "admin", AccessToken: "first", Action: "join-machine", Result: "denied"},
			{Action: "connect-machine", Result: "denied"},
			did("add-machine", ""),
			did("join-machine", other.system),
		}
		// Every other attempt to use the key of the machine is only counted by now.
		if got := i.auditLog(t); !slices.Equal(got, want) {
			t.Errorf("the audit log has:\n%+v\nwant:\n%+v", got, want)
		}
	})
	step(t, "no journal has a secret", func(t *testing.T, m *machine) { m.checkLog(t) })
}

// takeOver returns a machine that joined a server as whoever controls it has it:
// with its key, and with what its agent keeps of the last connection.
func (m *machine) takeOver(t *testing.T) *hostile.Machine {
	t.Helper()
	var membership struct {
		Key         []byte `json:"key"`
		Certificate []byte `json:"certificate"`
	}
	if err := json.Unmarshal([]byte(m.must(t, "sudo cat "+agentData+"/agent.json")), &membership); err != nil {
		t.Fatal(err)
	}
	key, err := x509.ParsePKCS8PrivateKey(membership.Key)
	if err != nil {
		t.Fatal(err)
	}
	return &hostile.Machine{
		Certificate:    tls.Certificate{Certificate: [][]byte{membership.Certificate}, PrivateKey: key},
		LastConnection: m.must(t, "sudo cat "+agentData+"/last-connection.json"),
	}
}

// connectHostile connects a machine that was taken over to a server, from the
// machine itself, until the caller calls stop.
func (m *machine) connectHostile(t *testing.T, home *machine, taken *hostile.Machine) (stop func()) {
	t.Helper()
	conn, err := m.connection.Dial("tcp", home.serverAddress()) // from the machine, and not from this computer
	if err != nil {
		t.Fatal(err)
	}
	return taken.Connect(conn)
}

func TestHostileMachineHarmsOnlyItself(t *testing.T) {
	home, other := pair[0], pair[1]
	step(t, "prepare", func(t *testing.T, m *machine) { m.prepare(t); m.createImage(t) })
	i := install(t, home, pair...)
	i.join(t, home)
	i.join(t, other)
	home.startContainer(t, "web")
	other.must(t, userSystemctl+"stop nori-agent")
	began := strings.TrimSpace(home.must(t, "date +%s"))
	const container = `[{"name":"site","image":"nginx","state":"running","created_at":"2026-01-01T00:00:00Z"}]`
	taken := other.takeOver(t)

	t.Run("with a time that does not exist, it does not hide the containers of others", func(t *testing.T) {
		taken.Answers = map[string]string{
			hostile.Description: hostile.HonestMachine,
			hostile.Containers:  strings.Replace(container, "00:00:00Z", "00:00:00+24:00", 1),
		}
		t.Cleanup(other.connectHostile(t, home, taken))
		i.waitForMachine(t, other, true)
		r := home.run(t, "nori container list")
		if r.exitCode != 0 {
			t.Errorf("container list exited with %d", r.exitCode)
		}
		if !strings.Contains(r.stdout, "web") {
			t.Errorf("printed %q, want the container of %s", r.stdout, home.system)
		}
		if want := "missing the containers of " + other.system; !strings.Contains(r.stderr, want) {
			t.Errorf("printed %q, want it to say %q", r.stderr, want)
		}
	})
	t.Run("with a name of a million characters, it does not fill the log", func(t *testing.T) {
		i.waitForMachine(t, other, false) // the agent of the subtest before
		taken.Answers = map[string]string{
			hostile.Description: hostile.HonestMachine,
			hostile.Containers:  strings.Replace(container, "site", strings.Repeat("n", 1_000_000), 1),
		}
		t.Cleanup(other.connectHostile(t, home, taken))
		i.waitForMachine(t, other, true)
		home.must(t, "nori container list")
		log := "sudo journalctl --output cat --no-pager --since @" + began + " _SYSTEMD_USER_UNIT=nori-server.service"
		if said := home.must(t, log+" | grep -c 'cannot be the name of a container' || true"); said == "0\n" {
			t.Error("the log does not say why the containers are missing")
		}
		longest, err := strconv.Atoi(strings.TrimSpace(home.must(t, log+" | wc --max-line-length")))
		if err != nil {
			t.Fatal(err)
		}
		if longest > 2000 {
			t.Errorf("a line of the log has %d characters", longest)
		}
	})
}
