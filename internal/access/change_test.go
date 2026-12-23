package access_test

import (
	"errors"
	"slices"
	"testing"

	"github.com/enzopita/nori/internal/access"
	"github.com/enzopita/nori/internal/store"
)

// The tests of nori app create cover this through a command. These add each
// permission of each kind of access token, and a change that fails halfway.

// changesOf is an access control with the projects blog and shop.
func changesOf(t *testing.T) control {
	t.Helper()
	c := newControl(t)
	for _, name := range []string{"blog", "shop"} {
		if _, err := c.ChangeInstallation(t.Context(), c.first, access.ActionCreateProject, name, func(change *store.InstallationChange) (store.Project, error) {
			return change.CreateProject(t.Context(), name)
		}); err != nil {
			t.Fatal(err)
		}
	}
	return c
}

// identity creates an access token, and returns who has it.
func (c control) identity(t *testing.T, name string, grant access.Grant) access.Identity {
	t.Helper()
	created, err := c.CreateToken(t.Context(), c.first, name, grant)
	if err != nil {
		t.Fatal(err)
	}
	identity, err := c.Authenticate(t.Context(), created.Secret)
	if err != nil {
		t.Fatal(err)
	}
	return identity
}

// lastEntry returns the newest entry of the audit log, as its action, its target
// and its result, and how many there are.
func (c control) lastEntry(t *testing.T) (entry []string, count int) {
	t.Helper()
	entries := c.entries(t)
	last := entries[len(entries)-1]
	return []string{last.AccessTokenName, last.Action, last.Target, last.Result}, len(entries)
}

func TestChangeToAProjectAsksForThePermissionOverIt(t *testing.T) {
	t.Parallel()
	overBlog := func(permission access.Permission) access.Grant {
		return access.Grant{Permission: permission, Projects: []string{"blog"}}
	}
	overAll := func(permission access.Permission) access.Grant {
		return access.Grant{Permission: permission, Installation: true}
	}
	for name, test := range map[string]struct {
		grant   access.Grant
		needs   access.Permission
		project string
		want    error
		result  string // in the audit log, or empty if it adds no entry
	}{
		"the same permission":                      {overBlog(access.PermissionOperate), access.PermissionOperate, "blog", nil, "success"},
		"a higher permission":                      {overBlog(access.PermissionAdmin), access.PermissionOperate, "blog", nil, "success"},
		"a lower permission":                       {overBlog(access.PermissionOperate), access.PermissionAdmin, "blog", access.ErrDenied, "denied"},
		"a lower permission over the installation": {overAll(access.PermissionRead), access.PermissionOperate, "blog", access.ErrDenied, "denied"},
		"the permission over the installation":     {overAll(access.PermissionAdmin), access.PermissionAdmin, "blog", nil, "success"},
		"a permission that does not exist":         {overAll(access.PermissionAdmin), "manage", "blog", access.ErrDenied, "denied"},
		"another project":                          {overBlog(access.PermissionAdmin), access.PermissionRead, "shop", access.ErrProjectNotFound, "denied"},
		"another project and a lower permission":   {overBlog(access.PermissionRead), access.PermissionAdmin, "shop", access.ErrProjectNotFound, "denied"},
		"a project that does not exist":            {overBlog(access.PermissionAdmin), access.PermissionAdmin, "nothing", access.ErrProjectNotFound, "denied"},
		"one that no project has over all":         {overAll(access.PermissionAdmin), access.PermissionAdmin, "nothing", access.ErrProjectNotFound, ""},
		"no project at all":                        {access.Grant{Permission: access.PermissionAdmin}, access.PermissionRead, "blog", access.ErrProjectNotFound, "denied"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := changesOf(t)
			client := c.identity(t, "client", test.grant)
			_, before := c.lastEntry(t)

			changed, err := c.ChangeProject(t.Context(), client, test.needs, "change", test.project, test.project+"/web", func(change *store.ProjectChange) (string, error) {
				return change.Project.Name, nil
			})
			if !errors.Is(err, test.want) {
				t.Errorf("it returned %v, want %v", err, test.want)
			}
			if allowed := test.want == nil; allowed != (changed == test.project) {
				t.Errorf("it changed %q", changed)
			}
			last, after := c.lastEntry(t)
			if test.result == "" {
				if after != before {
					t.Errorf("the audit log has %v", last)
				}
				return
			}
			if after != before+1 {
				t.Errorf("the audit log has %d more entries, want one", after-before)
			}
			if want := []string{"client", "change", test.project + "/web", test.result}; !slices.Equal(last, want) {
				t.Errorf("the audit log ends with %v, want %v", last, want)
			}
		})
	}
}

func TestChangeToAProjectIsRefusedOnceTheAccessTokenIsRevoked(t *testing.T) {
	t.Parallel()
	c := changesOf(t)
	client := c.identity(t, "client", access.Grant{Permission: access.PermissionAdmin, Projects: []string{"blog"}})
	if err := c.RevokeToken(t.Context(), c.first, "client"); err != nil {
		t.Fatal(err)
	}

	_, err := c.ChangeProject(t.Context(), client, access.PermissionAdmin, "change", "blog", "blog/web", func(*store.ProjectChange) (access.Nothing, error) {
		t.Error("the change was made")
		return access.Nothing{}, nil
	})
	if !errors.Is(err, access.ErrUnauthenticated) {
		t.Errorf("it returned %v, want %v", err, access.ErrUnauthenticated)
	}
	if last, _ := c.lastEntry(t); !slices.Equal(last, []string{"client", "change", "blog/web", "denied"}) {
		t.Errorf("the audit log ends with %v, want the attempt", last)
	}
}

func TestChangeToAProjectThatAModuleRefusesIsRecordedAsDenied(t *testing.T) {
	t.Parallel()
	c := changesOf(t)
	busy := errors.New("the app is busy")
	_, err := c.ChangeProject(t.Context(), c.first, access.PermissionAdmin, "change", "blog", "blog/web", func(*store.ProjectChange) (access.Nothing, error) {
		return access.Nothing{}, access.RefusedError{Reason: busy}
	})
	if !errors.Is(err, busy) {
		t.Errorf("it returned %v, want %v", err, busy)
	}
	if last, _ := c.lastEntry(t); !slices.Equal(last, []string{"first", "change", "blog/web", "denied"}) {
		t.Errorf("the audit log ends with %v, want the refusal", last)
	}
}
