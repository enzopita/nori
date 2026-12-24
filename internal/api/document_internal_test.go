package api

import (
	"context"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
)

type (
	Sent struct {
		Parts map[string]Part `json:"parts"`
	}
	Part struct {
		Pieces []Piece `json:"pieces"`
	}
	Piece struct {
		Name string `json:"name" maxLength:"3"`
	}
	Answered struct {
		Pieces []Piece `json:"pieces"`
		Notes  []Note  `json:"notes"`
	}
	Note struct {
		Text string `json:"text"`
	}
)

// afterItsDocument returns an API with one operation, once nothing needs to describe it.
func afterItsDocument(t *testing.T) (huma.API, http.Handler) {
	t.Helper()
	mux := http.NewServeMux()
	config := huma.DefaultConfig("Test", "1")
	config.CreateHooks = nil // as in NewHandler
	var operations []*huma.Operation
	config.OnAddOperation = append(config.OnAddOperation, func(_ *huma.OpenAPI, added *huma.Operation) {
		operations = append(operations, added)
	})
	api := humago.New(mux, config)
	type answer struct{ Body Answered }
	huma.Post(api, "/", func(context.Context, *struct{ Body Sent }) (*answer, error) { return &answer{}, nil })
	keepWhatRequestsNeed(api.OpenAPI(), operations)
	return api, mux
}

func TestOnlyWhatChecksARequestStays(t *testing.T) {
	t.Parallel()
	api, _ := afterItsDocument(t)
	got := slices.Sorted(maps.Keys(api.OpenAPI().Components.Schemas.Map()))
	if want := []string{"Part", "Piece", "Sent"}; !slices.Equal(got, want) {
		t.Errorf("the schemas %q stay, want %q", got, want)
	}
}

func TestRequestIsStillChecked(t *testing.T) {
	t.Parallel()
	_, handler := afterItsDocument(t)
	for name, want := range map[string]int{"abc": http.StatusOK, "abcd": http.StatusUnprocessableEntity} {
		t.Run("a piece with the name "+name, func(t *testing.T) {
			t.Parallel()
			request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", strings.NewReader(`{"parts":{"a":{"pieces":[{"name":"`+name+`"}]}}}`))
			request.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Code != want {
				t.Errorf("the server answers %d, want %d: %s", response.Code, want, response.Body)
			}
		})
	}
}
