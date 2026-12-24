package test

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
)

// openPort is what nori says of a port of the machine that leads to one of an app.
func openPort(machine, container int) appPort {
	return appPort{Container: container, Machine: machine, Address: fmt.Sprintf("127.0.0.1:%d", machine)}
}

func TestChangeAddsMovesAndRemovesPorts(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	chosen := admin.createdApp("blog/web", "--port", "80").Ports[0]
	first, second := freePort(t), freePort(t)

	r := admin.change("change", "blog/web", "--port", fmt.Sprintf("%d:443", first))
	if r.exitCode != 0 {
		t.Fatalf("app change exited with %d: %s", r.exitCode, r.stderr)
	}
	if want := fmt.Sprintf("Port 443 of the app answers at 127.0.0.1:%d, only on web itself\n", first); !strings.Contains(r.stdout, want) {
		t.Errorf("app change printed %q, want it to say %q", r.stdout, want)
	}
	admin.checkPorts(web, []appPort{chosen, openPort(first, 443)}, "adding a port")

	admin.changed("change", "blog/web", "--port", fmt.Sprintf("%d:443", second))
	admin.checkPorts(web, []appPort{chosen, openPort(second, 443)}, "moving a port")
	admin.checkFree([]appPort{openPort(first, 443)})

	admin.changed("change", "blog/web", "--remove-port", "443", "--port", fmt.Sprintf("%d:80", first))
	admin.checkPorts(web, []appPort{openPort(first, 80)}, "removing a port and choosing the other one")
	admin.checkFree([]appPort{openPort(second, 443)})
	admin.checkTaken(chosen.Machine, "the person chose another port than Nori did")

	admin.changed("change", "blog/web", "--port", "80")
	admin.checkPorts(web, []appPort{chosen}, "leaving the choice to Nori again")
	admin.checkFree([]appPort{openPort(first, 80)})
}

func TestPortIsRemovedAsTheAppHasIt(t *testing.T) { //nolint:tparallel // as below
	t.Parallel()
	_, admin, _ := startServerWithMachine(t)
	created := admin.createdApp("blog/web", "--port", "80")
	for name, test := range map[string]struct{ port, says string }{ //nolint:paralleltest // the cases share a server
		"that the app does not have": {"443", "--remove-port names a port that the app does not have. It is the one of the app, such as 80, and not the one of its machine"},
		"that is no number":          {"8080:80", "--remove-port names a port that the app does not have. It is the one of the app, such as 80, and not the one of its machine"},
	} {
		t.Run(name, func(t *testing.T) {
			admin := admin.in(t)
			refused := parseFailure(t, admin.change("change", "blog/web", "--remove-port", test.port, "--json").stderr)
			if refused.Code != "invalid-command" {
				t.Errorf("the code is %q, want invalid-command", refused.Code)
			}
			if !strings.Contains(refused.Error, test.says) {
				t.Errorf("printed %q, want it to say %q", refused.Error, test.says)
			}
		})
	}
	if now := admin.appNow(); *now.Revision != *created.Revision {
		t.Errorf("the revision is %+v, want %+v", now.Revision, created.Revision)
	}
}

func TestPortIsRemovedAsItWasGiven(t *testing.T) {
	t.Parallel()
	_, admin, _ := startServerWithMachine(t)
	admin.createdApp("blog/web", "--port", "080", "--port", "443")
	admin.changed("change", "blog/web", "--remove-port", "080")
	var left []int
	for _, port := range admin.appNow().Ports {
		left = append(left, port.Container)
	}
	if want := []int{443}; !slices.Equal(left, want) {
		t.Errorf("the app has the ports %v, want %v", left, want)
	}
}

