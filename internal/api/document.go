package api

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"strings"

	"github.com/danielgtaylor/huma/v2"
)

// document is what describes the whole API, in JSON. It is ten times as large as it is
// here, which is compressed, and almost nobody asks for it.
type document []byte

func documentOf(api *huma.OpenAPI) (document, error) {
	content, err := json.Marshal(api)
	if err != nil {
		return nil, err
	}
	var compressed bytes.Buffer
	w := gzip.NewWriter(&compressed)
	if _, err := w.Write(content); err != nil {
		return nil, err
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	return bytes.Clone(compressed.Bytes()), nil
}

func (d document) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	content, err := gzip.NewReader(bytes.NewReader(d))
	if err != nil {
		slog.Error("could not read the document of the API", "error", err)
		http.Error(w, "the server could not read the document of the API", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/openapi+json")
	_, _ = io.Copy(w, content) //nolint:errcheck,gosec // it fails when the client left, and nobody is there to tell. The server made the content
}

// keepWhatRequestsNeed takes out of the API what only its document needs, which is there
// already. That is the description of each answer: together, they would take 2 MB for as
// long as the server runs. What checks a request stays.
func keepWhatRequestsNeed(api *huma.OpenAPI, operations []*huma.Operation) {
	const reference = "#/components/schemas/"
	schemas := api.Components.Schemas
	needed := map[string]bool{}
	var need func(*huma.Schema)
	need = func(schema *huma.Schema) {
		if schema == nil {
			return
		}
		if name := strings.TrimPrefix(schema.Ref, reference); name != "" && !needed[name] {
			needed[name] = true
			need(schemas.SchemaFromRef(schema.Ref))
		}
		need(schema.Items)
		need(schema.Not)
		if values, ok := schema.AdditionalProperties.(*huma.Schema); ok {
			need(values)
		}
		for _, property := range schema.Properties {
			need(property)
		}
		for _, choices := range [][]*huma.Schema{schema.OneOf, schema.AnyOf, schema.AllOf} {
			for _, choice := range choices {
				need(choice)
			}
		}
	}
	for _, operation := range operations {
		operation.Responses = nil
		for _, parameter := range operation.Parameters {
			need(parameter.Schema)
		}
		if operation.RequestBody != nil {
			for _, content := range operation.RequestBody.Content {
				need(content.Schema)
			}
		}
	}
	maps.DeleteFunc(schemas.Map(), func(name string, _ *huma.Schema) bool { return !needed[name] })
}
