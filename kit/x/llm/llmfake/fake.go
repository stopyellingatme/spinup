// Package llmfake supplies an in-memory Messages API for tests and dev.
// It exposes no route that reads a prompt or programs an answer.
package llmfake

import (
	"bytes"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"sync"
)

// Options configure the fake.
type Options struct {
	// Key is the key that the fake accepts. Required.
	Key string
	// Models lists the model names that the fake knows. Required.
	Models []string
}

// Reply is one programmed answer.
type Reply struct {
	// Status is the HTTP status. Zero means 200.
	Status int
	// Text and Stop form a 200 answer. An empty Stop means end_turn.
	Text, Stop string
	// Thinking adds a thinking block before the text block.
	Thinking bool
	// Zero token numbers use the estimate of provenance entry A14.
	InputTokens, OutputTokens int64
	// ErrorType replaces the default error type for the status.
	ErrorType string
	// RetryAfter is the retry-after header of a 429, in seconds.
	RetryAfter int
	// Cut ends the body before the JSON is complete.
	Cut bool
	// Hold waits until the channel closes or the request context ends.
	Hold <-chan struct{}
}

// Request is one request that the fake received.
type Request struct {
	Header http.Header
	Body   json.RawMessage
}

// maxBody is the largest request body that the fake reads. A larger body answers 413.
const maxBody = 4 << 20

// Fake serves one route. Its methods are safe for concurrent use.
type Fake struct {
	mu       sync.Mutex
	o        Options
	queue    []Reply
	requests []Request
}

// New returns a fake with an empty queue and a fixed default answer.
func New(o Options) *Fake {
	o.Models = slices.Clone(o.Models)
	return &Fake{o: o}
}

// Push adds replies to the queue. A valid request takes the oldest reply.
func (f *Fake) Push(replies ...Reply) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.queue = append(f.queue, replies...)
}

// Requests returns copies of each request that the fake received.
func (f *Fake) Requests() []Request {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]Request, len(f.requests))
	for i, r := range f.requests {
		out[i] = Request{Header: r.Header.Clone(), Body: slices.Clone(r.Body)}
	}
	return out
}

type transport struct{ f *Fake }

// Transport returns a transport that uses no socket.
func (f *Fake) Transport() http.RoundTripper { return transport{f} }

func (t transport) RoundTrip(r *http.Request) (*http.Response, error) { return t.f.respond(r) }

// Handler returns the one API route, POST /v1/messages.
// A cancelled request returns without an answer.
// A cut answer declares its full length but writes only an incomplete JSON body.
func (f *Fake) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		res, err := f.respond(r)
		if err != nil {
			return
		}
		defer func() { _ = res.Body.Close() }()
		for name, values := range res.Header {
			w.Header()[name] = slices.Clone(values)
		}
		w.WriteHeader(res.StatusCode)
		_, _ = io.Copy(w, res.Body)
	})
}

func (f *Fake) respond(r *http.Request) (*http.Response, error) {
	var body []byte
	var readErr error
	if r.Body != nil {
		// Read one byte more than the limit, so a larger body is refused and not checked as a cut prefix.
		body, readErr = io.ReadAll(io.LimitReader(r.Body, maxBody+1))
		_ = r.Body.Close()
	}
	f.mu.Lock()
	f.requests = append(f.requests, Request{Header: r.Header.Clone(), Body: slices.Clone(body)})
	id := fmt.Sprintf("req_fake_%d", len(f.requests))
	f.mu.Unlock()
	if err := r.Context().Err(); err != nil {
		return nil, err
	}
	fail := func(status int) (*http.Response, error) { return errorResponse(r, status, "", id, 0), nil }
	if r.URL.Path != "/v1/messages" {
		return fail(http.StatusNotFound)
	}
	if r.Method != http.MethodPost {
		return fail(http.StatusMethodNotAllowed)
	}
	if len(body) > maxBody {
		return fail(http.StatusRequestEntityTooLarge)
	}
	if f.o.Key == "" || subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Api-Key")), []byte(f.o.Key)) != 1 {
		return fail(http.StatusUnauthorized)
	}
	if readErr != nil || r.Header.Get("Anthropic-Version") != "2026-10-21" {
		return fail(http.StatusBadRequest)
	}
	in, textBytes, ok := decodeRequest(body)
	if !ok {
		return fail(http.StatusBadRequest)
	}
	if !slices.Contains(f.o.Models, in.Model) {
		return fail(http.StatusNotFound)
	}
	f.mu.Lock()
	reply := Reply{Text: "This is an answer of the fake."}
	if len(f.queue) > 0 {
		reply = f.queue[0]
		f.queue = f.queue[1:]
	}
	f.mu.Unlock()
	if reply.Hold != nil {
		select {
		case <-r.Context().Done():
			return nil, r.Context().Err()
		case <-reply.Hold:
		}
		if err := r.Context().Err(); err != nil {
			return nil, err
		}
	}
	status := reply.Status
	if status == 0 {
		status = http.StatusOK
	}
	if status < 200 || status >= 300 {
		res := errorResponse(r, status, reply.ErrorType, id, reply.RetryAfter)
		return cutResponse(res, reply.Cut), nil
	}
	stop := reply.Stop
	if stop == "" {
		stop = "end_turn"
	}
	input, output := reply.InputTokens, reply.OutputTokens
	if input == 0 {
		input = int64((textBytes + 3) / 4)
	}
	if output == 0 {
		output = int64((len(reply.Text) + 3) / 4)
	}
	content := make([]any, 0, 2)
	if reply.Thinking {
		content = append(content, map[string]string{"type": "thinking", "thinking": "A thought of the fake.", "signature": "fake-signature"})
	}
	content = append(content, map[string]string{"type": "text", "text": reply.Text})
	res := jsonResponse(r, status, id, map[string]any{
		"id": "msg_" + id, "type": "message", "role": "assistant", "content": content,
		"model": in.Model, "stop_reason": stop, "stop_sequence": nil,
		"usage": map[string]int64{"input_tokens": input, "output_tokens": output},
	})
	return cutResponse(res, reply.Cut), nil
}

