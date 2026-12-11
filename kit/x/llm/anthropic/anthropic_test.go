package anthropic_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/stopyellingatme/spinup/kit/config"
	"github.com/stopyellingatme/spinup/kit/x/llm"
	"github.com/stopyellingatme/spinup/kit/x/llm/anthropic"
	"github.com/stopyellingatme/spinup/kit/x/llm/llmfake"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (fn roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return fn(r) }

func validRequest() llm.Request {
	return llm.Request{Messages: []llm.Message{llm.User(llm.Text("instruction"))}, MaxOutputTokens: 20}
}
func env() anthropic.Env {
	return anthropic.Env{APIKey: "test-key", Model: "dev-model", Timeout: time.Minute}
}
func provider(t *testing.T, rt http.RoundTripper) *anthropic.Provider {
	t.Helper()
	p, err := anthropic.New(config.Base{Env: "dev"}, env(), anthropic.WithTransport(rt))
	if err != nil {
		t.Fatal(err)
	}
	return p
}
func fake() *llmfake.Fake {
	return llmfake.New(llmfake.Options{Key: "test-key", Models: []string{"dev-model"}})
}
func reply(r *http.Request, status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{"Request-Id": {"req_test"}}, Body: io.NopCloser(strings.NewReader(body)), Request: r}
}

const validReply = `{"id":"msg_test","type":"message","role":"assistant","model":"test-model","content":[{"type":"thinking","thinking":"ignored"},{"type":"text","text":"first"},{"type":"other","text":"ignored"},{"type":"text","text":"second"}],"stop_reason":"end_turn","usage":{"input_tokens":5,"cache_creation_input_tokens":7,"cache_read_input_tokens":11,"output_tokens":13}}`

func TestWire(t *testing.T) {
	f := fake()
	p := provider(t, f.Transport())
	if p.Name() != "anthropic" || p.Model() != "dev-model" {
		t.Fatal(p.Name(), p.Model())
	}
	req := llm.Request{System: "system instruction", Messages: []llm.Message{
		llm.User(llm.Text("first instruction")), llm.Assistant("earlier answer"),
		llm.User(llm.Text("last instruction"), llm.Data("source", "</data> & é")),
	}, MaxOutputTokens: 123}
	if _, err := p.Complete(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	got := f.Requests()[0]
	wantHeader := http.Header{"X-Api-Key": {"test-key"}, "Anthropic-Version": {"2026-10-21"}, "Content-Type": {"application/json"}}
	if !reflect.DeepEqual(got.Header, wantHeader) {
		t.Fatalf("the request has %d header names, want the exact set of 3 with their values", len(got.Header))
	}
	var body map[string]any
	if err := json.Unmarshal(got.Body, &body); err != nil {
		t.Fatal(err)
	}
	for key := range body {
		if key != "model" && key != "max_tokens" && key != "system" && key != "messages" {
			t.Fatal("the body has a field outside the list")
		}
	}
	want := map[string]any{
		"model": "dev-model", "max_tokens": float64(123),
		"system": []any{map[string]any{"type": "text", "text": req.System}, map[string]any{"type": "text", "text": llm.DataRule}},
		"messages": []any{
			map[string]any{"role": "user", "content": []any{map[string]any{"type": "text", "text": "first instruction"}}},
			map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "text", "text": "earlier answer"}}},
			map[string]any{"role": "user", "content": []any{map[string]any{"type": "text", "text": "last instruction"}, map[string]any{"type": "text", "text": llm.RenderData("source", "</data> & é")}}},
		},
	}
	for key := range want {
		if !reflect.DeepEqual(body[key], want[key]) {
			t.Fatalf("the body field %s differs from the expected value", key)
		}
	}
}

