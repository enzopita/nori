package test

import (
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// secretFile is a file of an app with a secret, as nori shows it.
type secretFile struct {
	Secret string `json:"secret"`
	Path   string `json:"path"`
	User   int    `json:"user"`
	Group  int    `json:"group"`
	Mode   string `json:"mode"`
}

var secretMount = regexp.MustCompile(`(?m)^Secret=(\S+),type=mount,target=(\S+),(uid=\d+,gid=\d+,mode=\d+)$`)

// filesInSecrets returns the files that an app receives from the secrets of Podman, by
// their path and with their owner and mode after it.
func (c *computer) filesInSecrets(appID string) map[string]string {
	c.t.Helper()
	files := map[string]string{}
	for _, found := range secretMount.FindAllStringSubmatch(c.unitOfApp(appID), -1) {
		value, err := os.ReadFile(filepath.Join(c.home, "secret-"+found[1]))
		if err != nil {
			c.t.Fatal(err)
		}
		files[found[2]+" "+found[3]] = string(value)
	}
	return files
}

func TestAppReceivesSecretsAsFiles(t *testing.T) {
	t.Parallel()
	_, admin, web := startServerWithMachine(t)
	key := "-----BEGIN KEY-----\nwalrus-7\n-----END KEY-----\n"
	admin.createSecret("blog/TLS_KEY", key)
	admin.createSecret("blog/PASSWORD", asSecret("TLS_KEY")+" is not replaced in a file")

	created := admin.createdApp("blog/web", "--secret-file", "TLS_KEY:/run/secrets/tls.key:user=999,group=1000,mode=0400",
		"--secret-file", "PASSWORD:/run/secrets/password", "--secret-file", "TLS_KEY:/etc/app/tls.key:mode=600", "-e", "FILE=/run/secrets/password")
	want := map[string]string{
		"/run/secrets/tls.key uid=999,gid=1000,mode=0400": key,
		"/run/secrets/password uid=0,gid=0,mode=0444":     asSecret("TLS_KEY") + " is not replaced in a file",
		"/etc/app/tls.key uid=0,gid=0,mode=600":           key,
	}
	if got := web.filesInSecrets(created.ID); !maps.Equal(got, want) {
		t.Errorf("the app receives the files %q, want %q", got, want)
	}
	shown := []secretFile{
		{"TLS_KEY", "/run/secrets/tls.key", 999, 1000, "0400"},
		{"PASSWORD", "/run/secrets/password", 0, 0, ""},
		{"TLS_KEY", "/etc/app/tls.key", 0, 0, "600"},
	}
	if got := created.Document.Files; !slices.Equal(got, shown) {
		t.Errorf("the document has the files %+v, want %+v", got, shown)
	}
	wantText := "\nFiles with secrets:\n" +
		"  /run/secrets/tls.key has TLS_KEY (user 999, group 1000, mode 0400)\n" +
		"  /run/secrets/password has PASSWORD (user 0, group 0, mode 0444)\n" +
		"  /etc/app/tls.key has TLS_KEY (user 0, group 0, mode 600)\n"
	if got := admin.nori("", "app", "show", "blog/web").stdout; !strings.HasSuffix(got, wantText) {
		t.Errorf("app show printed:\n%s\nwant it to end with:\n%s", got, wantText)
	}
	for _, s := range admin.secrets("blog") {
		if want := []string{"web"}; !slices.Equal(s.Apps, want) {
			t.Errorf("%s is used by %q, want %q", s.Name, s.Apps, want)
		}
	}

	admin.changed("remove", "blog/web")
	if traces := web.traces(); len(traces) != 0 {
		t.Errorf("without the app, the machine has %v, want nothing", traces)
	}
}

func TestSizeOfSecretFilesHasALimit(t *testing.T) {
	t.Parallel()
	s, admin, web := startServerWithMachine(t)
	largest := strings.Repeat("walrus-7", 32<<10)
	admin.createSecret("blog/LARGEST", largest)
	admin.createSecret("blog/SMALLEST", "x")
	files := func(large, small int) string {
		var files []string
		for i := range large + small {
			name := "LARGEST"
			if i >= large {
				name = "SMALLEST"
			}
			files = append(files, fmt.Sprintf(`{"secret":%q,"path":"/run/secrets/%d"}`, name, i))
		}
		return "[" + strings.Join(files, ",") + "]"
	}
	for name, test := range map[string]struct{ files, reason string }{
		"the largest ones together":     {files(4, 0), ""},
		"one byte more together":        {files(4, 1), "1 MiB"},
		"as many as an app can have":    {files(0, 100), ""},
		"one more than an app can have": {files(0, 101), "100"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			response := newTool(t, s).createWith(strings.ReplaceAll(name, " ", "-"), `{"image":"nginx:1.29","secret_files":`+test.files+`}`)
			answered := readAll(t, response)
			if test.reason != "" {
				refused := parseFailure(t, answered)
				if got, want := locationsOf(refused), []string{"body.document.secret_files"}; !slices.Equal(got, want) {
					t.Errorf("blames %q, want %q", got, want)
				}
				if !strings.Contains(answered, test.reason) {
					t.Errorf("answered %q, want it to say %q", answered, test.reason)
				}
				return
			}
			if response.StatusCode != http.StatusAccepted {
				t.Fatalf("the server answered %s: %s", response.Status, answered)
			}
			waitForSuccess(t, admin.in(t), answered)
			created := readJSON[app](admin.in(t), "app", "show", "blog/"+strings.ReplaceAll(name, " ", "-"))
			got := web.in(t).filesInSecrets(created.ID)
			if want := strings.Count(test.files, "path"); len(got) != want {
				t.Errorf("the app receives %d files, want %d", len(got), want)
			}
			for path, content := range got {
				if content != largest && content != "x" {
					t.Errorf("%s has %d bytes, and not the ones of its secret", path, len(content))
				}
			}
		})
	}
}

