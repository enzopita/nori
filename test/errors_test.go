package test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
)

// failure is an error, as the API answers it and as nori prints it in JSON.
type failure struct {
	Error  string `json:"error"` // only from nori
	Status int    `json:"status"`
	Code   string `json:"code"`
	Detail string `json:"detail"`
	// Operation is the ID of the one that the error is about.
	Operation string `json:"operation"`
	// RequestKey is the one of a change whose answer was lost, only from nori.
	RequestKey string `json:"request_key"`
	Errors     []struct {
		Location string `json:"location"`
		Message  string `json:"message"`
	} `json:"errors"`
}

func parseFailure(t *testing.T, text string) failure {
	t.Helper()
	var f failure
	if err := json.Unmarshal([]byte(text), &f); err != nil {
		t.Fatalf("%q is not an error in JSON: %v", text, err)
	}
	return f
}

// readAll returns the body of an answer.
func readAll(t *testing.T, response *http.Response) string {
	t.Helper()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func TestEveryErrorOfTheAPIHasItsCode(t *testing.T) {
	t.Parallel()
	s, admin := startServerAndSignIn(t)
	bearer, reader := "Bearer "+s.token(), "Bearer "+admin.createToken("reader", "read")
	admin.joinByHand(s, "web")
	admin.createProject("blog")
	_, sameName := joinRequest(t, func(r map[string]any) { r["name"] = "web" })

	for name, test := range map[string]struct {
		method, path, authorization, body string
		status                            int
		code                              string
	}{
		"no access token":       {"GET", "/api/v1/whoami", "", "", 401, "unauthenticated"},
		"no join token":         {"POST", "/api/v1/join", bearer, "{}", 401, "unauthenticated"},
		"not enough permission": {"GET", "/api/v1/audit-log", reader, "", 403, "permission-denied"},
		"a path that does not exist": {
			"GET", "/api/v1/nothing", bearer, "", 404, "path-not-found",
		},
		"an unknown access token": {"DELETE", "/api/v1/access-tokens/nothing", bearer, "", 404, "access-token-not-found"},
		"an unknown machine":      {"DELETE", "/api/v1/machines/nothing", bearer, "", 404, "machine-not-found"},
		"the containers of an unknown machine": {
			"GET", "/api/v1/containers?machine=nothing", bearer, "", 404, "machine-not-found",
		},
		"a method that the path does not have": {"PUT", "/api/v1/machines", bearer, "", 405, "method-not-allowed"},
		"the name of another access token": {
			"POST", "/api/v1/access-tokens", bearer, `{"name":"reader","permission":"read","scope":{"kind":"installation"}}`, 409, "access-token-name-taken",
		},
		"the last access token of an administrator": {"DELETE", "/api/v1/access-tokens/first", bearer, "", 409, "last-admin-token"},
		"the name of another machine": {
			"POST", "/api/v1/join", "Bearer " + admin.addMachine().JoinToken, sameName.String(), 409, "machine-name-taken",
		},
		"the name of another project": {"POST", "/api/v1/projects", bearer, `{"name":"blog"}`, 409, "project-name-taken"},
		"an unknown project":          {"GET", "/api/v1/projects/nothing/apps", bearer, "", 404, "project-not-found"},
		"an unknown app":              {"GET", "/api/v1/projects/blog/apps/nothing", bearer, "", 404, "app-not-found"},
		"an unknown operation":        {"GET", "/api/v1/operations/nothing", bearer, "", 404, "operation-not-found"},
		"an app on a machine that is offline": {
			"POST", "/api/v1/projects/blog/apps", bearer, `{"name":"web","document":{"image":"nginx"}}`, 503, "machine-offline",
		},
		"an app on an unknown machine": {
			"POST", "/api/v1/projects/blog/apps", bearer, `{"name":"web","machine":"nothing","document":{"image":"nginx"}}`, 404, "machine-not-found",
		},
		"no body":                {"POST", "/api/v1/access-tokens", bearer, "", 400, "malformed-request"},
		"a body that ends early": {"POST", "/api/v1/access-tokens", bearer, `{"name":"x"`, 400, "malformed-request"},
		"a body that is too large": {
			"POST", "/api/v1/access-tokens", bearer, strings.Repeat(" ", 2<<20), 413, "request-too-large",
		},
		"a value that is not valid": {"GET", "/api/v1/audit-log?limit=0", bearer, "", 422, "invalid-request"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			response := newTool(t, s).send(test.method, test.path, test.authorization, strings.NewReader(test.body))
			if response.StatusCode != test.status {
				t.Errorf("the server answered %s, want %d", response.Status, test.status)
			}
			if got, want := response.Header.Get("Content-Type"), "application/problem+json"; got != want {
				t.Errorf("the answer is %q, want %q", got, want)
			}
			f := parseFailure(t, readAll(t, response))
			if f.Code != test.code {
				t.Errorf("the code is %q, want %q", f.Code, test.code)
			}
			if f.Status != test.status {
				t.Errorf("the body says the status %d, want %d", f.Status, test.status)
			}
			if f.Detail == "" {
				t.Error("the error has no text")
			}
		})
	}
}

