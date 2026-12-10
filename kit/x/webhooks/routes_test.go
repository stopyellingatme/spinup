package webhooks_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/stopyellingatme/spinup/kit/auth"
	"github.com/stopyellingatme/spinup/kit/auth/authtest"
	"github.com/stopyellingatme/spinup/kit/x/webhooks"
)

type listJSON struct {
	Events       []map[string]any `json:"events"`
	NextBeforeID *int64           `json:"next_before_id"`
}

type admin struct {
	t        *testing.T
	f        *fixture
	operator http.Handler
	member   http.Handler
}

func newAdmin(t *testing.T, pool *pgxpool.Pool, f *fixture) *admin {
	t.Helper()
	a, err := auth.New(pool, auth.WithSecureCookie(false))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close(context.Background()) })
	fx := authtest.TwoTenants(t, pool, auth.Roles{Names: []string{"owner", "viewer"}, Admin: "owner", Default: "viewer"})
	mux := http.NewServeMux()
	f.m.Routes(a)(mux)
	return &admin{t: t, f: f,
		operator: authtest.AsOperator(mux, fx.AdminA.ID, fx.TenantA),
		member:   authtest.AsMember(mux, fx.AdminA.ID, fx.TenantA, "owner")}
}

func (a *admin) do(h http.Handler, method, path, body string) *httptest.ResponseRecorder {
	a.t.Helper()
	r := httptest.NewRequestWithContext(a.t.Context(), method, path, strings.NewReader(body))
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func (a *admin) list(query string) listJSON {
	a.t.Helper()
	w := a.do(a.operator, http.MethodGet, "/api/admin/webhooks"+query, "")
	if w.Code != http.StatusOK {
		a.t.Fatalf("list %s: %d %s", query, w.Code, w.Body)
	}
	if w.Header().Get("Cache-Control") != "no-store" {
		a.t.Errorf("Cache-Control = %q", w.Header().Get("Cache-Control"))
	}
	var out listJSON
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		a.t.Fatal(err)
	}
	return out
}

func ids(l listJSON) []int64 {
	out := make([]int64, 0, len(l.Events))
	for _, e := range l.Events {
		out = append(out, int64(e["id"].(float64)))
	}
	return out
}