type wireRequest struct {
	Model     string          `json:"model"`
	MaxTokens *int            `json:"max_tokens"`
	System    json.RawMessage `json:"system"`
	Messages  []struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	} `json:"messages"`
}

func decodeRequest(body []byte) (wireRequest, int, bool) {
	var in wireRequest
	var fields map[string]json.RawMessage
	if json.Unmarshal(body, &in) != nil || json.Unmarshal(body, &fields) != nil || in.Model == "" || in.MaxTokens == nil || *in.MaxTokens < 0 || len(in.Messages) == 0 {
		return in, 0, false
	}
	for _, name := range []string{"temperature", "top_p", "top_k"} {
		if _, ok := fields[name]; ok {
			return in, 0, false
		}
	}
	count := 0
	if len(in.System) > 0 {
		n, ok := contentBytes(in.System, "system")
		if !ok {
			return in, 0, false
		}
		count += n
	}
	for _, message := range in.Messages {
		if message.Role != "user" && message.Role != "assistant" {
			return in, 0, false
		}
		n, ok := contentBytes(message.Content, message.Role)
		if !ok {
			return in, 0, false
		}
		count += n
	}
	return in, count, in.Messages[len(in.Messages)-1].Role == "user"
}

// contentBytes counts the text bytes of a content value. It refuses a user text block
// with a nonempty citations array (entry A17).
func contentBytes(raw json.RawMessage, role string) (int, bool) {
	var text string
	if json.Unmarshal(raw, &text) == nil && !bytes.Equal(raw, []byte("null")) {
		return len(text), true
	}
	var blocks []struct {
		Type      string          `json:"type"`
		Text      *string         `json:"text"`
		Citations json.RawMessage `json:"citations"`
	}
	if json.Unmarshal(raw, &blocks) != nil || blocks == nil {
		return 0, false
	}
	total := 0
	for _, block := range blocks {
		if block.Type != "text" || block.Text == nil {
			return 0, false
		}
		if role == "user" && len(block.Citations) > 0 && !bytes.Equal(block.Citations, []byte("null")) {
			var citations []json.RawMessage
			if json.Unmarshal(block.Citations, &citations) != nil || len(citations) > 0 {
				return 0, false
			}
		}
		total += len(*block.Text)
	}
	return total, true
}

func errorResponse(r *http.Request, status int, typ, id string, retryAfter int) *http.Response {
	if typ == "" {
		typ = map[int]string{400: "invalid_request_error", 401: "authentication_error", 402: "billing_error", 403: "permission_error", 404: "not_found_error", 413: "request_too_large", 429: "rate_limit_error", 500: "api_error", 504: "timeout_error", 529: "overloaded_error"}[status]
		if typ == "" {
			typ = "api_error"
		}
	}
	res := jsonResponse(r, status, id, map[string]any{"type": "error", "error": map[string]string{"type": typ, "message": "The fake refused the request.\nTry: check the request and the programmed reply"}, "request_id": id})
	if status == http.StatusTooManyRequests && retryAfter > 0 {
		res.Header.Set("Retry-After", strconv.Itoa(retryAfter))
	}
	return res
}

func jsonResponse(r *http.Request, status int, id string, value any) *http.Response {
	body, _ := json.Marshal(value)
	header := http.Header{"Content-Type": {"application/json"}, "Request-Id": {id}, "Content-Length": {strconv.Itoa(len(body))}}
	return &http.Response{StatusCode: status, Status: strconv.Itoa(status) + " " + http.StatusText(status), Header: header, Body: io.NopCloser(bytes.NewReader(body)), ContentLength: int64(len(body)), Request: r}
}

func cutResponse(res *http.Response, cut bool) *http.Response {
	if cut {
		body, _ := io.ReadAll(res.Body)
		_ = res.Body.Close()
		res.Body = io.NopCloser(io.MultiReader(bytes.NewReader(body[:len(body)/2]), cutReader{}))
	}
	return res
}

type cutReader struct{}

func (cutReader) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }
