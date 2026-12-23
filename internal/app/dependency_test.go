package app_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/enzopita/nori/internal/app"
)

func TestAppsComeAfterTheOnesThatTheyDependOn(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		needs map[string][]string
		want  string
	}{
		"none":                       {nil, ""},
		"without dependencies":       {map[string][]string{"web": nil, "api": nil, "db": nil}, "api db web"},
		"in a line":                  {map[string][]string{"api": {"db"}, "db": {"volumes"}, "volumes": nil}, "volumes db api"},
		"that share one":             {map[string][]string{"api": {"db"}, "admin": {"db"}, "db": nil}, "db admin api"},
		"with several dependencies":  {map[string][]string{"api": {"queue", "db"}, "queue": nil, "db": nil}, "db queue api"},
		"that meet again":            {map[string][]string{"a": {"b", "c"}, "b": {"d"}, "c": {"d"}, "d": nil}, "d b c a"},
		"that name one twice":        {map[string][]string{"api": {"db", "db"}, "db": nil}, "db api"},
		"that name one that is gone": {map[string][]string{"api": {"db"}}, "api"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := app.InOrder(test.needs)
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Join(got, " "); got != test.want {
				t.Errorf("the order is %q, want %q", got, test.want)
			}
		})
	}
}

func TestAppsThatWaitForEachOtherHaveNoOrder(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		needs map[string][]string
		want  []string
	}{
		"one that needs itself":     {map[string][]string{"web": {"web"}}, []string{"web", "web"}},
		"two":                       {map[string][]string{"web": {"db"}, "db": {"web"}}, []string{"db", "web", "db"}},
		"three":                     {map[string][]string{"a": {"b"}, "b": {"c"}, "c": {"a"}}, []string{"a", "b", "c", "a"}},
		"after one that is not":     {map[string][]string{"a": {"b"}, "b": {"c"}, "c": {"b"}}, []string{"b", "c", "b"}},
		"beside some that are fine": {map[string][]string{"a": nil, "b": {"a", "d"}, "c": {"a"}, "d": {"b"}}, []string{"b", "d", "b"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			order, err := app.InOrder(test.needs)
			circle, ok := errors.AsType[app.CircleError](err)
			if !ok {
				t.Fatalf("the answer is %v and the error %v, want a circle", order, err)
			}
			if !slices.Equal(circle.Apps, test.want) {
				t.Errorf("the circle is %v, want %v", circle.Apps, test.want)
			}
		})
	}
}

// The command line refuses these before a document has them.
func TestDocumentNamesEachDependencyOnce(t *testing.T) {
	t.Parallel()
	document := app.Document{Image: "nginx:1.29", Dependencies: []app.Dependency{{App: "db", Until: app.UntilStarted}, {App: "db", Until: app.UntilHealthy}}}
	invalid, ok := errors.AsType[app.InvalidError](document.Check())
	if !ok {
		t.Fatal("the document is valid, want it to be refused")
	}
	if want := "dependencies[1].app"; invalid.Option != want {
		t.Errorf("the refused option is %q, want %q", invalid.Option, want)
	}
}
