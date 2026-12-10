package webhooks_test

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/stopyellingatme/spinup/kit/config"
	"github.com/stopyellingatme/spinup/kit/x/webhooks"
	"github.com/stopyellingatme/spinup/kit/x/webhooks/webhookstest"
)

// lazyPool returns a pool that never connects in the test.
func lazyPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool, err := pgxpool.New(t.Context(), "postgres://nobody@127.0.0.1:1/none?connect_timeout=1")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func binding(name string) webhooks.Binding {
	return webhooks.Binding{Source: webhookstest.Source(name, testSecret), Resolver: noTenant}
}

func TestNewRefusesBadBindings(t *testing.T) {
	t.Parallel()
	pool := lazyPool(t)
	for _, c := range []struct {
		name     string
		bindings []webhooks.Binding
		opts     []webhooks.Option
		want     string
	}{
		{"two bindings with one name", []webhooks.Binding{binding("one"), binding("one")}, nil, `"one"`},
		{"a name outside the pattern", []webhooks.Binding{binding("Bad-Name")}, nil, `"Bad-Name"`},
		{"a name that is too long", []webhooks.Binding{binding("a" + strings.Repeat("b", 32))}, nil, "pattern"},
		{"no source", []webhooks.Binding{{Resolver: noTenant}}, nil, "no source"},
		{"no resolver", []webhooks.Binding{{Source: webhookstest.Source("one", testSecret)}}, nil, "no resolver"},
		{"a negative body limit", []webhooks.Binding{{Source: webhookstest.Source("one", testSecret), Resolver: noTenant, MaxBody: -1}}, nil, "MaxBody"},
		{"WithMaxBody below the range", []webhooks.Binding{binding("one")}, []webhooks.Option{webhooks.WithMaxBody(1023)}, "1024"},
		{"WithMaxBody above the range", []webhooks.Binding{binding("one")}, []webhooks.Option{webhooks.WithMaxBody(16777217)}, "16777216"},
		{"WithMaxAttempts 0", []webhooks.Binding{binding("one")}, []webhooks.Option{webhooks.WithMaxAttempts(0)}, "1 to 10"},
		{"WithMaxAttempts 11", []webhooks.Binding{binding("one")}, []webhooks.Option{webhooks.WithMaxAttempts(11)}, "1 to 10"},
		{"a negative retention", []webhooks.Binding{binding("one")}, []webhooks.Option{webhooks.WithRetention(-1)}, "retention"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			m, err := webhooks.New(pool, c.bindings, c.opts...)
			wantTry(t, err)
			if m != nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("New = %v, %v, want an error that names %s", m, err, c.want)
			}
		})
	}
	_, err := webhooks.New(nil, []webhooks.Binding{binding("one")})
	wantTry(t, err)
}

func TestNewAcceptsLimits(t *testing.T) {
	t.Parallel()
	pool := lazyPool(t)
	for _, n := range []int64{1024, 16777216} {
		if _, err := webhooks.New(pool, []webhooks.Binding{binding("one")}, webhooks.WithMaxBody(n)); err != nil {
			t.Errorf("WithMaxBody(%d): %v", n, err)
		}
	}
	for _, n := range []int{1, 10} {
		if _, err := webhooks.New(pool, []webhooks.Binding{binding("one")}, webhooks.WithMaxAttempts(n)); err != nil {
			t.Errorf("WithMaxAttempts(%d): %v", n, err)
		}
	}
	m, err := webhooks.New(pool, nil)
	if err != nil || m.MaxBody() != 1<<20 {
		t.Fatalf("New with no binding = %v; MaxBody %d, want 1 MiB", err, m.MaxBody())
	}
}

