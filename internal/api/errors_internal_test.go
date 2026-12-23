package api

import (
	"strings"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
)

// No field has one of these formats yet. Huma repeats a value of any of them in
// its message, and the first field with one must not reveal it.
func TestReasonDoesNotHaveTheValueOfAFormat(t *testing.T) {
	t.Parallel()
	const value = "hunter2 \x7f"
	for _, format := range []string{"duration", "uri", "uuid", "email", "regex", "date-time"} {
		t.Run(format, func(t *testing.T) {
			t.Parallel()
			text := value
			if format == "regex" {
				text = "hunter2("
			}
			schema := &huma.Schema{Type: huma.TypeString, Format: format}
			schema.PrecomputeMessages()
			var result huma.ValidateResult
			huma.Validate(huma.NewMapRegistry("#", huma.DefaultSchemaNamer), schema, huma.NewPathBuffer(nil, 0), huma.ModeWriteToServer, text, &result)
			if len(result.Errors) != 1 {
				t.Fatalf("Huma found %v", result.Errors)
			}
			found, ok := result.Errors[0].(huma.ErrorDetailer)
			if !ok {
				t.Fatalf("Huma found %T", result.Errors[0])
			}
			if reason := reasonOf(found.ErrorDetail()); strings.Contains(reason, "hunter2") {
				t.Errorf("the reason is %q", reason)
			}
		})
	}
}

func TestReasonDoesNotHaveTheValueOfAParameter(t *testing.T) {
	t.Parallel()
	_, err := time.ParseDuration("hunter2")
	if err == nil {
		t.Fatal("hunter2 is a duration")
	}
	found := &huma.ErrorDetail{Location: "query.wait", Message: "invalid value: " + err.Error(), Value: "hunter2"}
	if reason := reasonOf(found); strings.Contains(reason, "hunter2") {
		t.Errorf("the reason is %q", reason)
	}
}
