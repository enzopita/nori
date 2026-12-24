package test

import (
	"regexp"
	"slices"
	"strings"
	"testing"
)

// These are the capabilities of an app as Linux writes them, where each one is a bit:
// CHOWN is 0, KILL is 5, NET_ADMIN is 12, NET_RAW is 13, SYS_ADMIN is 21, SYS_TIME is 25,
// and the last one is 40.
const (
	noCapabilities    = "0000000000000000"
	usualCapabilities = "00000000800405fb"
	withNetAdmin      = "00000000800415fb"
	everyCapability   = "000001ffffffffff"
)

// checkProtections checks the most capabilities that an app can have, the ones that it
// has, and whether Linux keeps it from gaining privileges.
func (m *podmanMachine) checkProtections(of app, most, now, noNewPrivileges string) {
	m.t.Helper()
	status := m.read(of, "/proc/1/status")
	for option, want := range map[string]string{"CapBnd": most, "CapEff": now, "CapPrm": now, "NoNewPrivs": noNewPrivileges} {
		if !regexp.MustCompile(`(?m)^` + option + `:\t` + want + `$`).MatchString(status) {
			m.t.Errorf("the app %s does not have %s %s:\n%s", of.Name, option, want, status)
		}
	}
}

func TestPodmanAppHasExactlyTheProtectionsOfItsDocument(t *testing.T) {
	t.Parallel()
	m := newPodmanMachine(t)
	_, admin, _ := m.joinWithProjects("blog")
	image := m.startRegistry().push("1", appImage{command: []string{"serve", "hello"}})
	for name, test := range map[string]struct {
		options                    []string
		most, now, noNewPrivileges string
	}{
		"without any option": {nil, usualCapabilities, usualCapabilities, "1"},
		"with more and less": {
			[]string{"--add-capability", "NET_ADMIN", "--add-capability", "SYS_TIME", "--drop-capability", "CHOWN"},
			"00000000820415fa", "00000000820415fa", "1",
		},
		"with only one":       {[]string{"--drop-capability", "ALL", "--add-capability", "NET_RAW"}, "0000000000002000", "0000000000002000", "1"},
		"with none":           {[]string{"--drop-capability", "ALL"}, noCapabilities, noCapabilities, "1"},
		"with all but one":    {[]string{"--add-capability", "ALL", "--drop-capability", "SYS_ADMIN"}, "000001ffffdfffff", "000001ffffdfffff", "1"},
		"with new privileges": {[]string{"--gain-new-privileges"}, usualCapabilities, usualCapabilities, "0"},
		"as a user":           {[]string{"--user", "1000"}, usualCapabilities, noCapabilities, "1"},
		"as a user with more": {[]string{"--user", "1000", "--add-capability", "NET_ADMIN"}, withNetAdmin, "0000000000001000", "1"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			arguments := append([]string{"--image", image}, test.options...)
			created := admin.in(t).createdApp("blog/"+strings.ReplaceAll(name, " ", "-"), arguments...)
			m.in(t).checkProtections(created, test.most, test.now, test.noNewPrivileges)
		})
	}
}

// No protection that an app can lose opens its network or its range of user IDs.
func TestPodmanAppWithRelaxedProtectionsStaysInItsProject(t *testing.T) {
	t.Parallel()
	m := newPodmanMachine(t)
	_, admin, _ := m.joinWithProjects("blog", "shop")
	image := m.startRegistry().push("1", appImage{command: []string{"serve", "hello"}})
	web := admin.createdApp("blog/web", "--image", image, "--add-capability", "ALL", "--gain-new-privileges")
	shop := admin.createdApp("shop/web", "--image", image)
	m.checkProtections(web, everyCapability, everyCapability, "0")

	projects := admin.projects()
	blog := slices.IndexFunc(projects, func(p project) bool { return p.Name == "blog" })
	m.checkRange(web, projects[blog].IDRange)
	if got, err := m.fetch(web, m.addressOf(web)); err != nil {
		t.Errorf("the app does not reach itself, and answers %q: %v", got, err)
	}
	if got, err := m.fetch(web, m.addressOf(shop)); err == nil {
		t.Errorf("the app reaches the one of another project, which answers %q", got)
	}
}

func TestPodmanAppGoesBackToItsRelaxedProtections(t *testing.T) { //nolint:tparallel // as below
	t.Parallel()
	m := newPodmanMachine(t)
	s, admin, _ := m.joinWithProjects("blog")
	image := m.startRegistry().push("1", appImage{command: []string{"serve", "hello"}})
	created := admin.createdApp("blog/web", "--image", image, "--add-capability", "NET_ADMIN", "--gain-new-privileges")
	client := signedInWith(t, admin.createProjectToken("client", "admin", "blog"), s)

	t.Run("after a change that does not work", func(t *testing.T) { //nolint:paralleltest // each step begins where the one before ended
		r := client.in(t).change("change", "blog/web", "--remove-capability", "NET_ADMIN", "--gain-new-privileges=false",
			"--ready-timeout", "15s", "--json", "--", "end", "3", "0s")
		checkFailure(t, r, "undone", "went back to the revision that it had, and it runs")
		m.in(t).checkProtections(created, withNetAdmin, withNetAdmin, "0")
	})
	t.Run("after a restart", func(t *testing.T) { //nolint:paralleltest // each step begins where the one before ended
		client.in(t).changed("restart", "blog/web")
		m.in(t).checkProtections(created, withNetAdmin, withNetAdmin, "0")
	})
	t.Run("from a revision without them", func(t *testing.T) { //nolint:paralleltest // each step begins where the one before ended
		m := m.in(t)
		client.in(t).changed("change", "blog/web", "--remove-capability", "NET_ADMIN", "--gain-new-privileges=false")
		m.checkProtections(created, usualCapabilities, usualCapabilities, "1")
		admin := admin.in(t)
		admin.changed("go-back", "blog/web", "1")
		m.checkProtections(created, withNetAdmin, withNetAdmin, "0")
		m.checkDrift(admin)
	})
	t.Run("after someone changed the unit", func(t *testing.T) { //nolint:paralleltest // each step begins where the one before ended
		m := m.in(t)
		m.edits(m.quadletOf(created), "AddCapability=NET_ADMIN", "AddCapability=SYS_TIME")
		m.run("systemctl", "--user", "daemon-reload")
		m.run("systemctl", "--user", "restart", appPrefix+created.ID)
		client.in(t).changed("apply", "blog/web")
		m.checkProtections(created, withNetAdmin, withNetAdmin, "0")
		m.checkDrift(admin.in(t))
	})
}
