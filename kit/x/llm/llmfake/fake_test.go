package llmfake_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stopyellingatme/spinup/kit/x/devfakes"
	"github.com/stopyellingatme/spinup/kit/x/llm/llmfake"
)

const goodBody = `{"model":"dev-model","max_tokens":10,"system":[{"type":"text","text":"é"}],"messages":[{"role":"user","content":[{"type":"text","text":"abc"}]}]}`

func newFake() *llmfake.Fake {
	return llmfake.New(llmfake.Options{Key: "test-key", Models: []string{"dev-model"}})
}

func request(ctx context.Context, body string) *http.Request {
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.anthropic.com/v1/messages", strings.NewReader(body))
	if err != nil {
		panic(err)
	}
	r.Header.Set("X-Api-Key", "test-key")
	r.Header.Set("Anthropic-Version", "2026-10-21")
	r.Header.Set("Content-Type", "application/json")
	return r
}

// send exercises the handler with a recorder, or the transport directly.
func send(t *testing.T, f *llmfake.Fake, handler bool, r *http.Request) *http.Response {
	t.Helper()
	if handler {
		w := httptest.NewRecorder()
		f.Handler().ServeHTTP(w, r)
		return w.Result()
	}
	res, err := f.Transport().RoundTrip(r)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func readJSON(t *testing.T, res *http.Response) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestValidation(t *testing.T) {
	cases := []struct {
		name, body, key, version string
		status                   int
	}{
		{"valid", goodBody, "test-key", "2026-10-21", 200},
		{"no key", goodBody, "", "2026-10-21", 401},
		{"wrong key", goodBody, "other", "2026-10-21", 401},
		{"no version", goodBody, "test-key", "", 400},
		{"wrong version", goodBody, "test-key", "other", 400},
		{"no model", `{"max_tokens":10,"messages":[{"role":"user","content":"abc"}]}`, "test-key", "2026-10-21", 400},
		{"no tokens", `{"model":"dev-model","messages":[{"role":"user","content":"abc"}]}`, "test-key", "2026-10-21", 400},
		{"no messages", `{"model":"dev-model","max_tokens":10}`, "test-key", "2026-10-21", 400},
		{"bad JSON", `{`, "test-key", "2026-10-21", 400},
		{"unknown model", strings.Replace(goodBody, "dev-model", "test-unknown", 1), "test-key", "2026-10-21", 404},
		{"last assistant", strings.Replace(goodBody, `"role":"user"`, `"role":"assistant"`, 1), "test-key", "2026-10-21", 400},
		{"unknown role", strings.Replace(goodBody, `"role":"user"`, `"role":"other"`, 1), "test-key", "2026-10-21", 400},
		{"string content", `{"model":"dev-model","max_tokens":10,"system":"abc","messages":[{"role":"user","content":"é"}]}`, "test-key", "2026-10-21", 200},
	}
	for _, sampling := range []string{"temperature", "top_p", "top_k"} {
		cases = append(cases, struct {
			name, body, key, version string
			status                   int
		}{sampling, strings.TrimSuffix(goodBody, "}") + `,"` + sampling + `":0}`, "test-key", "2026-10-21", 400})
	}
	for _, handler := range []bool{false, true} {
		for _, tc := range cases {
			t.Run(fmt.Sprintf("%t/%s", handler, tc.name), func(t *testing.T) {
				f := newFake()
				r := request(context.Background(), tc.body)
				r.Header.Set("X-Api-Key", tc.key)
				r.Header.Set("Anthropic-Version", tc.version)
				r.Header.Set("Idempotency-Key", "ignored")
				res := send(t, f, handler, r)
				defer func() { _ = res.Body.Close() }()
				if res.StatusCode != tc.status {
					t.Fatalf("status = %d, want %d", res.StatusCode, tc.status)
				}
				out := readJSON(t, res)
				if res.Header.Get("Request-Id") == "" {
					t.Fatal("missing request ID")
				}
				if tc.status != 200 {
					want := map[int]string{400: "invalid_request_error", 401: "authentication_error", 404: "not_found_error"}[tc.status]
					if out["type"] != "error" || out["error"].(map[string]any)["type"] != want || out["request_id"] != res.Header.Get("Request-Id") {
						t.Fatalf("the error answer has a bad type, error type, or request ID")
					}
				}
			})
		}
	}
}

func TestDefaultAndQueue(t *testing.T) {
	for _, handler := range []bool{false, true} {
		f := newFake()
		f.Push(llmfake.Reply{Text: "first", Thinking: true, InputTokens: 9, OutputTokens: 7}, llmfake.Reply{Text: "second", Stop: "refusal"})
		for i, text := range []string{"first", "second", "This is an answer of the fake."} {
			res := send(t, f, handler, request(context.Background(), goodBody))
			out := readJSON(t, res)
			_ = res.Body.Close()
			if out["id"] == "" || out["type"] != "message" || out["role"] != "assistant" || out["model"] != "dev-model" {
				t.Fatalf("reply %d has a bad id, type, role, or model", i)
			}
			content := out["content"].([]any)
			if i == 0 {
				if content[0].(map[string]any)["type"] != "thinking" {
					t.Fatal("the first block is not a thinking block")
				}
				content = content[1:]
			}
			if content[0].(map[string]any)["text"] != text {
				t.Fatalf("reply %d has another text", i)
			}
			usage := out["usage"].(map[string]any)
			in, output := float64(2), float64((len(text)+3)/4)
			if i == 0 {
				in, output = 9, 7
			}
			if usage["input_tokens"] != in || usage["output_tokens"] != output {
				t.Fatalf("usage: %v", usage)
			}
			stop := "end_turn"
			if i == 1 {
				stop = "refusal"
			}
			if out["stop_reason"] != stop {
				t.Fatalf("reply %d has stop reason %v, want %s", i, out["stop_reason"], stop)
			}
			if _, ok := out["stop_sequence"]; !ok {
				t.Fatal("missing stop_sequence")
			}
		}
		reqs := f.Requests()
		if len(reqs) != 3 || string(reqs[0].Body) != goodBody || reqs[0].Header.Get("X-Api-Key") != "test-key" {
			t.Fatalf("the fake recorded %d requests, or the first request differs", len(reqs))
		}
		reqs[0].Header.Set("X-Api-Key", "mutated")
		reqs[0].Body[0] = '!'
		if string(f.Requests()[0].Body) != goodBody || f.Requests()[0].Header.Get("X-Api-Key") != "test-key" {
			t.Fatal("Requests exposed state")
		}
	}
}

func TestProgrammedErrors(t *testing.T) {
	for status, typ := range map[int]string{400: "invalid_request_error", 401: "authentication_error", 402: "billing_error", 403: "permission_error", 404: "not_found_error", 413: "request_too_large", 429: "rate_limit_error", 500: "api_error", 504: "timeout_error", 529: "overloaded_error"} {
		for _, handler := range []bool{false, true} {
			f := newFake()
			f.Push(llmfake.Reply{Status: status, RetryAfter: 31})
			res := send(t, f, handler, request(context.Background(), goodBody))
			defer func() { _ = res.Body.Close() }()
			out := readJSON(t, res)
			if res.StatusCode != status || out["error"].(map[string]any)["type"] != typ {
				t.Fatalf("status %d: got status %d and another error type", status, res.StatusCode)
			}
			if status == 429 && res.Header.Get("Retry-After") != "31" {
				t.Fatal(res.Header)
			}
		}
	}
	f := newFake()
	f.Push(llmfake.Reply{Status: 400, ErrorType: "test_error"})
	res := send(t, f, false, request(context.Background(), goodBody))
	defer func() { _ = res.Body.Close() }()
	if readJSON(t, res)["error"].(map[string]any)["type"] != "test_error" {
		t.Fatal("ignored error type")
	}
}

func TestCut(t *testing.T) {
	for _, handler := range []bool{false, true} {
		f := newFake()
		f.Push(llmfake.Reply{Cut: true})
		res := send(t, f, handler, request(context.Background(), goodBody))
		defer func() { _ = res.Body.Close() }()
		body, err := io.ReadAll(res.Body)
		if res.StatusCode != http.StatusOK || res.Header.Get("Request-Id") == "" || json.Valid(body) {
			t.Fatalf("bad cut: status %d, request ID %t, valid JSON %t", res.StatusCode, res.Header.Get("Request-Id") != "", json.Valid(body))
		}
		if !handler && !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatalf("read error = %v", err)
		}
		if handler && res.ContentLength <= int64(len(body)) {
			t.Fatal("handler did not declare the missing bytes")
		}
		if err := json.NewDecoder(bytes.NewReader(body)).Decode(new(any)); !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatalf("JSON error = %v", err)
		}
	}
}

