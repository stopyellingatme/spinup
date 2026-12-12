package tenants_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stopyellingatme/spinup/kit/audit"
	"github.com/stopyellingatme/spinup/kit/auth"
	"github.com/stopyellingatme/spinup/kit/auth/authtest"
	"github.com/stopyellingatme/spinup/kit/internal/packsql"
	"github.com/stopyellingatme/spinup/kit/testkit"
	"github.com/stopyellingatme/spinup/kit/x/tenants"
)

type answer struct {
	Tenants []struct {
		ID          int64      `json:"id"`
		Name        string     `json:"name"`
		State       string     `json:"state"`
		Members     int        `json:"members"`
		Plan        *string    `json:"plan"`
		CreatedAt   time.Time  `json:"created_at"`
		DeleteAfter *time.Time `json:"delete_after"`
	} `json:"tenants"`
	Next  *int64 `json:"next"`
	Entry bool   `json:"entry"`
}

func fixture(t *testing.T) (*pgxpool.Pool, authtest.Fixture, int64) {
	t.Helper()
	if os.Getenv("DATABASE_URL") == "" {
		t.Skip()
	}
	pool := testkit.DBWithMigrations(t, fstest.MapFS{}, testkit.WithKitMigrations(packsql.Kit(t, "auth", "audit")))
	f := authtest.TwoTenants(t, pool, auth.DefaultRoles())
	_, err := pool.Exec(t.Context(), `UPDATE users SET email=replace(email,'example.test','example.com'); UPDATE tenants SET name='Alpha' WHERE name='Tenant A'; UPDATE tenants SET name='Beta',state='marked',delete_after=now()+interval '1 day' WHERE name='Tenant B'`)
	if err != nil {
		t.Fatal(err)
	}
	var third int64
	if err := pool.QueryRow(t.Context(), `INSERT INTO tenants(name) VALUES ('Gamma') RETURNING id`).Scan(&third); err != nil {
		t.Fatal(err)
	}
	return pool, f, third
}

func handler(t *testing.T, pool *pgxpool.Pool, opts ...tenants.Option) http.Handler {
	t.Helper()
	s, err := tenants.New(pool, opts...)
	if err != nil {
		t.Fatal(err)
	}
	a, err := auth.New(pool)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	s.AdminRoutes(mux, a)
	return mux
}

func get(t *testing.T, h http.Handler, query string) (*httptest.ResponseRecorder, answer) {
	t.Helper()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), "GET", "/api/admin/tenants"+query, nil))
	var out answer
	if w.Code == 200 {
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
	}
	return w, out
}

