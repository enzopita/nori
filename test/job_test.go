package test

import (
	"net/http"
	"slices"
	"strings"
	"testing"
)

// startsJob starts the operation that creates the job blog/migrate, and does not wait for
// it.
func (c *computer) startsJob(args ...string) appOperation {
	c.t.Helper()
	return readJSON[appOperation](c, append([]string{"app", "create", "blog/migrate", "--image", "nginx:1.29", "--job", "--no-wait"}, args...)...)
}

// jobNow returns the job blog/migrate as it is now.
func (c *computer) jobNow() app {
	c.t.Helper()
	return readJSON[app](c, "app", "show", "blog/migrate")
}

// ended waits until an operation ends, and returns it.
func (c *computer) ended(id string) appOperation {
	c.t.Helper()
	waitUntil(c.t, "the operation ends", func() bool { return c.operation(id).EndedAt != "" })
	return c.operation(id)
}

func TestJobRunsOnceAndSaysHowItEnded(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		exitCode              int
		result, reason, state string
	}{
		"well":          {0, "succeeded", "", "finished"},
		"with an error": {3, "failed", "it ended with the exit code 3", "failed"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin, web := startServerWithMachine(t)
			web.holdsJobs()
			started := admin.startsJob()
			admin.waitForStep(started.ID, "running")
			if state := admin.jobNow().State; state != "running" {
				t.Errorf("while it runs, the job is %s, want running", state)
			}

			web.endsJob(started.AppID, test.exitCode)
			o := admin.ended(started.ID)
			if o.Result != test.result || !strings.Contains(o.Reason, test.reason) {
				t.Errorf("the operation has %s (%s), want %s (%s)", o.Result, o.Reason, test.result, test.reason)
			}
			if want := []string{"downloading", "starting", "running"}; !slices.Equal(o.steps(), want) {
				t.Errorf("the operation had the steps %v, want %v", o.steps(), want)
			}
			job := admin.jobNow()
			if job.State != test.state {
				t.Errorf("the job is %s, want %s", job.State, test.state)
			}
			if job.Revision == nil || !job.Revision.Tried || job.Revision.Ready != (test.exitCode == 0) {
				t.Errorf("the revision is %+v, want it tried, and ready only if the job ended well", job.Revision)
			}
			if got := web.containersOf(job.ID); got != 1 {
				t.Errorf("the job had %d containers, want 1", got)
			}
			if web.startsWithMachine(job.ID) {
				t.Error("the job starts with the machine")
			}
		})
	}
}

func TestCreatingAJobSaysHowItEnded(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)

	r := admin.createApp("blog/migrate", "--image", "nginx:1.29", "--job")
	if want := "Created the job blog/migrate on web, and it ended well\n"; r.exitCode != 0 || r.stdout != want {
		t.Errorf("app create exited with %d and printed %q, want 0 and %q", r.exitCode, r.stdout, want)
	}
	if want := "Downloading nginx:1.29 on web\nStarting the container\nWaiting until the job ends\n"; r.stderr != want {
		t.Errorf("app create showed the progress %q, want %q", r.stderr, want)
	}
	if text, want := admin.nori("", "app", "show", "blog/migrate").stdout, "State:    finished\n"; !strings.Contains(text, want) {
		t.Errorf("app show printed %q, want it to say %q", text, want)
	}

	web.failsToRunApps()
	r = admin.createApp("blog/import", "--image", "nginx:1.29", "--job")
	if r.exitCode != exitNotDone {
		t.Errorf("app create exited with %d for a job that failed, want %d", r.exitCode, exitNotDone)
	}
	if want := "the job blog/import was created, but it did not end well, and nothing runs it again by itself: it ended with the exit code 3."; !strings.Contains(r.stderr, want) {
		t.Errorf("app create printed %q, want it to say %q", r.stderr, want)
	}
}

func TestWhetherAnAppIsAJobCannotChange(t *testing.T) {
	t.Parallel()
	s, admin, _ := startServerWithMachine(t)
	job, web := admin.createdApp("blog/migrate", "--job"), admin.createdApp("blog/web")
	tool := newTool(t, s)
	for name, response := range map[string]*http.Response{
		"a job":              tool.replace(job, `{"image":"nginx:1.30"}`),
		"an app that is not": tool.replace(web, `{"image":"nginx:1.30","job":true}`),
	} {
		refused := parseFailure(t, readAll(t, response))
		if refused.Code != "invalid-request" || !slices.Equal(locationsOf(refused), []string{"body.document.job"}) {
			t.Errorf("%s: the code is %q and blames %q, want invalid-request and body.document.job", name, refused.Code, locationsOf(refused))
		}
	}
	if now := admin.jobNow(); *now.Revision != *job.Revision || now.State != "finished" {
		t.Errorf("the job is %s with the revision %+v, want finished with %+v", now.State, now.Revision, job.Revision)
	}
}

func TestJobRefusesWhatOnlyAnAppThatGoesOnCanHave(t *testing.T) {
	t.Parallel()
	_, admin, _ := startServerWithMachine(t)
	for option, args := range map[string][]string{
		"health_check":       {"--health-cmd", "ready"},
		"ready_timeout":      {"--ready-timeout", "1m"},
		"stay_after_failure": {"--stay-after-failure"},
	} {
		r := admin.createApp(append([]string{"blog/migrate", "--image", "nginx:1.29", "--job", "--json"}, args...)...)
		refused := parseFailure(t, r.stderr)
		if want := []string{"body.document." + option}; refused.Code != "invalid-request" || !slices.Equal(locationsOf(refused), want) {
			t.Errorf("with %v, the code is %q and blames %q, want invalid-request and %q", args, refused.Code, locationsOf(refused), want)
		}
	}
	if apps := admin.apps(); len(apps) != 0 {
		t.Errorf("the server has the apps %+v, want none", apps)
	}
}