type observedContext struct {
	context.Context
	entered chan struct{}
}

func (c observedContext) Done() <-chan struct{} {
	select {
	case c.entered <- struct{}{}:
	default:
	}
	return c.Context.Done()
}

func TestHold(t *testing.T) {
	for _, handler := range []bool{false, true} {
		for _, cancelFirst := range []bool{false, true} {
			f := newFake()
			hold := make(chan struct{})
			f.Push(llmfake.Reply{Hold: hold, Text: "released"})
			ctx, cancel := context.WithCancel(context.Background())
			entered := make(chan struct{}, 1)
			r := request(observedContext{ctx, entered}, goodBody)
			done := make(chan error, 1)
			w := httptest.NewRecorder()
			go func() {
				if handler {
					f.Handler().ServeHTTP(w, r)
					done <- r.Context().Err()
					return
				}
				res, err := f.Transport().RoundTrip(r)
				if res != nil {
					_ = res.Body.Close()
				}
				done <- err
			}()
			<-entered
			select {
			case err := <-done:
				t.Fatalf("did not hold: %v", err)
			default:
			}
			if cancelFirst {
				cancel()
			} else {
				close(hold)
			}
			err := <-done
			cancel()
			if cancelFirst && !errors.Is(err, context.Canceled) {
				t.Fatalf("cancel error = %v", err)
			}
			if !cancelFirst && err != nil {
				t.Fatal(err)
			}
			if handler && !cancelFirst && !strings.Contains(w.Body.String(), "released") {
				t.Fatal("the held answer does not hold the released text")
			}
			if handler && cancelFirst && w.Body.Len() != 0 {
				t.Fatal("cancelled handler wrote an answer")
			}
		}
	}
}

