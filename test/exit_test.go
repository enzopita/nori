package test

import (
	"crypto/sha256"
	"crypto/tls"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
)

// signInToStandIn signs in to a server that answers every request after that as
// answer does. It is for what the real server cannot be told to do.
func (c *computer) signInToStandIn(answer http.HandlerFunc) {
	c.t.Helper()
	certificate := forgedCertificate(c.t, newMLDSAKey(c.t))
	standIn := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/whoami" {
			io.WriteString(w, `{"user":"admin","permission":"admin"}`) //nolint:errcheck // then the login fails
			return
		}
		answer(w, r)
	}))
	// StartTLS would add a certificate of its own.
	standIn.Listener = tls.NewListener(standIn.Listener, &tls.Config{Certificates: []tls.Certificate{certificate}})
	standIn.Start()
	c.t.Cleanup(standIn.Close)
	// A token has the fingerprint of the certificate that the server has to prove.
	c.signInAt(standIn.Listener.Addr().String(), fmt.Sprintf("nori_%x_A", sha256.Sum256(certificate.Certificate[0])))
}

func TestCommandFailsAsTheAPIDoes(t *testing.T) {
	t.Parallel()
	s, admin := startServerAndSignIn(t)
	reader := newComputer(t)
	reader.signInWith(admin.createToken("reader", "read"), s)
	admin.createProject("blog")
	const tokens, machines = "/api/v1/access-tokens", "/api/v1/machines"
	unclear := url.PathEscape(secret)

	for name, test := range map[string]struct {
		as                 *computer
		args               []string
		method, path, body string
		exitCode           int
	}{
		"not enough permission": {reader, []string{"token", "list"}, "GET", tokens, "", exitDenied},
		"a name that is taken": {
			admin, []string{"token", "create", "reader"}, "POST", tokens, `{"name":"reader","permission":"read","scope":{"kind":"installation"}}`, exitFailure,
		},
		"a name that is not valid": {
			admin, []string{"token", "create", secret}, "POST", tokens, `{"name":"` + secret + `","permission":"read","scope":{"kind":"installation"}}`, exitFailure,
		},
		"a permission that is not valid": {
			admin, []string{"token", "create", "x", "--permission", secret}, "POST", tokens, `{"name":"x","scope":{"kind":"installation"},"permission":"` + secret + `"}`, exitFailure,
		},
		"an unknown access token":        {admin, []string{"token", "revoke", "nothing"}, "DELETE", tokens + "/nothing", "", exitFailure},
		"the last administrator":         {admin, []string{"token", "revoke", "first"}, "DELETE", tokens + "/first", "", exitFailure},
		"an access token without a name": {admin, []string{"token", "revoke", secret}, "DELETE", tokens + "/" + unclear, "", exitFailure},
		"an unknown machine":             {admin, []string{"machine", "remove", "nothing"}, "DELETE", machines + "/nothing", "", exitFailure},
		"a machine without a name":       {admin, []string{"machine", "remove", secret}, "DELETE", machines + "/" + unclear, "", exitFailure},
		"forgetting an unknown machine": {
			admin, []string{"machine", "forget", "nothing", "--yes"}, "POST", machines + "/nothing/forget", `{"seen":"` + strings.Repeat("0", 64) + `"}`, exitFailure,
		},
		"forgetting a machine without a name": {
			admin, []string{"machine", "forget", secret, "--yes"}, "GET", machines + "/" + unclear + "/contents", "", exitFailure,
		},
		"containers of an unknown machine": {
			admin, []string{"container", "list", "--machine", "nothing"}, "GET", "/api/v1/containers?machine=nothing", "", exitFailure,
		},
		"containers of a machine without a name": {
			admin, []string{"container", "list", "--machine", secret}, "GET", "/api/v1/containers?machine=" + unclear, "", exitFailure,
		},
		"a project that exists": {
			admin, []string{"project", "create", "blog"}, "POST", "/api/v1/projects", `{"name":"blog"}`, exitFailure,
		},
		"a project without a name": {
			admin, []string{"project", "create", secret}, "POST", "/api/v1/projects", `{"name":"` + secret + `"}`, exitFailure,
		},
		"an app of an unknown project": {
			admin, []string{"app", "show", "nothing/web"}, "GET", "/api/v1/projects/nothing/apps/web", "", exitFailure,
		},
		"an unknown app": {admin, []string{"app", "show", "blog/nothing"}, "GET", "/api/v1/projects/blog/apps/nothing", "", exitFailure},
		"an app without a name": {
			admin,
			[]string{"app", "create", "blog/" + secret, "--image", "nginx"},
			"POST", "/api/v1/projects/blog/apps", `{"name":"` + secret + `","document":{"image":"nginx"}}`, exitFailure,
		},
		"an app without an image": {
			admin,
			[]string{"app", "create", "blog/web", "--image", secret},
			"POST", "/api/v1/projects/blog/apps", `{"name":"web","document":{"image":"` + secret + `"}}`, exitFailure,
		},
		"an app without a machine": {
			admin,
			[]string{"app", "create", "blog/web", "--image", "nginx"},
			"POST", "/api/v1/projects/blog/apps", `{"name":"web","document":{"image":"nginx"}}`, exitFailure,
		},
		"the log of an unknown app": {
			admin, []string{"app", "logs", "blog/nothing"}, "GET", "/api/v1/projects/blog/apps/nothing/logs", "", exitFailure,
		},
		"the log of an unknown app, followed": {
			admin, []string{"app", "logs", "blog/nothing", "--follow", "--lines", "0"}, "GET", "/api/v1/projects/blog/apps/nothing/logs/follow", "", exitFailure,
		},
		"an unknown registry credential": {
			admin, []string{"registry", "remove", "blog", "ghcr.io"}, "DELETE", "/api/v1/projects/blog/registry-credentials/ghcr.io", "", exitFailure,
		},
		"a registry without a name": {
			admin, []string{"registry", "remove", "blog", secret}, "DELETE", "/api/v1/projects/blog/registry-credentials/" + unclear, "", exitFailure,
		},
		"an unknown operation":       {admin, []string{"operation", "show", "nothing"}, "GET", "/api/v1/operations/nothing", "", exitFailure},
		"an operation without an ID": {admin, []string{"operation", "show", secret}, "GET", "/api/v1/operations/" + unclear, "", exitFailure},
		"a limit that is not valid":  {admin, []string{"audit", "list", "--limit", "0"}, "GET", "/api/v1/audit-log?limit=0", "", exitFailure},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			token := s.token()
			if test.as == reader {
				token = admin.in(t).createToken("same", "read")
			}
			api := parseFailure(t, readAll(t, newTool(t, s).send(test.method, test.path, "Bearer "+token, strings.NewReader(test.body))))

			r := test.as.in(t).nori("", append(test.args, "--json")...)
			if r.exitCode != test.exitCode {
				t.Errorf("exited with %d, want %d", r.exitCode, test.exitCode)
			}
			shown := parseFailure(t, r.stderr)
			if shown.Error == "" {
				t.Errorf("printed no text for a person: %s", r.stderr)
			}
			if shown.Code != api.Code {
				t.Errorf("the code is %q, want %q", shown.Code, api.Code)
			}
			if shown.Status != api.Status {
				t.Errorf("the status is %d, want %d", shown.Status, api.Status)
			}
			if got, want := locationsOf(shown), locationsOf(api); !slices.Equal(got, want) {
				t.Errorf("blames %q, and the API blames %q", got, want)
			}
		})
	}
}

