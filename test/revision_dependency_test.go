package test

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestAppGoesBackToTheAppsThatItWaitedFor(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	db := admin.createdApp("blog/db")
	created := admin.createdApp("blog/web", "--depends-on", "db")
	admin.changed("change", "blog/web", "--remove-dependency", "db")

	admin.changed("go-back", "blog/web", "1")
	if got, want := admin.appNow().Document.Dependencies, []dependency{{"db", "started"}}; !slices.Equal(got, want) {
		t.Errorf("the app depends on %+v, want %+v", got, want)
	}
	checkUnitHas(t, web.unitOfApp(created.ID), "After="+appPrefix+db.ID+".service")
}

func TestGoingBackToAnAppThatItCannotWaitForIsRefused(t *testing.T) {
	t.Parallel()
	const itself = "blog/web"
	for name, test := range map[string]struct {
		since  [][]string // what happened after the first revision of blog/web, which waits until db is healthy
		reason string
	}{
		"because it is gone": {
			[][]string{{"change", itself, "--remove-dependency", "db"}, {"remove", "blog/db"}},
			"it depended on the app db: the project has no app with this name",
		},
		"because that one waits for it": {
			[][]string{{"change", itself, "--remove-dependency", "db"}, {"change", "blog/db", "--depends-on", "web"}},
			"these apps would wait for each other: db, web, db",
		},
		"because nobody can say when that one is healthy": {
			[][]string{{"change", itself, "--remove-dependency", "db"}, {"change", "blog/db", "--no-healthcheck"}},
			"it depended on the app db: the app has no health check, neither one of its own nor one that its image is known to have, so nobody can say when it is healthy. Give it one first, or wait only until it started",
		},
		"because another one waits for the health check that it did not have": {
			[][]string{{"change", itself, "--health-cmd", "ready"}, {"change", "blog/api", "--depends-on", "web=healthy"}},
			"the app api waits until this one is healthy, so it needs a health check",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin, web := startServerWithMachine(t)
			web.checksAppsWith("true")
			admin.createdApp("blog/db", "--health-cmd", "ready")
			admin.createdApp("blog/api")
			admin.createdApp(itself, "--depends-on", "db=healthy")
			for _, change := range test.since {
				admin.changed(change[0], change[1], change[2:]...)
			}
			before := admin.appNow()

			refused := parseFailure(t, admin.change("go-back", itself, "1", "--json").stderr)
			if refused.Code != "cannot-go-back" {
				t.Errorf("the code is %q, want cannot-go-back", refused.Code)
			}
			if want := "the app cannot go back to its revision 1, and nothing changed: " + test.reason; refused.Error != want {
				t.Errorf("printed %q, want %q", refused.Error, want)
			}
			if now := admin.appNow(); *now.Revision != *before.Revision {
				t.Errorf("the app is at %+v, want %+v", now.Revision, before.Revision)
			}
		})
	}
}

// The name of the image says nothing about which of its versions has a health check.
func TestGoingBackKnowsWhichVersionOfTheImageHasAHealthCheck(t *testing.T) {
	t.Parallel()
	noCheck := func(web *computer) {
		if err := os.Remove(filepath.Join(web.home, "image-has-check")); err != nil {
			web.t.Fatal(err)
		}
	}
	t.Run("that had none", func(t *testing.T) {
		t.Parallel()
		_, admin, web := startServerWithMachine(t)
		web.checksAppsWith("true")
		admin.createdApp("blog/web")
		web.hasImagesWithACheck()
		web.updatesTo(admin, version2)
		admin.createdApp("blog/api", "--depends-on", "web=healthy")

		refused := parseFailure(t, admin.change("go-back", "blog/web", "1", "--json").stderr)
		if want := "the app cannot go back to its revision 1, and nothing changed: the app api waits until this one is healthy, so it needs a health check"; refused.Error != want {
			t.Errorf("printed %q, want %q", refused.Error, want)
		}
	})
	t.Run("that had one", func(t *testing.T) {
		t.Parallel()
		_, admin, web := startServerWithMachine(t)
		web.checksAppsWith("true")
		web.hasImagesWithACheck()
		admin.createdApp("blog/web")
		admin.createdApp("blog/api", "--depends-on", "web=healthy")
		noCheck(web)
		web.updatesTo(admin, version2)

		admin.changed("go-back", "blog/web", "1")
		admin.changed("restart", "blog/api")
	})
}

func TestUpdatedImageKeepsTheAppsThatItWaitsFor(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	db := admin.createdApp("blog/db")
	created := admin.createdApp("blog/web", "--depends-on", "db")
	web.updatesTo(admin, version2)
	checkUnitHas(t, web.unitOfApp(created.ID), "After="+appPrefix+db.ID+".service")
}
