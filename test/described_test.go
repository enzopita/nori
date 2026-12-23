package test

import (
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"net/http"
	"path"
	"slices"
	"strings"
	"testing"
)

// schema is what the OpenAPI document says about a value in JSON. It has what the document
// uses for an answer, and not the limits of a text or of a number.
type schema struct {
	Ref                  string            `json:"$ref"`
	Type                 any               `json:"type"` // a name, or a list of them
	Enum                 []any             `json:"enum"`
	Required             []string          `json:"required"`
	Properties           map[string]schema `json:"properties"`
	AdditionalProperties json.RawMessage   `json:"additionalProperties"` // a schema, or false
	Items                *schema           `json:"items"`
}

// differences returns what a value has that its schema does not allow. The value is at a
// path of the answer.
func (d *openAPIDocument) differences(s schema, value any, at string) []string {
	if s.Ref != "" {
		s = d.Components.Schemas[path.Base(s.Ref)]
	}
	if s.Type == nil { // it can be anything
		return nil
	}
	if kind := kindOf(value); !allows(s.Type, kind) {
		return []string{fmt.Sprintf("%s is %s, and the document says %v", at, kind, s.Type)}
	}
	var found []string
	if len(s.Enum) > 0 && !slices.Contains(s.Enum, value) {
		found = append(found, fmt.Sprintf("%s is %v, and the document says one of %v", at, value, s.Enum))
	}
	switch value := value.(type) {
	case []any:
		for i := range value {
			found = append(found, d.differences(*s.Items, value[i], fmt.Sprintf("%s[%d]", at, i))...)
		}
	case map[string]any:
		for _, name := range s.Required {
			if _, has := value[name]; !has {
				found = append(found, fmt.Sprintf("%s has no %s, and the document says that it always has", at, name))
			}
		}
		for _, name := range slices.Sorted(maps.Keys(value)) {
			field, known := s.Properties[name]
			if !known && json.Unmarshal(s.AdditionalProperties, &field) != nil {
				found = append(found, fmt.Sprintf("%s has %s, which the document does not have", at, name))
				continue
			}
			found = append(found, d.differences(field, value[name], at+"."+name)...)
		}
	}
	return found
}

// kindOf is how JSON Schema calls the type of a value.
func kindOf(value any) string {
	switch value := value.(type) {
	case nil:
		return "null"
	case bool:
		return "boolean"
	case string:
		return "string"
	case float64:
		if value == math.Trunc(value) {
			return "integer"
		}
		return "number"
	case []any:
		return "array"
	case map[string]any:
		return "object"
	default:
		return fmt.Sprintf("%T", value) // which no value in JSON is
	}
}

func allows(types any, kind string) bool {
	if types, several := types.([]any); several {
		return slices.ContainsFunc(types, func(one any) bool { return allows(one, kind) })
	}
	return types == kind || types == "number" && kind == "integer"
}

// checkDescribed checks that an answer in JSON to an operation of the API, such as
// "get /api/v1/apps", is as the document says.
func (d *openAPIDocument) checkDescribed(t *testing.T, name string, status int, body string) {
	t.Helper()
	method, route, _ := strings.Cut(name, " ")
	response := d.Paths[route][method].Responses[fmt.Sprint(status)]
	if response == nil {
		t.Errorf("the server answered %d, which the document does not have: %s", status, body)
		return
	}
	described, hasBody := response.Content["application/json"]
	if !hasBody {
		if body != "" {
			t.Errorf("the answer has the body %s, and the document says none", body)
		}
		return
	}
	var value any
	if err := json.Unmarshal([]byte(body), &value); err != nil {
		t.Fatalf("the server answered %q: %v", body, err)
	}
	for _, difference := range d.differences(described.Schema, value, "the answer") {
		t.Error(difference)
	}
}

// readWith returns what the server answers at a path, which belongs to a route of the API,
// and checks that it is as the document says.
func (d *openAPIDocument) readWith(tool *tool, route, path string) string {
	tool.t.Helper()
	response := tool.call(http.MethodGet, path, "Bearer "+tool.server.token())
	body := readAll(tool.t, response)
	if response.StatusCode != http.StatusOK {
		tool.t.Fatalf("the server answered %s: %s", response.Status, body)
	}
	d.checkDescribed(tool.t, "get "+route, response.StatusCode, body)
	return body
}

// Whoever makes a client from the document refuses an answer that it does not describe.
func TestEveryAnswerToReadIsAsTheDocumentSays(t *testing.T) {
	t.Parallel()
	s, admin, web := startServerWithMachine(t)
	web.hasPrivateImages("ghcr.io", "octocat", registryPassword)
	admin.createSecret("blog/PASSWORD", secretValue)
	admin.addRegistryCredential("blog", "ghcr.io", "octocat", registryPassword)
	bearer := "Bearer " + s.token()
	created := change{"POST", "/api/v1/projects/blog/apps", `{"name":"web","document":{"image":"nginx","ports":[{"container":80}],` +
		`"volumes":[{"name":"data","folder":"/data"}],"variables":{"A":"` + asSecret("PASSWORD") + `"}}}`}
	status, started := newTool(t, s).sendWithKey(created, bearer, "key-1")
	if status >= 300 {
		t.Fatalf("the server answered %d: %s", status, started)
	}
	admin.waitForEndOf(started)
	admin.changed("change", "blog/web", "--image", "nginx:1.30")

	fill := strings.NewReplacer("{project}", "blog", "{app}", "web", "{revision}", "2", "{operation}", parseJSON(t, started)["id"],
		"{secret}", "PASSWORD", "{volume}", "data", "/machines/{name}", "/machines/web", "{key}", "key-1")
	document := newTool(t, s).openAPIDocument(bearer)
	for route, operations := range document.Paths {
		if _, reads := operations["get"]; !reads || strings.HasSuffix(route, "/logs/follow") { // which does not end
			continue
		}
		t.Run(strings.TrimPrefix(route, "/api/v1/"), func(t *testing.T) {
			t.Parallel()
			document.readWith(newTool(t, s), route, fill.Replace(route)+operationUsers["get "+route].body)
		})
	}
}
