package test

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/enzopita/nori/test/hostile"
)

// checkPortsOf checks that the app blog/web has these ports, that its machine opens
// them, and that no other app can have one.
func (i *interruption) checkPortsOf(created app, after string) {
	i.t.Helper()
	if now := i.admin.appNow(); !slices.Equal(now.Ports, created.Ports) {
		i.t.Errorf("after %s, the app has the ports %+v, want %+v", after, now.Ports, created.Ports)
	}
	unit := i.web.unitOfApp(created.ID)
	for _, port := range created.Ports {
		if want := fmt.Sprintf("\nPublishPort=%s:%d\n", port.Address, port.Container); !strings.Contains(unit, want) {
			i.t.Errorf("after %s, the unit of the app does not have %q:\n%s", after, want, unit)
		}
		i.checkTaken(port.Machine, after)
	}
}

// checkTaken checks that a port of the machine web is the one of blog/web, so that no
// other app can have it.
func (i *interruption) checkTaken(port int, after string) {
	i.t.Helper()
	r := i.admin.createApp("blog/other", "--image", "nginx:1.29", "--port", fmt.Sprintf("%d:80", port))
	if want := "the app blog/web has it"; r.exitCode != exitConflict || !strings.Contains(r.stderr, want) {
		i.t.Errorf("after %s, creating another app with the port %d exited with %d and printed %q, want %d and %q", after, port, r.exitCode, r.stderr, exitConflict, want)
	}
}

func TestAppKeepsItsPortsWhileItExists(t *testing.T) {
	t.Parallel()
	i := startsInterruption(t)
	i.releaseData = func() {}
	created := i.admin.createdApp("blog/web", "--port", "80", "--port", fmt.Sprintf("%d:443", freePort(t)))
	if len(created.Ports) != 2 {
		t.Fatalf("the app has the ports %+v, want two", created.Ports)
	}
	for _, action := range []string{"stop", "start", "restart"} {
		i.admin.changed(action, "blog/web")
		i.checkPortsOf(created, "app "+action)
	}
	i.killAgent()
	i.checkPortsOf(created, "another start of the agent")
	i.killServer()
	i.checkPortsOf(created, "another start of the server")
	i.admin.changed("stop", "blog/web")
	i.admin.changed("start", "blog/web")
	i.checkPortsOf(created, "all of that")
}

func TestRemovedAppFreesItsPorts(t *testing.T) {
	t.Parallel()
	for name, prepare := range map[string]func(admin, web *computer, created app){
		"when it was running": func(*computer, *computer, app) {},
		"when it was stopped": func(admin, _ *computer, _ app) { admin.changed("stop", "blog/web") },
		"when it was failing": func(_, web *computer, created app) { web.endsApp(created.ID, 3) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin, web := startServerWithMachine(t)
			created := admin.createdApp("blog/web", "--port", "80", "--port", fmt.Sprintf("%d:443", freePort(t)))
			prepare(admin, web, created)

			admin.changed("remove", "blog/web")
			admin.checkFree(created.Ports)
		})
	}
}

// checkFree checks that another app of the machine web can have all of these ports.
func (c *computer) checkFree(ports []appPort) {
	c.t.Helper()
	var flags []string
	for _, port := range ports {
		flags = append(flags, "--port", fmt.Sprintf("%d:%d", port.Machine, port.Container))
	}
	if other := c.createdApp("blog/other", flags...); len(ports) == 0 || !slices.Equal(other.Ports, ports) {
		c.t.Errorf("the other app has the ports %+v, want %+v", other.Ports, ports)
	}
}

func TestRemovalThatWasInterruptedFreesThePorts(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		interrupt func(i *interruption, backup string)
		result    string
	}{
		"in its agent":  {func(i *interruption, _ string) { i.killAgent() }, "succeeded"},
		"in its server": {func(i *interruption, _ string) { i.killServer() }, "succeeded"},
		"in an agent that lost it": {func(i *interruption, backup string) {
			kill(i.agent.cmd)
			<-i.agent.exited
			i.releaseData()
			i.acceptRestored(backup)
		}, "abandoned"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			i := startsInterruption(t)
			created := i.admin.createdApp("blog/web", "--port", "80", "--port", fmt.Sprintf("%d:443", freePort(t)))
			backup := i.web.backUpAgent()
			i.releaseData = i.web.makesSystemd("reloads-held")
			i.operation = readJSON[appOperation](i.admin, "app", "remove", "blog/web", "--yes", "--no-wait").ID
			waitUntil(t, "the machine removes the unit", func() bool {
				return !slices.ContainsFunc(i.web.traces(), func(name string) bool { return strings.Contains(name, created.ID) })
			})
			for _, port := range created.Ports {
				i.checkTaken(port.Machine, "a part of the removal")
			}

			test.interrupt(i, backup)
			i.waitForEnd(test.result)
			i.admin.checkFree(created.Ports)
		})
	}
}

