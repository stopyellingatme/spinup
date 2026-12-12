package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	lognoop "go.opentelemetry.io/otel/log/noop"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/stopyellingatme/spinup/kit/config"
	"github.com/stopyellingatme/spinup/kit/logx"
	"github.com/stopyellingatme/spinup/kit/telemetry"
)

const publicPattern = "POST /api/hooks/{source}"

// keyCheck stands in for the API key middleware: it refuses each request with
// an Authorization header, and it marks each other request.
func keyCheck(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("X-App-Middleware", "ran")
		next.ServeHTTP(w, r)
	})
}

func publicRequest(ctx context.Context, path string, body []byte) *http.Request {
	r := httptest.NewRequestWithContext(ctx, http.MethodPost, path, bytes.NewReader(body))
	r.Header.Set("Authorization", "Bearer not-a-key")
	return r
}

func TestPublicRouteSkipsAppMiddleware(t *testing.T) {
	t.Parallel()
	a := New(WithLogger(discardLogger()), WithMiddleware(keyCheck),
		WithRoutes(func(mux *http.ServeMux) {
			mux.HandleFunc("POST /api/items", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusCreated) })
		}),
		WithPublicRoute(publicPattern, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, r.PathValue("source"))
		})))

	w := httptest.NewRecorder()
	a.Handler().ServeHTTP(w, publicRequest(t.Context(), "/api/items", nil))
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("normal route: status = %d, want 401", w.Code)
	}

	w = httptest.NewRecorder()
	a.Handler().ServeHTTP(w, publicRequest(t.Context(), "/api/hooks/test", nil))
	if w.Code != http.StatusOK || w.Body.String() != "test" {
		t.Fatalf("public route: %d %q", w.Code, w.Body)
	}
	if got := w.Header().Get("X-App-Middleware"); got != "" {
		t.Fatalf("public route passed the app middleware: %q", got)
	}

	// A request with no header still passes the app middleware on a normal route.
	w = httptest.NewRecorder()
	a.Handler().ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/items", nil))
	if w.Code != http.StatusCreated || w.Header().Get("X-App-Middleware") != "ran" {
		t.Fatalf("normal route: %d %v", w.Code, w.Header())
	}
}

func TestPublicRouteKeepsDefaultChain(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	a := New(WithLogger(logx.New(&out, logx.Options{})), WithMiddleware(keyCheck),
		WithPublicRoute(publicPattern, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		})),
		WithPublicRoute("POST /api/panic", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
			panic("handler failed")
		})))

	w := httptest.NewRecorder()
	a.Handler().ServeHTTP(w, publicRequest(t.Context(), "/api/hooks/test", nil))
	if w.Code != http.StatusNoContent {
		t.Fatalf("status = %d", w.Code)
	}
	if w.Header().Get("X-Request-ID") == "" {
		t.Error("answer has no request ID")
	}
	if w.Header().Get("X-Content-Type-Options") != "nosniff" || w.Header().Get("X-Frame-Options") != "DENY" {
		t.Errorf("answer has no security headers: %v", w.Header())
	}
	if got := strings.Count(out.String(), `"msg":"HTTP request"`); got != 1 {
		t.Errorf("access log lines = %d, want 1: %s", got, out.String())
	}

	w = httptest.NewRecorder()
	a.Handler().ServeHTTP(w, publicRequest(t.Context(), "/api/panic", nil))
	if w.Code != http.StatusInternalServerError || w.Header().Get("Content-Type") != "application/problem+json" {
		t.Fatalf("panic: %d %s %q", w.Code, w.Header().Get("Content-Type"), w.Body)
	}
}

func readAll(t *testing.T, result *error) http.Handler {
	t.Helper()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, *result = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusNoContent)
	})
}

func TestPublicRouteBodyLimit(t *testing.T) {
	t.Parallel()
	var defaultErr, smallErr, normalErr error
	a := New(WithLogger(discardLogger()),
		WithPublicRoute(publicPattern, readAll(t, &defaultErr)),
		WithPublicRoute("POST /api/small", readAll(t, &smallErr), PublicMaxBody(16)),
		WithRoutes(func(mux *http.ServeMux) { mux.Handle("POST /api/normal", readAll(t, &normalErr)) }))

	send := func(path string, n int) {
		a.Handler().ServeHTTP(httptest.NewRecorder(), publicRequest(t.Context(), path, bytes.Repeat([]byte("a"), n)))
	}
	var tooBig *http.MaxBytesError
	send("/api/hooks/test", DefaultPublicMaxBody+1)
	if !errors.As(defaultErr, &tooBig) || tooBig.Limit != DefaultPublicMaxBody {
		t.Fatalf("default limit + 1: error = %v", defaultErr)
	}
	send("/api/hooks/test", DefaultPublicMaxBody)
	if defaultErr != nil {
		t.Fatalf("default limit: error = %v", defaultErr)
	}
	send("/api/small", 17)
	if !errors.As(smallErr, &tooBig) || tooBig.Limit != 16 {
		t.Fatalf("16 + 1: error = %v", smallErr)
	}
	send("/api/small", 16)
	if smallErr != nil {
		t.Fatalf("16: error = %v", smallErr)
	}
	send("/api/normal", 2*DefaultPublicMaxBody)
	if normalErr != nil {
		t.Fatalf("normal route got a body limit: %v", normalErr)
	}
}

