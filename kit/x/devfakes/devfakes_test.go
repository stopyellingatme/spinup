package devfakes

import (
	"context"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

// pingHandler answers each request with its name and the path that it sees.
func pingHandler(name string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, name+" "+r.URL.Path)
	})
}

// freeAddr returns a loopback address with a port that is free now.
func freeAddr(t *testing.T) string {
	t.Helper()
	var lc net.ListenConfig
	l, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	return addr
}

func get(t *testing.T, url string) (int, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Timeout: 5 * time.Second}
	var resp *http.Response
	for range 100 {
		resp, err = client.Do(req)
		if err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(body)
}

func TestServeRoutesEachFake(t *testing.T) {
	t.Parallel()
	addr := freeAddr(t)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- Serve(ctx, addr, Fake{Name: "a", Handler: pingHandler("a")}, Fake{Name: "b", Handler: pingHandler("b")})
	}()
	for _, tc := range []struct {
		path   string
		status int
		body   string
	}{
		{"/a/ping", http.StatusOK, "a /ping"},
		{"/b/ping", http.StatusOK, "b /ping"},
		{"/c/ping", http.StatusNotFound, ""},
		{"/ping", http.StatusNotFound, ""},
	} {
		status, body := get(t, "http://"+addr+tc.path)
		if status != tc.status || tc.body != "" && body != tc.body {
			t.Errorf("GET %s = %d %q, want %d %q", tc.path, status, body, tc.status, tc.body)
		}
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Serve after the end of the context: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Serve did not return after the end of the context")
	}
}

func TestServeRefusesBadInput(t *testing.T) {
	t.Parallel()
	ok := Fake{Name: "a", Handler: pingHandler("a")}
	for _, tc := range []struct {
		name  string
		addr  string
		fakes []Fake
		want  string
	}{
		{"all interfaces", "0.0.0.0:8089", []Fake{ok}, "loopback"},
		{"empty host", ":8089", []Fake{ok}, "loopback"},
		{"other host", "192.0.2.10:8089", []Fake{ok}, "loopback"},
		{"a name", "example.com:8089", []Fake{ok}, "loopback"},
		{"no port", "127.0.0.1", []Fake{ok}, "address"},
		{"no fake", "127.0.0.1:0", nil, "no fake"},
		{"empty name", "127.0.0.1:0", []Fake{{Handler: ok.Handler}}, "name"},
		{"slash in name", "127.0.0.1:0", []Fake{{Name: "a/b", Handler: ok.Handler}}, "name"},
		{"two names", "127.0.0.1:0", []Fake{ok, ok}, "twice"},
		{"no handler", "127.0.0.1:0", []Fake{{Name: "a"}}, "handler"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			err := Serve(ctx, tc.addr, tc.fakes...)
			if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "\nTry: ") {
				t.Fatalf("Serve(%q) = %v, want an error with %q and a Try: line", tc.addr, err, tc.want)
			}
		})
	}
}

func TestServeAcceptsLocalhost(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for _, addr := range []string{"localhost:0", "[::1]:0", "127.0.0.2:0"} {
		err := Serve(ctx, addr, Fake{Name: "a", Handler: pingHandler("a")})
		// [::1] or 127.0.0.2 can be missing on a host. Only a refusal of the address is wrong.
		if err != nil && strings.Contains(err.Error(), "loopback") {
			t.Errorf("Serve(%q) = %v, want no refusal", addr, err)
		}
	}
}

func env(values map[string]string) func(string) string {
	return func(key string) string { return values[key] }
}

func TestRunChecksTheEnvironment(t *testing.T) {
	t.Parallel()
	fake := Fake{Name: "a", Handler: pingHandler("a")}
	for _, tc := range []struct {
		name   string
		values map[string]string
		want   string
	}{
		{"no env", map[string]string{"SPINUP_DEV_FAKES_ADDR": "127.0.0.1:0"}, "SPINUP_ENV"},
		{"production", map[string]string{"SPINUP_ENV": "production", "SPINUP_DEV_FAKES_ADDR": "127.0.0.1:0"}, "SPINUP_ENV"},
		{"test", map[string]string{"SPINUP_ENV": "test", "SPINUP_DEV_FAKES_ADDR": "127.0.0.1:0"}, "SPINUP_ENV"},
		{"no address", map[string]string{"SPINUP_ENV": "dev"}, "SPINUP_DEV_FAKES_ADDR"},
		{"wide address", map[string]string{"SPINUP_ENV": "dev", "SPINUP_DEV_FAKES_ADDR": "0.0.0.0:8089"}, "loopback"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := run(t.Context(), env(tc.values), io.Discard, []Fake{fake})
			if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "\nTry: ") {
				t.Fatalf("run = %v, want an error with %q and a Try: line", err, tc.want)
			}
		})
	}
}

func TestRunServesInDev(t *testing.T) {
	t.Parallel()
	addr := freeAddr(t)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- run(ctx, env(map[string]string{"SPINUP_ENV": "dev", "SPINUP_DEV_FAKES_ADDR": addr}), io.Discard, []Fake{{Name: "a", Handler: pingHandler("a")}})
	}()
	if status, body := get(t, "http://"+addr+"/a/ping"); status != http.StatusOK || body != "a /ping" {
		t.Fatalf("GET /a/ping = %d %q", status, body)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("run after the end of the context: %v", err)
	}
}
