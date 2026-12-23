package test

import (
	"strings"
	"testing"
)

func TestOneOfSomethingIsNotSeveral(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	web.checksAppsWith("")
	admin.createdApp("blog/web", "--file", admin.personFile("a.conf", "a", 0o600)+":/a", "--health-cmd", "true", "--health-retries", "1")
	compose := admin.writeCompose(`
services:
  web:
    image: nginx
    volumes: ["./conf:/etc/app"]
    tmpfs: ["/cache:size=1"]
    healthcheck: {test: "true", retries: 1}
`, map[string]string{"conf/a.conf": "a"})

	for name, test := range map[string]struct {
		args []string
		want string
	}{
		"a byte of a file":          {[]string{"app", "show", "blog/web"}, "  files: /a (1 byte)\n"},
		"a failure of an app":       {[]string{"app", "show", "blog/web"}, ", unhealthy after 1 failure\n"},
		"a file of a folder":        {[]string{"import", "--folder", "conf=files", compose}, "the only file of ./conf becomes a configuration file, which the app can only read"},
		"a byte of memory":          {[]string{"import", "--folder", "conf=files", compose}, "/cache, up to 1 byte\n"},
		"a check of an app to come": {[]string{"import", "--folder", "conf=files", compose}, "CMD-SHELL true, 1 time\n"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if r := admin.in(t).nori("", test.args...); !strings.Contains(r.stdout, test.want) {
				t.Errorf("printed\n%s\nwant it to have %q\n%s", r.stdout, test.want, r.stderr)
			}
		})
	}
}
