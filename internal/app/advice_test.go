package app_test

import (
	"testing"

	"github.com/enzopita/nori/internal/app"
)

func TestAdviceIsDroppedOnlyForWhatIsGone(t *testing.T) {
	t.Parallel()
	const why = "it depends on another app, which does not run"
	for name, test := range map[string]struct{ advice, about string }{
		"about an app":                       {"To start it: nori app start blog/db", "db"},
		"about an app with an underscore":    {"To start it: nori app start blog/my_db", "my_db"},
		"about an app of a project":          {"To start it: nori app start my_blog/db", "db"},
		"about a project":                    {"To give another credential: nori registry replace my_blog ghcr.io", ""},
		"with a command of two words":        {"To go back: nori app go-back blog/db", "db"},
		"with a sentence about what it does": {"To try again, run nori app apply blog/my-db. This replaces its configuration", "my-db"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			reason := why + ". " + test.advice
			if got := app.WithoutAdvice(reason, func(name string) bool { return name == test.about }); got != reason {
				t.Errorf("while it is there, the reason is %q, want %q", got, reason)
			}
			if got := app.WithoutAdvice(reason, func(name string) bool { return name != test.about }); got != why {
				t.Errorf("once it is gone, the reason is %q, want %q", got, why)
			}
		})
	}
}

// It is how a person repeats an import, whose project is always gone.
func TestAdviceWithoutAnAppOrAProjectStays(t *testing.T) {
	t.Parallel()
	const reason = "the import has no credential for ghcr.io. To give one: nori import --registry ghcr.io=<user>"
	if got := app.WithoutAdvice(reason, func(string) bool { return false }); got != reason {
		t.Errorf("the reason is %q, want %q", got, reason)
	}
}
