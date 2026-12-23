package test

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptrace"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// parseJSON reads the only JSON object in the output of a command, with every
// value as text.
func parseJSON(t *testing.T, output string) map[string]string {
	t.Helper()
	var object map[string]any
	if err := json.Unmarshal([]byte(output), &object); err != nil {
		t.Fatalf("%q is not a JSON object: %v", output, err)
	}
	values := map[string]string{}
	for name, value := range object {
		values[name] = fmt.Sprint(value)
	}
	return values
}

func TestServerAnswersInJSON(t *testing.T) {
	t.Parallel()
	c := newComputer(t)
	data := filepath.Join(t.TempDir(), "data")

	s := c.startServer("--data", data, "--json")
	first := parseJSON(t, s.stdout.String())
	if r := c.nori(first["access_token"], "login", first["address"]); r.exitCode != 0 {
		t.Errorf("login exited with %d: %s", r.exitCode, r.stderr)
	}
	if first["fingerprint"] == "" {
		t.Errorf("the server did not say its fingerprint: %v", first)
	}
	if !strings.Contains(first["access_token"], first["fingerprint"]) {
		t.Errorf("the access token does not carry the fingerprint of the server: %v", first)
	}
	s.stop()

	second := parseJSON(t, c.startServer("--data", data, "--json").stdout.String())
	if token, printed := second["access_token"]; printed {
		t.Errorf("second start printed the access token %q", token)
	}
	if second["fingerprint"] != first["fingerprint"] {
		t.Errorf("fingerprint changed from %s to %s", first["fingerprint"], second["fingerprint"])
	}
}

func TestServerWarnsInJSON(t *testing.T) {
	t.Parallel()
	c := newComputer(t)
	public := c.startServerInNetwork(nil, "--listen", "0.0.0.0:6674", "--json")
	if parseJSON(t, public.stdout.String())["warning"] == "" {
		t.Errorf("no warning in %s", public.stdout.String())
	}
	if text := public.stderr.String(); text != "" {
		t.Errorf("printed %q besides the JSON", text)
	}
	private := newComputer(t).startServer("--json")
	if warning, warned := parseJSON(t, private.stdout.String())["warning"]; warned {
		t.Errorf("unexpected warning: %s", warning)
	}
}

func TestCommandsFailInJSON(t *testing.T) {
	t.Parallel()
	for name, args := range map[string][]string{
		"before signing in":                    {"whoami", "--json"},
		"with an unknown flag":                 {"whoami", "--unknown", "--json"},
		"with an unknown flag and --json=true": {"whoami", "--unknown", "--json=true"},
		"with an unknown command":              {"unknown", "--json"},
		"with an unknown command of a group":   {"token", "unknown", "--json"},
		"with --json=false as a permission":    {"token", "create", "laptop", "--json", "--permission", "--json=false"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newComputer(t).nori("", args...)
			if r.exitCode == 0 {
				t.Error("exited with 0")
			}
			if r.stdout != "" {
				t.Errorf("printed %q to standard output", r.stdout)
			}
			if parseJSON(t, r.stderr)["error"] == "" {
				t.Errorf("printed %q, want the error in JSON", r.stderr)
			}
		})
	}
}

func TestCommandWithoutAnOptionThatItNeedsIsInvalid(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		args   []string
		option string // the one that is missing
	}{
		"an app without its image":              {[]string{"app", "create", "blog/web"}, "image"},
		"a registry credential without a user":  {[]string{"registry", "add", "blog", "ghcr.io"}, "user"},
		"an agent with a server and no token":   {[]string{"agent", "--server", "192.0.2.1"}, "join-token"},
		"a service of an agent without a token": {[]string{"agent", "install", "--server", "192.0.2.1"}, "join-token"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newComputer(t).nori("", append(test.args, "--json")...)
			if r.exitCode != exitFailure {
				t.Errorf("exited with %d, want %d", r.exitCode, exitFailure)
			}
			refused := parseFailure(t, r.stderr)
			if want := "invalid-command"; refused.Code != want {
				t.Errorf("the code is %q, want %q", refused.Code, want)
			}
			if !strings.Contains(refused.Error, test.option) {
				t.Errorf("printed %q, want it to name %q", refused.Error, test.option)
			}
		})
	}
}

