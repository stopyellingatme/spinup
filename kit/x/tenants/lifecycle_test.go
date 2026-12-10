package tenants

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stopyellingatme/spinup/kit/audit"
	"github.com/stopyellingatme/spinup/kit/auth"
	"github.com/stopyellingatme/spinup/kit/auth/authtest"
	"github.com/stopyellingatme/spinup/kit/internal/packsql"
	"github.com/stopyellingatme/spinup/kit/jobs"
	"github.com/stopyellingatme/spinup/kit/testkit"
)

var clockStart = time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

func lifecycleDB(t *testing.T) (*pgxpool.Pool, authtest.Fixture) {
	t.Helper()
	if os.Getenv("DATABASE_URL") == "" {
		t.Skip()
	}
	p := testkit.DBWithMigrations(t, fstest.MapFS{}, testkit.WithKitMigrations(packsql.Kit(t, "auth", "audit")))
	f := authtest.TwoTenants(t, p, auth.DefaultRoles())
	sqlExec(t, p, `UPDATE users SET email=replace(email,'example.test','example.com')`)
	f.AdminA.Email = "admin-a@example.com"
	f.MemberA.Email = "member-a@example.com"
	f.AdminB.Email = "admin-b@example.com"
	if err := jobs.MigrationHook(jobs.WithMigrateOutput(io.Discard)).AfterUp(t.Context(), testkit.URL(t, p)); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TENANT_DELETE_LIST", filepath.Join(t.TempDir(), "tenants.jsonl"))
	return p, f
}

func sqlExec(t *testing.T, p *pgxpool.Pool, query string, args ...any) {
	t.Helper()
	if _, err := p.Exec(t.Context(), query, args...); err != nil {
		t.Fatal(err)
	}
}