func TestPublicRoutePanics(t *testing.T) {
	t.Parallel()
	ok := http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})
	for _, tc := range []struct {
		name    string
		pattern string
		opts    []Option
		want    []string
	}{
		{name: "no method", pattern: "/api/hooks", opts: []Option{WithPublicRoute("/api/hooks", ok)}, want: []string{"WithPublicRoute", `"/api/hooks"`}},
		{name: "not api", pattern: "POST /hooks", opts: []Option{WithPublicRoute("POST /hooks", ok)}, want: []string{"WithPublicRoute", `"POST /hooks"`}},
		{name: "host", pattern: "POST example.com/api/hooks", opts: []Option{WithPublicRoute("POST example.com/api/hooks", ok)}, want: []string{"WithPublicRoute", `"POST example.com/api/hooks"`}},
		{name: "nil handler", pattern: "POST /api/hooks", opts: []Option{WithPublicRoute("POST /api/hooks", nil)}, want: []string{"WithPublicRoute", `"POST /api/hooks"`}},
		{name: "zero limit", pattern: "POST /api/hooks", opts: []Option{WithPublicRoute("POST /api/hooks", ok, PublicMaxBody(0))}, want: []string{"PublicMaxBody", `"POST /api/hooks"`}},
		{name: "duplicate", pattern: "POST /api/hooks", opts: []Option{
			WithRoutes(func(mux *http.ServeMux) { mux.Handle("POST /api/hooks", ok) }),
			WithPublicRoute("POST /api/hooks", ok),
		}, want: []string{"POST /api/hooks"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			defer func() {
				value := recover()
				if value == nil {
					t.Fatal("New did not panic")
				}
				text := fmt.Sprint(value)
				for _, want := range tc.want {
					if !strings.Contains(text, want) {
						t.Errorf("panic %q does not name %s", text, want)
					}
				}
			}()
			New(append([]Option{WithLogger(discardLogger())}, tc.opts...)...)
		})
	}
}

func TestPublicRouteRequestDeadline(t *testing.T) {
	t.Parallel()
	a := New(WithLogger(discardLogger()), WithRequestTimeout(20*time.Millisecond),
		WithPublicRoute(publicPattern, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			<-r.Context().Done()
		})))
	w := httptest.NewRecorder()
	start := time.Now()
	a.Handler().ServeHTTP(w, publicRequest(t.Context(), "/api/hooks/test", nil))
	if time.Since(start) > time.Second {
		t.Fatal("handler did not stop at the request deadline")
	}
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", w.Code)
	}
}

func TestPublicRouteDevRoutes(t *testing.T) {
	t.Parallel()
	a := New(WithLogger(discardLogger()), WithConfig(config.Base{Env: "dev"}),
		WithPublicRoute("POST /api/hooks/test", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})))
	w := httptest.NewRecorder()
	a.Handler().ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/_dev", nil))
	if !strings.Contains(w.Body.String(), "<code>POST /api/hooks/test</code>") {
		t.Fatalf("dev route list has no public pattern: %s", w.Body)
	}
}

// This test changes the global providers, so it does not run in parallel.
func TestPublicRouteSpanName(t *testing.T) {
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "http://127.0.0.1:1")
	stop, err := telemetry.Setup(context.Background(), telemetry.Options{ServiceName: "test-api"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if err := stop(ctx); err != nil && !errors.Is(err, context.Canceled) {
			t.Error(err)
		}
	})
	exporter := tracetest.NewInMemoryExporter()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	otel.SetTracerProvider(tp)
	otel.SetLoggerProvider(lognoop.NewLoggerProvider())
	t.Cleanup(func() { _ = tp.Shutdown(context.Background()) })

	a := New(WithLogger(discardLogger()), WithMiddleware(keyCheck),
		WithPublicRoute(publicPattern, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		})))
	a.Handler().ServeHTTP(httptest.NewRecorder(), publicRequest(context.Background(), "/api/hooks/test", nil))
	spans := exporter.GetSpans()
	if len(spans) != 1 || spans[0].Name != publicPattern {
		t.Fatalf("spans = %+v", spans)
	}
}