func TestCommandThatOnlyGroupsOthersNamesThemInJSON(t *testing.T) {
	t.Parallel()
	ofToken := []string{"nori token create", "nori token list", "nori token revoke"}
	for name, test := range map[string]struct {
		args     []string
		commands []string // some of those that a tool can choose from
	}{
		"nori":                     {[]string{"--json"}, []string{"nori login", "nori token", "nori whoami"}},
		"token":                    {[]string{"token", "--json"}, ofToken},
		"token after --json":       {[]string{"--json", "token"}, ofToken},
		"token between two --json": {[]string{"--json=false", "token", "--json"}, ofToken},
		"audit":                    {[]string{"audit", "--json"}, []string{"nori audit list"}},
		"machine":                  {[]string{"machine", "--json"}, []string{"nori machine add", "nori machine list", "nori machine remove"}},
		"container":                {[]string{"container", "--json"}, []string{"nori container list"}},
		"completion":               {[]string{"completion", "--json"}, []string{"nori completion bash", "nori completion zsh"}},
		"completion of an unknown": {[]string{"completion", "unknown", "--json"}, []string{"nori completion bash", "nori completion zsh"}},
		"token with --help=false":  {[]string{"token", "--help=false", "--json"}, ofToken},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newComputer(t).nori("", test.args...)
			if r.exitCode != exitFailure {
				t.Errorf("exited with %d, want %d", r.exitCode, exitFailure)
			}
			if r.stdout != "" {
				t.Errorf("printed %q to standard output", r.stdout)
			}
			message := parseJSON(t, r.stderr)["error"]
			for _, command := range test.commands {
				if !strings.Contains(message, command) {
					t.Errorf("the error does not name %q: %s", command, message)
				}
			}
		})
	}
}

func TestCommandShowsItsHelp(t *testing.T) {
	t.Parallel()
	const (
		ofNori       = "Usage:\n  nori [command]\n\nAvailable Commands:\n"
		ofToken      = "Usage:\n  nori token [flags]\n  nori token [command]\n\nAvailable Commands:\n"
		ofCompletion = "Usage:\n  nori completion [command]\n\nAvailable Commands:\n"
		ofHelp       = "Usage:\n  nori help [command] [flags]\n"
	)
	for name, test := range map[string]struct {
		args []string
		help string
	}{
		"nori":                           {nil, ofNori},
		"nori with --json=false":         {[]string{"--json=false"}, ofNori},
		"nori with --help and --json":    {[]string{"--help", "--json"}, ofNori},
		"nori help with --json":          {[]string{"help", "--json"}, ofNori},
		"token":                          {[]string{"token"}, ofToken},
		"token with --json=false":        {[]string{"token", "--json=false"}, ofToken},
		"token with --help and --json":   {[]string{"token", "--help", "--json"}, ofToken},
		"nori help of token with --json": {[]string{"help", "token", "--json"}, ofToken},
		"nori help of help with --json":  {[]string{"help", "help", "--json"}, ofHelp},
		"completion":                     {[]string{"completion"}, ofCompletion},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newComputer(t).nori("", test.args...)
			if r.exitCode != 0 {
				t.Errorf("exited with %d", r.exitCode)
			}
			if !strings.Contains(r.stdout, test.help) {
				t.Errorf("printed %q, want it to have %q", r.stdout, test.help)
			}
			if r.stderr != "" {
				t.Errorf("printed %q besides the help", r.stderr)
			}
		})
	}
}