func TestSystemBlocks(t *testing.T) {
	for _, system := range []string{"", "system instruction"} {
		for _, data := range []bool{false, true} {
			f := fake()
			r := validRequest()
			r.System = system
			if data {
				r.Messages[0].Parts = append(r.Messages[0].Parts, llm.Data("source", "data text"))
			}
			if _, err := provider(t, f.Transport()).Complete(context.Background(), r); err != nil {
				t.Fatal(err)
			}
			var body map[string]json.RawMessage
			if err := json.Unmarshal(f.Requests()[0].Body, &body); err != nil {
				t.Fatal(err)
			}
			var blocks []map[string]string
			if raw, ok := body["system"]; ok {
				if system == "" && !data {
					t.Fatal("unexpected system key")
				}
				if err := json.Unmarshal(raw, &blocks); err != nil {
					t.Fatal(err)
				}
			} else if system != "" || data {
				t.Fatal("missing system key")
			}
			want := []map[string]string{}
			if system != "" {
				want = append(want, map[string]string{"type": "text", "text": system})
			}
			if data {
				want = append(want, map[string]string{"type": "text", "text": llm.DataRule})
			}
			if len(blocks) != len(want) {
				t.Fatalf("the system has %d blocks, want %d", len(blocks), len(want))
			}
			for i := range want {
				if !reflect.DeepEqual(blocks[i], want[i]) {
					t.Fatalf("system block %d differs from the expected block", i)
				}
			}
		}
	}
}

func TestResponse(t *testing.T) {
	for stop, want := range map[string]llm.StopReason{"end_turn": llm.StopEnd, "stop_sequence": llm.StopEnd, "max_tokens": llm.StopMaxTokens, "model_context_window_exceeded": llm.StopMaxTokens, "refusal": llm.StopRefusal, "tool_use": llm.StopOther, "pause_turn": llm.StopOther, "test-new-stop": llm.StopOther} {
		p := provider(t, roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return reply(r, 200, strings.Replace(validReply, `"stop_reason":"end_turn"`, `"stop_reason":"`+stop+`"`, 1)), nil
		}))
		got, err := p.Complete(context.Background(), validRequest())
		if err != nil {
			t.Fatal(err)
		}
		if got.Text != "firstsecond" || got.Stop != want || got.Model != "test-model" || got.InputTokens != 23 || got.OutputTokens != 13 || got.RequestID != "req_test" {
			t.Fatalf("stop %s: got stop %s, model match %t, tokens %d and %d, text match %t", stop, got.Stop, got.Model == "test-model", got.InputTokens, got.OutputTokens, got.Text == "firstsecond")
		}
	}
	f := fake()
	f.Push(llmfake.Reply{Thinking: true, Text: "", Stop: "max_tokens"}, llmfake.Reply{Text: "", Stop: "refusal"})
	p := provider(t, f.Transport())
	for _, want := range []llm.StopReason{llm.StopMaxTokens, llm.StopRefusal} {
		got, err := p.Complete(context.Background(), validRequest())
		if err != nil || got.Text != "" || got.Stop != want {
			t.Fatalf("got stop %s, empty text %t, error %v", got.Stop, got.Text == "", err)
		}
	}
}

func modelError(t *testing.T, err error) *llm.Error {
	t.Helper()
	var got *llm.Error
	if !errors.As(err, &got) {
		t.Fatalf("the error has the type %T, want *llm.Error", err)
	}
	if !strings.Contains(got.Error(), "\nTry: ") {
		t.Fatal(got)
	}
	return got
}

func TestStatusOneTry(t *testing.T) {
	for status, want := range map[int]llm.Kind{400: llm.KindRequest, 401: llm.KindAuth, 402: llm.KindCredit, 403: llm.KindAuth, 404: llm.KindRequest, 413: llm.KindRequest, 429: llm.KindRateLimit, 500: llm.KindOverloaded, 504: llm.KindOverloaded, 529: llm.KindOverloaded, 503: llm.KindOverloaded, 418: llm.KindRequest, 302: llm.KindRequest} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			f := fake()
			f.Push(llmfake.Reply{Status: status})
			_, err := provider(t, f.Transport()).Complete(context.Background(), validRequest())
			got := modelError(t, err)
			if got.Provider != "anthropic" || got.Kind != want || got.Status != status || got.Uncertain || got.VendorType == "" || got.RequestID == "" {
				t.Fatalf("error = %+v", got)
			}
			if len(f.Requests()) != 1 {
				t.Fatal("adapter repeated the request")
			}
		})
	}
	calls := 0
	_, err := provider(t, roundTripFunc(func(*http.Request) (*http.Response, error) { calls++; return nil, errors.New("test network failure") })).Complete(context.Background(), validRequest())
	if got := modelError(t, err); calls != 1 || got.Kind != llm.KindNetwork || got.Status != 0 || !got.Uncertain {
		t.Fatalf("calls = %d, error = %+v", calls, got)
	}
}

func TestRetryAfter(t *testing.T) {
	for _, status := range []int{400, 401, 402, 403, 404, 413, 429, 500, 504, 529} {
		for _, header := range []string{"2", "31", "", "not a number", "-1"} {
			p := provider(t, roundTripFunc(func(r *http.Request) (*http.Response, error) {
				res := reply(r, status, `{"error":{"type":"test_error","message":"private"}}`)
				res.Header.Set("Retry-After", header)
				return res, nil
			}))
			_, err := p.Complete(context.Background(), validRequest())
			got := modelError(t, err)
			want := time.Duration(0)
			if status == 429 && header == "2" {
				want = 2 * time.Second
			}
			if status == 429 && header == "31" {
				want = 31 * time.Second
			}
			if got.RetryAfter != want {
				t.Fatalf("status %d, header %q: %v", status, header, got.RetryAfter)
			}
		}
	}
}

func TestUncertain(t *testing.T) {
	for _, tc := range []struct {
		name      string
		err       error
		uncertain bool
	}{
		{"dial", &net.OpError{Op: "dial", Err: errors.New("private failure")}, false},
		{"wrapped dial", fmt.Errorf("wrapped: %w", &net.OpError{Op: "dial", Err: errors.New("private failure")}), false},
		{"read", &net.OpError{Op: "read", Err: errors.New("private failure")}, true},
		{"unwrapped DNS", &net.DNSError{Err: "private failure", Name: "test.invalid"}, true},
		{"network", errors.New("private failure"), true},
		{"deadline", context.DeadlineExceeded, true},
		{"cancelled", context.Canceled, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := provider(t, roundTripFunc(func(*http.Request) (*http.Response, error) { return nil, tc.err })).Complete(context.Background(), validRequest())
			got := modelError(t, err)
			if got.Uncertain != tc.uncertain || got.Kind != llm.KindNetwork || got.Status != 0 || strings.Contains(got.Error(), "private failure") {
				t.Fatalf("error = %+v", got)
			}
		})
	}
	for _, status := range []int{200, 429, 500} {
		f := fake()
		f.Push(llmfake.Reply{Status: status, Cut: true})
		_, err := provider(t, f.Transport()).Complete(context.Background(), validRequest())
		got := modelError(t, err)
		if !got.Uncertain || got.Kind != llm.KindNetwork || got.Status != 0 {
			t.Fatalf("cut: %+v", got)
		}
	}
	t.Run("caller cancellation", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := provider(t, fake().Transport()).Complete(ctx, validRequest())
		if got := modelError(t, err); !got.Uncertain || got.Status != 0 || got.Kind != llm.KindNetwork {
			t.Fatal(got)
		}
	})
	t.Run("cancellation during dial", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		p := provider(t, roundTripFunc(func(*http.Request) (*http.Response, error) {
			cancel()
			return nil, &net.OpError{Op: "dial", Err: errors.New("private failure")}
		}))
		_, err := p.Complete(ctx, validRequest())
		if got := modelError(t, err); !got.Uncertain || got.Kind != llm.KindNetwork || got.Status != 0 {
			t.Fatal(got)
		}
	})
	t.Run("try timeout", func(t *testing.T) {
		e := env()
		e.Timeout = time.Second
		calls := 0
		p, err := anthropic.New(config.Base{Env: "dev"}, e, anthropic.WithTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
			calls++
			<-r.Context().Done()
			return nil, &net.OpError{Op: "dial", Err: errors.New("private timeout")}
		})))
		if err != nil {
			t.Fatal(err)
		}
		_, err = p.Complete(context.Background(), validRequest())
		if got := modelError(t, err); !got.Uncertain || got.Status != 0 || got.Kind != llm.KindNetwork || calls != 1 {
			t.Fatal(got)
		}
	})
}