// Until a change ends, nobody knows which of the two revisions the app will have.
func TestAppHasThePortsOfBothRevisionsDuringAChange(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		works bool
		left  func(before, after []appPort) (kept, freed []appPort)
	}{
		"that works":     {true, func(before, after []appPort) (kept, freed []appPort) { return after, before }},
		"that goes back": {false, func(before, after []appPort) (kept, freed []appPort) { return before, after }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin, web := startServerWithMachine(t)
			moved := freePort(t)
			before := admin.createdApp("blog/web", "--port", fmt.Sprintf("%d:80", freePort(t))).Ports
			if !test.works {
				web.failsToRunAppsWith("BAD=1")
			}
			release := web.holdsStarts()
			started := readJSON[appOperation](admin, "app", "change", "blog/web", "--port", fmt.Sprintf("%d:80", moved), "--port", "443", "--variable", "BAD=1", "--no-wait")
			after := started.Ports
			if len(after) != 2 {
				t.Fatalf("the ports are %+v, want two", after)
			}
			if after[0] != openPort(moved, 80) {
				t.Fatalf("the port is %+v, want %+v", after[0], openPort(moved, 80))
			}
			if after[1].Container != 443 {
				t.Fatalf("the other port is of the port %d of the container, want 443", after[1].Container)
			}
			admin.waitForStep(started.ID, "starting")
			if now := admin.appNow(); !slices.Equal(now.Ports, before) {
				t.Errorf("during the change, the app has the ports %+v, want %+v", now.Ports, before)
			}
			for _, port := range slices.Concat(before, after) {
				admin.checkTaken(port.Machine, "a part of the change")
			}

			release()
			waitUntil(t, "the operation ends", func() bool { return admin.operation(started.ID).EndedAt != "" })
			kept, freed := test.left(before, after)
			admin.checkPorts(web, kept, "the change")
			admin.checkFree(freed)
		})
	}
}

func TestPortOfAChangeIsRefusedBeforeAnythingChanges(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		has  func(admin *computer, created app) int // the port that the change asks for
		says string
	}{
		"because another app has it": {func(admin *computer, _ app) int {
			return admin.createdApp("blog/db", "--port", "5432").Ports[0].Machine
		}, "the app blog/db has it"},
		"because another program has it": {func(admin *computer, _ app) int {
			port, _ := usesPort(admin.t, "127.0.0.1")
			return port
		}, "another program of the machine has it"},
		"because it leads to another port of the app": {func(_ *computer, created app) int {
			return created.Ports[0].Machine
		}, "the app has it already, for its port 80"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin, web := startServerWithMachine(t)
			created := admin.createdApp("blog/web", "--port", "80")
			port := test.has(admin, created)
			unit, start := web.unitOfApp(created.ID), len(admin.auditLog())
			added := freePort(t)

			r := admin.change("change", "blog/web", "--port", fmt.Sprintf("%d:8443", added), "--port", fmt.Sprintf("%d:443", port), "--json")
			if r.exitCode != exitConflict {
				t.Errorf("app change exited with %d, want %d", r.exitCode, exitConflict)
			}
			refused := parseFailure(t, r.stderr)
			if refused.Code != "in-use" {
				t.Errorf("app change printed the code %q, want in-use", refused.Code)
			}
			if !strings.Contains(refused.Error, test.says) {
				t.Errorf("app change printed the error %q, want it to say %q", refused.Error, test.says)
			}
			if got, want := locationsOf(refused), []string{"body.document.ports[2].machine"}; !slices.Equal(got, want) {
				t.Errorf("blames %q, want %q", got, want)
			}
			now := admin.appNow()
			if *now.Revision != *created.Revision {
				t.Errorf("the app has the revision %+v, want %+v", *now.Revision, *created.Revision)
			}
			if !slices.Equal(now.Ports, created.Ports) {
				t.Errorf("the app has the ports %+v, want %+v", now.Ports, created.Ports)
			}
			if now := web.unitOfApp(created.ID); now != unit {
				t.Errorf("the machine has the unit\n%s\nwant\n%s", now, unit)
			}
			if web.containersOf(created.ID) != 1 {
				t.Errorf("the app had %d containers, want 1", web.containersOf(created.ID))
			}
			checkEntries(t, admin.auditLog()[start:], []entry{
				{User: "admin", AccessTokenName: "first", Action: "change-app", Target: "blog/web", Result: "denied"},
			})
			admin.checkFree([]appPort{openPort(added, 8443)})
		})
	}
}

func TestPortThatNoriChoseBeforeIsRefusedWhileAnotherProgramHasIt(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	chosen := admin.createdApp("blog/web", "--port", "80").Ports[0]
	now := openPort(freePort(t), 80)
	admin.changed("change", "blog/web", "--port", fmt.Sprintf("%d:80", now.Machine))
	stop := takePort(t, "127.0.0.1", chosen.Machine)

	r := admin.change("change", "blog/web", "--port", "80")
	if r.exitCode != exitConflict {
		t.Errorf("app change exited with %d, want %d: %s", r.exitCode, exitConflict, r.stderr)
	}
	if want := fmt.Sprintf("the app had %d before, and another program of the machine has it", chosen.Machine); !strings.Contains(r.stderr, want) {
		t.Errorf("app change printed %q, want it to say %q", r.stderr, want)
	}
	admin.checkPorts(web, []appPort{now}, "the change that was refused")
	stop()
	admin.changed("change", "blog/web", "--port", "80")
	admin.checkPorts(web, []appPort{chosen}, "the same change once the port is free")
}