func locationsOf(f failure) []string {
	var locations []string
	for _, field := range f.Errors {
		locations = append(locations, field.Location)
	}
	return locations
}

func TestFailureThatIsNotOfTheAPIHasACode(t *testing.T) {
	t.Parallel()
	c := newComputer(t)
	s := c.startServer("--listen", ownAddress())
	public := publicCertificates(t, s.address)
	stopped := newComputer(t)
	stopped.signIn(s)
	token := s.token()
	impostor := startImpostor(t, "127.0.0.1:0", forgedCertificate(t, newMLDSAKey(t), public...))
	other := newComputer(t).startServer()
	s.stop()

	for name, test := range map[string]struct {
		on       *computer
		stdin    string
		args     []string
		exitCode int
		code     string
	}{
		"before signing in":               {c, "", []string{"whoami"}, exitUnauthenticated, "not-signed-in"},
		"without an access token":         {c, "", []string{"login", other.address}, exitUnauthenticated, "unauthenticated"},
		"with something else":             {c, "hunter2", []string{"login", other.address}, exitUnauthenticated, "unauthenticated"},
		"with an unknown access token":    {c, otherToken(other.token()), []string{"login", other.address}, exitUnauthenticated, "unauthenticated"},
		"an impostor":                     {c, token, []string{"login", impostor.listener.Addr().String()}, exitUntrusted, "server-untrusted"},
		"a server that is stopped":        {stopped, "", []string{"whoami"}, exitFailure, "server-unreachable"},
		"a change that was never sent":    {stopped, "", []string{"token", "create", "x"}, exitFailure, "server-unreachable"},
		"an agent that never joined":      {newMachine(t, "5.4.2"), "", []string{"agent"}, exitUnauthenticated, "not-joined"},
		"an unknown command":              {c, "", []string{"unknown"}, exitFailure, "invalid-command"},
		"an unknown flag":                 {c, "", []string{"whoami", "--unknown"}, exitFailure, "invalid-command"},
		"an argument that is missing":     {c, "", []string{"token", "create"}, exitFailure, "invalid-command"},
		"a flag that is missing":          {c, "", []string{"agent", "--server", "127.0.0.1"}, exitFailure, "invalid-command"},
		"a command that groups others":    {c, "", []string{"token"}, exitFailure, "invalid-command"},
		"an address that is not one":      {c, "", []string{"login", "my server"}, exitFailure, "invalid-command"},
		"a server without an address":     {c, "", []string{"server", "--listen", ""}, exitFailure, "invalid-command"},
		"a host that is not one":          {c, "", []string{"server", "--host", "my server"}, exitFailure, "invalid-command"},
		"a service that is not installed": {c, "", []string{"server", "uninstall"}, exitFailure, "failure"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := test.on.in(t).nori(test.stdin, append(test.args, "--json")...)
			if r.exitCode != test.exitCode {
				t.Errorf("exited with %d, want %d", r.exitCode, test.exitCode)
			}
			if got := parseFailure(t, r.stderr).Code; got != test.code {
				t.Errorf("the code is %q, want %q: %s", got, test.code, r.stderr)
			}
		})
	}
}

