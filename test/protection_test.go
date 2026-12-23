package test

import (
	"runtime"
	"slices"
	"strings"
	"testing"
)

// protectionsOf returns the lines about protections in the unit that a machine has for an
// app.
func (c *computer) protectionsOf(id string) []string {
	c.t.Helper()
	var lines []string
	for line := range strings.Lines(c.unitOfApp(id)) {
		option, _, _ := strings.Cut(line, "=")
		if slices.Contains([]string{"NoNewPrivileges", "AddCapability", "DropCapability"}, option) {
			lines = append(lines, strings.TrimSpace(line))
		}
	}
	return lines
}

func TestAppHasTheProtectionsOfItsDocument(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		arguments       []string
		document, shown string
		unit            []string
	}{
		"all of them, without any option": {
			nil, "", "", []string{"NoNewPrivileges=true"},
		},
		"with more and less capabilities": {
			[]string{"--add-capability", "NET_ADMIN", "--add-capability", "SYS_TIME", "--drop-capability", "CHOWN"},
			`,"add_capabilities":["NET_ADMIN","SYS_TIME"],"drop_capabilities":["CHOWN"]`,
			"  add_capabilities: NET_ADMIN\n  add_capabilities: SYS_TIME\n  drop_capabilities: CHOWN\n",
			[]string{"NoNewPrivileges=true", "DropCapability=CHOWN", "AddCapability=NET_ADMIN", "AddCapability=SYS_TIME"},
		},
		"with only one capability, written as Docker also takes it": {
			[]string{"--drop-capability", "all", "--add-capability", "cap_net_raw"},
			`,"add_capabilities":["NET_RAW"],"drop_capabilities":["ALL"]`,
			"  add_capabilities: NET_RAW\n  drop_capabilities: ALL\n",
			[]string{"NoNewPrivileges=true", "DropCapability=ALL", "AddCapability=NET_RAW"},
		},
		"with new privileges": {
			[]string{"--gain-new-privileges"},
			`,"gain_new_privileges":true`,
			"  gain_new_privileges: true\n",
			nil,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, admin, web := startServerWithMachine(t)
			created := admin.createdApp("blog/web", test.arguments...)
			if got, want := newTool(t, s).document("web"), `{"image":"nginx:1.29"`+test.document+`}`; got != want {
				t.Errorf("the API shows the document %s, want %s", got, want)
			}
			if shown := admin.nori("", "app", "show", "blog/web").stdout; !strings.HasSuffix(shown, test.shown) {
				t.Errorf("app show printed %q, want it to end with %q", shown, test.shown)
			}
			if got := web.protectionsOf(created.ID); !slices.Equal(got, test.unit) {
				t.Errorf("the machine has the unit with %q, want %q", got, test.unit)
			}
		})
	}
}

func TestProtectionThatDoesNotMakeSenseIsRefused(t *testing.T) {
	t.Parallel()
	s, admin, web := startServerWithMachine(t)
	for name, test := range map[string]struct{ options, location, reason string }{
		"a capability that does not exist":      {`"add_capabilities":["HUNTER2"]`, "add_capabilities[0]", "such as NET_ADMIN"},
		"a capability with another option":      {`"add_capabilities":["CHOWN --privileged"]`, "add_capabilities[0]", "such as NET_ADMIN"},
		"a capability in lowercase":             {`"drop_capabilities":["chown"]`, "drop_capabilities[0]", "such as NET_ADMIN"},
		"a capability twice":                    {`"add_capabilities":["CHOWN","CHOWN"]`, "add_capabilities[1]", "twice"},
		"a capability that is added and not":    {`"add_capabilities":["CHOWN"],"drop_capabilities":["KILL","CHOWN"]`, "drop_capabilities[1]", "also adds"},
		"all capabilities added and not":        {`"add_capabilities":["ALL"],"drop_capabilities":["ALL"]`, "drop_capabilities[0]", "also adds"},
		"privileges that are a text":            {`"gain_new_privileges":"hunter2"`, "gain_new_privileges", "expected boolean"},
		"control of the machine":                {`"privileged":true`, "privileged", "does not know"},
		"the network of the machine":            {`"network":"host"`, "network", "does not know"},
		"the network of another project":        {`"networks":["nori-project-hunter2hunter"]`, "networks", "does not know"},
		"the user IDs of the machine":           {`"userns":"host"`, "userns", "does not know"},
		"the range of another project":          {`"uid_map":["0:1:65536"]`, "uid_map", "does not know"},
		"the range of a project by its number":  {`"id_range":3`, "id_range", "does not know"},
		"arguments that go to Podman":           {`"podman_args":["--privileged"]`, "podman_args", "does not know"},
		"a user that another namespace has too": {`"user":"0:0:hunter2"`, "user", "such as 1000"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			response := newTool(t, s).createWith("web", `{"image":"nginx:1.29",`+test.options+`}`)
			checkRefusedOption(t, response, "body.document."+test.location, test.reason, "hunter2")
			if apps := admin.in(t).apps(); len(apps) != 0 {
				t.Errorf("the server has the apps %+v, want none", apps)
			}
			if traces := web.in(t).traces(); len(traces) != 0 {
				t.Errorf("the machine has %v, want nothing", traces)
			}
		})
	}
}

