package test

import (
	"encoding/json"
	"slices"
	"testing"
)

// hasEditableApp creates the app blog/web, which has a secret and a config file.
func (i *interruption) hasEditableApp() app {
	i.t.Helper()
	i.web.checksAppsWith("")
	i.admin.createSecret("blog/PASSWORD", secretValue)
	return i.admin.createdApp("blog/web", "--health-cmd", "true", "--ready-timeout", "1m", "-e", "LEVEL=info", "-e", "A="+asSecret("PASSWORD"),
		"--file", i.admin.personFile("x.conf", "level=1", 0o600)+":/etc/x.conf")
}

// A change goes on with what someone left, which then shows. What that needs stays too.
func TestInterruptedChangeKeepsWhatSomeoneChanged(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		leaves func(i *interruption) (operation string)
		edit   func(web *computer, id, before, next string)
		result string
		drift  []string
		stay   bool // whether the secrets of both revisions do
	}{
		"the unit from before": {
			(*interruption).leavesAnUnreadyChange, func(web *computer, id, before, _ string) { web.writesUnit(id, before) },
			"succeeded",
			[]string{"unit-changed"},
			true,
		},
		"the unit of the change, while it goes back": {
			(*interruption).leavesAChangeThatGoesBack, func(web *computer, id, _, next string) { web.writesUnit(id, next) },
			"undone",
			[]string{"unit-changed", "container-changed"},
			true,
		},
		"no unit": { // with which systemd starts nothing, so the change goes back
			(*interruption).leavesAnUnreadyChange, func(web *computer, id, _, _ string) { web.deletesUnit(id) },
			"undone",
			[]string{},
			false,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			i := startsInterruption(t)
			created := i.hasEditableApp()
			before := i.web.unitOfApp(created.ID)
			i.web.checksAppsWith("exit 1")
			operation := test.leaves(i)
			kill(i.agent.cmd)
			<-i.agent.exited
			i.web.asksSystemd("stop", created.ID)
			secrets := i.web.secretsOfPodman()
			if len(secrets) != 2 {
				t.Fatalf("the machine has the secrets %q, want the one from before and the one of the change", secrets)
			}
			test.edit(i.web, created.ID, before, i.web.nextUnitOf(operation))
			i.web.checksAppsWith("")

			i.web.startAgent("agent")
			i.web.waitForRecord(operation, `"closed":true`)
			if o := i.admin.operation(operation); o.Result != test.result {
				t.Errorf("the operation has %s (%s), want %s", o.Result, o.Reason, test.result)
			}
			now := i.admin.appNow()
			if now.State != "healthy" {
				t.Errorf("the app is %s, want healthy", now.State)
			}
			if got := kindsOf(now.Drift); !slices.Equal(got, test.drift) {
				t.Errorf("the app has the drift %q, want %q", got, test.drift)
			}
			if got := i.web.secretsOfPodman(); slices.Equal(got, secrets) != test.stay {
				t.Errorf("the machine has the secrets %q of %q, want all of them: %t", got, secrets, test.stay)
			}
			if got := i.web.variablesInSecrets(created.ID)["A"]; got != secretValue {
				t.Errorf("the app receives %q, want %q", got, secretValue)
			}
		})
	}
}

// Someone puts the unit from before back once the job has the new one, and before the
// machine deletes what only the one from before needs.
func TestInterruptedJobKeepsWhatItsUnitNeeds(t *testing.T) {
	t.Parallel()
	for name, starts := range map[string]func(i *interruption, id string) appOperation{
		"in a change": func(i *interruption, _ string) appOperation {
			i.web.keepsFile("ls-secret-held", "")
			return readJSON[appOperation](i.admin, "app", "change", "blog/migrate", "--no-wait", "--variable", "B=1")
		},
		"in a run that gives it a new value": func(i *interruption, id string) appOperation {
			i.replacesSecretOfRunningJob(id)
			i.web.keepsFile("ls-secret-held", "")
			return readJSON[appOperation](i.admin, "app", "run", "blog/migrate", "--no-wait")
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			i := startsInterruption(t)
			i.admin.createSecret("blog/PASSWORD", secretValue)
			job := i.admin.createdApp("blog/migrate", "--job", "-e", "A="+asSecret("PASSWORD"))
			before := i.web.unitOfApp(job.ID)
			started := starts(i, job.ID)
			i.killsAgentWaitingFor("ls-secret")
			secrets := i.web.secretsOfPodman()
			i.web.writesUnit(job.ID, before)

			i.web.startAgent("agent")
			i.admin.ended(started.ID)
			if got := i.web.secretsOfPodman(); !slices.Equal(got, secrets) {
				t.Errorf("the machine has the secrets %q, want still %q", got, secrets)
			}
			if got := i.web.variablesInSecrets(job.ID)["A"]; got != secretValue {
				t.Errorf("the job receives %q, want %q", got, secretValue)
			}
		})
	}
}

// nextUnitOf returns the unit that an operation prepared for its app.
func (c *computer) nextUnitOf(operation string) string {
	c.t.Helper()
	var kept struct {
		Made struct {
			Next string `json:"next"`
		} `json:"made"`
	}
	if err := json.Unmarshal([]byte(c.record(operation)), &kept); err != nil {
		c.t.Fatal(err)
	}
	if kept.Made.Next == "" {
		c.t.Fatalf("the agent wrote no unit down for the operation: %s", c.record(operation))
	}
	return kept.Made.Next
}
