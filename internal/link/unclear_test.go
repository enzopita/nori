package link_test

import (
	"bytes"
	"context"
	"log"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/enzopita/nori/internal/link"
)

// sendsRaw sends an agent what no server of this version of nori sends, and returns the
// status of its answer and what it wrote to its log.
func sendsRaw(t *testing.T, method, path, content string) (status int, logged string) {
	t.Helper()
	var written bytes.Buffer
	log.SetOutput(&written) // slog writes there too
	defer log.SetOutput(os.Stderr)

	server, conn := net.Pipe()
	ended := make(chan error, 1)
	go func() {
		ended <- link.Serve(t.Context(), conn, link.Machine{Apps: silentApps{}}, func() error { return nil })
	}()
	transport := &http.Transport{
		Protocols:   new(http.Protocols),
		DialContext: func(context.Context, string, string) (net.Conn, error) { return server, nil },
	}
	transport.Protocols.SetUnencryptedHTTP2(true)
	request, err := http.NewRequestWithContext(t.Context(), method, "http://agent"+path, strings.NewReader(content))
	if err != nil {
		t.Fatal(err)
	}
	response, err := transport.RoundTrip(request)
	server.Close()
	<-ended //nolint:errcheck // it says that the connection ended, and nothing writes to the log after it
	if err != nil {
		t.Fatal(err)
	}
	return response.StatusCode, written.String()
}

//nolint:paralleltest // the log belongs to the whole process
func TestAgentLogsWhyItDoesNotUnderstandTheServer(t *testing.T) {
	const operation = "/v1/operations/abcdefghijkl"
	for name, test := range map[string]struct {
		method, path, content string
		want                  []string // what the log says
	}{
		"an order with an option that it does not know": {
			http.MethodPut, operation, `{"operation":"abcdefghijkl","document":{"image":"nginx","gpus":2}}`, []string{"abcdefghijkl", "gpus"},
		},
		"an order of another operation":                                  {http.MethodPut, operation, `{"operation":"mnopqrstuvwx"}`, []string{"abcdefghijkl", "mnopqrstuvwx"}},
		"a question about the apps with something that it does not know": {http.MethodPost, "/v1/apps", `{"color":"red"}`, []string{"color"}},
		"steps that are not a number":                                    {http.MethodGet, operation + "?seen=two", "", []string{"two"}},
		"a port that is not one":                                         {http.MethodGet, "/v1/ports?port=70000", "", []string{"70000"}},
		"a query for a log without a number of lines":                    {http.MethodGet, "/v1/apps/abcdefghijkl/logs?lines=many", "", []string{"many"}},
	} {
		t.Run(name, func(t *testing.T) {
			status, logged := sendsRaw(t, test.method, test.path, test.content)
			if status != http.StatusBadRequest {
				t.Errorf("the agent answered %d, want %d", status, http.StatusBadRequest)
			}
			for _, want := range test.want {
				if !strings.Contains(logged, want) {
					t.Errorf("the log of the agent does not say %q:\n%s", want, logged)
				}
			}
		})
	}
}

// What an operation needs has the values of its secrets.
//
//nolint:paralleltest // the log belongs to the whole process
func TestAgentDoesNotLogWhatIsConfidential(t *testing.T) {
	status, logged := sendsRaw(t, http.MethodPut, "/v1/operations/abcdefghijkl/permission", `{"hunter2":"hunter2"}`)
	if status != http.StatusBadRequest {
		t.Errorf("the agent answered %d, want %d", status, http.StatusBadRequest)
	}
	if strings.Contains(logged, "hunter2") {
		t.Errorf("the log of the agent has what is confidential:\n%s", logged)
	}
	if !strings.Contains(logged, "abcdefghijkl") {
		t.Errorf("the log of the agent does not say which operation it is about:\n%s", logged)
	}
}