func TestListFieldsSearchAndPages(t *testing.T) {
	pool, f, third := fixture(t)
	plans := func(_ context.Context, _ tenants.Querier, ids []int64) (map[int64]string, error) {
		return map[int64]string{f.TenantA: "plan_a"}, nil
	}
	h := authtest.AsOperator(handler(t, pool, tenants.WithPlans(plans), tenants.WithEntry()), f.AdminA.ID, f.TenantA)
	w, out := get(t, h, "")
	if w.Code != 200 || len(out.Tenants) != 3 || !out.Entry || out.Next != nil {
		t.Fatalf("list: %d %s", w.Code, w.Body)
	}
	first := out.Tenants[0]
	if first.ID != f.TenantA || first.Name != "Alpha" || first.State != "active" || first.Members != 2 || first.Plan == nil || *first.Plan != "plan_a" || first.CreatedAt.IsZero() || first.DeleteAfter != nil {
		t.Errorf("first: %+v", first)
	}
	if out.Tenants[1].DeleteAfter == nil || out.Tenants[1].Members != 1 || out.Tenants[1].Plan != nil {
		t.Errorf("second: %+v", out.Tenants[1])
	}
	for _, tt := range []struct {
		q   string
		ids []int64
	}{
		{"?q=aLp", []int64{f.TenantA}}, {"?q=ADMIN-A%40EXAMPLE.COM", []int64{f.TenantA}},
		{"?q=admin-a%40example.co", nil}, {"?q=lph", nil}, {"?q=%25", nil}, {"?q=_", nil},
		{fmt.Sprintf("?q=%d", f.TenantB), []int64{f.TenantB}}, {"?state=active", []int64{f.TenantA, third}}, {"?state=marked", []int64{f.TenantB}},
	} {
		w, out := get(t, h, tt.q)
		if w.Code != 200 || len(out.Tenants) != len(tt.ids) {
			t.Fatalf("%s: %d %s", tt.q, w.Code, w.Body)
		}
		for i, id := range tt.ids {
			if out.Tenants[i].ID != id {
				t.Errorf("%s: got %d, want %d", tt.q, out.Tenants[i].ID, id)
			}
		}
	}
	w, out = get(t, h, "?limit=2")
	if w.Code != 200 || len(out.Tenants) != 2 || out.Next == nil || *out.Next != f.TenantB {
		t.Fatalf("page: %s", w.Body)
	}
	w, out = get(t, h, fmt.Sprintf("?limit=2&after=%d", *out.Next))
	if w.Code != 200 || len(out.Tenants) != 1 || out.Tenants[0].ID != third || out.Next != nil {
		t.Fatalf("last: %s", w.Body)
	}
	w, out = get(t, authtest.AsOperator(handler(t, pool), f.AdminA.ID, f.TenantA), "")
	if w.Code != 200 || out.Entry || out.Tenants[0].Plan != nil {
		t.Fatalf("defaults: %s", w.Body)
	}
}

func TestListAuditAndFailure(t *testing.T) {
	pool, f, _ := fixture(t)
	h := authtest.AsUser(handler(t, pool, tenants.WithAudit()), auth.User{ID: f.AdminA.ID, Email: "operator@example.com", TenantID: f.TenantA, Operator: true})
	q := "Écho@example.com"
	w, _ := get(t, h, "?q="+url.QueryEscape(q)+"&state=active")
	if w.Code != 200 {
		t.Fatal(w.Body)
	}
	events, err := audit.List(t.Context(), pool, audit.Filter{Action: "admin.tenants.listed"})
	if err != nil || len(events) != 1 {
		t.Fatalf("events: %v %v", events, err)
	}
	e := events[0]
	var changes map[string]struct {
		New any `json:"new"`
	}
	if err := json.Unmarshal(e.Changes, &changes); err != nil {
		t.Fatal(err)
	}
	if changes["q_chars"].New != float64(16) || changes["state"].New != "active" || len(changes) != 2 || strings.Contains(string(e.Changes), q) || e.TenantID != 0 || e.Table != "tenants" || e.RecordID != "*" || e.Actor.ID != f.AdminA.ID || e.Actor.Role != "operator" || e.Actor.Source != "api" {
		t.Errorf("event: %+v", e)
	}
	_, err = pool.Exec(t.Context(), `CREATE FUNCTION refuse_list() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'test write failure'; END $$; CREATE TRIGGER refuse_list BEFORE INSERT ON audit_events FOR EACH ROW EXECUTE FUNCTION refuse_list()`)
	if err != nil {
		t.Fatal(err)
	}
	w, _ = get(t, h, "")
	if w.Code != 503 || strings.Contains(w.Body.String(), "Alpha") || !strings.Contains(w.Body.String(), "Try:") {
		t.Fatalf("failed audit: %d %s", w.Code, w.Body)
	}
}

func TestListRejectsBadParameters(t *testing.T) {
	pool, f, _ := fixture(t)
	h := authtest.AsOperator(handler(t, pool), f.AdminA.ID, f.TenantA)
	for _, q := range []string{"limit=0", "limit=101", "limit=x", "after=-1", "after=x", "state=other", "q=" + strings.Repeat("x", 101)} {
		w, _ := get(t, h, "?"+q)
		if w.Code != 400 || !strings.Contains(w.Body.String(), "Try:") {
			t.Errorf("%s: %d %s", q, w.Code, w.Body)
		}
	}
}

