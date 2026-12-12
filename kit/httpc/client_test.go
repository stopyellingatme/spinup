package httpc_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/stopyellingatme/spinup/kit/httpc"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type trackedBody struct {
	io.Reader
	closed bool
}

func (b *trackedBody) Close() error { b.closed = true; return nil }

func newClient(t *testing.T, o httpc.Options) *httpc.Client {
	t.Helper()
	if o.Name == "" {
		o.Name = "example"
	}
	if o.BaseURL == "" {
		o.BaseURL = "https://example.com"
	}
	c, err := httpc.New(o)
	if err != nil {
		t.Fatal(err)
	}
	return c
}
func answer(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{"X-Answer": {"present"}}, Body: io.NopCloser(strings.NewReader(body))}
}
func TestDoOneRoundTrip(t *testing.T) {
	networkErr := errors.New("connection failed")
	for _, status := range []int{200, 404, 500, 429, 302, 0} {
		for _, prefix := range []string{"", "/v1/"} {
			t.Run(http.StatusText(status)+prefix, func(t *testing.T) {
				calls := 0
				c := newClient(t, httpc.Options{BaseURL: "https://example.com" + prefix, Header: http.Header{"X-Shared": {"client"}, "X-Client": {"present"}}, Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
					calls++
					if r.Method != http.MethodPost || r.URL.Path != strings.TrimRight(prefix, "/")+"/items" || r.URL.Query().Get("q") != "a b" {
						t.Errorf("request = %s %s", r.Method, r.URL)
					}
					if r.Header.Get("X-Shared") != "request" || r.Header.Get("X-Client") != "present" || r.Header.Get("Content-Type") != "application/json" {
						t.Error(r.Header)
					}
					if r.Header.Get("Idempotency-Key") != "" || r.Header.Get("X-Idempotency-Key") != "" {
						t.Error("unexpected idempotency header")
					}
					body, err := io.ReadAll(r.Body)
					_ = r.Body.Close()
					if err != nil || string(body) != `{}` {
						t.Errorf("body = %s, %v", body, err)
					}
					if status == 0 {
						return nil, networkErr
					}
					res := answer(status, "complete answer")
					if status == 302 {
						res.Header.Set("Location", "https://elsewhere.example/items")
					}
					return res, nil
				})})
				res, err := c.Do(context.Background(), httpc.Request{Method: http.MethodPost, Path: "/items", Query: url.Values{"q": {"a b"}}, Header: http.Header{"X-Shared": {"request"}}, Body: []byte(`{}`)})
				if calls != 1 {
					t.Fatalf("round trips = %d", calls)
				}
				if status == 0 {
					if !errors.Is(err, networkErr) {
						t.Fatal(err)
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				if res.Status != status || res.Header.Get("X-Answer") != "present" || string(res.Body) != "complete answer" {
					t.Fatal(res)
				}
			})
		}
	}
}
func TestBodyLimit(t *testing.T) {
	for _, size := range []int{8, 9} {
		body := &trackedBody{Reader: strings.NewReader(strings.Repeat("x", size))}
		c := newClient(t, httpc.Options{MaxResponseBytes: 8, Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusOK, Body: body}, nil
		})})
		res, err := c.Do(context.Background(), httpc.Request{Method: http.MethodGet, Path: "/"})
		if !body.closed {
			t.Fatal("body was not closed")
		}
		if size == 9 {
			if !errors.Is(err, httpc.ErrResponseTooLarge) {
				t.Fatal(err)
			}
		} else if err != nil || len(res.Body) != 8 {
			t.Fatalf("response = %v, %v", res, err)
		}
	}
}
func TestDeadline(t *testing.T) {
	for _, caller := range []bool{false, true} {
		ctx := context.Background()
		timeout := 10 * time.Millisecond
		if caller {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, timeout)
			defer cancel()
			timeout = time.Second
		}
		c := newClient(t, httpc.Options{Timeout: timeout, Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) { <-r.Context().Done(); return nil, r.Context().Err() })})
		_, err := c.Do(ctx, httpc.Request{Method: http.MethodGet, Path: "/"})
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal(err)
		}
	}
}