// relaxesNetAdmin is what the audit log says of an app with the capability NET_ADMIN.
const relaxesNetAdmin = `{"add_capabilities":["NET_ADMIN"]}`

func TestEveryRevisionThatRelaxesAProtectionNeedsAdminOverTheInstallation(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		created []string // arguments of the app that is there, or nil if there is none
		changed []string // arguments of a change to it, or nil if it did not change
		command string
		args    []string
		action  string
		relaxes writtenAs
		says    string
	}{
		"an app with more capabilities": {
			command: "create", action: "create-app",
			args:    []string{"--add-capability", "SYS_TIME", "--add-capability", "CHOWN", "--add-capability", "NET_ADMIN"},
			relaxes: `{"add_capabilities":["SYS_TIME","NET_ADMIN"]}`, says: "add_capabilities=SYS_TIME,NET_ADMIN",
		},
		"an app with every capability but one": {
			command: "create", action: "create-app",
			args:    []string{"--add-capability", "ALL", "--drop-capability", "SYS_ADMIN"},
			relaxes: `{"add_capabilities":["ALL"]}`, says: "add_capabilities=ALL",
		},
		"an app that gains privileges": {
			command: "create", action: "create-app",
			args:    []string{"--gain-new-privileges"},
			relaxes: `{"gain_new_privileges":true}`, says: "gain_new_privileges",
		},
		"a change that adds a capability": {
			created: []string{},
			command: "change", action: "change-app",
			args:    []string{"--add-capability", "NET_ADMIN"},
			relaxes: relaxesNetAdmin, says: "add_capabilities=NET_ADMIN",
		},
		"another image for an app that has one": {
			created: []string{"--add-capability", "NET_ADMIN"},
			command: "change", action: "change-app",
			args:    []string{"--image", "nginx:1.30"},
			relaxes: relaxesNetAdmin, says: "add_capabilities=NET_ADMIN",
		},
		"a change that puts back only one of two": {
			created: []string{"--add-capability", "NET_ADMIN", "--gain-new-privileges"},
			command: "change", action: "change-app",
			args:    []string{"--remove-capability", "NET_ADMIN"},
			relaxes: `{"gain_new_privileges":true}`, says: "gain_new_privileges",
		},
		"going back to a revision that had one": {
			created: []string{"--add-capability", "NET_ADMIN"},
			changed: []string{"--remove-capability", "NET_ADMIN"},
			command: "go-back", action: "go-back-app",
			args:    []string{"1"},
			relaxes: relaxesNetAdmin, says: "add_capabilities=NET_ADMIN",
		},
		"the newest image for an app that has one": {
			created: []string{"--add-capability", "NET_ADMIN"},
			command: "update-image", action: "update-image-app",
			relaxes: relaxesNetAdmin, says: "add_capabilities=NET_ADMIN",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, admin, web := startServerWithMachine(t)
			var before app
			var unit string
			if test.created != nil {
				admin.createdApp("blog/web", test.created...)
				if test.changed != nil {
					admin.changed("change", "blog/web", test.changed...)
				}
				before = admin.appNow()
				unit = web.unitOfApp(before.ID)
			} else {
				test.args = append(test.args, "--image", "nginx:1.29")
			}
			client := signedInWith(t, admin.createProjectToken("client", "admin", "blog"), s)
			start, traces := len(admin.auditLog()), web.traces()

			r := client.change(test.command, "blog/web", append(test.args, "--json")...)
			if r.exitCode != exitDenied {
				t.Errorf("app %s exited with %d, want %d: %s", test.command, r.exitCode, exitDenied, r.stderr)
			}
			refused := parseFailure(t, r.stderr)
			if want := "permission-denied"; refused.Code != want {
				t.Errorf("the code is %q, want %q", refused.Code, want)
			}
			want := "relaxing a protection with " + test.says + " needs admin permission over the whole installation, each time that the app changes, " +
				"and the access token has admin permission, only over some projects"
			if !strings.HasSuffix(refused.Error, want) {
				t.Errorf("printed %q, want it to end with %q", refused.Error, want)
			}
			checkEntries(t, admin.auditLog()[start:], []entry{
				{User: "admin", AccessTokenName: "client", Action: test.action, Target: "blog/web", Relaxed: test.relaxes, Result: "denied"},
			})
			if got := web.traces(); !slices.Equal(got, traces) {
				t.Errorf("the machine has %v, want %v", got, traces)
			}
			if test.created == nil {
				if apps := admin.apps(); len(apps) != 0 {
					t.Errorf("the server has the apps %+v, want none", apps)
				}
				return
			}
			now := admin.appNow()
			if *now.Revision != *before.Revision {
				t.Errorf("the app has the revision %+v, want %+v", *now.Revision, *before.Revision)
			}
			if now.Document.Image != before.Document.Image {
				t.Errorf("the app has the image %s, want %s", now.Document.Image, before.Document.Image)
			}
			if got := web.unitOfApp(before.ID); got != unit {
				t.Errorf("the machine has the unit\n%s\nwant\n%s", got, unit)
			}
		})
	}
}

