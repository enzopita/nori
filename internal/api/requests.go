package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"

	"github.com/enzopita/nori/internal/access"
)

const (
	// RequestKeyHeader has the key of a request, which the caller chooses.
	RequestKeyHeader = "Request-Key"
	// RequestIntentHeader has what stands for what the caller wanted.
	RequestIntentHeader = "Request-Intent"
)

// RequestKey is the key of a request that changes something.
type RequestKey string

// Schema describes the keys that the API accepts.
func (RequestKey) Schema(huma.Registry) *huma.Schema { return requestKeyRule.schema() }

// Check returns why the API would refuse the key, if it would. A client checks a key
// before putting it in a path, as with the name of an access token.
func (k RequestKey) Check() error { return requestKeyRule.check(string(k)) }

// RequestIntent stands for what a caller wanted when it chose a key.
type RequestIntent string

// Schema describes the intents that the API accepts.
func (RequestIntent) Schema(huma.Registry) *huma.Schema { return requestIntentRule.schema() }

// registerChange adds an operation that changes something to the API. The change is
// made by access.Control, whose ChangeInstallation or ChangeProject returns a D, and
// answer says it in the format of the API. That is all it takes for the operation to
// accept a key, and to make the change only once.
//
// A request that repeats another gets the answer of that one. What the server shows
// only once is not in it: do adds that to the D after the change.
func registerChange[I, D, B any](
	r routes, operation huma.Operation, named []failure, answer func(D) B,
	do func(ctx context.Context, by access.Identity, request *I) (D, error),
) {
	type response struct{ Body B }
	keep := func(result any) ([]byte, error) {
		changed, ok := result.(D)
		if !ok {
			return nil, fmt.Errorf("%s changed a %T, and answers with a %T", operation.OperationID, result, changed)
		}
		return keptAnswer(answer(changed))
	}
	register(r.api, takesKey(r.api, operation), append(named, requestKeyReused), func(ctx context.Context, request *I) (*response, error) {
		by, err := asking(ctx, operation.OperationID, request, keep)
		if err != nil {
			return nil, err
		}
		changed, err := do(ctx, by, request)
		if repeated, ok := errors.AsType[access.RepeatedError](err); ok {
			first, err := firstAnswer[B](repeated.Used)
			if err != nil {
				return nil, err
			}
			return &response{Body: first}, nil
		}
		if err != nil {
			return nil, err
		}
		return &response{Body: answer(changed)}, nil
	})
}

// keptAnswer returns what the server keeps of an answer, along with the key of the
// request. The document of an operation is not in it: it can have many megabytes, and
// the operation keeps it already.
func keptAnswer(answer any) ([]byte, error) {
	if operation, ok := answer.(Operation); ok {
		operation.Document = nil
		answer = operation
	}
	return json.Marshal(answer)
}

// firstAnswer returns the whole answer that a request got, from what the server keeps
// of it.
func firstAnswer[B any](used access.UsedKey) (B, error) {
	var nothing, answer B
	if err := json.Unmarshal(used.Answer, &answer); err != nil {
		return nothing, fmt.Errorf("read what the server answered to a request: %w", err)
	}
	if operation, ok := any(&answer).(*Operation); ok && used.Document != nil {
		if err := json.Unmarshal(used.Document, &operation.Document); err != nil {
			return nothing, fmt.Errorf("read the document that the server answered to a request: %w", err)
		}
	}
	return answer, nil
}

// registerChangeWithoutAnswer is registerChange for an operation that has nothing to
// say about what it did.
func registerChangeWithoutAnswer[I any](
	r routes, operation huma.Operation, named []failure,
	do func(ctx context.Context, by access.Identity, request *I) error,
) {
	keep := func(any) ([]byte, error) { return nil, nil }
	register(r.api, takesKey(r.api, operation), append(named, requestKeyReused), func(ctx context.Context, request *I) (*struct{}, error) {
		by, err := asking(ctx, operation.OperationID, request, keep)
		if err != nil {
			return nil, err
		}
		err = do(ctx, by, request)
		if _, repeated := errors.AsType[access.RepeatedError](err); repeated {
			err = nil
		}
		return nil, err
	})
}

// asking returns who makes a request, along with the key of the request, if it has
// one.
func asking(ctx context.Context, operationID string, request any, keep func(any) ([]byte, error)) (access.Identity, error) {
	by := identityFrom(ctx)
	asked, ok := ctx.Value(keyOfRequest{}).(requestKey)
	if !ok {
		return by, nil
	}
	content, err := json.Marshal([]any{operationID, request})
	if err != nil {
		return access.Identity{}, fmt.Errorf("describe a request: %w", err)
	}
	return by.Asking(access.Request{
		Key: string(asked.key), Content: content, Intent: []byte(asked.intent), Answer: keep,
	}), nil
}

type keyOfRequest struct{}

// requestKey is what the headers of a request say about its key.
type requestKey struct {
	key    RequestKey
	intent RequestIntent
}

