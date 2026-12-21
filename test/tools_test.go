package test

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"maps"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
)

// parseJSON reads the only JSON object in the output of a command.
func parseJSON(t *testing.T, output string) map[string]string {
	t.Helper()
	var object map[string]string
	if err := json.Unmarshal([]byte(output), &object); err != nil {
		t.Fatalf("%q is not a JSON object: %v", output, err)
	}
	return object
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
	if first["fingerprint"] == "" || !strings.Contains(first["access_token"], first["fingerprint"]) {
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
	private := newComputer(t).startServer("--json")
	if warning, warned := parseJSON(t, private.stdout.String())["warning"]; warned {
		t.Errorf("unexpected warning: %s", warning)
	}
}

func TestCommandsAnswerInJSON(t *testing.T) {
	t.Parallel()
	c := newComputer(t)
	s := c.startServer()

	r := c.nori("", "whoami", "--json")
	if r.exitCode != exitUnauthenticated || r.stdout != "" || parseJSON(t, r.stderr)["error"] == "" {
		t.Errorf("whoami before signing in: %+v", r)
	}

	r = c.nori("", "whoami", "--unknown", "--json")
	if r.exitCode == 0 || r.stdout != "" || parseJSON(t, r.stderr)["error"] == "" {
		t.Errorf("whoami with an unknown flag: %+v", r)
	}

	r = c.nori(s.token(), "login", s.address, "--json")
	want := map[string]string{"address": s.address, "user": "admin", "permission": "admin"}
	if got := parseJSON(t, r.stdout); !maps.Equal(got, want) {
		t.Errorf("login answered %v, want %v", got, want)
	}

	r = c.nori("", "whoami", "--json")
	want = map[string]string{"user": "admin", "permission": "admin"}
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
	return &tool{t: t, server: s, http: http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: authority}}}}
}

func (tool *tool) call(method, path, authorization string) *http.Response {
	tool.t.Helper()
	request, err := http.NewRequestWithContext(tool.t.Context(), method, "https://"+tool.server.address+path, http.NoBody)
	if err != nil {
		tool.t.Fatal(err)
	}
	request.Header.Set("Authorization", authorization)
	response, err := tool.http.Do(request)
	if err != nil {
		tool.t.Fatal(err)
	}
	tool.t.Cleanup(func() { response.Body.Close() })
	return response
}

// openAPIDocument is what the server says about its API.
type openAPIDocument struct {
	OpenAPI string
	Paths   map[string]map[string]any
}

func (tool *tool) openAPIDocument(authorization string) openAPIDocument {
	tool.t.Helper()
	response := tool.call(http.MethodGet, "/api/openapi.json", authorization)
	if response.StatusCode != http.StatusOK {
		tool.t.Fatalf("the server answered %s", response.Status)
	}
	var document openAPIDocument
	if err := json.NewDecoder(response.Body).Decode(&document); err != nil {
		tool.t.Fatal(err)
	}
	return document
}

func TestServerPublishesItsOpenAPIDocumentToSignedInTools(t *testing.T) {
	t.Parallel()
	s := newComputer(t).startServer()
	tool := newTool(t, s)

	for _, authorization := range []string{"", s.token(), "Basic " + s.token()} {
		if response := tool.call(http.MethodGet, "/api/openapi.json", authorization); response.StatusCode != http.StatusUnauthorized {
			t.Errorf("with the authorization %q the server answered %s", authorization, response.Status)
		}
	}

	document := tool.openAPIDocument("bearer " + s.token()) // the name of the scheme is case-insensitive
	if !strings.HasPrefix(document.OpenAPI, "3.") || document.Paths["/api/v1/whoami"]["get"] == nil {
		t.Errorf("the document does not describe the API: %+v", document)
	}
}