func number(t *testing.T, p *pgxpool.Pool, query string, args ...any) int64 {
	t.Helper()
	var n int64
	if err := p.QueryRow(t.Context(), query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func service(t *testing.T, p *pgxpool.Pool, opts ...Option) *Service {
	t.Helper()
	s, err := New(p, opts...)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestMarkCancelAndAudit(t *testing.T) {
	p, f := lifecycleDB(t)
	s := service(t, p, WithAudit(), WithClock(func() time.Time { return clockStart }))
	after, err := s.Mark(t.Context(), f.TenantA, "user:1", "  Synthetic reason  ")
	if err != nil || !after.Equal(clockStart.Add(14*24*time.Hour)) {
		t.Fatalf("mark: %v %v", after, err)
	}
	if _, err := s.Mark(t.Context(), f.TenantA, "user:1", "Synthetic reason"); !errors.Is(err, ErrNotActive) {
		t.Fatalf("mark state: %v", err)
	}
	if err := s.Cancel(t.Context(), f.TenantA, "user:1", "Synthetic cancel"); err != nil {
		t.Fatal(err)
	}
	if err := s.Cancel(t.Context(), f.TenantA, "user:1", "Synthetic cancel"); !errors.Is(err, ErrNotMarked) {
		t.Fatalf("cancel state: %v", err)
	}
	if n := number(t, p, `SELECT count(*) FROM tenants WHERE id=$1 AND state='active' AND delete_after IS NULL AND delete_reason IS NULL AND delete_requested_at IS NULL AND delete_requested_by IS NULL`, f.TenantA); n != 1 {
		t.Fatal("cancel kept the mark")
	}
	if err := s.MarkNow(t.Context(), f.TenantA, "command:test", "Synthetic reason"); err != nil {
		t.Fatal(err)
	}
	if n := number(t, p, `SELECT count(*) FROM tenants WHERE id=$1 AND delete_after=$2 AND delete_reason='Synthetic reason'`, f.TenantA, clockStart); n != 1 {
		t.Fatal("MarkNow used a wait")
	}
	for _, action := range []string{"tenant.delete_marked", "tenant.delete_cancelled"} {
		events, err := audit.List(t.Context(), p, audit.Filter{Action: action, TenantID: f.TenantA})
		if err != nil || len(events) == 0 {
			t.Fatalf("%s: %v %v", action, events, err)
		}
		if !strings.Contains(string(events[0].Changes), "reason") || !strings.Contains(string(events[0].Changes), "by") {
			t.Fatalf("event fields: %s", events[0].Changes)
		}
	}
	for _, reason := range []string{"short", strings.Repeat("x", 501), "          "} {
		if _, err := s.Mark(t.Context(), f.TenantB, "user:1", reason); err == nil || !strings.Contains(err.Error(), "Try:") {
			t.Fatalf("reason: %v", err)
		}
	}
}

func lifecycleRoutes(t *testing.T, p *pgxpool.Pool, s *Service) http.Handler {
	t.Helper()
	a, err := auth.New(p)
	if err != nil {
		t.Fatal(err)
	}
	m := http.NewServeMux()
	s.Routes(a)(m)
	s.AdminRoutes(m, a)
	return m
}

func request(t *testing.T, h http.Handler, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	r := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	h.ServeHTTP(w, r)
	return w
}

func TestLifecycleRoutes(t *testing.T) {
	p, f := lifecycleDB(t)
	checks := 0
	s := service(t, p, WithAudit(), WithMarkCheck(func(context.Context, Querier, int64) error {
		checks++
		return errors.New("The test check refuses the mark.\nTry: cancel the subscription.")
	}))
	h := lifecycleRoutes(t, p, s)
	member := authtest.AsUser(h, f.AdminA)
	for _, tt := range []struct {
		body   string
		status int
	}{
		{`{"name":"Tenant A ","reason":"Synthetic reason"}`, 422},
		{`{"name":"Tenant A","reason":"short"}`, 422},
		{`{"name":"Tenant A","reason":"Synthetic reason"}`, 409},
	} {
		w := request(t, member, "POST", "/api/tenant/delete", tt.body)
		if w.Code != tt.status || !strings.Contains(w.Body.String(), "Try:") {
			t.Fatalf("route: %d %s", w.Code, w.Body)
		}
		if tt.status == 422 && strings.Contains(tt.body, "Tenant A ") && !strings.Contains(w.Body.String(), `"field":"name"`) {
			t.Fatal(w.Body)
		}
	}
	if checks != 1 {
		t.Fatalf("checks=%d", checks)
	}
	op := authtest.AsOperator(h, f.AdminA.ID, f.TenantA)
	path := fmt.Sprintf("/api/admin/tenants/%d/delete", f.TenantA)
	if w := request(t, op, "POST", path, `{"reason":"Synthetic reason"}`); w.Code != 200 || !strings.Contains(w.Body.String(), `"state":"marked"`) {
		t.Fatalf("operator: %d %s", w.Code, w.Body)
	}
	if checks != 1 {
		t.Fatal("operator ran MarkCheck")
	}
	if w := request(t, member, "DELETE", "/api/tenant/delete", ""); w.Code != 200 || !strings.Contains(w.Body.String(), `"state":"active"`) {
		t.Fatal(w.Body)
	}
	s.markCheck = nil
	if w := request(t, member, "POST", "/api/tenant/delete", `{"name":"Tenant A","reason":"Synthetic reason"}`); w.Code != 200 {
		t.Fatal(w.Body)
	}
	if w := request(t, member, "POST", "/api/tenant/delete", `{"name":"Tenant A","reason":"Synthetic reason"}`); w.Code != 409 {
		t.Fatal(w.Body)
	}
	if w := request(t, op, "DELETE", path, ""); w.Code != 200 {
		t.Fatal(w.Body)
	}
	if w := request(t, op, "DELETE", path, ""); w.Code != 409 {
		t.Fatal(w.Body)
	}
	for _, method := range []string{"POST", "DELETE"} {
		if w := request(t, authtest.AsUser(h, f.MemberA), method, "/api/tenant/delete", "{}"); w.Code != 403 {
			t.Fatalf("member: %d", w.Code)
		}
		if w := request(t, h, method, "/api/tenant/delete", "{}"); w.Code != 401 {
			t.Fatalf("anonymous: %d", w.Code)
		}
		for _, route := range []string{"/api/tenant/delete", path} {
			entry := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				r = r.WithContext(auth.ContextWithEntry(auth.WithUser(r.Context(), auth.User{ID: f.AdminA.ID, TenantID: f.TenantA, Role: f.AdminA.Role, Operator: true}), auth.Entry{ID: 1, TenantID: f.TenantA}))
				h.ServeHTTP(w, r)
			})
			if w := request(t, entry, method, route, "{}"); w.Code != 403 {
				t.Fatalf("entry: %d %s", w.Code, w.Body)
			}
		}
	}
}

func TestLifecycleBearerRefusal(t *testing.T) {
	p, f := lifecycleDB(t)
	s := service(t, p)
	h := lifecycleRoutes(t, p, s)
	u := f.AdminA
	u.Operator = true
	operator := authtest.AsUser(h, u)
	for _, route := range []string{"/api/tenant/delete", fmt.Sprintf("/api/admin/tenants/%d/delete", f.TenantA)} {
		t.Run(route, func(t *testing.T) {
			body := `{"name":"Tenant A","reason":"Synthetic reason"}`
			key := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				r.Header.Set("Authorization", "Bearer synthetic")
				operator.ServeHTTP(w, r)
			})
			for _, method := range []string{"POST", "DELETE"} {
				if method == "DELETE" {
					if _, err := s.Mark(t.Context(), f.TenantA, "command:test", "Synthetic reason"); err != nil {
						t.Fatal(err)
					}
				}
				w := request(t, key, method, route, body)
				if w.Code != 403 || !strings.Contains(w.Body.String(), "An API key cannot manage tenant data.") || !strings.Contains(w.Body.String(), "Try:") {
					t.Fatalf("bearer %s: %d %s", method, w.Code, w.Body)
				}
				if w := request(t, operator, method, route, body); w.Code != 200 {
					t.Fatalf("session %s: %d %s", method, w.Code, w.Body)
				}
				if method == "POST" {
					if err := s.Cancel(t.Context(), f.TenantA, "command:test", "Synthetic cancel"); err != nil {
						t.Fatal(err)
					}
				}
			}
		})
	}
}