func TestMaxBodyIsTheLargestLimit(t *testing.T) {
	t.Parallel()
	pool := lazyPool(t)
	big := binding("big")
	big.MaxBody = 4 << 20
	small := binding("small")
	small.MaxBody = 2048
	m, err := webhooks.New(pool, []webhooks.Binding{small, big, binding("plain")}, webhooks.WithMaxBody(2<<20))
	if err != nil {
		t.Fatal(err)
	}
	if got := m.MaxBody(); got != 4<<20 {
		t.Errorf("MaxBody = %d, want %d", got, 4<<20)
	}
	m, err = webhooks.New(pool, []webhooks.Binding{small, binding("plain")}, webhooks.WithMaxBody(2<<20))
	if err != nil {
		t.Fatal(err)
	}
	if got := m.MaxBody(); got != 2<<20 {
		t.Errorf("MaxBody = %d, want the module limit %d", got, 2<<20)
	}
}

func TestOrigin(t *testing.T) {
	t.Parallel()
	dev := config.Base{Env: "dev", Port: 8181}
	prod := config.Base{Env: "production", Port: 8080}
	for _, c := range []struct {
		name          string
		cfg           config.Base
		value, public string
		want, errName string
	}{
		{"a set value", prod, "https://hooks.example.test", "https://app.example.test", "https://hooks.example.test", ""},
		{"a set value with a port", prod, "https://hooks.example.test:8443", "", "https://hooks.example.test:8443", ""},
		{"a set http value in dev", dev, "http://tunnel.example.test", "", "http://tunnel.example.test", ""},
		{"the dev default", dev, "", "http://localhost:5173", "http://localhost:8181", ""},
		{"the production fallback", prod, "", "https://app.example.test", "https://app.example.test", ""},
		{"an empty public origin", prod, "", "", "", "PUBLIC_ORIGIN"},
		{"a path", prod, "https://hooks.example.test/api", "", "", "WEBHOOK_ORIGIN"},
		{"a trailing slash", prod, "https://hooks.example.test/", "", "", "WEBHOOK_ORIGIN"},
		{"a query", prod, "https://hooks.example.test?a=1", "", "", "WEBHOOK_ORIGIN"},
		{"http outside dev", prod, "http://hooks.example.test", "", "", "WEBHOOK_ORIGIN"},
		{"http public origin outside dev", prod, "", "http://app.example.test", "", "PUBLIC_ORIGIN"},
		{"no host", prod, "https://", "", "", "WEBHOOK_ORIGIN"},
		{"another scheme", dev, "ftp://hooks.example.test", "", "", "WEBHOOK_ORIGIN"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			got, err := webhooks.Origin(c.cfg, c.value, c.public)
			if c.errName != "" {
				wantTry(t, err)
				if !strings.Contains(err.Error(), c.errName) {
					t.Fatalf("error %q does not name %s", err, c.errName)
				}
				return
			}
			if err != nil || got != c.want {
				t.Fatalf("Origin = %q, %v, want %q", got, err, c.want)
			}
		})
	}
}

func TestURL(t *testing.T) {
	t.Parallel()
	pool := lazyPool(t)
	m, err := webhooks.New(pool, []webhooks.Binding{binding("one")}, webhooks.WithOrigin("https://hooks.example.test"))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := m.URL("one"); err != nil || got != "https://hooks.example.test/api/webhooks/one" {
		t.Errorf("URL = %q, %v", got, err)
	}
	_, err = m.URL("two")
	wantTry(t, err)
	m, err = webhooks.New(pool, []webhooks.Binding{binding("one")})
	if err != nil {
		t.Fatal(err)
	}
	_, err = m.URL("one")
	wantTry(t, err)
}