func TestAdminOverTheProjectPutsTheProtectionsBack(t *testing.T) {
	t.Parallel()
	s, admin, web := startServerWithMachine(t)
	created := admin.createdApp("blog/web", "--add-capability", "NET_ADMIN", "--gain-new-privileges")
	client := signedInWith(t, admin.createProjectToken("client", "admin", "blog"), s)
	start := len(admin.auditLog())

	client.changed("change", "blog/web", "--image", "nginx:1.30", "--remove-capability", "NET_ADMIN", "--gain-new-privileges=false")
	if got, want := web.protectionsOf(created.ID), []string{"NoNewPrivileges=true"}; !slices.Equal(got, want) {
		t.Errorf("the machine has the unit with %q, want %q", got, want)
	}
	made := admin.appNow().Revision
	if made.Number != 2 {
		t.Errorf("the app has the revision %d, want 2", made.Number)
	}
	checkEntries(t, admin.auditLog()[start:], []entry{
		{User: "admin", AccessTokenName: "client", Action: "change-app", Target: "blog/web", Operation: made.Operation, Result: "accepted"},
		{User: "admin", AccessTokenName: "client", Action: "change-app", Target: "blog/web", Operation: made.Operation, Result: "succeeded"},
	})
}

// An app with only some of the capabilities of every app is more protected than others.
func TestAdminOverTheProjectChoosesAmongTheCapabilitiesOfEveryApp(t *testing.T) {
	t.Parallel()
	s, admin, web := startServerWithMachine(t)
	client := signedInWith(t, admin.createProjectToken("client", "admin", "blog"), s)
	created := client.createdApp("blog/web", "--drop-capability", "ALL", "--add-capability", "CHOWN", "--add-capability", "SETUID")
	want := []string{"NoNewPrivileges=true", "DropCapability=ALL", "AddCapability=CHOWN", "AddCapability=SETUID"}
	if got := web.protectionsOf(created.ID); !slices.Equal(got, want) {
		t.Errorf("the machine has the unit with %q, want %q", got, want)
	}
	for _, e := range admin.auditLog() {
		if e.Relaxed != "" {
			t.Errorf("the audit log says that %s of %s relaxed %s", e.Action, e.Target, e.Relaxed)
		}
	}
}

