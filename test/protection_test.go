package test

import (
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