func TestExitCodeTellsOutcomesApart(t *testing.T) {
	t.Parallel()
	for code, test := range map[string]struct{ status, exitCode int }{
		"undone":                 {409, 7},
		"failed":                 {409, 7},
		"cancelled":              {409, 7},
		"abandoned":              {409, 7},
		"revision-changed":       {409, 8},
		"operation-running":      {409, 8},
		"drift":                  {409, 8},
		"plan-changed":           {409, 8},
		"in-use":                 {409, 8},
		"app-outdated":           {409, 8},
		"refusal-changed":        {409, 8},
		"project-partly-removed": {409, 8},
		"machine-offline":        {503, 9},
		"unknown":                {409, 10},
		"running":                {409, 10},
		"request-key-reused":     {422, exitFailure},
		"another-code":           {409, exitFailure},
	} {
		t.Run(code, func(t *testing.T) {
			t.Parallel()
			c := newComputer(t)
			c.signInToStandIn(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(test.status)
				fmt.Fprintf(w, `{"status":%d,"code":%q,"detail":"it did not work"}`, test.status, code)
			})

			r := c.nori("", "token", "create", "x", "--json")
			if r.exitCode != test.exitCode {
				t.Errorf("exited with %d, want %d", r.exitCode, test.exitCode)
			}
			if got := parseFailure(t, r.stderr).Code; got != code {
				t.Errorf("the code is %q, want %q", got, code)
			}
		})
	}
}

func TestHelpExplainsTheExitCodes(t *testing.T) {
	t.Parallel()
	help := newComputer(t).nori("", "--help").stdout
	for _, code := range []string{"0", "1", "3", "4", "5", "6", "7", "8", "9", "10"} {
		if !strings.Contains(help, "\n"+fmt.Sprintf("%3s", code)+"  ") {
			t.Errorf("the help does not explain the exit code %s:\n%s", code, help)
		}
	}
}

func hangUp(w http.ResponseWriter, _ *http.Request) {
	conn, _, err := http.NewResponseController(w).Hijack()
	if err == nil {
		conn.Close()
	}
}

func hangUpHalfway(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Length", "100")
	io.WriteString(w, `{"access_token":`) //nolint:errcheck // the test looks at what nori does with it
}

func TestLostAnswerToAChangeIsNotAFailure(t *testing.T) {
	t.Parallel()
	for name, answer := range map[string]http.HandlerFunc{
		"when the server hangs up":              hangUp,
		"when the server hangs up halfway":      hangUpHalfway,
		"when nobody can read what it answered": func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "?") }, //nolint:errcheck // as above
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := newComputer(t)
			c.signInToStandIn(answer)

			r := c.nori("", "token", "create", "x", "--json")
			if want := 10; r.exitCode != want {
				t.Errorf("exited with %d, want %d", r.exitCode, want)
			}
			f := parseFailure(t, r.stderr)
			if want := "answer-lost"; f.Code != want {
				t.Errorf("the code is %q, want %q", f.Code, want)
			}
			if want := "answer was lost"; !strings.Contains(f.Error, want) {
				t.Errorf("printed %q, want it to say %q", f.Error, want)
			}
		})
	}
}

func TestLostAnswerToAQuestionIsAFailure(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		answer http.HandlerFunc
		code   string
	}{
		"when the server hangs up":         {hangUp, "server-unreachable"},
		"when the server hangs up halfway": {hangUpHalfway, "server-unreachable"},
		"when nobody can read what it answered": {
			func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "?") }, "unexpected-answer", //nolint:errcheck // as above
		},
		"when an error has no code": {func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) }, "unexpected-answer"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := newComputer(t)
			c.signInToStandIn(test.answer)

			r := c.nori("", "token", "list", "--json")
			if r.exitCode != exitFailure {
				t.Errorf("exited with %d, want %d", r.exitCode, exitFailure)
			}
			if got := parseFailure(t, r.stderr).Code; got != test.code {
				t.Errorf("the code is %q, want %q", got, test.code)
			}
		})
	}
}

