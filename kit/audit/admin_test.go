package audit_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/stopyellingatme/spinup/kit/audit"
	"github.com/stopyellingatme/spinup/kit/auth"
	"github.com/stopyellingatme/spinup/kit/auth/authtest"
	"github.com/stopyellingatme/spinup/kit/internal/packsql"
	"github.com/stopyellingatme/spinup/kit/testkit"
)

func TestAdminHandlerListsAndRecords(t *testing.T) {
	if os.Getenv("DATABASE_URL") == "" {
		t.Skip()
	}
	pool := testkit.DBWithMigrations(t, fstest.MapFS{}, testkit.WithKitMigrations(packsql.Kit(t, "auth", "audit")))
	f := authtest.TwoTenants(t, pool, auth.DefaultRoles())
	for _, id := range []int64{f.TenantA, f.TenantB, 0} {
		if err := audit.Record(t.Context(), pool, audit.Event{Action: "test.read", Table: "examples", RecordID: "1", TenantID: id}); err != nil {
			t.Fatal(err)
		}
	}
	a, err := auth.New(pool)
	if err != nil {
		t.Fatal(err)
	}
	h := authtest.AsUser(a.RequireOperator(audit.AdminHandler(pool)), auth.User{ID: f.AdminA.ID, Email: "operator@example.com", TenantID: f.TenantA, Operator: true})
	seen := make(map[int64]bool)
	for i, tt := range []struct {
		query  string
		count  int
		tenant int64
	}{
		{"?action=test.read", 3, 0}, {"?tenant_id=&action=test.read", 3, 0}, {fmt.Sprintf("?action=test.read&tenant_id=%d", f.TenantA), 1, f.TenantA},
	} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), "GET", "/api/admin/audit"+tt.query, nil))
		var out struct {
			Events []audit.Event `json:"events"`
		}
		if w.Code != 200 {
			t.Fatalf("list: %d %s", w.Code, w.Body)
		}
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		if len(out.Events) != tt.count {
			t.Fatalf("list: %s", w.Body)
		}
		if tt.tenant != 0 {
			for _, e := range out.Events {
				if e.TenantID != tt.tenant {
					t.Errorf("foreign event: %+v", e)
				}
			}
		}
		listed, err := audit.List(t.Context(), pool, audit.Filter{Action: "admin.audit.listed"})
		if err != nil || len(listed) != i+1 {
			t.Fatalf("listed: %v %v", listed, err)
		}
		e := listed[0]
		if seen[e.ID] {
			t.Fatalf("request %d reused event ID %d", i+1, e.ID)
		}
		seen[e.ID] = true
		var changes map[string]struct {
			New *int64 `json:"new"`
		}
		if err := json.Unmarshal(e.Changes, &changes); err != nil {
			t.Fatal(err)
		}
		v, ok := changes["tenant_id"]
		if !ok || (tt.tenant == 0 && v.New != nil) || (tt.tenant != 0 && (v.New == nil || *v.New != tt.tenant)) || e.TenantID != 0 || e.Table != "audit_events" || e.RecordID != "*" || e.Actor.ID != f.AdminA.ID || e.Actor.Email != "operator@example.com" || e.Actor.Role != "operator" {
			t.Errorf("event: %+v", e)
		}
	}
	_, err = pool.Exec(t.Context(), `CREATE FUNCTION refuse_admin_list() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'test write failure'; END $$; CREATE TRIGGER refuse_admin_list BEFORE INSERT ON audit_events FOR EACH ROW EXECUTE FUNCTION refuse_admin_list()`)
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), "GET", "/api/admin/audit", nil))
	if w.Code != 503 || strings.Contains(w.Body.String(), "test.read") || !strings.Contains(w.Body.String(), "Try:") {
		t.Fatalf("failed audit: %d %s", w.Code, w.Body)
	}
}

