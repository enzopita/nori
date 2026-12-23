package test

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestAppGoesBackToThePortsThatItHad(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	had, moved := freePort(t), openPort(freePort(t), 443)
	before := admin.createdApp("blog/web", "--port", "80", "--port", fmt.Sprintf("%d:443", had)).Ports
	admin.changed("change", "blog/web", "--remove-port", "80", "--port", fmt.Sprintf("%d:443", moved.Machine))

	r := admin.change("go-back", "blog/web", "1")
	if r.exitCode != 0 {
		t.Fatalf("app go-back exited with %d: %s", r.exitCode, r.stderr)
	}
	if want := fmt.Sprintf("Port 443 of the app answers at 127.0.0.1:%d, only on web itself\n", had); !strings.Contains(r.stdout, want) {
		t.Errorf("app go-back printed %q, want it to say %q", r.stdout, want)
	}
	admin.checkPorts(web, before, "going back")
	admin.checkFree([]appPort{moved})
}

func TestGoingBackToAPortThatIsNotFreeIsRefused(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		port string // of the app in its first revision, or empty if it is one that a person chose
		has  func(admin *computer, port int)
		says string // with the port in it
	}{
		"because another app has it": {"", func(admin *computer, port int) {
			admin.createdApp("blog/db", "--port", fmt.Sprintf("%d:5432", port))
		}, "it had the port %d of the machine, and the app blog/db has it"},
		"because another program has it": {"", func(admin *computer, port int) {
			takePort(admin.t, "127.0.0.1", port)
		}, "it had the port %d of the machine, and another program of the machine has it"},
		"although Nori chose it": {"80", func(admin *computer, port int) {
			takePort(admin.t, "127.0.0.1", port)
		}, "the app had %d before, and another program of the machine has it"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, admin, web := startServerWithMachine(t)
			port := test.port
			if port == "" {
				port = fmt.Sprintf("%d:80", freePort(t))
			}
			had := admin.createdApp("blog/web", "--port", port).Ports[0]
			admin.changed("change", "blog/web", "--remove-port", "80")
			test.has(admin, had.Machine)
			before, start := admin.appNow(), len(admin.auditLog())
			unit := web.unitOfApp(before.ID)

			refused := parseFailure(t, admin.change("go-back", "blog/web", "1", "--json").stderr)
			if refused.Code != "cannot-go-back" {
				t.Errorf("the code is %q, want cannot-go-back", refused.Code)
			}
			if want := "the app cannot go back to its revision 1, and nothing changed: "; !strings.HasPrefix(refused.Error, want) {
				t.Errorf("printed %q, want it to begin with %q", refused.Error, want)
			}
			if want := fmt.Sprintf(test.says, had.Machine); !strings.Contains(refused.Error, want) {
				t.Errorf("printed %q, want it to say %q", refused.Error, want)
			}
			now := admin.appNow()
			if *now.Revision != *before.Revision {
				t.Errorf("the app has the revision %+v, want %+v", *now.Revision, *before.Revision)
			}
			if !slices.Equal(now.Ports, before.Ports) {
				t.Errorf("the app has the ports %+v, want %+v", now.Ports, before.Ports)
			}
			if now := web.unitOfApp(before.ID); now != unit {
				t.Errorf("the machine has the unit\n%s\nwant\n%s", now, unit)
			}
			checkEntries(t, admin.auditLog()[start:], []entry{
				{User: "admin", AccessTokenName: "first", Action: "go-back-app", Target: "blog/web", Result: "denied"},
			})
		})
	}
}

func TestUpdatedImageKeepsThePorts(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	before := admin.createdApp("blog/web", "--port", "80", "--port", fmt.Sprintf("%d:443", freePort(t))).Ports
	web.updatesTo(admin, version2)
	admin.checkPorts(web, before, "the image was updated")
}