// takesKey makes an operation read the key of its requests, and say that it does.
func takesKey(api *gatheredAPI, operation huma.Operation) huma.Operation {
	registry := api.OpenAPI().Components.Schemas
	operation.Parameters = append(slices.Clone(operation.Parameters), &huma.Param{
		Name: RequestKeyHeader, In: "header", Schema: huma.SchemaFromType(registry, reflect.TypeFor[RequestKey]()),
		Description: "Text that no other request of the access token has, chosen by the caller. For 7 days, the same request with the same key changes nothing again, and gets the answer of the first one, without what is shown only once",
	}, &huma.Param{
		Name: RequestIntentHeader, In: "header", Schema: huma.SchemaFromType(registry, reflect.TypeFor[RequestIntent]()),
		Description: "Text that stands for what the caller wanted, such as a hash of it, which the server compares when the caller asks what the key did",
	})
	operation.Middlewares = append(slices.Clone(operation.Middlewares), readRequestKey)
	return operation
}

// readRequestKey keeps in the context of a request what its headers say about its key, if
// it has one.
func readRequestKey(ctx huma.Context, next func(huma.Context)) {
	request, w := humago.Unwrap(ctx)
	asked, hasKey, err := requestKeyIn(request.Header)
	if err != nil {
		writeError(w, answerTo(err, nil))
		return
	}
	if hasKey {
		ctx = huma.WithValue(ctx, keyOfRequest{}, asked)
	}
	next(ctx)
}

// requestKeyIn returns what the headers of a request say about its key, and whether it has
// one. It refuses a key that the server would not keep, because the caller would believe
// that the request can be repeated.
func requestKeyIn(headers http.Header) (asked requestKey, found bool, err error) {
	key, hasKey, err := onlyHeader(headers, RequestKeyHeader, requestKeyRule)
	if err != nil {
		return requestKey{}, false, err
	}
	intent, hasIntent, err := onlyHeader(headers, RequestIntentHeader, requestIntentRule)
	if err != nil {
		return requestKey{}, false, err
	}
	if hasIntent && !hasKey {
		return requestKey{}, false, InvalidField("header."+RequestIntentHeader, errors.New("it comes only with a key"))
	}
	return requestKey{RequestKey(key), RequestIntent(intent)}, hasKey, nil
}

// onlyHeader returns the value of a header that a request has at most once.
func onlyHeader(headers http.Header, name string, rule textRule) (value string, found bool, err error) {
	values := headers.Values(name)
	switch len(values) {
	case 0:
		return "", false, nil
	case 1:
		if err := InvalidField("header."+name, rule.check(values[0])); err != nil {
			return "", false, err
		}
		return values[0], true, nil
	default:
		return "", false, InvalidField("header."+name, errors.New("the request has it more than once"))
	}
}

// UsedRequestKey is what a request with a key did.
type UsedRequestKey struct {
	RequestKey RequestKey      `json:"request_key" doc:"The key"`
	Action     string          `json:"action" doc:"What the request did, as in the audit log"`
	Target     string          `json:"target,omitempty" doc:"What it did that to, as in the audit log"`
	Operation  string          `json:"operation,omitempty" doc:"ID of the operation that it started, if it started one"`
	Answer     json.RawMessage `json:"answer,omitempty" doc:"What the server answered to the request, without what it shows only once. It is missing if the answer had nothing"`
	UsedAt     time.Time       `json:"used_at" doc:"When the request did it"`
	ExpiresAt  time.Time       `json:"expires_at" doc:"When the server forgets the key. After that, a request with it is a new one"`
}

func (r routes) registerRequestKeys() {
	type response struct{ Body UsedRequestKey }
	register(r.api, huma.Operation{
		OperationID: "get-request-key",
		Method:      http.MethodGet,
		Path:        RequestKeysPath + "/{key}",
		Summary:     "Show what a request with a key did, to the access token that made it",
		Description: "If no request with the key changed anything, the key is not found. Then the request can be made, with the same key.",
	}, []failure{requestKeyNotFound, requestKeyReused}, func(ctx context.Context, request *struct {
		Key    RequestKey    `path:"key" doc:"Key of the request"`
		Intent RequestIntent `header:"Request-Intent" doc:"What stands for what the caller wants now. If it is not what the request had, the key is refused"`
	},
	) (*response, error) {
		var intent []byte
		if request.Intent != "" {
			intent = []byte(request.Intent)
		}
		used, err := r.control.RequestKey(ctx, identityFrom(ctx), string(request.Key), intent)
		if err != nil {
			return nil, err
		}
		if used.Document != nil { // only the answer about an operation misses a part
			first, err := firstAnswer[Operation](used)
			if err != nil {
				return nil, err
			}
			if used.Answer, err = json.Marshal(first); err != nil { //nolint:gosec // G117: the field has the name of a secret
				return nil, err
			}
		}
		return &response{Body: UsedRequestKey{
			RequestKey: request.Key, Action: used.Action, Target: used.Target, Operation: used.Operation, Answer: used.Answer,
			UsedAt: used.At, ExpiresAt: used.At.Add(access.RequestKeyLifetime),
		}}, nil
	})
}