func TestAdminHandlerFilters(t *testing.T) {
	if os.Getenv("DATABASE_URL") == "" {
		t.Skip()
	}
	pool := testkit.DBWithMigrations(t, fstest.MapFS{}, testkit.WithKitMigrations(packsql.Kit(t, "auth", "audit")))
	f := authtest.TwoTenants(t, pool, auth.DefaultRoles())
	var ids [3]int64
	for i, row := range []struct {
		table, record, email, at string
		tenant                   int64
	}{
		{"examples", "one", "actor@example.com", "2025-01-01T00:00:00Z", f.TenantA},
		{"other", "two", "other@example.com", "2035-01-01T00:00:00Z", f.TenantB},
		{"other", "three", "other@example.com", "2045-01-01T00:00:00Z", f.TenantB},
	} {
		err := pool.QueryRow(t.Context(), `INSERT INTO audit_events
			(occurred_at, action, table_name, record_id, tenant_id, actor_kind, actor_email, source)
			VALUES ($1::timestamptz, 'test.filtered', $2, $3, $4, 'user', $5, 'api') RETURNING id`,
			row.at, row.table, row.record, row.tenant, row.email).Scan(&ids[i])
		if err != nil {
			t.Fatal(err)
		}
	}
	h := authtest.AsOperator(audit.AdminHandler(pool), f.AdminA.ID, f.TenantA)
	for _, tt := range []struct {
		query string
		want  [3]bool
	}{
		{"table=examples", [3]bool{true, false, false}},
		{"record_id=one", [3]bool{true, false, false}},
		{"actor_email=actor%40example.com", [3]bool{true, false, false}},
		{"since=2030-01-01T00:00:00Z", [3]bool{false, true, true}},
		{"until=2040-01-01T00:00:00Z", [3]bool{true, true, false}},
		{fmt.Sprintf("tenant_id=%d", f.TenantA), [3]bool{true, false, false}},
	} {
		t.Run(tt.query, func(t *testing.T) {
			w := httptest.NewRecorder()
			h.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), "GET", "/api/admin/audit?"+tt.query, nil))
			var out struct {
				Events []audit.Event `json:"events"`
			}
			if w.Code != 200 {
				t.Fatalf("filter: %d %s", w.Code, w.Body)
			}
			if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
				t.Fatal(err)
			}
			got := make(map[int64]bool)
			for _, e := range out.Events {
				got[e.ID] = true
			}
			for i, id := range ids {
				if got[id] != tt.want[i] {
					t.Errorf("event %d: got %t, want %t", id, got[id], tt.want[i])
				}
			}
		})
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), "GET", "/api/admin/audit?action=test.filtered&limit=1&offset=1", nil))
	var page struct {
		Events []audit.Event `json:"events"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	if w.Code != 200 || len(page.Events) != 1 || page.Events[0].ID != ids[1] {
		t.Errorf("page: %d %s", w.Code, w.Body)
	}
	for _, query := range []string{"tenant_id=-1", "tenant_id=0", "tenant_id=x", "limit=x", "limit=201", "limit=-1", "offset=-1", "offset=10001", "since=x", "until=x"} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), "GET", "/api/admin/audit?"+query, nil))
		if w.Code != 400 || !strings.Contains(w.Body.String(), "Try:") {
			t.Errorf("%s: %d %s", query, w.Code, w.Body)
		}
	}
}

type adminBearer struct{ user auth.User }

func (b adminBearer) AuthenticateBearer(ctx context.Context, _ string) (context.Context, auth.User, error) {
	return ctx, b.user, nil
}

func TestAdminHandlerGuard(t *testing.T) {
	if os.Getenv("DATABASE_URL") == "" {
		t.Skip()
	}
	pool := testkit.DBWithMigrations(t, fstest.MapFS{}, testkit.WithKitMigrations(packsql.Kit(t, "auth", "audit")))
	f := authtest.TwoTenants(t, pool, auth.DefaultRoles())
	a, err := auth.New(pool, auth.WithBearer(adminBearer{auth.User{ID: f.AdminA.ID, TenantID: f.TenantA, Operator: true}}))
	if err != nil {
		t.Fatal(err)
	}
	h := a.RequireOperator(audit.AdminHandler(pool))
	for _, role := range auth.DefaultRoles().Names {
		w := httptest.NewRecorder()
		authtest.AsMember(h, f.AdminA.ID, f.TenantA, role).ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), "GET", "/api/admin/audit", nil))
		if w.Code != 403 {
			t.Errorf("role %s: %d", role, w.Code)
		}
	}
	r := httptest.NewRequestWithContext(t.Context(), "GET", "/api/admin/audit", nil)
	r = r.WithContext(auth.ContextWithEntry(auth.WithUser(r.Context(), auth.User{ID: f.AdminA.ID, Operator: true}), auth.Entry{ID: 1, TenantID: f.TenantB}))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 403 {
		t.Errorf("entry: %d", w.Code)
	}
	r = httptest.NewRequestWithContext(t.Context(), "GET", "/api/admin/audit", nil)
	r.Header.Set("Authorization", "Bearer fake")
	w = httptest.NewRecorder()
	a.Middleware()(h).ServeHTTP(w, r)
	if w.Code != 403 {
		t.Errorf("key: %d %s", w.Code, w.Body)
	}
}

func TestAdminHandlerHeadAndEmptyResult(t *testing.T) {
	if os.Getenv("DATABASE_URL") == "" {
		t.Skip()
	}
	pool := testkit.DBWithMigrations(t, fstest.MapFS{}, testkit.WithKitMigrations(packsql.Kit(t, "auth", "audit")))
	h := audit.AdminHandler(pool)
	for _, method := range []string{"HEAD", "OPTIONS"} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), method, "/api/admin/audit", nil))
		if w.Code != 200 || w.Body.Len() != 0 || w.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("%s: %d %s", method, w.Code, w.Body)
		}
	}
	events, err := audit.List(t.Context(), pool, audit.Filter{Action: "admin.audit.listed"})
	if err != nil || len(events) != 0 {
		t.Fatalf("head events: %v %v", events, err)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), "GET", "/api/admin/audit?action=absent", nil))
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"events":[]`) {
		t.Fatalf("empty: %d %s", w.Code, w.Body)
	}
}