func TestCommandsFailInTextUnlessAskedForJSON(t *testing.T) {
	t.Parallel()
	for name, args := range map[string][]string{
		"with --json=false":             {"whoami", "--unknown", "--json=false"},
		"with a name that reads --json": {"token", "revoke", "--", "--json"},
		"with --json as a permission":   {"token", "create", "laptop", "--permission", "--json"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newComputer(t).nori("", args...)
			if r.exitCode == 0 {
				t.Error("exited with 0")
			}
			if !strings.HasPrefix(r.stderr, "Error: ") {
				t.Errorf("printed %q, want the error in text", r.stderr)
			}
		})
	}
}

func TestLoginAnswersInJSON(t *testing.T) {
	t.Parallel()
	c := newComputer(t)
	s := c.startServer()

	r := c.nori(s.token(), "login", s.address, "--json")
	want := map[string]string{"address": s.address, "user": "admin", "permission": "admin", "scope": "map[kind:installation]"}
	if got := parseJSON(t, r.stdout); !maps.Equal(got, want) {
		t.Errorf("login answered %v, want %v", got, want)
	}
}

func TestWhoAmIAnswersInJSON(t *testing.T) {
	t.Parallel()
	_, admin := startServerAndSignIn(t)

	r := admin.nori("", "whoami", "--json")
	want := map[string]string{"user": "admin", "permission": "admin", "scope": "map[kind:installation]"}
	if got := parseJSON(t, r.stdout); !maps.Equal(got, want) {
		t.Errorf("whoami answered %v, want %v", got, want)
	}
}

// tool is a program other than nori that calls the API of a server. It trusts
// the certificate authority of the server.
type tool struct {
	t      *testing.T
	server *server
	http   http.Client
}

func newTool(t *testing.T, s *server) *tool {
	t.Helper()
	authority := x509.NewCertPool()
	for _, raw := range publicCertificates(t, s.address) {
		certificate, err := x509.ParseCertificate(raw)
		if err != nil {
			t.Fatal(err)
		}
		if certificate.IsCA {
			authority.AddCert(certificate)
		}
	}
	return &tool{t: t, server: s, http: http.Client{Timeout: patience, Transport: &http.Transport{
		TLSClientConfig: &tls.Config{RootCAs: authority},
		// Lets a tool that asks first wait for the server to want its request.
		ExpectContinueTimeout: patience,
	}}}
}

func (tool *tool) call(method, path, authorization string) *http.Response {
	tool.t.Helper()
	return tool.send(method, path, authorization, http.NoBody)
}

func (tool *tool) send(method, path, authorization string, body io.Reader) *http.Response {
	tool.t.Helper()
	return tool.sendWith(http.Header{}, method, path, authorization, body)
}

// sendWith makes a request with these headers too.
func (tool *tool) sendWith(headers http.Header, method, path, authorization string, body io.Reader) *http.Response {
	tool.t.Helper()
	request, err := http.NewRequestWithContext(tool.t.Context(), method, "https://"+tool.server.address+path, body)
	if err != nil {
		tool.t.Fatal(err)
	}
	maps.Copy(request.Header, headers)
	request.Header.Set("Authorization", authorization)
	response, err := tool.http.Do(request)
	if err != nil {
		tool.t.Fatal(err)
	}
	tool.t.Cleanup(func() { response.Body.Close() })
	return response
}

// answer is what a server answered, or why it did not.
type answer struct{ status, challenge string }