// acceptRestored starts an agent from a backup, and lets it in although it does not have
// the permission of an operation.
func (i *interruption) acceptRestored(backup string) {
	i.t.Helper()
	i.web.restoreAgent(backup)
	i.agent = i.web.startAgentOffline()
	i.agent.waitForMessage(saysMissingOperation)
	if r := i.admin.nori("", "machine", "accept", "web", "--yes"); r.exitCode != 0 {
		i.t.Fatalf("machine accept exited with %d: %s", r.exitCode, r.stderr)
	}
	i.admin.waitLongerForMachine(lettingIn, "web", true)
}

// waitForEnd waits until the operation ends, and checks how.
func (i *interruption) waitForEnd(result string) {
	i.t.Helper()
	waitUntil(i.t, "the operation ends", func() bool { return i.admin.operation(i.operation).EndedAt != "" })
	if o := i.admin.operation(i.operation); o.Result != result {
		i.t.Errorf("the operation has %s (%s), want %s", o.Result, o.Reason, result)
	}
	i.admin.waitForMachine("web", true)
}

func TestCreationThatNeverBeganFreesItsPorts(t *testing.T) {
	t.Parallel()
	admin, data := newComputer(t), t.TempDir()
	s := admin.startServer("--data", data, "--listen", ownAddress())
	admin.signIn(s)
	admin.createProject("blog")
	asked, goOn := make(chan struct{}), make(chan struct{})
	web := &hostile.Machine{
		Certificate: admin.joinByHand(s, "web"),
		Answers:     map[string]string{hostile.Description: hostile.HonestMachine, hostile.Ports: "[]"},
		Progress:    saysCreated,
		Hesitate:    sync.OnceFunc(func() { close(asked); <-goOn }),
	}
	disconnect := connectHostile(t, s, web)
	admin.waitForMachine("web", true)
	started := admin.startsApp("--port", "80")
	<-asked
	kill(s.cmd)
	<-s.exited
	close(goOn)
	disconnect()

	s = admin.startServer("--data", data, "--listen", s.address)
	if o := admin.operation(started.ID); o.Result != "failed" {
		t.Errorf("the operation has %s, want failed", o.Result)
	}
	t.Cleanup(connectHostile(t, s, web))
	admin.waitForMachine("web", true)
	admin.checkFree(started.Ports)
}

func TestCreationThatItsMachineRefusesFreesItsPorts(t *testing.T) {
	t.Parallel()
	admin := hostileMachine(t, "", map[string]string{hostile.Ports: "[]"})
	for _, name := range []string{"blog/web", "blog/other"} {
		r := admin.createApp(name, "--image", "nginx:1.29", "--port", "8080:80")
		if want := "the machine did not accept the operation"; r.exitCode != exitNotDone || !strings.Contains(r.stderr, want) {
			t.Errorf("creating %s exited with %d and printed %q, want %d and %q", name, r.exitCode, r.stderr, exitNotDone, want)
		}
	}
}

// Nobody knows whether the machine opens the ports of an app whose creation was
// abandoned, so the app keeps them until someone removes it.
func TestAppWhoseCreationWasAbandonedKeepsItsPortsUntilItIsRemoved(t *testing.T) {
	t.Parallel()
	i := startsInterruption(t)
	backup := i.web.backUpAgent()
	release := i.web.holdsDownloads()
	started := i.admin.startsApp("--port", "80")
	i.operation = started.ID
	i.admin.waitForStep(started.ID, "downloading")
	kill(i.agent.cmd)
	<-i.agent.exited
	release()
	i.acceptRestored(backup)
	i.waitForEnd("abandoned")

	if now := i.admin.appNow(); !slices.Equal(now.Ports, started.Ports) || len(now.Ports) != 1 {
		t.Fatalf("the app has the ports %+v, want %+v", now.Ports, started.Ports)
	}
	i.checkTaken(started.Ports[0].Machine, "the creation was abandoned")
	i.admin.changed("remove", "blog/web")
	i.admin.checkFree(started.Ports)
}

func TestPortsOfARemovedMachineAreFreeOnTheNextOneWithItsName(t *testing.T) {
	t.Parallel()
	i := startsInterruption(t)
	created := i.admin.createdApp("blog/web", "--port", "80")
	if r := i.admin.nori("", "machine", "remove", "web"); r.exitCode != 0 {
		t.Fatalf("machine remove exited with %d: %s", r.exitCode, r.stderr)
	}
	newMachine(t, "5.4.2").join(i.admin, "web")
	i.admin.checkFree(created.Ports)
}
