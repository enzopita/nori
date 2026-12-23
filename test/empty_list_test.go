package test

import (
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
)

// A tool that goes through a list fails on null, so a list without anything is [].
func TestListWithoutAnythingIsEmptyInJSON(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)
	_, owner, _, _ := startServerWithApp(t)
	_, leaver, _ := startServerWithMachine(t)
	owner.createProject("empty")
	compose := owner.writeCompose("services:\n  web:\n    image: nginx\n", nil)

	for name, test := range map[string]struct {
		as    *computer
		args  []string
		lists []string // the ones that have nothing
	}{
		"machines":                      {admin, []string{"machine", "list"}, []string{"machines"}},
		"projects":                      {admin, []string{"project", "list"}, []string{"projects"}},
		"apps":                          {admin, []string{"app", "list"}, []string{"apps"}},
		"volumes":                       {admin, []string{"volume", "list"}, []string{"volumes"}},
		"containers":                    {admin, []string{"container", "list"}, []string{"containers", "missing_machines"}},
		"a project":                     {owner, []string{"project", "show", "empty"}, []string{"apps", "machines"}},
		"registry credentials":          {owner, []string{"registry", "list", "empty"}, []string{"registry_credentials"}},
		"secrets":                       {owner, []string{"secret", "list", "empty"}, []string{"secrets"}},
		"an app":                        {owner, []string{"app", "show", "blog/web"}, []string{"ports", "volumes"}},
		"the log of an app":             {owner, []string{"app", "logs", "blog/web"}, []string{"lines"}},
		"a revision":                    {owner, []string{"app", "revision", "show", "blog/web", "1"}, []string{"volumes"}},
		"a revision compared to itself": {owner, []string{"app", "revision", "compare", "blog/web", "1"}, []string{"differences"}},
		"an operation":                  {owner, []string{"operation", "show", owner.revisions()[0].Operation}, []string{"parts", "ports", "volumes"}},
		"a machine without anything":    {leaver, []string{"machine", "forget", "web", "--yes"}, []string{"apps", "operations", "volumes"}},
		"the plan of an import":         {owner, []string{"import", compose}, []string{"missing", "registries", "secrets", "stops", "volumes"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := test.as.in(t).nori("", append(test.args, "--json")...)
			var answer map[string]json.RawMessage
			if err := json.Unmarshal([]byte(r.stdout), &answer); err != nil {
				t.Fatalf("printed %q, which is not an object in JSON: %v\n%s", r.stdout, err, r.stderr)
			}
			for _, list := range test.lists {
				if got := string(answer[list]); got != "[]" {
					t.Errorf("%s is %q, want []", list, got)
				}
			}
			for _, name := range slices.Sorted(maps.Keys(answer)) {
				if string(answer[name]) == "null" {
					t.Errorf("%s is null", name)
				}
			}
		})
	}
}

func TestOpenAPIDocumentSaysThatNoListIsNull(t *testing.T) {
	t.Parallel()
	s := newComputer(t).startServer()
	document := readAll(t, newTool(t, s).call(http.MethodGet, "/api/openapi.json", "Bearer "+s.token()))
	if nullable := strings.Count(document, `["array","null"]`); nullable != 0 {
		t.Errorf("the document says that %d lists can be null", nullable)
	}
}