func TestTwoAppsNeverChangeToTheSamePort(t *testing.T) {
	t.Parallel()
	_, admin, _ := startServerWithMachine(t)
	const people = 4
	for i := range people {
		admin.createdApp(fmt.Sprintf("blog/web-%d", i))
	}
	port, codes := fmt.Sprintf("%d:80", freePort(t)), make([]int, people)
	var asking sync.WaitGroup
	for i := range people {
		asking.Go(func() { codes[i] = admin.change("change", fmt.Sprintf("blog/web-%d", i), "--port", port).exitCode })
	}
	asking.Wait()
	slices.Sort(codes)
	if want := append([]int{0}, slices.Repeat([]int{exitConflict}, people-1)...); !slices.Equal(codes, want) {
		t.Errorf("the commands exited with %d, want %d", codes, want)
	}
}

func TestPortThatWasTakenDuringAChangeLeavesTheAppAsItWas(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	created := admin.createdApp("blog/web", "--port", "80")
	unit, port := web.unitOfApp(created.ID), freePort(t)
	release := web.holdsDownloads()
	started := readJSON[appOperation](admin, "app", "change", "blog/web", "--port", fmt.Sprintf("%d:80", port), "--volume", "files:/files", "--no-wait")
	stop := takePort(t, "127.0.0.1", port)
	release()

	waitUntil(t, "the operation ends", func() bool { return admin.operation(started.ID).EndedAt != "" })
	ended := admin.operation(started.ID)
	if ended.Result != "failed" {
		t.Errorf("the operation has %s (%s), want failed", ended.Result, ended.Reason)
	}
	if want := fmt.Sprintf("the port %d of the machine is not free anymore", port); !strings.Contains(ended.Reason, want) {
		t.Errorf("the reason is %q, want it to say %q", ended.Reason, want)
	}
	if now := web.unitOfApp(created.ID); now != unit {
		t.Errorf("the machine has the unit\n%s\nwant\n%s", now, unit)
	}
	if web.containersOf(created.ID) != 1 {
		t.Errorf("the app had %d containers, want 1", web.containersOf(created.ID))
	}
	stop()
	admin.checkPorts(web, created.Ports, "the change that failed")
	admin.checkFree([]appPort{openPort(port, 80)})
	if volumes := admin.volumes(); len(volumes) != 0 {
		t.Errorf("the server has the volumes %+v, want none", volumes)
	}
	if kept := web.keptVolumes(); len(kept) != 0 {
		t.Errorf("the machine has the volumes %q, want none", kept)
	}
}

func TestStoppedAppChangesItsPorts(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	before := openPort(freePort(t), 80)
	admin.createdApp("blog/web", "--port", fmt.Sprintf("%d:80", before.Machine))
	admin.changed("stop", "blog/web")
	stop := takePort(t, "127.0.0.1", before.Machine)
	admin.changed("change", "blog/web", "--variable", "A=1") // which adds no port
	admin.checkPorts(web, []appPort{before}, "a change of something else")

	after := openPort(freePort(t), 80)
	admin.changed("change", "blog/web", "--port", fmt.Sprintf("%d:80", after.Machine))
	admin.changed("start", "blog/web")
	admin.checkPorts(web, []appPort{after}, "the change")
	stop()
	admin.checkFree([]appPort{before})
}

func TestChangeThatWasInterruptedLeavesThePortsOfOneRevision(t *testing.T) {
	t.Parallel()
	for name, interrupt := range map[string]func(*interruption){
		"in its agent":  (*interruption).killAgent,
		"in its server": (*interruption).killServer,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			i := startsInterruption(t)
			before, after := openPort(freePort(t), 80), openPort(freePort(t), 80)
			i.admin.createdApp("blog/web", "--port", fmt.Sprintf("%d:80", before.Machine))
			i.releaseData = i.web.holdsStarts()
			i.operation = readJSON[appOperation](i.admin, "app", "change", "blog/web", "--port", fmt.Sprintf("%d:80", after.Machine), "--no-wait").ID
			i.admin.waitForStep(i.operation, "starting")

			interrupt(i)
			i.waitForEnd("succeeded")
			i.admin.checkPorts(i.web, []appPort{after}, "the change")
			i.admin.checkFree([]appPort{before})
		})
	}
}