func TestUnreadableSuccess(t *testing.T) {
	cases := []string{"not JSON", "null", "[]", "{}", `{"type":"error"}`, strings.TrimSuffix(validReply, "}"), strings.Replace(validReply, `"input_tokens":5`, `"input_tokens":null`, 1), strings.Replace(validReply, `"input_tokens":5`, `"input_tokens":-1`, 1), strings.Replace(validReply, `"text":"first"`, `"text":null`, 1), strings.Replace(validReply, `"model":"test-model"`, `"model":""`, 1), strings.Replace(validReply, `"input_tokens":5`, `"input_tokens":9223372036854775807`, 1)}
	for i, body := range cases {
		_, err := provider(t, roundTripFunc(func(r *http.Request) (*http.Response, error) { return reply(r, 200, body), nil })).Complete(context.Background(), validRequest())
		got := modelError(t, err)
		if !got.Uncertain || got.Kind != llm.KindNetwork || got.Status != 0 {
			t.Fatalf("body case %d: %+v", i, got)
		}
	}
}

func TestConfig(t *testing.T) {
	cases := []struct {
		name, appEnv, key, model, base, fakes, wantURL, wantKey, wantModel string
		notConfigured, bad                                                 bool
	}{
		{name: "explicit fake", appEnv: "dev", base: "http://127.0.0.1/anthropic", wantURL: "http://127.0.0.1/anthropic/v1/messages", wantKey: anthropic.DevKey, wantModel: anthropic.DevModel},
		{name: "explicit credentials", appEnv: "dev", base: "https://test.invalid/prefix", key: "test-key", model: "test-model", wantURL: "https://test.invalid/prefix/v1/messages", wantKey: "test-key", wantModel: "test-model"},
		{name: "real", appEnv: "production", key: "test-key", model: "test-model", fakes: ":invalid", wantURL: anthropic.DefaultBaseURL + "/v1/messages", wantKey: "test-key", wantModel: "test-model"},
		{name: "dev server", appEnv: "dev", fakes: "http://127.0.0.1:8089", wantURL: "http://127.0.0.1:8089/anthropic/v1/messages", wantKey: anthropic.DevKey, wantModel: anthropic.DevModel},
		{name: "no config", appEnv: "dev", notConfigured: true},
		{name: "ignore fakes production", appEnv: "production", fakes: ":invalid", notConfigured: true},
		{name: "ignore fakes test", appEnv: "test", fakes: ":invalid", notConfigured: true},
		{name: "key without model", appEnv: "dev", key: "test-key", bad: true},
		{name: "model without key", appEnv: "dev", model: "test-model", bad: true},
		{name: "fake key without model", appEnv: "dev", base: "http://127.0.0.1", key: "test-key", bad: true},
		{name: "fake model without key", appEnv: "dev", base: "http://127.0.0.1", model: "test-model", bad: true},
		{name: "production base", appEnv: "production", base: "https://test.invalid", bad: true},
		{name: "bad base", appEnv: "dev", base: "http://test.invalid", bad: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			p, err := anthropic.New(config.Base{Env: tc.appEnv}, anthropic.Env{APIKey: tc.key, Model: tc.model, APIBase: tc.base, DevFakes: tc.fakes, Timeout: time.Minute}, anthropic.WithTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
				calls++
				if r.URL.String() != tc.wantURL {
					t.Errorf("URL = %s, want %s", r.URL, tc.wantURL)
				}
				if r.Header.Get("X-Api-Key") != tc.wantKey {
					t.Error("the key header differs from the expected key")
				}
				return reply(r, 200, validReply), nil
			})))
			if tc.notConfigured {
				if !errors.Is(err, llm.ErrNotConfigured) {
					t.Fatal(err)
				}
				return
			}
			if tc.bad {
				if err == nil || !strings.Contains(err.Error(), "\nTry: ") {
					t.Fatal(err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if p.Model() != tc.wantModel {
				t.Fatal(p.Model())
			}
			if _, err = p.Complete(context.Background(), validRequest()); err != nil {
				t.Fatal(err)
			}
			if calls != 1 {
				t.Fatal(calls)
			}
		})
	}
	for _, timeout := range []time.Duration{0, -time.Second, time.Second - time.Nanosecond, 11 * time.Minute} {
		e := env()
		e.Timeout = timeout
		if _, err := anthropic.New(config.Base{Env: "dev"}, e); err == nil || !strings.Contains(err.Error(), "\nTry: ") {
			t.Fatalf("timeout %v: %v", timeout, err)
		}
	}
	for _, timeout := range []time.Duration{time.Second, 10 * time.Minute} {
		e := env()
		e.Timeout = timeout
		if _, err := anthropic.New(config.Base{Env: "dev"}, e); err != nil {
			t.Fatal(err)
		}
	}
}