func TestEnvOptions(t *testing.T) {
	t.Parallel()
	load := func(t *testing.T, vars map[string]string) webhooks.Env {
		t.Helper()
		var e webhooks.Env
		err := config.LoadFrom(&e, func(k string) (string, bool) { v, ok := vars[k]; return v, ok },
			func(string) ([]byte, error) { return nil, errors.New("no file") })
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	prod := config.Base{Env: "production"}
	e := load(t, map[string]string{"SECRETS_DIR": ""})
	if e != (webhooks.Env{MaxBody: 1048576, RetentionDays: 30}) {
		t.Fatalf("defaults = %+v", e)
	}
	opts, err := e.Options(prod, "https://app.example.test")
	if err != nil || len(opts) != 3 {
		t.Fatalf("Options = %d options, %v", len(opts), err)
	}
	e = load(t, map[string]string{"SECRETS_DIR": "", "WEBHOOK_ORIGIN": "https://hooks.example.test", "WEBHOOKS_MAX_BODY": "2048", "WEBHOOKS_RETENTION_DAYS": "0"})
	if e != (webhooks.Env{Origin: "https://hooks.example.test", MaxBody: 2048}) {
		t.Fatalf("values = %+v", e)
	}
	opts, err = e.Options(prod, "")
	if err != nil {
		t.Fatal(err)
	}
	pool := lazyPool(t)
	m, err := webhooks.New(pool, []webhooks.Binding{binding("one")}, opts...)
	if err != nil {
		t.Fatal(err)
	}
	if m.MaxBody() != 2048 {
		t.Errorf("MaxBody = %d, want 2048", m.MaxBody())
	}
	if got, _ := m.URL("one"); got != "https://hooks.example.test/api/webhooks/one" {
		t.Errorf("URL = %q", got)
	}
	for _, c := range []struct {
		env  webhooks.Env
		name string
	}{
		{webhooks.Env{MaxBody: 1023, RetentionDays: 30}, "WEBHOOKS_MAX_BODY"},
		{webhooks.Env{MaxBody: 16777217, RetentionDays: 30}, "WEBHOOKS_MAX_BODY"},
		{webhooks.Env{MaxBody: 1048576, RetentionDays: -1}, "WEBHOOKS_RETENTION_DAYS"},
		{webhooks.Env{MaxBody: 1048576, RetentionDays: 3651}, "WEBHOOKS_RETENTION_DAYS"},
		{webhooks.Env{MaxBody: 1048576, RetentionDays: 30, Origin: "https://hooks.example.test/"}, "WEBHOOK_ORIGIN"},
	} {
		_, err := c.env.Options(prod, "https://app.example.test")
		wantTry(t, err)
		if !strings.Contains(err.Error(), c.name) {
			t.Errorf("Options(%+v) = %v, want the name %s", c.env, err, c.name)
		}
	}
}

func TestDecodeJSON(t *testing.T) {
	t.Parallel()
	var v struct {
		Type string `json:"type"`
	}
	if err := webhooks.DecodeJSON([]byte(`{"type":"a","added_later":{"x":1}}`), &v); err != nil || v.Type != "a" {
		t.Fatalf("unknown field: %v, %+v", err, v)
	}
	for name, payload := range map[string]string{
		"a duplicate name":          `{"type":"a","type":"b"}`,
		"data after the value":      `{"type":"a"} {}`,
		"text after the value":      `{"type":"a"}x`,
		"a body that is no JSON":    `type=a`,
		"an empty body":             ``,
		"a value of the wrong type": `{"type":1}`,
	} {
		if err := webhooks.DecodeJSON([]byte(payload), &v); err == nil {
			t.Errorf("%s: DecodeJSON accepted %q", name, payload)
		}
	}
}

func TestReadBody(t *testing.T) {
	t.Parallel()
	r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/x", strings.NewReader("0123456789"))
	got, err := webhooks.ReadBody(r)
	if err != nil || string(got) != "0123456789" {
		t.Fatalf("ReadBody = %q, %v", got, err)
	}
	r = httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/x", nil)
	r.Body = http.MaxBytesReader(httptest.NewRecorder(), io.NopCloser(bytes.NewReader(make([]byte, 20))), 10)
	_, err = webhooks.ReadBody(r)
	var tooLarge *http.MaxBytesError
	if !errors.As(err, &tooLarge) {
		t.Fatalf("ReadBody over the limit = %v, want *http.MaxBytesError", err)
	}
}