type bearer struct{ user auth.User }

func (b bearer) AuthenticateBearer(ctx context.Context, _ string) (context.Context, auth.User, error) {
	return ctx, b.user, nil
}

func TestListGuard(t *testing.T) {
	pool, f, _ := fixture(t)
	h := handler(t, pool)
	for _, role := range auth.DefaultRoles().Names {
		w, _ := get(t, authtest.AsMember(h, f.AdminA.ID, f.TenantA, role), "")
		if w.Code != 403 {
			t.Errorf("role %s: %d", role, w.Code)
		}
	}
	u := auth.User{ID: f.AdminA.ID, TenantID: f.TenantA, Operator: true}
	r := httptest.NewRequestWithContext(t.Context(), "GET", "/api/admin/tenants", nil)
	r = r.WithContext(auth.ContextWithEntry(auth.WithUser(r.Context(), u), auth.Entry{ID: 1, TenantID: f.TenantB}))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 403 {
		t.Errorf("entry: %d", w.Code)
	}
	a, err := auth.New(pool, auth.WithBearer(bearer{u}))
	if err != nil {
		t.Fatal(err)
	}
	r = httptest.NewRequestWithContext(t.Context(), "GET", "/api/admin/tenants", nil)
	r.Header.Set("Authorization", "Bearer fake")
	w = httptest.NewRecorder()
	a.Middleware()(h).ServeHTTP(w, r)
	if w.Code != 403 {
		t.Errorf("key: %d %s", w.Code, w.Body)
	}
}

func TestListHeadAndEmptyResult(t *testing.T) {
	pool, f, _ := fixture(t)
	h := authtest.AsOperator(handler(t, pool), f.AdminA.ID, f.TenantA)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), "HEAD", "/api/admin/tenants", nil))
	if w.Code != 200 || w.Body.Len() != 0 || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("head: %d %s", w.Code, w.Body)
	}
	events, err := audit.List(t.Context(), pool, audit.Filter{Action: "admin.tenants.listed"})
	if err != nil || len(events) != 0 {
		t.Fatalf("head events: %v %v", events, err)
	}
	w, out := get(t, h, "?q=absent")
	if w.Code != 200 || len(out.Tenants) != 0 || out.Next != nil || !strings.Contains(w.Body.String(), `"tenants":[]`) {
		t.Fatalf("empty: %d %s", w.Code, w.Body)
	}
	w, _ = get(t, h, "")
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(w.Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	if string(raw["next"]) != "null" || string(raw["entry"]) != "false" {
		t.Errorf("fields: %s", w.Body)
	}
	var rows []map[string]json.RawMessage
	if err := json.Unmarshal(raw["tenants"], &rows); err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		for _, key := range []string{"id", "name", "state", "members", "plan", "created_at", "delete_after"} {
			if _, ok := row[key]; !ok {
				t.Errorf("missing field %s", key)
			}
		}
		if string(row["plan"]) != "null" {
			t.Errorf("plan: %s", row["plan"])
		}
	}
}

func TestListWithoutAudit(t *testing.T) {
	pool, f, _ := fixture(t)
	h := authtest.AsOperator(handler(t, pool), f.AdminA.ID, f.TenantA)
	w, out := get(t, h, "")
	if w.Code != 200 || len(out.Tenants) != 3 {
		t.Fatalf("list: %d %s", w.Code, w.Body)
	}
	events, err := audit.List(t.Context(), pool, audit.Filter{Action: "admin.tenants.listed"})
	if err != nil || len(events) != 0 {
		t.Fatalf("events: %v %v", events, err)
	}
	_, err = pool.Exec(t.Context(), `DROP TABLE audit_events CASCADE`)
	if err != nil {
		t.Fatal(err)
	}
	w, _ = get(t, h, "")
	if w.Code != 200 {
		t.Fatalf("list without audit table: %d %s", w.Code, w.Body)
	}
}
