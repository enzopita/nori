package api

import (
	"net/http"
	"testing"
)

// What describes the answers takes 1 MB for as long as it is in memory.
func TestOnlyTheDocumentDescribesAnswers(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct{ describes, hasAnswers bool }{
		"the API that serves":  {false, false},
		"what it says of them": {true, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			schemas := routes{}.addTo(http.NewServeMux(), test.describes).Components.Schemas.Map()
			if schemas["NewApp"] == nil {
				t.Error("nothing describes the request NewApp, and what checks a request needs that")
			}
			if has := schemas["App"] != nil; has != test.hasAnswers {
				t.Errorf("whether something describes the answer App is %t, want %t", has, test.hasAnswers)
			}
		})
	}
}
