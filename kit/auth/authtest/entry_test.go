package authtest

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/stopyellingatme/spinup/kit/auth"
	"github.com/stopyellingatme/spinup/kit/internal/packsql"
	"github.com/stopyellingatme/spinup/kit/testkit"
)

func TestAsEntry(t *testing.T) {
	if os.Getenv("DATABASE_URL") == "" {
		t.Skip()
	}
	pool := testkit.DBWithMigrations(t, fstest.MapFS{}, testkit.WithKitMigrations(packsql.Kit(t, "auth")))
	roles := auth.DefaultRoles()
	f := TwoTenants(t, pool, roles)
	if _, err := pool.Exec(t.Context(), `UPDATE users SET operator=true WHERE id=$1`, f.AdminA.ID); err != nil {
		t.Fatal(err)
	}
	a, err := auth.New(pool, auth.WithEntry(), auth.WithEvents(func(context.Context, auth.Execer, auth.Event) error { return nil }))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close(context.Background()) })
	if _, err := pool.Exec(t.Context(), `CREATE TABLE records(tenant_id bigint NOT NULL REFERENCES tenants(id), label text NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `INSERT INTO records VALUES($1,'alpha'),($2,'beta')`, f.TenantA, f.TenantB); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	a.Routes(mux)
	mux.Handle("/api/records", a.RequireUser(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, _ := auth.UserFrom(r.Context())
		entry, ok := auth.EntryFrom(r.Context())
		if !ok || u.Operator || u.Role != roles.Admin || entry.OperatorID != f.AdminA.ID {
			t.Errorf("entry user = %+v, entry = %+v", u, entry)
		}
		var label string
		if err := pool.QueryRow(r.Context(), `SELECT label FROM records WHERE tenant_id=$1`, u.TenantID).Scan(&label); err != nil {
			t.Error(err)
		}
		_, _ = w.Write([]byte(label))
	})))
	handler := a.Middleware()(mux)
	for _, write := range []bool{false, true} {
		for _, target := range []struct {
			id    int64
			label string
		}{{f.TenantA, "alpha"}, {f.TenantB, "beta"}} {
			cookie := AsEntry(t, &f, f.AdminA, target.id, write)
			method := "GET"
			if write {
				method = "POST"
			}
			req := httptest.NewRequestWithContext(t.Context(), method, "http://example.com/api/records", nil)
			req.AddCookie(cookie)
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != 200 || strings.TrimSpace(rec.Body.String()) != target.label {
				t.Fatalf("entry records = %d %s", rec.Code, rec.Body)
			}
		}
	}
}