func TestCommandDoesNotRepeatAValueThatItRefuses(t *testing.T) {
	t.Parallel()
	_, admin, _, _ := startServerWithApp(t)
	for name, args := range map[string][]string{
		"in the name of a new access token": {"token", "create", secret},
		"in the name of an access token":    {"token", "revoke", secret},
		"in a permission":                   {"token", "create", "x", "--permission", secret},
		"in the name of a new project":      {"project", "create", secret},
		"in the name of a machine":          {"machine", "remove", secret},
		"in the name of a forgotten one":    {"machine", "forget", secret, "--yes"},
		"in the machine of containers":      {"container", "list", "--machine", secret},
		"in a number":                       {"audit", "list", "--limit", secret},
		"in the number of processes":        {"app", "create", "blog/web", "--image", "nginx", "--processes", secret},
		"in the user of an app":             {"app", "create", "blog/web", "--image", "nginx", "--user", secret},
		"in a config file":                  {"app", "create", "blog/web", "--image", "nginx", "--file", secret + ":/x"},
		"in the place of a config file":     {"app", "create", "blog/web", "--image", "nginx", "--file", "/dev/null:/" + secret},
		"in a variable to remove":           {"app", "change", "blog/web", "--remove-variable", "PASSWORD=" + secret},
		"in a file with a secret to remove": {"app", "change", "blog/web", "--remove-secret-file", secret},
		"in a volume to remove":             {"app", "change", "blog/web", "--remove-volume", secret},
		"in a dependency to remove":         {"app", "change", "blog/web", "--remove-dependency", secret},
		"in a tmpfs to remove":              {"app", "change", "blog/web", "--remove-tmpfs", secret},
		"in a config file to remove":        {"app", "change", "blog/web", "--remove-file", secret},
		"in a ulimit to remove":             {"app", "change", "blog/web", "--remove-ulimit", secret},
		"in a capability to remove":         {"app", "change", "blog/web", "--remove-capability", secret},
		"in an extra host to remove":        {"app", "change", "blog/web", "--remove-extra-host", secret},
		"in a port to remove":               {"app", "change", "blog/web", "--remove-port", secret},
		"in a dependency that is repeated":  {"app", "change", "blog/web", "--depends-on", secret, "--depends-on", secret},
		"in the age of a log":               {"app", "logs", "blog/web", "--since", secret},
		"in the operation of a log":         {"app", "logs", "blog/web", "--operation", secret},
		"in the app of a log":               {"app", "logs", secret, "--follow"},
		"in a choice between yes and no":    {"whoami", "--json=" + secret},
		"in a command":                      {secret},
		"in a command of a group":           {"token", secret},
		"in an argument that is not taken":  {"whoami", secret},
		"in the wrong flag":                 {"token", "list", "-p" + secret},
		"in a flag without a name":          {"token", "list", "--=" + secret},
		"in the address of a server":        {"login", secret},
		"in the address to listen on":       {"server", "--listen", secret},
		"in a host":                         {"server", "--host", secret},
		"in the server to join":             {"agent", "--server", secret, "--join-token", "nori_" + strings.Repeat("0", 64) + "_A"},
		"in the name of a machine to join":  {"agent", "--server", "127.0.0.1", "--join-token", "nori_" + strings.Repeat("0", 64) + "_A", "--name", secret},
		"in a join token":                   {"agent", "--server", "127.0.0.1", "--join-token", secret},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			on := admin.in(t)
			if args[0] == "agent" {
				on = newMachine(t, "5.4.2")
			}
			r := on.nori("", args...)
			if r.exitCode == 0 {
				t.Error("exited with 0")
			}
			for word := range strings.FieldsSeq(secret) {
				if strings.Contains(strings.ToLower(r.stdout+r.stderr), word) {
					t.Errorf("printed %q: %s%s", word, r.stdout, r.stderr)
				}
			}
		})
	}
}

// Someone can paste an access token where the address goes, and a host name can
// have the characters of one.
func TestAccessTokenGivenAsAnAddressIsNotRepeated(t *testing.T) {
	t.Parallel()
	token := "nori_" + strings.Repeat("0", 64) + "_SECRET"
	r := newComputer(t).nori(token, "login", token)
	if r.exitCode != exitFailure {
		t.Errorf("exited with %d, want %d", r.exitCode, exitFailure)
	}
	if strings.Contains(r.stderr, "SECRET") {
		t.Errorf("printed the access token: %s", r.stderr)
	}
}