func TestAPIRefusesABodyThatIsNotJSON(t *testing.T) {
	t.Parallel()
	s := newComputer(t).startServer()
	tool := newTool(t, s)
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "https://"+s.address+"/api/v1/access-tokens", strings.NewReader("name=x"))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+s.token())
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response, err := tool.http.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { response.Body.Close() })

	if response.StatusCode != http.StatusUnsupportedMediaType {
		t.Errorf("the server answered %s", response.Status)
	}
	if got, want := parseFailure(t, readAll(t, response)).Code, "unsupported-media-type"; got != want {
		t.Errorf("the code is %q, want %q", got, want)
	}
}

func TestFailureOfTheServerHasItsCode(t *testing.T) {
	t.Parallel()
	for name, table := range map[string]string{
		"while it checks the access token": "access_tokens",
		"while it does what it was asked":  "machines",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			data := t.TempDir()
			s := newComputer(t).startServer("--data", data)
			changeData(t, data, "ALTER TABLE "+table+" RENAME TO lost")

			response := newTool(t, s).call(http.MethodGet, "/api/v1/machines", "Bearer "+s.token())
			if response.StatusCode != http.StatusInternalServerError {
				t.Errorf("the server answered %s", response.Status)
			}
			body := readAll(t, response)
			if got, want := parseFailure(t, body).Code, "internal-error"; got != want {
				t.Errorf("the code is %q, want %q", got, want)
			}
			if strings.Contains(body, table) {
				t.Errorf("the answer says how the server works: %s", body)
			}
			// What nori prints can arrive after its answer.
			waitUntil(t, "the log says what failed", func() bool { return strings.Contains(s.stderr.String(), table) })
		})
	}
}