func TestOnlyRoute(t *testing.T) {
	for _, handler := range []bool{false, true} {
		for _, path := range []string{"/_fake/requests", "/_fake/replies", "/v1/messages/extra", "/v1/other", "/"} {
			f := newFake()
			r := request(context.Background(), goodBody)
			r.URL.Path = path
			res := send(t, f, handler, r)
			_ = res.Body.Close()
			if res.StatusCode != http.StatusNotFound {
				t.Fatalf("POST %s: status %d, want 404", path, res.StatusCode)
			}
		}
		for _, method := range []string{http.MethodGet, http.MethodPut, http.MethodDelete} {
			f := newFake()
			r := request(context.Background(), goodBody)
			r.Method = method
			res := send(t, f, handler, r)
			_ = res.Body.Close()
			if res.StatusCode != http.StatusMethodNotAllowed {
				t.Fatalf("%s /v1/messages: status %d, want 405", method, res.StatusCode)
			}
		}
	}
}

// TestOversizedBody proves that the fake refuses a body above 4 MiB and does not check a cut prefix.
func TestOversizedBody(t *testing.T) {
	limit := 4 << 20
	padded := goodBody + strings.Repeat(" ", limit-len(goodBody))
	for _, handler := range []bool{false, true} {
		for _, tc := range []struct {
			name   string
			body   string
			status int
		}{
			{"at the limit", padded, http.StatusOK},
			{"one byte more", padded + " ", http.StatusRequestEntityTooLarge},
			{"invalid text after the limit", padded + "not JSON", http.StatusRequestEntityTooLarge},
		} {
			t.Run(fmt.Sprintf("%t/%s", handler, tc.name), func(t *testing.T) {
				res := send(t, newFake(), handler, request(context.Background(), tc.body))
				defer func() { _ = res.Body.Close() }()
				if res.StatusCode != tc.status {
					t.Fatalf("status = %d, want %d", res.StatusCode, tc.status)
				}
				out := readJSON(t, res)
				if tc.status != http.StatusOK && (out["type"] != "error" || out["error"].(map[string]any)["type"] != "request_too_large") {
					t.Fatal("the answer does not have the error form of the vendor with request_too_large")
				}
			})
		}
	}
}

// TestUserCitations proves rule A17: a user text block with a nonempty citations array answers 400.
func TestUserCitations(t *testing.T) {
	body := func(role, citations string) string {
		msg := `{"role":"` + role + `","content":[{"type":"text","text":"abc","citations":` + citations + `}]}`
		if role == "assistant" {
			msg += `,{"role":"user","content":"next"}`
		}
		return `{"model":"dev-model","max_tokens":10,"messages":[{"role":"user","content":"first"},` + msg + `]}`
	}
	cite := `[{"type":"char_location","cited_text":"a","document_index":0,"start_char_index":0,"end_char_index":1}]`
	for _, handler := range []bool{false, true} {
		for _, tc := range []struct {
			name, role, citations string
			status                int
		}{
			{"user nonempty", "user", cite, http.StatusBadRequest},
			{"user empty", "user", `[]`, http.StatusOK},
			{"user null", "user", `null`, http.StatusOK},
			{"assistant nonempty", "assistant", cite, http.StatusOK},
		} {
			t.Run(fmt.Sprintf("%t/%s", handler, tc.name), func(t *testing.T) {
				res := send(t, newFake(), handler, request(context.Background(), body(tc.role, tc.citations)))
				defer func() { _ = res.Body.Close() }()
				if res.StatusCode != tc.status {
					t.Fatalf("status = %d, want %d", res.StatusCode, tc.status)
				}
				out := readJSON(t, res)
				if tc.status != http.StatusOK && out["error"].(map[string]any)["type"] != "invalid_request_error" {
					t.Fatal("the 400 has another error type")
				}
			})
		}
	}
}

func TestProvenance(t *testing.T) {
	if err := devfakes.CheckFacts(llmfake.Provenance, []string{"POST /v1/messages"}); err != nil {
		t.Fatal(err)
	}
	want := []string{"verified", "verified", "partly", "verified", "verified", "partly", "verified", "partly", "verified", "verified", "verified", "verified", "partly", "assumed", "assumed", "control", "verified"}
	if len(llmfake.Provenance) != 17 {
		t.Fatal(len(llmfake.Provenance))
	}
	for i, fact := range llmfake.Provenance {
		if fact.ID != fmt.Sprintf("A%d", i+1) || fact.Date != "2026-12-10" || fact.Status != want[i] {
			t.Fatalf("bad fact: %+v", fact)
		}
	}
}