func TestAuditLogShowsWhichProtectionsWereRelaxed(t *testing.T) {
	t.Parallel()
	_, admin, _ := startServerWithMachine(t)
	start := len(admin.auditLog())
	first := admin.createdApp("blog/web", "--add-capability", "NET_ADMIN")
	admin.changed("change", "blog/web", "--gain-new-privileges", "--remove-capability", "NET_ADMIN", "--add-capability", "SYS_TIME", "--add-capability", "SYS_NICE")
	second := admin.appNow().Revision.Operation
	admin.changed("restart", "blog/web")

	log := admin.auditLog()[start:]
	const changed = `{"add_capabilities":["SYS_TIME","SYS_NICE"],"gain_new_privileges":true}`
	checkEntries(t, log[:4], []entry{
		{User: "admin", AccessTokenName: "first", Action: "create-app", Target: "blog/web", Operation: first.Revision.Operation, Relaxed: relaxesNetAdmin, Result: "accepted"},
		{User: "admin", AccessTokenName: "first", Action: "create-app", Target: "blog/web", Operation: first.Revision.Operation, Relaxed: relaxesNetAdmin, Result: "succeeded"},
		{User: "admin", AccessTokenName: "first", Action: "change-app", Target: "blog/web", Operation: second, Relaxed: changed, Result: "accepted"},
		{User: "admin", AccessTokenName: "first", Action: "change-app", Target: "blog/web", Operation: second, Relaxed: changed, Result: "succeeded"},
	})
	for _, e := range log[4:] {
		if e.Relaxed != "" {
			t.Errorf("%s relaxed %s, want nothing", e.Action, e.Relaxed)
		}
	}
	shown := admin.nori("", "audit", "list").stdout
	if want := "blog/web (relaxes add_capabilities=SYS_TIME,SYS_NICE and gain_new_privileges) (operation " + second + ")"; !strings.Contains(shown, want) {
		t.Errorf("audit list printed\n%s\nwant it to say %q", shown, want)
	}
}

func TestAppWithARelaxedProtectionIsControlledAsAnyOther(t *testing.T) {
	t.Parallel()
	s, admin, web := startServerWithMachine(t)
	created := admin.createdApp("blog/web", "--add-capability", "NET_ADMIN", "--gain-new-privileges")
	operator := signedInWith(t, admin.createProjectToken("operator", "operate", "blog"), s)
	for _, action := range []string{"stop", "start", "restart"} {
		operator.changed(action, "blog/web")
	}
	if got, want := web.protectionsOf(created.ID), []string{"AddCapability=NET_ADMIN"}; !slices.Equal(got, want) {
		t.Errorf("the machine has the unit with %q, want %q", got, want)
	}

	// The same document again makes no revision.
	client := signedInWith(t, admin.createProjectToken("client", "admin", "blog"), s)
	start := len(admin.auditLog())
	r := client.change("change", "blog/web", "--image", "nginx:1.29")
	if r.exitCode != 0 {
		t.Errorf("app change exited with %d: %s", r.exitCode, r.stderr)
	}
	if want := "The app blog/web is like that already, so nothing changed\n"; r.stdout != want {
		t.Errorf("app change printed %q, want %q", r.stdout, want)
	}
	for _, e := range admin.auditLog()[start:] {
		if e.Relaxed != "" {
			t.Errorf("a change that did nothing relaxed %s", e.Relaxed)
		}
	}
	client.changed("remove", "blog/web")
}