type waitingBody struct {
	ctx    context.Context
	closed bool
}

func (b *waitingBody) Read([]byte) (int, error) { <-b.ctx.Done(); return 0, b.ctx.Err() }
func (b *waitingBody) Close() error             { b.closed = true; return nil }
func TestDeadlineIncludesBody(t *testing.T) {
	var body *waitingBody
	c := newClient(t, httpc.Options{Timeout: 10 * time.Millisecond, Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		body = &waitingBody{ctx: r.Context()}
		return &http.Response{StatusCode: http.StatusOK, Body: body}, nil
	})})
	_, err := c.Do(context.Background(), httpc.Request{Method: http.MethodGet, Path: "/"})
	if !errors.Is(err, context.DeadlineExceeded) || !body.closed {
		t.Fatalf("error = %v, closed = %v", err, body.closed)
	}
}
func TestJSON(t *testing.T) {
	c := newClient(t, httpc.Options{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		body, err := io.ReadAll(r.Body)
		_ = r.Body.Close()
		if err != nil || string(body) != `{"value":1}` {
			t.Errorf("body = %s, %v", body, err)
		}
		return answer(201, `{"value":2,"unknown":true}`), nil
	})})
	var out struct {
		Value int `json:"value"`
	}
	if err := c.JSON(context.Background(), http.MethodPost, "/items", map[string]int{"value": 1}, &out); err != nil || out.Value != 2 {
		t.Fatalf("out = %v, error = %v", out, err)
	}
}
func TestJSONStatusError(t *testing.T) {
	c := newClient(t, httpc.Options{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.Body != nil && r.Body != http.NoBody {
			t.Error("nil input sent a body")
		}
		res := answer(422, strings.Repeat("private-body", 600))
		res.Header.Set("X-Private", "private-header")
		return res, nil
	})})
	err := c.JSON(context.Background(), http.MethodGet, "/items", nil, nil)
	var status *httpc.StatusError
	if !errors.As(err, &status) || status.Status != 422 || len(status.Body) != 4096 || status.Header.Get("X-Private") != "private-header" {
		t.Fatalf("error = %v", err)
	}
	for _, part := range []string{"example", http.MethodGet, "/items", "422", "\nTry:"} {
		if !strings.Contains(err.Error(), part) {
			t.Errorf("error lacks %q: %v", part, err)
		}
	}
	if strings.Contains(err.Error(), "private-") {
		t.Fatal("error exposed response data")
	}
}
func TestJSONFailures(t *testing.T) {
	c := newClient(t, httpc.Options{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) { return answer(200, "invalid"), nil })})
	if err := c.JSON(context.Background(), http.MethodPost, "/", make(chan int), nil); err == nil {
		t.Fatal("invalid input passed")
	}
	var out any
	if err := c.JSON(context.Background(), http.MethodGet, "/", nil, &out); err == nil {
		t.Fatal("invalid answer passed")
	}
	if err := c.JSON(context.Background(), http.MethodGet, "/", nil, nil); err != nil {
		t.Fatal(err)
	}
}
func TestNewValidation(t *testing.T) {
	for _, base := range []string{"", "https://example.com?x=1", "https://user@example.com", "http://example.com", "https://example.com#part", "https://example.com?", "relative", "https:///path"} {
		_, err := httpc.New(httpc.Options{Name: "example", BaseURL: base})
		if err == nil || !strings.Contains(err.Error(), "\nTry:") {
			t.Errorf("base %q: %v", base, err)
		}
	}
	for _, name := range []string{"", " "} {
		if _, err := httpc.New(httpc.Options{Name: name, BaseURL: "https://example.com"}); err == nil || !strings.Contains(err.Error(), "\nTry:") {
			t.Error(err)
		}
	}
	for _, base := range []string{"https://example.com/v1", "http://127.0.0.1:9000", "http://127.4.3.2:9000", "http://localhost:9000", "http://[::1]:9000"} {
		if _, err := httpc.New(httpc.Options{Name: "example", BaseURL: base}); err != nil {
			t.Error(err)
		}
	}
}
func TestAPIBase(t *testing.T) {
	for _, env := range []string{"", "dev", "test", "production"} {
		for _, value := range []string{"", "https://example.com/v1", "http://localhost:9000", "http://127.0.0.1:9000", "http://[::1]:9000", "http://example.com", "https://user@example.com", "https://example.com?q=1", "bad"} {
			got, err := httpc.APIBase(env, "EXAMPLE_API_BASE", value, "https://real.example")
			valid := value == "" || (env != "production" && (strings.HasPrefix(value, "https://example.com/v1") || strings.Contains(value, "localhost") || strings.Contains(value, "127.0.0.1") || strings.Contains(value, "[::1]")))
			if valid {
				want := value
				if want == "" {
					want = "https://real.example"
				}
				if err != nil || got != want {
					t.Errorf("%q %q: %q, %v", env, value, got, err)
				}
			} else if err == nil || !strings.Contains(err.Error(), "EXAMPLE_API_BASE") || !strings.Contains(err.Error(), "\nTry:") {
				t.Errorf("%q %q: %v", env, value, err)
			}
		}
	}
}
func TestClientSpan(t *testing.T) {
	exporter := tracetest.NewInMemoryExporter()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	previous := otel.GetTracerProvider()
	otel.SetTracerProvider(provider)
	t.Cleanup(func() { otel.SetTracerProvider(previous); _ = provider.Shutdown(context.Background()) })
	c := newClient(t, httpc.Options{Header: http.Header{"Authorization": {"private-credential"}}, Transport: roundTripFunc(func(*http.Request) (*http.Response, error) { return answer(200, "private-body"), nil })})
	if _, err := c.Do(context.Background(), httpc.Request{Method: http.MethodGet, Path: "/items/123"}); err != nil {
		t.Fatal(err)
	}
	spans := exporter.GetSpans()
	if len(spans) != 1 || spans[0].Name != "GET example" || spans[0].SpanKind != trace.SpanKindClient {
		t.Fatal(spans)
	}
	found := false
	for _, a := range spans[0].Attributes {
		if string(a.Key) == "httpc.service.name" && a.Value.AsString() == "example" {
			found = true
		}
		if strings.Contains(a.Value.String(), "private-") {
			t.Fatal(a)
		}
	}
	if !found {
		t.Error("service name attribute is missing")
	}
}

