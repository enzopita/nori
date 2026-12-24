package main

import (
	"crypto/rand"
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

// replacement is the replacement of a secret that an app on each machine of pair uses,
// while one of them, on, is in the middle of its part.
type replacement struct {
	*interrupted
	before, value string // of the secret
	operation     listedOperation
}

// listedReplacement is what "nori operation show" says of the replacement of a secret.
type listedReplacement struct {
	listedOperation
	Apps []struct {
		Machine string `json:"machine"`
		Result  string `json:"result"`
	} `json:"apps"`
	Parts []listedPart `json:"parts"`
}

// startReplacement replaces the secret blog/PASSWORD, which has a value.
func (i *interrupted) startReplacement(t *testing.T, before string, options ...string) *replacement {
	t.Helper()
	r := &replacement{interrupted: i, before: before, value: rand.Text()}
	started := i.home.runWith(t, "nori secret replace blog/PASSWORD --yes --no-wait --json "+strings.Join(options, " "), strings.NewReader(r.value), nil)
	if started.exitCode != 0 {
		t.Fatalf("secret replace exited with %d: %s", started.exitCode, started.stderr)
	}
	if err := json.Unmarshal([]byte(started.stdout), &r.operation); err != nil {
		t.Fatal(err)
	}
	return r
}

// startInTheMiddle does what startReplacement does, and waits until on stops its app, and
// the other machine ended its part. The app of on does not hear that it has to end, so
// Podman waits 10 seconds for it.
func (i *interrupted) startInTheMiddle(t *testing.T, before string) *replacement {
	t.Helper()
	deaf := "nori-app-" + i.on.app(t, "web").ID
	i.on.must(t, "sudo kill -STOP "+strings.TrimSpace(i.on.must(t, "sudo -iu nori podman container inspect --format {{.State.Pid}} "+deaf)))
	r := i.startReplacement(t, before)
	waitUntil(t, i.on.system+" stops its app", func() bool { return slices.Contains(r.steps(t, i.on), "stopping") })
	waitUntil(t, i.home.system+" ends its part", func() bool { return r.result(t, i.home) == "updated" })
	return r
}

// result returns what the replacement did to the app of a machine.
func (r *replacement) result(t *testing.T, of *machine) string {
	t.Helper()
	for _, a := range answerOf[listedReplacement](t, r.home, "operation show "+r.operation.ID).Apps {
		if a.Machine == of.system {
			return a.Result
		}
	}
	return ""
}

func (r *replacement) steps(t *testing.T, of *machine) []string {
	t.Helper()
	var steps []string
	for _, part := range answerOf[listedReplacement](t, r.home, "operation show "+r.operation.ID).Parts {
		if part.Machine != of.system {
			continue
		}
		for _, step := range part.Steps {
			steps = append(steps, step.Step)
		}
	}
	return steps
}

// waitForEnd waits until the operation ends, and checks how, and what it did to the app of
// on. The one of the other machine has the new value.
func (r *replacement) waitForEnd(t *testing.T, result, on string) {
	t.Helper()
	waitUntil(t, "the operation ends", func() bool { return r.interrupted.operation(t, r.operation.ID).EndedAt != "" })
	shown := r.home.must(t, "nori operation show "+r.operation.ID)
	t.Logf("the operation ended as:\n%s", shown)
	if o := r.interrupted.operation(t, r.operation.ID); o.Result != result {
		t.Errorf("the operation ended as %s (%s), want %s", o.Result, o.Reason, result)
	}
	if got := r.result(t, r.on); got != on {
		t.Errorf("the app of %s is %s, want %s", r.on.system, got, on)
	}
	if got := r.result(t, r.home); got != "updated" {
		t.Errorf("the app of %s is %s, want updated", r.home.system, got)
	}
	r.checkReceives(t, r.home, r.value)
}

// checkReceives checks which value the app of a machine has, and that the machine does not
// have the one from before if that is another one.
func (r *replacement) checkReceives(t *testing.T, on *machine, value string) {
	t.Helper()
	id := on.app(t, "web").ID
	waitUntil(t, "the app runs on "+on.system, func() bool { return on.property(t, "nori-app-"+id, "ActiveState") == "active" })
	if got := on.must(t, "sudo -iu nori podman exec nori-app-"+id+" printenv URL"); got != "db://me:"+value+"@db\n" {
		t.Errorf("the app of %s received another value than it should", on.system)
	}
	if value == r.before {
		return
	}
	if found := on.findTexts(t, r.before); found != "" {
		t.Errorf("%s still has the value from before here:\n%s", on.system, found)
	}
	if found := on.findSecret(t, value); found != "" {
		t.Errorf("%s has the new value here:\n%s", on.system, found)
	}
}

// checkRepairs checks that the app of on has an older value, and that applying it again
// gives it the new one.
func (r *replacement) checkRepairs(t *testing.T) {
	t.Helper()
	name := "blog/" + r.on.system + "-web"
	if shown, want := r.home.must(t, "nori app show "+name), "Outdated: Nori did not confirm that this app has the current value of PASSWORD"; !strings.Contains(shown, want) {
		t.Errorf("app show printed:\n%s\nwant it to say %q", shown, want)
	}
	t.Log(r.home.must(t, "nori app apply "+name))
	r.checkReceives(t, r.on, r.value)
	if shown := r.home.must(t, "nori app show "+name); strings.Contains(shown, "Outdated") {
		t.Errorf("once it was applied again, app show printed:\n%s", shown)
	}
}

// checkIsNotChanged checks that Nori refuses to change the app of on, which has the value from
// before, and leaves its container as it is.
func (r *replacement) checkIsNotChanged(t *testing.T) {
	t.Helper()
	name, container := "blog/"+r.on.system+"-web", "sudo -iu nori podman container inspect --format {{.Id}} nori-app-"+r.on.app(t, "web").ID
	before := r.on.must(t, container)
	for _, change := range []string{"change " + name + " -e CHANGED=1", "update-image " + name} {
		refused := r.home.run(t, "nori app "+change)
		if refused.exitCode != conflict {
			t.Errorf("app %s exited with %d, want %d: %s", change, refused.exitCode, conflict, refused.stderr)
		}
		if want := "Nori did not confirm that the app"; !strings.Contains(refused.stderr, want) {
			t.Errorf("app %s printed %q, want it to say %q", change, refused.stderr, want)
		}
	}
	if now := r.on.must(t, container); now != before {
		t.Errorf("the app of %s had the container %s, and has %s now", r.on.system, before, now)
	}
	r.checkReceives(t, r.on, r.before)
}

func TestSecretIsReplacedOnTwoMachines(t *testing.T) {
	home, other := pair[0], pair[1]
	step(t, "prepare", func(t *testing.T, m *machine) {
		m.prepare(t)
		m.createImage(t)
	})
	i := &interrupted{installation: install(t, home, pair...), on: other}
	i.join(t, home)
	i.join(t, other)
	other.startContainer(t, other.system+"-web")
	unmanaged := other.unmanaged(t)
	home.must(t, "nori project create blog")
	value := rand.Text()
	if r := home.runWith(t, "nori secret create blog/PASSWORD", strings.NewReader(value), nil); r.exitCode != 0 {
		t.Fatalf("secret create exited with %d: %s", r.exitCode, r.stderr)
	}
	for _, m := range pair {
		home.must(t, m.create("web", webImage)+" -e 'URL=db://me:${PASSWORD}@db'")
	}

	for _, fails := range []failure{i.connectionFails(), i.machineFails()} {
		t.Run(fails.name+" fails in the middle, and comes back", func(t *testing.T) {
			r := i.startInTheMiddle(t, value)
			fails.begin(t)
			if fails.cuts {
				i.waitUntilUnknown(t, r.operation)
				if got := r.result(t, other); got != "unknown" {
					t.Errorf("meanwhile, the app of %s is %s, want unknown", other.system, got)
				}
				if refused := home.run(t, home.create("late", webImage)+" -e 'A=${PASSWORD}'"); refused.exitCode != conflict {
					t.Errorf("creating an app that uses the secret exited with %d, want %d: %s", refused.exitCode, conflict, refused.stderr)
				}
			}
			fails.end(t)
			r.waitForEnd(t, "succeeded", "updated")
			r.checkReceives(t, other, r.value)
			value = r.value
		})
	}
	t.Run("one of them does not know of it anymore, and is let in again", func(t *testing.T) {
		i.waitForMachine(t, other, true)
		backup := other.backUp(t, "before-replacement")
		r := i.startInTheMiddle(t, value)
		other.restore(t, backup)
		waitUntil(t, "the agent is refused", func() bool { return i.refusal(t, other) == "missing-operation" })
		i.accept(t, r.operation)
		r.waitForEnd(t, "abandoned", "unknown")
		r.checkRepairs(t)
		value = r.value
	})
	t.Run("one of them never began, and receives nothing once it is back", func(t *testing.T) {
		i.waitForMachine(t, other, true)
		thaw := i.freeze(t)
		r := i.startReplacement(t, value)
		r.waitForEnd(t, "failed", "outdated")
		thaw()
		i.waitForMachine(t, other, true)
		r.checkReceives(t, other, r.before)
		if found := other.findTexts(t, r.value); found != "" {
			t.Errorf("%s has the new value here:\n%s", other.system, found)
		}
		r.checkRepairs(t)
		value = r.value
	})
	t.Run("one of them is offline, and is skipped", func(t *testing.T) {
		i.waitForMachine(t, other, true)
		fails := i.connectionFails()
		fails.begin(t)
		i.waitForMachine(t, other, false)
		r := i.startReplacement(t, value, "--skip-offline")
		r.waitForEnd(t, "succeeded", "outdated")
		fails.end(t)
		i.waitForMachine(t, other, true)
		r.checkIsNotChanged(t)
		r.checkRepairs(t)
		value = r.value
	})
	t.Run("one of them is forgotten", func(t *testing.T) {
		i.waitForMachine(t, other, true)
		service := "nori-app-" + other.app(t, "web").ID
		r := i.startInTheMiddle(t, value)
		fails := i.connectionFails()
		fails.begin(t)
		i.waitUntilUnknown(t, r.operation)
		i.forgets(t, "blog/"+other.system+"-web", r.operation.ID)
		r.waitForEnd(t, "abandoned", "unknown")
		fails.end(t)
		waitUntil(t, "its agent is refused and ends", func() bool { return other.property(t, "nori-agent", "ActiveState") == "failed" })
		waitUntil(t, "its app still runs", func() bool { return other.property(t, service, "ActiveState") == "active" })

		next := i.startReplacement(t, r.value)
		next.waitForEnd(t, "succeeded", "") // the forgotten one takes no part
		if found := other.findTexts(t, next.value); found != "" {
			t.Errorf("%s has the value that came after it was forgotten here:\n%s", other.system, found)
		}
	})
	if now := other.unmanaged(t); now != unmanaged {
		t.Errorf("the container that Nori does not manage was %s, and is now %s", unmanaged, now)
	}
}