// Applying again puts back what an admin of the installation allowed, and makes no revision.
func TestAppWithARelaxedProtectionIsAppliedAgainAsAnyOther(t *testing.T) {
	t.Parallel()
	s, admin, web := startServerWithMachine(t)
	created := admin.createdApp("blog/web", "--add-capability", "NET_ADMIN", "--gain-new-privileges")
	operator := signedInWith(t, admin.createProjectToken("operator", "operate", "blog"), s)
	unit := web.unitOfApp(created.ID)
	web.editsUnit(created.ID, "AddCapability=NET_ADMIN\n", "NoNewPrivileges=true\n")
	start := len(admin.auditLog())

	operator.changed("apply", "blog/web")
	if got := web.unitOfApp(created.ID); got != unit {
		t.Errorf("the unit is\n%s\nwant the one from before:\n%s", got, unit)
	}
	if now := admin.appNow(); *now.Revision != *created.Revision {
		t.Errorf("the app is at the revision %+v, want still %+v", *now.Revision, *created.Revision)
	}
	operation := admin.auditLog()[start].Operation
	checkEntries(t, admin.auditLog()[start:], []entry{ // it relaxed nothing
		{User: "admin", AccessTokenName: "operator", Action: "apply-app", Target: "blog/web", Operation: operation, Result: "accepted"},
		{User: "admin", AccessTokenName: "operator", Action: "apply-app", Target: "blog/web", Operation: operation, Result: "succeeded"},
	})

	web.losesImages()
	web.holdsDownloads()
	started := readJSON[appOperation](operator, "app", "apply", "blog/web", "--no-wait")
	admin.waitForStep(started.ID, "downloading")
	if r := operator.cancel(started.ID); r.exitCode != 0 {
		t.Errorf("operation cancel exited with %d: %s", r.exitCode, r.stderr)
	}
}

func TestAppGoesBackByItselfToARevisionThatRelaxesAProtection(t *testing.T) {
	t.Parallel()
	s, admin, web := startServerWithMachine(t)
	before := admin.createdApp("blog/web", "--add-capability", "NET_ADMIN", "--gain-new-privileges")
	unit := web.unitOfApp(before.ID)
	client := signedInWith(t, admin.createProjectToken("client", "admin", "blog"), s)
	web.failsToRunAppsWith("BAD=1")

	r := client.change("change", "blog/web", "--variable", "BAD=1", "--remove-capability", "NET_ADMIN", "--gain-new-privileges=false", "--json")
	checkFailure(t, r, "undone", "Nori went back to the revision that it had, and it runs")
	now := admin.appNow()
	if now.State != "running" {
		t.Errorf("the app is %s, want running", now.State)
	}
	if *now.Revision != *before.Revision {
		t.Errorf("the app has the revision %+v, want %+v", *now.Revision, *before.Revision)
	}
	if got := web.unitOfApp(before.ID); got != unit {
		t.Errorf("the machine has the unit\n%s\nwant\n%s", got, unit)
	}
}

func TestChangeAddsAndTakesOutCapabilitiesByTheirNames(t *testing.T) { //nolint:tparallel // as below
	t.Parallel()
	s, admin, _ := startServerWithMachine(t)
	admin.createdApp("blog/web", "--drop-capability", "CHOWN", "--drop-capability", "KILL", "--add-capability", "NET_ADMIN")
	tool := newTool(t, s)
	for _, step := range []struct { //nolint:paralleltest // each step begins where the one before ended
		arguments []string
		document  string
	}{
		{
			[]string{"--add-capability", "net_admin", "--add-capability", "SYS_TIME", "--drop-capability", "SETUID"},
			`,"add_capabilities":["NET_ADMIN","SYS_TIME"],"drop_capabilities":["CHOWN","KILL","SETUID"]`,
		},
		{
			[]string{"--remove-capability", "CAP_NET_ADMIN", "--remove-capability", "kill"},
			`,"add_capabilities":["SYS_TIME"],"drop_capabilities":["CHOWN","SETUID"]`,
		},
		{ // from one list to the other, in one change
			[]string{"--remove-capability", "CHOWN", "--add-capability", "CHOWN", "--remove-capability", "SETUID"},
			`,"add_capabilities":["SYS_TIME","CHOWN"]`,
		},
		{[]string{"--remove-capability", "CHOWN", "--remove-capability", "SYS_TIME"}, ""},
	} {
		t.Run(strings.Join(step.arguments, " "), func(t *testing.T) {
			admin := admin.in(t)
			admin.changed("change", "blog/web", step.arguments...)
			if got, want := tool.document("web"), `{"image":"nginx:1.29"`+step.document+`}`; got != want {
				t.Errorf("the API shows the document %s, want %s", got, want)
			}
		})
	}
}

