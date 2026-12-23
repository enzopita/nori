package test

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/enzopita/nori/test/hostile"
)

// checkPorts checks that the app blog/web has these ports, that its machine web opens
// them and no other, and that no other app can have one.
func (c *computer) checkPorts(web *computer, ports []appPort, after string) {
	c.t.Helper()
	now := c.appNow()
	if !slices.Equal(now.Ports, ports) {
		c.t.Errorf("after %s, the app has the ports %+v, want %+v", after, now.Ports, ports)
	}
	unit := web.unitOfApp(now.ID)
	if got := strings.Count(unit, "\nPublishPort="); got != len(ports) {
		c.t.Errorf("after %s, the unit of the app opens %d ports, want %d:\n%s", after, got, len(ports), unit)
	}
	for _, port := range ports {
		if want := fmt.Sprintf("\nPublishPort=%s:%d\n", port.Address, port.Container); !strings.Contains(unit, want) {
			c.t.Errorf("after %s, the unit of the app does not have %q:\n%s", after, want, unit)
		}
		c.checkTaken(port.Machine, after)
	}
}

// checkTaken checks that a port of the machine web is the one of blog/web, so that no
// other app can have it.
func (c *computer) checkTaken(port int, after string) {
	c.t.Helper()
	r := c.createApp("blog/other", "--image", "nginx:1.29", "--port", fmt.Sprintf("%d:80", port))
	if r.exitCode != exitConflict {
		c.t.Errorf("after %s, creating another app with the port %d exited with %d, want %d: %s", after, port, r.exitCode, exitConflict, r.stderr)
	}
	if want := "the app blog/web has it"; !strings.Contains(r.stderr, want) {
		c.t.Errorf("after %s, creating another app with the port %d printed %q, want it to say %q", after, port, r.stderr, want)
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
	for _, action := range []string{"stop", "apply", "start", "restart", "change", "apply"} {
		i.admin.changed(action, "blog/web", argumentsOf[action]...)
		i.admin.checkPorts(i.web, created.Ports, "app "+action)
	}
	i.killAgent()
	i.admin.checkPorts(i.web, created.Ports, "another start of the agent")
	i.killServer()
	i.admin.checkPorts(i.web, created.Ports, "another start of the server")
	i.admin.changed("stop", "blog/web")
	i.admin.changed("start", "blog/web")
	i.admin.checkPorts(i.web, created.Ports, "all of that")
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

// checkFree checks that another app of the machine web can have all of these ports. That
// app does not stay.
func (c *computer) checkFree(ports []appPort) {
	c.t.Helper()
	var flags []string
	for _, port := range ports {
		flags = append(flags, "--port", fmt.Sprintf("%d:%d", port.Machine, port.Container))
	}
	if len(ports) == 0 {
		c.t.Error("there is no port to check")
	}
	if other := c.createdApp("blog/other", flags...); !slices.Equal(other.Ports, ports) {
		c.t.Errorf("the other app has the ports %+v, want %+v", other.Ports, ports)
	}
	c.changed("remove", "blog/other")
}

func TestRemovalThatWasInterruptedFreesThePorts(t *testing.T) {
	t.Parallel()
	for name, interrupt := range map[string]func(*interruption){
		"in its agent":  (*interruption).killAgent,
		"in its server": (*interruption).killServer,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			i := startsInterruption(t)
			created := i.admin.createdApp("blog/web", "--port", "80", "--port", fmt.Sprintf("%d:443", freePort(t)))
			i.removesHalf(created)
			for _, port := range created.Ports {
				i.admin.checkTaken(port.Machine, "a part of the removal")
			}

			interrupt(i)
			i.waitForEnd("succeeded")
			i.admin.checkFree(created.Ports)
		})
	}
}

// removesHalf starts to remove the app blog/web, and holds the removal once its machine
// has removed the unit.
func (i *interruption) removesHalf(created app) {
	i.t.Helper()
	i.releaseData = i.web.makesSystemd("reloads-held")
	i.operation = readJSON[appOperation](i.admin, "app", "remove", "blog/web", "--yes", "--no-wait").ID
	waitUntil(i.t, "the machine removes the unit", func() bool {
		return !slices.ContainsFunc(i.web.traces(), func(name string) bool { return strings.Contains(name, created.ID) })
	})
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
		if r.exitCode != exitNotDone {
			t.Errorf("creating %s exited with %d, want %d: %s", name, r.exitCode, exitNotDone, r.stderr)
		}
		if want := "the machine did not accept the operation"; !strings.Contains(r.stderr, want) {
			t.Errorf("creating %s printed %q, want it to say %q", name, r.stderr, want)
		}
	}
}

// Nobody knows whether the machine still opens the ports of an app after an operation
// was abandoned, so the app keeps them until a removal ends.
func TestAppKeepsItsPortsAfterAnOperationWasAbandoned(t *testing.T) {
	t.Parallel()
	for name, begin := range map[string]func(i *interruption) (ports []appPort, release func()){
		"its creation": func(i *interruption) ([]appPort, func()) {
			release := i.web.holdsDownloads()
			started := i.admin.startsApp("--port", "80")
			i.operation = started.ID
			i.admin.waitForStep(started.ID, "downloading")
			return started.Ports, release
		},
		"its removal": func(i *interruption) ([]appPort, func()) {
			created := i.admin.createdApp("blog/web", "--port", "80")
			i.removesHalf(created)
			return created.Ports, i.releaseData
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			i := startsInterruption(t)
			backup := i.web.backUpAgent()
			ports, release := begin(i)
			kill(i.agent.cmd)
			<-i.agent.exited
			release()
			i.abandons(backup)
			i.waitForEnd("abandoned")

			now := i.admin.appNow()
			if !slices.Equal(now.Ports, ports) {
				t.Fatalf("the app has the ports %+v, want %+v", now.Ports, ports)
			}
			if len(now.Ports) != 1 {
				t.Fatalf("the app has the ports %+v, want one", now.Ports)
			}
			i.admin.checkTaken(ports[0].Machine, name+" was abandoned")
			i.admin.changed("remove", "blog/web")
			i.admin.checkFree(ports)
		})
	}
}

func TestPortsOfAForgottenMachineAreFreeOnTheNextOneWithItsName(t *testing.T) {
	t.Parallel()
	i := startsInterruption(t)
	created := i.admin.createdApp("blog/web", "--port", "80")
	i.admin.forgetMachine()
	newMachine(t, "5.4.2").join(i.admin, "web")
	i.admin.checkFree(created.Ports)
}