func TestOpenAPIDocumentDescribesTheCodesOfEveryError(t *testing.T) {
	t.Parallel()
	s := newComputer(t).startServer()
	response := newTool(t, s).call(http.MethodGet, "/api/openapi.json", "Bearer "+s.token())
	type schema struct {
		AllOf      []schema `json:"allOf"`
		Required   []string `json:"required"`
		Properties map[string]struct {
			Enum []string `json:"enum"`
		} `json:"properties"`
	}
	var document struct {
		Paths map[string]map[string]struct {
			Responses map[string]struct {
				Content map[string]struct {
					Schema schema `json:"schema"`
				} `json:"content"`
			} `json:"responses"`
		} `json:"paths"`
		Components struct {
			Schemas map[string]schema `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal([]byte(readAll(t, response)), &document); err != nil {
		t.Fatal(err)
	}

	if required := document.Components.Schemas["Error"].Required; !slices.Contains(required, "code") {
		t.Errorf("an error always has %v, want it to always have its code", required)
	}
	described := map[string][]string{} // the codes, by operation and status
	for path, operations := range document.Paths {
		for method, operation := range operations {
			for status, response := range operation.Responses {
				if status < "400" {
					continue
				}
				name := method + " " + path + " " + status
				described[name] = nil
				for _, part := range response.Content["application/problem+json"].Schema.AllOf {
					described[name] = append(described[name], part.Properties["code"].Enum...)
				}
			}
		}
	}
	for name, codes := range described {
		if len(codes) == 0 {
			t.Errorf("%s has no code", name)
		}
		if want := ""; slices.Contains(codes, want) {
			t.Errorf("%s has an error without a code: %q", name, codes)
		}
	}
	for name, want := range map[string][]string{
		"delete /api/v1/access-tokens/{name} 404": {"access-token-not-found"},
		"delete /api/v1/access-tokens/{name} 409": {"last-admin-token"},
		"post /api/v1/access-tokens 409":          {"access-token-name-taken"},
		"post /api/v1/access-tokens 422":          {"request-key-reused", "invalid-request"},
		"post /api/v1/access-tokens 404":          {"project-not-found"},
		"get /api/v1/projects/{project} 404":      {"project-not-found"},
		"post /api/v1/machines/{name}/accept 404": {"machine-not-found"},
		"post /api/v1/machines/{name}/accept 409": {"refusal-changed"},
		"post /api/v1/projects 409":               {"project-name-taken", "too-many-projects"},
		"get /api/v1/machines 401":                {"unauthenticated"},
		"get /api/v1/machines 500":                {"internal-error"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := described[name]; !slices.Equal(got, want) {
				t.Errorf("it has the codes %v, want %v", got, want)
			}
		})
	}
}

// secret stands for a password in the wrong place. No name takes it, because of
// the spaces.
const secret = "correct horse battery staple"

func TestRefusedValueIsNotRepeated(t *testing.T) { //nolint:tparallel // the checks at the end need every request to have ended
	t.Parallel()
	data := t.TempDir()
	c := newComputer(t)
	s := c.startServer("--data", data)
	c.signIn(s)
	const tokens, logPath = "/api/v1/access-tokens", "/api/v1/projects/blog/apps/web/logs"
	inPath := url.PathEscape(secret)
	joinWith := func(field string) string {
		_, body := joinRequest(t, func(r map[string]any) { r[field] = secret })
		return body.String()
	}

	t.Run("in the answer", func(t *testing.T) {
		for name, test := range map[string]struct{ method, path, body, location string }{
			"in a name":                      {"POST", tokens, `{"name":"` + secret + `","permission":"read","scope":{"kind":"installation"}}`, "body.name"},
			"in a choice":                    {"POST", tokens, `{"name":"x","scope":{"kind":"installation"},"permission":"` + secret + `"}`, "body.permission"},
			"in a field of another type":     {"POST", tokens, `{"name":["` + secret + `"],"permission":"read","scope":{"kind":"installation"}}`, "body.name"},
			"in a field that is not known":   {"POST", tokens, `{"name":"x","permission":"read","scope":{"kind":"installation"},"password":"` + secret + `"}`, "body.password"},
			"beside a field that is missing": {"POST", tokens, `{"name":"x","password":"` + secret + `"}`, "body"},
			"as the whole body":              {"POST", tokens, `"` + secret + `"`, "body"},
			"in a body that is not JSON":     {"POST", tokens, secret, ""},
			"in a body that ends early":      {"POST", tokens, `{"name":"` + secret, ""},
			"in a body that is not taken":    {"POST", "/api/v1/join-tokens", `{"name":"` + secret + `"}`, "body"},
			"in a path":                      {"DELETE", tokens + "/" + inPath, "", "path.name"},
			"in a path that does not exist":  {"GET", "/api/v1/" + inPath, "", ""},
			"in a query":                     {"GET", "/api/v1/containers?machine=" + url.QueryEscape(secret), "", "query.machine"},
			"in a number":                    {"GET", "/api/v1/audit-log?limit=" + url.QueryEscape(secret), "", "query.limit"},
			"in a query that is not known":   {"GET", "/api/v1/audit-log?password=" + url.QueryEscape(secret), "", "query.password"},
			"in the position of a log":       {"GET", logPath + "?before=" + url.QueryEscape(secret), "", "query.before"},
			"in the time of a log":           {"GET", logPath + "?since=" + url.QueryEscape(secret), "", "query.since"},
			"in the operation of a log":      {"GET", logPath + "/follow?operation=" + url.QueryEscape(secret), "", "query.operation"},
			"in the name of a project":       {"POST", "/api/v1/projects", `{"name":"` + secret + `"}`, "body.name"},
			"in the name of a machine":       {"POST", "/api/v1/join", joinWith("name"), "body.name"},
			"in an architecture":             {"POST", "/api/v1/join", joinWith("architecture"), "body.architecture"},
			"in a certificate request":       {"POST", "/api/v1/join", joinWith("certificate_request"), "body.certificate_request"},
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				token := s.token()
				if test.path == "/api/v1/join" {
					token = c.in(t).addMachine().JoinToken
				}
				response := newTool(t, s).send(test.method, test.path, "Bearer "+token, strings.NewReader(test.body))
				body := readAll(t, response)
				if response.StatusCode < 400 {
					t.Errorf("the server answered %s", response.Status)
				}
				for word := range strings.FieldsSeq(secret) {
					if strings.Contains(body, word) {
						t.Errorf("the answer repeats %q: %s", word, body)
					}
				}
				if test.location == "" {
					return
				}
				locations := []string{}
				for _, field := range parseFailure(t, body).Errors {
					if field.Message == "" {
						t.Errorf("the error does not say what is wrong with %s", field.Location)
					}
					locations = append(locations, field.Location)
				}
				if !slices.Contains(locations, test.location) {
					t.Errorf("the error blames %q, want %q", locations, test.location)
				}
			})
		}
	})

	log, entries := s.stderr.String(), fmt.Sprint(c.auditLog())
	for word := range strings.FieldsSeq(secret) {
		if strings.Contains(log, word) {
			t.Errorf("the log of the server repeats %q: %s", word, log)
		}
		if strings.Contains(entries, word) {
			t.Errorf("the audit log repeats %q: %s", word, entries)
		}
	}
}