// postWhile sends a request, and does something while the request waits, already
// authenticated, for the rest of it to arrive.
func (tool *tool) postWhile(path, authorization, body string, meanwhile func()) answer {
	tool.t.Helper()
	// A tool that asks before it sends learns that the server has authenticated
	// the request and waits for the rest of it.
	content, rest := io.Pipe()
	waiting := make(chan struct{})
	ctx := httptrace.WithClientTrace(tool.t.Context(), &httptrace.ClientTrace{Got100Continue: func() { close(waiting) }})
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://"+tool.server.address+path, content)
	if err != nil {
		tool.t.Fatal(err)
	}
	request.Header.Set("Authorization", authorization)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Expect", "100-continue")
	answered := make(chan answer, 1)
	go func() {
		response, err := tool.http.Do(request)
		if err != nil {
			answered <- answer{status: err.Error()}
			return
		}
		defer response.Body.Close()
		answered <- answer{response.Status, response.Header.Get("WWW-Authenticate")}
	}()
	select {
	case <-waiting:
	case <-time.After(patience):
		tool.t.Fatal("the server never waited for the rest of the request")
	}

	meanwhile()
	if _, err := io.WriteString(rest, body); err != nil {
		tool.t.Fatal(err)
	}
	if err := rest.Close(); err != nil {
		tool.t.Fatal(err)
	}
	return <-answered
}

// openAPIDocument is what the server says about its API.
type openAPIDocument struct {
	OpenAPI    string                          `json:"openapi"`
	Paths      map[string]map[string]operation `json:"paths"` // by path and by method
	Components struct {
		Schemas map[string]schema `json:"schemas"`
	} `json:"components"`
}

// operation is what an OpenAPI document says about one method of a path.
type operation struct {
	Responses  map[string]*described `json:"responses"` // by status
	Parameters []parameter           `json:"parameters"`
}

// described is what an OpenAPI document says about an answer.
type described struct {
	Content map[string]struct {
		Schema schema `json:"schema"`
	} `json:"content"` // by its type
}

// parameter is what a request has besides its body.
type parameter struct {
	In   string `json:"in"`
	Name string `json:"name"`
}

func (tool *tool) openAPIDocument(authorization string) *openAPIDocument {
	tool.t.Helper()
	response := tool.call(http.MethodGet, "/api/openapi.json", authorization)
	if response.StatusCode != http.StatusOK {
		tool.t.Fatalf("the server answered %s", response.Status)
	}
	var document openAPIDocument
	if err := json.NewDecoder(response.Body).Decode(&document); err != nil {
		tool.t.Fatal(err)
	}
	return &document
}

func TestServerPublishesItsOpenAPIDocumentToSignedInTools(t *testing.T) {
	t.Parallel()
	s := newComputer(t).startServer()

	document := newTool(t, s).openAPIDocument("bearer " + s.token()) // the name of the scheme is case-insensitive
	if !strings.HasPrefix(document.OpenAPI, "3.") {
		t.Errorf("the document follows OpenAPI %q, want 3", document.OpenAPI)
	}
	if _, described := document.Paths["/api/v1/whoami"]["get"]; !described {
		t.Errorf("the document does not describe whoami: %+v", document.Paths)
	}
}

func TestEveryOperationDeclaresThatItRefusesACallerWithoutAToken(t *testing.T) {
	t.Parallel()
	s := newComputer(t).startServer()

	document := newTool(t, s).openAPIDocument("Bearer " + s.token())
	if len(document.Paths) == 0 {
		t.Error("the document describes no operation")
	}
	for path, operations := range document.Paths {
		for method, operation := range operations {
			t.Run(method+" "+path, func(t *testing.T) {
				t.Parallel()
				if operation.Responses["401"] == nil {
					t.Errorf("it declares only %v", slices.Sorted(maps.Keys(operation.Responses)))
				}
			})
		}
	}
}

func TestServerHidesItsOpenAPIDocumentFromEveryoneElse(t *testing.T) {
	t.Parallel()
	s := newComputer(t).startServer()

	for name, authorization := range map[string]string{
		"without an access token":             "",
		"with an access token and no scheme":  s.token(),
		"with an access token as a password":  "Basic " + s.token(),
		"with an access token that is not it": "Bearer " + s.token() + "A",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			response := newTool(t, s).call(http.MethodGet, "/api/openapi.json", authorization)
			if response.StatusCode != http.StatusUnauthorized {
				t.Errorf("the server answered %s", response.Status)
			}
		})
	}
}