func TestLifecycleVariables(t *testing.T) {
	p, _ := lifecycleDB(t)
	for _, tt := range []struct {
		name   string
		values []string
	}{
		{"TENANT_DELETE_WAIT_DAYS", []string{"0", "91", "bad"}},
		{"TENANT_EXPORT_MAX_BYTES", []string{"1048575", "4294967297", "bad"}},
		{"TENANT_EXPORT_DAYS", []string{"0", "31", "bad"}},
		{"TENANT_AUDIT_FILE_DAYS", []string{"-1", "3651", "bad"}},
	} {
		for _, value := range tt.values {
			t.Run(tt.name+"/"+value, func(t *testing.T) {
				t.Setenv(tt.name, value)
				if _, err := New(p); err == nil || !strings.Contains(err.Error(), tt.name) || !strings.Contains(err.Error(), "Try:") {
					t.Fatalf("config: %v", err)
				}
			})
		}
	}
	for _, tt := range []struct{ name, low, high string }{
		{"TENANT_DELETE_WAIT_DAYS", "1", "90"}, {"TENANT_EXPORT_MAX_BYTES", "1048576", "4294967296"}, {"TENANT_EXPORT_DAYS", "1", "30"}, {"TENANT_AUDIT_FILE_DAYS", "0", "3650"},
	} {
		for _, value := range []string{tt.low, tt.high} {
			t.Run(tt.name+"/"+value, func(t *testing.T) {
				t.Setenv(tt.name, value)
				if _, err := New(p); err != nil {
					t.Fatal(err)
				}
			})
		}
	}
}