func TestFieldThatIsNotKnownIsRefusedWithTheReason(t *testing.T) {
	t.Parallel()
	s, admin := startServerAndSignIn(t)
	for name, test := range map[string]struct{ method, path, body, location string }{
		"in the body":  {"POST", "/api/v1/access-tokens", `{"name":"x","permission":"read","scope":{"kind":"installation"},"expires":"never"}`, "body.expires"},
		"in the query": {"GET", "/api/v1/machines?online=true", "", "query.online"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			response := newTool(t, s).send(test.method, test.path, "Bearer "+s.token(), strings.NewReader(test.body))
			f := parseFailure(t, readAll(t, response))
			if want := "invalid-request"; f.Code != want {
				t.Errorf("the code is %q, want %q", f.Code, want)
			}
			if len(f.Errors) != 1 {
				t.Fatalf("the error blames %+v, want one field", f.Errors)
			}
			if got := f.Errors[0].Location; got != test.location {
				t.Errorf("the error blames %q, want %q", got, test.location)
			}
			if got := f.Errors[0].Message; !strings.Contains(got, "does not know this field") {
				t.Errorf("the reason is %q", got)
			}
		})
	}
	if list := admin.nori("", "token", "list").stdout; strings.Contains(list, "\nx ") {
		t.Errorf("the request was accepted in part:\n%s", list)
	}
}