func TestClientHeaderOwnership(t *testing.T) {
	header := http.Header{"authorization": {"original"}, "content-type": {"text/plain"}}
	calls := 0
	c := newClient(t, httpc.Options{Header: header, Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		want := "original"
		if calls == 1 {
			want = "request"
		}
		if r.Header.Get("Authorization") != want || r.Header.Get("Content-Type") != "text/plain" {
			t.Error(r.Header)
		}
		r.Header.Set("Authorization", "changed by transport")
		return answer(http.StatusOK, "ok"), nil
	})})
	for _, values := range header {
		values[0] = "changed after New"
	}
	for _, h := range []http.Header{{"authorization": {"request"}}, nil} {
		if _, err := c.Do(context.Background(), httpc.Request{Method: http.MethodPost, Path: "/", Header: h, Body: []byte("data")}); err != nil {
			t.Fatal(err)
		}
	}
}
func TestDefaults(t *testing.T) {
	for _, size := range []int{4 << 20, (4 << 20) + 1} {
		body := &trackedBody{Reader: strings.NewReader(strings.Repeat("x", size))}
		c := newClient(t, httpc.Options{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			deadline, ok := r.Context().Deadline()
			remaining := time.Until(deadline)
			if !ok || remaining < 29*time.Second || remaining > 30*time.Second {
				t.Errorf("default timeout = %s", remaining)
			}
			return &http.Response{StatusCode: http.StatusOK, Body: body}, nil
		})})
		res, err := c.Do(context.Background(), httpc.Request{Method: http.MethodGet, Path: "/"})
		if size == 4<<20 {
			if err != nil || len(res.Body) != size {
				t.Fatal(err)
			}
		} else if !errors.Is(err, httpc.ErrResponseTooLarge) {
			t.Fatal(err)
		}
		if !body.closed {
			t.Fatal("body was not closed")
		}
	}
}