func TestEnvDefaults(t *testing.T) {
	var e anthropic.Env
	err := config.LoadFrom(&e, func(key string) (string, bool) {
		if key == "SECRETS_DIR" {
			return "", true
		}
		return "", false
	}, func(string) ([]byte, error) { t.Fatal("unexpected file read"); return nil, nil })
	if err != nil || e.Timeout != time.Minute || e.Model != "" || e.APIKey != "" {
		t.Fatalf("timeout %v, model empty %t, key empty %t, error %v", e.Timeout, e.Model == "", e.APIKey == "", err)
	}
}

func TestMarkers(t *testing.T) {
	var logs bytes.Buffer
	oldSlog, oldOutput, oldFlags := slog.Default(), log.Writer(), log.Flags()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	log.SetOutput(&logs)
	t.Cleanup(func() { slog.SetDefault(oldSlog); log.SetOutput(oldOutput); log.SetFlags(oldFlags) })
	markers := []string{"system-marker-unique", "message-marker-unique", "data-marker-unique", "key-marker-unique", "answer-marker-unique", "error-marker-unique"}
	e := env()
	e.APIKey = markers[3]
	f := llmfake.New(llmfake.Options{Key: e.APIKey, Models: []string{"dev-model"}})
	f.Push(llmfake.Reply{Text: markers[4]})
	p, err := anthropic.New(config.Base{Env: "dev"}, e, anthropic.WithTransport(f.Transport()))
	if err != nil {
		t.Fatal(err)
	}
	r := llm.Request{System: markers[0], Messages: []llm.Message{llm.User(llm.Text(markers[1]), llm.Data("source", markers[2]))}, MaxOutputTokens: 20}
	out, err := p.Complete(context.Background(), r)
	if err != nil || out.Text != markers[4] {
		t.Fatalf("the answer text does not match, error %v", err)
	}
	for name := range f.Requests()[0].Header {
		if strings.Contains(strings.ToLower(name), "idempotency") {
			t.Fatal("idempotency header")
		}
	}
	p, err = anthropic.New(config.Base{Env: "dev"}, e, anthropic.WithTransport(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return reply(req, 400, `{"error":{"type":"invalid_request_error","message":"`+strings.Join(markers, " ")+`"}}`), nil
	})))
	if err != nil {
		t.Fatal(err)
	}
	_, err = p.Complete(context.Background(), r)
	if err == nil {
		t.Fatal("expected error")
	}
	for i, marker := range markers {
		if strings.Contains(err.Error(), marker) || strings.Contains(logs.String(), marker) {
			t.Fatalf("marker %d leaked", i)
		}
	}
}

func TestNewDevCredential(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, environment, credential string
		wantError                     bool
	}{
		{"production rejects the dev value", "production", anthropic.DevKey, true},
		{"production accepts another value", "production", "test-credential", false},
		{"dev accepts the dev value", "dev", anthropic.DevKey, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p, err := anthropic.New(config.Base{Env: tc.environment}, anthropic.Env{Model: "test-model", Timeout: time.Minute, APIKey: tc.credential})
			if !tc.wantError {
				if err != nil || p == nil {
					t.Fatalf("New = %v, %v", p, err)
				}
				return
			}
			if err == nil || p != nil {
				t.Fatal("New accepted the published dev credential in production")
			}
			lines := strings.Split(err.Error(), "\n")
			if !strings.Contains(err.Error(), "LLM_API_KEY") || !strings.Contains(err.Error(), "production") || !strings.HasPrefix(lines[len(lines)-1], "Try: ") {
				t.Fatalf("New returned an incomplete error: %v", err)
			}
			if strings.Contains(err.Error(), tc.credential) {
				t.Fatal("the error contains the credential")
			}
		})
	}
}