func TestAppWithRelaxedProtectionsGoesBackAndGetsItsNewestImage(t *testing.T) { //nolint:tparallel // as below
	t.Parallel()
	s, admin, web := startServerWithMachine(t)
	created := admin.createdApp("blog/web", "--add-capability", "NET_ADMIN")
	admin.changed("change", "blog/web", "--remove-capability", "NET_ADMIN")
	client := signedInWith(t, admin.createProjectToken("client", "admin", "blog"), s)
	usual, relaxed := []string{"NoNewPrivileges=true"}, []string{"NoNewPrivileges=true", "AddCapability=NET_ADMIN"}
	web.downloadsVersion(movedDigest, runtime.GOARCH)
	for _, step := range []struct { //nolint:paralleltest // each step begins where the one before ended
		by      *computer
		action  string
		args    []string
		unit    []string
		relaxes writtenAs
	}{
		{admin, "go-back", []string{"1"}, relaxed, relaxesNetAdmin},
		{admin, "update-image", nil, relaxed, relaxesNetAdmin},
		{client, "go-back", []string{"2"}, usual, ""}, // the protections are there again
	} {
		t.Run(step.action+" "+strings.Join(step.args, " "), func(t *testing.T) {
			admin := admin.in(t)
			web := web.in(t)
			start := len(admin.auditLog())
			step.by.in(t).changed(step.action, "blog/web", step.args...)
			if got := web.protectionsOf(created.ID); !slices.Equal(got, step.unit) {
				t.Errorf("the machine has the unit with %q, want %q", got, step.unit)
			}
			for _, e := range admin.auditLog()[start:] {
				if e.Relaxed != step.relaxes {
					t.Errorf("the audit log says that %s relaxed %q, want %q", e.Action, e.Relaxed, step.relaxes)
				}
			}
		})
	}
	if now := admin.appNow(); now.Revision.Number != 5 {
		t.Errorf("the app has the revision %d, want 5", now.Revision.Number)
	}
}

// Canceling an operation needs what starting it needs.
func TestCancelOfAnOperationThatRelaxesAProtectionNeedsAdminOverTheInstallation(t *testing.T) {
	t.Parallel()
	s, admin, web := startServerWithMachine(t)
	client := signedInWith(t, admin.createProjectToken("client", "admin", "blog"), s)
	web.holdsDownloads()
	started := admin.startsApp("--add-capability", "NET_ADMIN")
	admin.waitForStep(started.ID, "downloading")
	start := len(admin.auditLog())

	r := client.cancel(started.ID, "--json")
	if r.exitCode != exitDenied {
		t.Errorf("operation cancel exited with %d, want %d: %s", r.exitCode, exitDenied, r.stderr)
	}
	refused := parseFailure(t, r.stderr)
	if want := "permission-denied"; refused.Code != want {
		t.Errorf("the code is %q, want %q", refused.Code, want)
	}
	const want = "canceling an operation that relaxes a protection with add_capabilities=NET_ADMIN needs admin permission over the whole installation, " +
		"and the access token has admin permission, only over some projects"
	if !strings.HasSuffix(refused.Error, want) {
		t.Errorf("printed %q, want it to end with %q", refused.Error, want)
	}
	checkEntries(t, admin.auditLog()[start:], []entry{
		{User: "admin", AccessTokenName: "client", Action: "cancel-operation", Target: "blog/web", Operation: started.ID, Result: "denied"},
	})
	o := admin.operation(started.ID)
	if o.Result != "running" {
		t.Errorf("the operation has %s (%s), want running", o.Result, o.Reason)
	}
	if o.CancelRequested {
		t.Error("the operation says that someone cancelled it")
	}

	if r := admin.cancel(started.ID); r.exitCode != 0 {
		t.Errorf("operation cancel exited with %d: %s", r.exitCode, r.stderr)
	}
	checkNothingWasCreated(t, admin, web)
}