// abandonsMove starts to give another port to the app blog/web, and abandons that
// operation once the new container runs.
func (i *interruption) abandonsMove(to appPort) {
	i.t.Helper()
	backup := i.web.backUpAgent()
	release := i.web.holdsStarts()
	i.operation = readJSON[appOperation](i.admin, "app", "change", "blog/web", "--port", fmt.Sprintf("%d:80", to.Machine), "--no-wait").ID
	i.admin.waitForStep(i.operation, "starting")
	letsCheck := i.web.holdsChecks()
	release()
	i.admin.waitForStep(i.operation, "checking")
	kill(i.agent.cmd)
	<-i.agent.exited
	letsCheck()
	i.abandons(backup)
	i.waitForEnd("abandoned")
}

// Nobody knows which of the two revisions the machine has after its change was
// abandoned, so the app keeps the ports of both until someone applies it again.
func TestAppHasThePortsOfBothRevisionsAfterItsChangeWasAbandoned(t *testing.T) {
	t.Parallel()
	i := startsInterruption(t)
	before, after := openPort(freePort(t), 80), openPort(freePort(t), 80)
	created := i.admin.createdApp("blog/web", "--port", fmt.Sprintf("%d:80", before.Machine))
	i.abandonsMove(after)
	i.admin.checkTaken(before.Machine, "the change was abandoned")
	i.admin.checkTaken(after.Machine, "the change was abandoned")

	// The container of the app has the port that the same change asks for once more, which
	// is no reason to refuse it.
	stop := takePort(t, "127.0.0.1", after.Machine)
	i.web.podmanLists(fmt.Appendf(nil, `[{"Names":[%q],"Image":"nginx","State":"running","Created":1,"Labels":{"nori.app":%q},
		"Ports":[{"host_ip":"127.0.0.1","container_port":80,"host_port":%d,"range":1,"protocol":"tcp"}]}]`, appPrefix+created.ID, created.ID, after.Machine))
	refused := parseFailure(t, i.admin.change("change", "blog/web", "--port", fmt.Sprintf("%d:80", after.Machine), "--json").stderr)
	if want := "drift"; refused.Code != want {
		t.Errorf("the same change once more was refused with the code %q (%s), want %q", refused.Code, refused.Error, want)
	}
	stop()
	i.web.podmanLists([]byte("[]"))

	i.admin.changed("apply", "blog/web")
	i.admin.checkPorts(i.web, []appPort{before}, "applying the app again")
	i.admin.checkFree([]appPort{after})
}

func TestAppIsNotAppliedAgainWhileAnotherProgramHasItsPort(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	port := freePort(t)
	created := admin.createdApp("blog/web", "--port", fmt.Sprintf("%d:80", port))
	web.asksSystemd("stop", created.ID)
	unit, containers := web.unitOfApp(created.ID), web.containersOf(created.ID)
	stop := takePort(t, "127.0.0.1", port)

	r := admin.change("apply", "blog/web")
	if r.exitCode != exitNotDone {
		t.Errorf("app apply exited with %d, want %d: %s", r.exitCode, exitNotDone, r.stderr)
	}
	if want := fmt.Sprintf("the port %d of the machine is not free anymore", port); !strings.Contains(r.stderr, want) {
		t.Errorf("app apply printed %q, want it to say %q", r.stderr, want)
	}
	if got := web.unitOfApp(created.ID); got != unit {
		t.Errorf("the unit of the app is\n%s\nwant nothing to change:\n%s", got, unit)
	}
	if web.containersOf(created.ID) != containers {
		t.Errorf("the app had %d containers, want %d", web.containersOf(created.ID), containers)
	}
	stop()
	admin.changed("apply", "blog/web")
	now := admin.appNow()
	if now.State != "running" {
		t.Errorf("the app is %s, want running", now.State)
	}
	if len(now.Drift) != 0 {
		t.Errorf("the app has the drift %+v, want none", now.Drift)
	}
}
