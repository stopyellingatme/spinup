package handlers_test

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	kitmigrations "example.com/todo/api/db/kit"
	"example.com/todo/api/db/migrations"
	"example.com/todo/api/internal/gen"
	"example.com/todo/api/internal/roles"
	"example.com/todo/api/internal/routes"
	"github.com/stopyellingatme/spinup/kit/app"
	"github.com/stopyellingatme/spinup/kit/auth/authtest"
	"github.com/stopyellingatme/spinup/kit/testkit"
)

// TestNoteTenantIsolation proves that the notes of one tenant stay in that
// tenant (ADR 0043 section 5.8). spinup g resource wrote this test.
func TestNoteTenantIsolation(t *testing.T) {
	t.Parallel()
	pool := testkit.DBWithMigrations(t, migrations.FS, testkit.WithKitMigrations(kitmigrations.FS))
	handler := app.New(app.WithRoutes(func(mux *http.ServeMux) {
		routes.Register(mux, routes.Deps{DB: pool})
	})).Handler()
	fixture := authtest.TwoTenants(t, pool, roles.Set)
	memberA := authtest.AsUser(handler, fixture.MemberA)
	adminB := authtest.AsUser(handler, fixture.AdminB)

	// A row of tenant A, and the rows that it refers to.
	var projectID int64
	if err := pool.QueryRow(t.Context(), `INSERT INTO projects (tenant_id, user_id, name) VALUES ($1, $2, 'sample') RETURNING id`, fixture.TenantA, fixture.AdminA.ID).Scan(&projectID); err != nil {
		t.Fatalf("insert a row into projects: %v", err)
	}
	var id int64
	if err := pool.QueryRow(t.Context(), `INSERT INTO notes (tenant_id, user_id, title, project_id) VALUES ($1, $2, 'sample', $3) RETURNING id`, fixture.TenantA, fixture.AdminA.ID, projectID).Scan(&id); err != nil {
		t.Fatalf("insert a row into notes: %v", err)
	}
	path := fmt.Sprintf("/api/notes/%d", id)
	body := fmt.Sprintf(`{"title": "sample", "project_id": %d, "parent_id": null}`, projectID)
	snapshot := func() string {
		t.Helper()
		var data string
		if err := pool.QueryRow(t.Context(), `SELECT to_jsonb(r)::text FROM notes r WHERE id = $1`, id).Scan(&data); err != nil {
			t.Fatalf("read the row of tenant A: %v", err)
		}
		return data
	}
	before := snapshot()

	// Tenant B does not see the row, and cannot read, change, or delete it.
	rec := testkit.Do(t, adminB, http.MethodGet, "/api/notes", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("list of tenant B: status %d, want 200: %s", rec.Code, rec.Body)
	}
	if got := testkit.DecodeJSON[gen.NoteList](t, rec); got.Total != 0 || len(got.Items) != 0 {
		t.Fatalf("list of tenant B: got %+v, want no rows", got)
	}
	for _, method := range []string{http.MethodGet, http.MethodPut, http.MethodDelete} {
		var reqBody io.Reader
		if method == http.MethodPut {
			reqBody = strings.NewReader(body)
		}
		rec := testkit.Do(t, adminB, method, path, reqBody)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("%s by tenant B: status %d, want 404: %s", method, rec.Code, rec.Body)
		}
		if after := snapshot(); after != before {
			t.Fatalf("%s by tenant B changed the row:\n%s\nwant:\n%s", method, after, before)
		}
	}

	// Tenant B cannot refer to a row of tenant A. The other references
	// of each body refer to the rows of tenant B.
	var projectIDB int64
	if err := pool.QueryRow(t.Context(), `INSERT INTO projects (tenant_id, user_id, name) VALUES ($1, $2, 'sample') RETURNING id`, fixture.TenantB, fixture.AdminB.ID).Scan(&projectIDB); err != nil {
		t.Fatalf("insert a row into projects: %v", err)
	}
	for _, tc := range []struct{ field, body string }{
		{"project_id", fmt.Sprintf(`{"title": "sample", "project_id": %d, "parent_id": null}`, projectID)},
		{"parent_id", fmt.Sprintf(`{"title": "sample", "project_id": %d, "parent_id": %d}`, projectIDB, id)},
	} {
		rec := testkit.Do(t, adminB, http.MethodPost, "/api/notes", strings.NewReader(tc.body))
		if rec.Code != http.StatusUnprocessableEntity {
			t.Fatalf("create by tenant B with %s of tenant A: status %d, want 422: %s", tc.field, rec.Code, rec.Body)
		}
	}
	var rowsB int64
	if err := pool.QueryRow(t.Context(), `SELECT count(*) FROM notes WHERE tenant_id = $1`, fixture.TenantB).Scan(&rowsB); err != nil || rowsB != 0 {
		t.Fatalf("rows of tenant B = %d (%v), want 0", rowsB, err)
	}

	// The second member of tenant A lists, reads, and changes the row.
	rec = testkit.Do(t, memberA, http.MethodGet, "/api/notes", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("list of tenant A: status %d, want 200: %s", rec.Code, rec.Body)
	}
	if got := testkit.DecodeJSON[gen.NoteList](t, rec); got.Total != 1 || len(got.Items) != 1 || got.Items[0].Id != id {
		t.Fatalf("list of tenant A: got %+v, want the row %d", got, id)
	}
	rec = testkit.Do(t, memberA, http.MethodGet, path, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("read by tenant A: status %d, want 200: %s", rec.Code, rec.Body)
	}
	if got := testkit.DecodeJSON[gen.Note](t, rec); got.Id != id || got.TenantId == nil || *got.TenantId != fixture.TenantA {
		t.Fatalf("read by tenant A: got %+v, want the row %d of tenant %d", got, id, fixture.TenantA)
	}
	rec = testkit.Do(t, memberA, http.MethodPut, path, strings.NewReader(body))
	if rec.Code != http.StatusOK {
		t.Fatalf("update by tenant A: status %d, want 200: %s", rec.Code, rec.Body)
	}

	// A user with no active tenant gets 401.
	noTenant := authtest.As(handler, fixture.AdminA.ID)
	for _, tc := range []struct{ method, path, body string }{
		{http.MethodGet, "/api/notes", ""},
		{http.MethodPost, "/api/notes", body},
		{http.MethodGet, path, ""},
		{http.MethodPut, path, body},
		{http.MethodDelete, path, ""},
	} {
		var reqBody io.Reader
		if tc.body != "" {
			reqBody = strings.NewReader(tc.body)
		}
		rec := testkit.Do(t, noTenant, tc.method, tc.path, reqBody)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s %s with no tenant: status %d, want 401: %s", tc.method, tc.path, rec.Code, rec.Body)
		}
	}
}
