package test

import (
	"slices"
	"testing"
)

// Running and stopping a job makes no revision, so whoever operates the project can do it
// also if an admin of the installation relaxed a protection of the job.
func TestJobWithARelaxedProtectionIsRunAsAnyOther(t *testing.T) {
	t.Parallel()
	s, admin, web := startServerWithMachine(t)
	created := admin.createdApp("blog/migrate", "--job", "--add-capability", "NET_ADMIN", "--gain-new-privileges")
	operator := signedInWith(t, admin.createProjectToken("operator", "operate", "blog"), s)
	start := len(admin.auditLog())

	operator.changed("run", "blog/migrate")
	web.holdsJobs()
	started := readJSON[appOperation](operator, "app", "run", "blog/migrate", "--no-wait")
	admin.waitForStep(started.ID, "running")
	operator.changed("stop", "blog/migrate")

	if got, want := web.protectionsOf(created.ID), []string{"AddCapability=NET_ADMIN"}; !slices.Equal(got, want) {
		t.Errorf("the machine has the unit with %q, want %q", got, want)
	}
	if job := admin.jobNow(); *job.Revision != *created.Revision {
		t.Errorf("the job is at the revision %+v, want still %+v", *job.Revision, *created.Revision)
	}
	for _, e := range admin.auditLog()[start:] {
		if e.Relaxed != "" {
			t.Errorf("%s relaxed %s, want nothing", e.Action, e.Relaxed)
		}
	}
}

// Going back never runs a job, but gives it a revision that relaxes the protection again.
func TestJobGoesBackToARevisionThatRelaxesAProtection(t *testing.T) {
	t.Parallel()
	s, admin, web := startServerWithMachine(t)
	job := admin.createdApp("blog/migrate", "--job", "--add-capability", "NET_ADMIN")
	admin.changed("change", "blog/migrate", "--remove-capability", "NET_ADMIN")
	client := signedInWith(t, admin.createProjectToken("client", "admin", "blog"), s)
	unit := web.unitOfApp(job.ID)

	r := client.change("go-back", "blog/migrate", "1", "--json")
	if r.exitCode != exitDenied {
		t.Errorf("app go-back exited with %d, want %d: %s", r.exitCode, exitDenied, r.stderr)
	}
	if got := web.unitOfApp(job.ID); got != unit {
		t.Errorf("after it was denied, the machine has the unit\n%s\nwant\n%s", got, unit)
	}

	admin.changed("go-back", "blog/migrate", "1")
	if got, want := web.protectionsOf(job.ID), []string{"NoNewPrivileges=true", "AddCapability=NET_ADMIN"}; !slices.Equal(got, want) {
		t.Errorf("the machine has the unit with %q, want %q", got, want)
	}
	if got := web.containersOf(job.ID); got != 1 {
		t.Errorf("the job had %d containers, want only the one of its creation", got)
	}
	client.changed("run", "blog/migrate")
	if got := web.containersOf(job.ID); got != 2 {
		t.Errorf("after it ran again, the job had %d containers, want 2", got)
	}
}