func TestSecretFileThatNoAppCanHaveIsRefused(t *testing.T) {
	t.Parallel()
	s, admin, web := startServerWithMachine(t)
	admin.createSecret("blog/A", "zebra-value")
	const first = `{"secret":"A","path":"/run/a"},`
	for name, test := range map[string]struct{ files, code, location string }{
		"with a secret that does not exist": {first + `{"secret":"B","path":"/run/b"}`, "secret-not-found", "body.document.secret_files[1].secret"},
		"with an impossible name":           {`{"secret":"zebra-1","path":"/run/b"}`, "invalid-request", "body.document.secret_files[0].secret"},
		"without a path":                    {`{"secret":"A","path":""}`, "invalid-request", "body.document.secret_files[0].path"},
		"with a path from nowhere":          {`{"secret":"A","path":"zebra"}`, "invalid-request", "body.document.secret_files[0].path"},
		"with a path that goes up":          {`{"secret":"A","path":"/run/../zebra"}`, "invalid-request", "body.document.secret_files[0].path"},
		"with a folder as its path":         {`{"secret":"A","path":"/zebra/"}`, "invalid-request", "body.document.secret_files[0].path"},
		"with the root as its path":         {`{"secret":"A","path":"/"}`, "invalid-request", "body.document.secret_files[0].path"},
		"with another option in its path":   {`{"secret":"A","path":"/zebra,uid=0"}`, "invalid-request", "body.document.secret_files[0].path"},
		"with a line in its path":           {`{"secret":"A","path":"/zebra\nNetwork=host"}`, "invalid-request", "body.document.secret_files[0].path"},
		"with a specifier in its path":      {`{"secret":"A","path":"/zebra%h"}`, "invalid-request", "body.document.secret_files[0].path"},
		"where another one is":              {first + `{"secret":"A","path":"/run/a"}`, "invalid-request", "body.document.secret_files[1].path"},
		"inside another one":                {first + `{"secret":"A","path":"/run/a/b/c"}`, "invalid-request", "body.document.secret_files[1].path"},
		"around another one":                {first + `{"secret":"A","path":"/run"}`, "invalid-request", "body.document.secret_files[1].path"},
		"where a volume is":                 {first + `{"secret":"A","path":"/data/zebra"}`, "invalid-request", "body.document.secret_files[1].path"},
		"around a volume":                   {first + `{"secret":"A","path":"/data"}`, "invalid-request", "body.document.secret_files[1].path"},
		"where a config file is":            {first + `{"secret":"A","path":"/zebra"}`, "invalid-request", "body.document.secret_files[1].path"},
		"inside a config file":              {first + `{"secret":"A","path":"/zebra/a"}`, "invalid-request", "body.document.secret_files[1].path"},
		"where a tmpfs is":                  {first + `{"secret":"A","path":"/tmp/zebra"}`, "invalid-request", "body.document.secret_files[1].path"},
		"of a user that does not exist":     {`{"secret":"A","path":"/run/b","user":65536}`, "invalid-request", "body.document.secret_files[0].user"},
		"of a group below all":              {`{"secret":"A","path":"/run/b","group":-1}`, "invalid-request", "body.document.secret_files[0].group"},
		"with a mode in letters":            {`{"secret":"A","path":"/run/b","mode":"u=r"}`, "invalid-request", "body.document.secret_files[0].mode"},
		"with a mode that gives more":       {`{"secret":"A","path":"/run/b","mode":"4755"}`, "invalid-request", "body.document.secret_files[0].mode"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			answered := readAll(t, newTool(t, s).createWith("web", `{"image":"nginx:1.29","volumes":[{"name":"data","folder":"/data/zebra"}],"files":[{"path":"/zebra","content":""}],"tmpfs":[{"folder":"/tmp/zebra"}],"secret_files":[`+test.files+`]}`))
			refused := parseFailure(t, answered)
			if refused.Code != test.code {
				t.Errorf("the code is %q, want %q", refused.Code, test.code)
			}
			if got, want := locationsOf(refused), []string{test.location}; !slices.Equal(got, want) {
				t.Errorf("blames %q, want %q", got, want)
			}
			if strings.Contains(answered, "zebra") {
				t.Errorf("repeats a value: %s", answered)
			}
			if apps := admin.in(t).apps(); len(apps) != 0 {
				t.Errorf("the server has the apps %+v, want none", apps)
			}
			if traces := web.in(t).traces(); len(traces) != 0 {
				t.Errorf("the machine has %v, want nothing", traces)
			}
		})
	}
}

func TestSecretFileThatTheCommandCannotReadIsRefused(t *testing.T) {
	t.Parallel()
	_, admin, _ := startServerWithMachine(t)
	admin.createSecret("blog/A", secretValue)
	for name, text := range map[string]string{
		"without a path":              "A",
		"with an option that is none": "A:/run/a:owner=1",
		"with a user in letters":      "A:/run/a:user=postgres",
		"with an empty mode":          "A:/run/a:mode=",
		"with nothing after a colon":  "A:/run/a:",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := admin.in(t).createApp("blog/web", "--image", "nginx:1.29", "--secret-file", text, "--json")
			if got, want := parseFailure(t, r.stderr).Code, "invalid-command"; got != want {
				t.Errorf("the code is %q, want %q: %s", got, want, r.stderr)
			}
		})
	}
}