func TestAdminRoutes(t *testing.T) {
	t.Parallel()
	pool := hooksDB(t)
	f := newFixture(t, pool, webhooks.Binding{Default: func(context.Context, pgx.Tx, webhooks.Event) error {
		return webhooks.Fail("row_upsert", "the upsert of the row failed", nil)
	}}, webhooks.WithMaxAttempts(1))
	a := newAdmin(t, pool, f)
	for i := range 210 {
		f.postOK(body("item_created", "evt_"+strconv.Itoa(i), "secret_field", "payload-fragment"))
	}
	f.run()
	exec(t, pool, `UPDATE webhook_events SET status = 'done', last_error_code = '', last_error = '' WHERE id > (SELECT min(id) + 4 FROM webhook_events)`)
	tenant := int64(count(t, pool, `INSERT INTO tenants (name) VALUES ('Tenant C') RETURNING id`))
	exec(t, pool, `UPDATE webhook_events SET tenant_id = $1 WHERE id IN (SELECT id FROM webhook_events ORDER BY id LIMIT 2)`, tenant)
	all := rows(t, pool)

	t.Run("a member gets 403", func(t *testing.T) {
		for _, c := range []struct{ method, path, body string }{
			{http.MethodGet, "/api/admin/webhooks", ""},
			{http.MethodPost, "/api/admin/webhooks/" + itoa(all[0].ID) + "/replay", `{"force":false}`},
		} {
			if w := a.do(a.member, c.method, c.path, c.body); w.Code != http.StatusForbidden {
				t.Errorf("%s %s: %d, want 403", c.method, c.path, w.Code)
			}
		}
	})
	t.Run("the list and its paging", func(t *testing.T) {
		l := a.list("")
		if len(l.Events) != 50 || l.NextBeforeID == nil || ids(l)[0] != all[len(all)-1].ID || ids(l)[49] != *l.NextBeforeID {
			t.Fatalf("default page: %d events, next %v", len(l.Events), l.NextBeforeID)
		}
		l = a.list("?limit=500")
		if len(l.Events) != 200 {
			t.Fatalf("limit 500: %d events, want at most 200", len(l.Events))
		}
		next := a.list("?limit=200&before_id=" + itoa(*l.NextBeforeID))
		if len(next.Events) != 10 || next.NextBeforeID != nil || ids(next)[9] != all[0].ID {
			t.Fatalf("second page: %d events, next %v", len(next.Events), next.NextBeforeID)
		}
		if got := a.list("?status=failed"); len(got.Events) != 5 {
			t.Errorf("status failed: %d events, want 5", len(got.Events))
		}
		if got := a.list("?tenant_id=" + itoa(tenant)); len(got.Events) != 2 {
			t.Errorf("tenant: %d events, want 2", len(got.Events))
		}
		if got := a.list("?source=other"); len(got.Events) != 0 {
			t.Errorf("source other: %d events, want 0", len(got.Events))
		}
		if got := a.list("?source=test&status=done&limit=3"); len(got.Events) != 3 {
			t.Errorf("source and status: %d events, want 3", len(got.Events))
		}
		for _, q := range []string{"?status=lost", "?source=Bad-Name", "?tenant_id=x", "?before_id=-1", "?limit=0", "?limit=x"} {
			w := a.do(a.operator, http.MethodGet, "/api/admin/webhooks"+q, "")
			if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "Try: ") {
				t.Errorf("%s: %d %s, want 400 with a Try: line", q, w.Code, w.Body)
			}
		}
	})
	t.Run("the fields of one event", func(t *testing.T) {
		l := a.list("?status=failed&limit=1")
		e := l.Events[0]
		want := []string{"id", "source", "type", "key", "tenant_id", "status", "attempts", "last_error_code", "last_error", "has_payload", "received_at", "processed_at"}
		if len(e) != len(want) {
			t.Errorf("fields = %v, want %v", e, want)
		}
		for _, k := range want {
			if _, ok := e[k]; !ok {
				t.Errorf("no field %s in %v", k, e)
			}
		}
		if e["last_error_code"] != "row_upsert" || e["last_error"] != "the upsert of the row failed" || e["has_payload"] != true || e["status"] != "failed" {
			t.Errorf("event = %v", e)
		}
		raw := a.do(a.operator, http.MethodGet, "/api/admin/webhooks?limit=200", "").Body.String()
		if strings.Contains(raw, "payload-fragment") {
			t.Error("the list holds a payload")
		}
	})
	t.Run("the replay route", func(t *testing.T) {
		replay := func(id int64, body string) int {
			return a.do(a.operator, http.MethodPost, "/api/admin/webhooks/"+itoa(id)+"/replay", body).Code
		}
		failed, done := all[0].ID, all[len(all)-1].ID
		if code := replay(failed, `{"force":false}`); code != http.StatusNoContent {
			t.Errorf("replay of a failed event = %d, want 204", code)
		}
		if code := replay(failed, ""); code != http.StatusConflict {
			t.Errorf("replay of a pending event = %d, want 409", code)
		}
		if code := replay(done, `{"force":false}`); code != http.StatusConflict {
			t.Errorf("replay of a done event = %d, want 409", code)
		}
		if code := replay(done, `{"force":true}`); code != http.StatusNoContent {
			t.Errorf("forced replay of a done event = %d, want 204", code)
		}
		if code := replay(999999, `{"force":true}`); code != http.StatusNotFound {
			t.Errorf("replay of an unknown event = %d, want 404", code)
		}
		if code := replay(all[1].ID, `{"force":false,"extra":1}`); code != http.StatusBadRequest {
			t.Errorf("replay with an unknown field = %d, want 400", code)
		}
		exec(t, pool, `UPDATE webhook_events SET payload = NULL WHERE id = $1`, all[2].ID)
		w := a.do(a.operator, http.MethodPost, "/api/admin/webhooks/"+itoa(all[2].ID)+"/replay", `{"force":true}`)
		if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "Try: ") {
			t.Errorf("replay of an event with no payload = %d %s, want 409 with a Try: line", w.Code, w.Body)
		}
	})
}

func TestCommand(t *testing.T) {
	t.Parallel()
	pool := hooksDB(t)
	f := newFixture(t, pool, webhooks.Binding{Default: handled(&calls{})})
	f.postOK(body("item_created", "evt_1", "field", "value-one"))
	f.postOK(body("item_archived", "evt_2"))
	f.run()
	f.postOK(body("item_created", "evt_3"))
	list := rows(t, pool)
	first, second, third := itoa(list[0].ID), itoa(list[1].ID), itoa(list[2].ID)

	out, err := f.command("list")
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 3 || lines[0] != third+"\ttest\titem_created\tpending\t0\t2026-12-10T12:00:00Z" ||
		lines[2] != first+"\ttest\titem_created\tdone\t1\t2026-12-10T12:00:00Z" {
		t.Fatalf("list = %q", out)
	}
	if out, _ := f.command("list", "--status", "done", "--source", "test", "--limit", "1"); strings.Count(out, "\n") != 1 || !strings.HasPrefix(out, second+"\t") {
		t.Errorf("list with filters = %q", out)
	}

	out, err = f.command("show", first)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"id\t" + first + "\n", "source\ttest\n", "type\titem_created\n", "key\tevt_1\n", "tenant_id\t-\n", "status\tdone\n",
		"attempts\t1\n", "last_error_code\t-\n", "has_payload\ttrue\n", "received_at\t2026-12-10T12:00:00Z\n", "processed_at\t2026-12-10T12:00:00Z\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("show has no %q: %s", want, out)
		}
	}
	if strings.Contains(out, "value-one") {
		t.Error("show without --payload writes the payload")
	}
	out, err = f.command("show", first, "--payload")
	if err != nil || !strings.HasSuffix(strings.TrimSpace(out), string(body("item_created", "evt_1", "field", "value-one"))) {
		t.Fatalf("show --payload = %q, %v", out, err)
	}

	if _, err := f.command("replay", first); err == nil {
		t.Error("replay of a done event with no --force passed")
	} else {
		wantTry(t, err)
	}
	if out, err := f.command("replay", first, "--force"); err != nil || out != "replayed "+first+"\n" {
		t.Errorf("replay --force = %q, %v", out, err)
	}
	if out, err := f.command("replay", "--force", third); err != nil || out != "replayed "+third+"\n" {
		t.Errorf("replay --force of a pending event = %q, %v", out, err)
	}
	f.run()

	f.clock.Add(31 * 24 * time.Hour)
	if out, err := f.command("prune", "--before", "720h"); err != nil || out != "pruned 3 payloads\n" {
		t.Errorf("prune = %q, %v", out, err)
	}
	for _, args := range [][]string{{"show", first, "--payload"}, {"replay", first, "--force"}} {
		_, err := f.command(args...)
		wantTry(t, err)
		if !strings.Contains(err.Error(), "payload") {
			t.Errorf("%v: %v, want an error that names the payload", args, err)
		}
	}

	if out, err := f.command("urls"); err != nil || out != "test\thttps://hooks.example.test/api/webhooks/test\n" {
		t.Errorf("urls = %q, %v", out, err)
	}

	for _, args := range [][]string{
		{}, {"nope"}, {"show"}, {"show", "x"}, {"show", "999999"}, {"replay"}, {"replay", "999999"},
		{"prune"}, {"prune", "--before", "x"}, {"prune", "--before", "-1h"}, {"list", "--status", "lost"},
		{"list", "--limit", "0"}, {"list", "extra"}, {"urls", "extra"},
	} {
		_, err := f.command(args...)
		wantTry(t, err)
	}
}
