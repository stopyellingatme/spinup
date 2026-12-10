package connect_test

import (
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stopyellingatme/spinup/kit/crypt"
	"github.com/stopyellingatme/spinup/kit/x/connect"
)

func TestTenantIsolation(t *testing.T) {
	t.Parallel()
	f := newFixture(t, fixtureOptions{})
	ctx := t.Context()
	a := f.tt.TenantA
	f.connect(f.tt.AdminA, "calendar", "fake-account-1")
	inB := f.connect(f.tt.AdminB, "calendar", "fake-account-2")
	before := f.row(inB).JSON
	checks := map[string]error{}
	_, checks["Get"] = f.svc.Get(ctx, a, inB)
	_, checks["Token"] = f.svc.Token(ctx, a, inB)
	_, checks["Header"] = f.svc.Header(ctx, a, inB)
	_, checks["Renew"] = f.svc.Renew(ctx, a, inB, "x")
	_, checks["Remove"] = f.svc.Remove(ctx, a, inB)
	for name, err := range checks {
		if !errors.Is(err, connect.ErrNotFound) || !strings.Contains(err.Error(), "\nTry: ") {
			t.Errorf("%s with an ID of tenant B = %v, want ErrNotFound", name, err)
		}
	}
	admin := f.tt.AdminA
	expectStatus(t, f.do(&admin, "DELETE", connect.SessionPrefix+"connections/"+itoa(inB)), http.StatusNotFound)
	if f.row(inB).JSON != before || f.fake.Calls("/revoke") != 0 {
		t.Error("a call of tenant A changed a row of tenant B")
	}
	if list, _ := f.svc.List(ctx, a); len(list) != 1 || list[0].ID == inB {
		t.Errorf("List of A = %v", list)
	}
	// A row that SQL moves to another tenant does not open.
	execSQL(t, f.pool, `UPDATE connect_connections SET tenant_id = $1 WHERE id = $2`, a, inB)
	if _, err := f.svc.Token(ctx, a, inB); !errors.Is(err, crypt.ErrOpen) {
		t.Errorf("Token of a moved row = %v, want crypt.ErrOpen", err)
	}
	f.clock.Add(time.Hour)
	if _, err := f.svc.Token(ctx, a, inB); !errors.Is(err, crypt.ErrOpen) || f.fake.Calls("/token") != 2 {
		t.Errorf("Token of a moved row past its end = %v, calls %d", err, f.fake.Calls("/token"))
	}
}

type auditRow struct {
	action, kind string
	actor        *int64
	tenant       *int64
	record       string
	changes      string
}

func readAudit(t *testing.T, f *fixture) []auditRow {
	t.Helper()
	rows, err := f.pool.Query(t.Context(), `SELECT action, actor_kind, actor_id, tenant_id, record_id, changes::text FROM audit_events WHERE table_name = 'connect_connections' ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []auditRow
	for rows.Next() {
		var r auditRow
		if err := rows.Scan(&r.action, &r.kind, &r.actor, &r.tenant, &r.record, &r.changes); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	return out
}

// TestAuditEvents covers ADR 0049 section 10.
func TestAuditEvents(t *testing.T) {
	t.Parallel()
	f := newFixture(t, fixtureOptions{opts: []connect.Option{connect.WithAudit()}})
	admin := f.tt.AdminA
	id := f.connect(admin, "calendar", "fake-account-1")
	f.connect(admin, "calendar", "fake-account-1")
	f.clock.Add(time.Hour)
	if _, err := f.svc.Token(t.Context(), f.tt.TenantA, id); err != nil {
		t.Fatal(err)
	}
	f.fake.EndGrant("fake-account-1")
	f.clock.Add(time.Hour)
	if _, err := f.svc.Token(t.Context(), f.tt.TenantA, id); !errors.Is(err, connect.ErrNeedsReconnect) {
		t.Fatal(err)
	}
	expectStatus(t, f.do(&admin, "DELETE", connect.SessionPrefix+"connections/"+itoa(id)), http.StatusOK)
	got := readAudit(t, f)
	want := []struct{ action, kind, changes string }{
		{"connect.connected", "user", `{"reason": "", "status": "active", "provider": "calendar"}`},
		{"connect.reconnected", "user", `{"reason": "", "status": "active", "provider": "calendar"}`},
		{"connect.needs_reconnect", "system", `{"reason": "invalid_grant", "status": "needs_reconnect", "provider": "calendar"}`},
		{"connect.removed", "user", `{"reason": "", "status": "revoked", "provider": "calendar"}`},
	}
	if len(got) != len(want) {
		t.Fatalf("events = %+v, want %d", got, len(want))
	}
	for i, w := range want {
		g := got[i]
		if g.action != w.action || g.kind != w.kind || g.changes != w.changes || g.record != itoa(id) || g.tenant == nil || *g.tenant != f.tt.TenantA {
			t.Errorf("event %d = %+v, want %+v", i, g, w)
		}
		if w.kind == "user" && (g.actor == nil || *g.actor != admin.ID) {
			t.Errorf("event %d has the actor %v, want %d", i, g.actor, admin.ID)
		}
	}
	for _, e := range f.auditEvents() {
		if strings.Contains(e.JSON, "fake-account") || strings.Contains(e.JSON, "sc1.") || strings.Contains(e.JSON, "fake-access") {
			t.Errorf("an event holds the account or a token: %s", e.JSON)
		}
	}
}

// TestAuditInTransaction checks that a failed audit write rolls the change back.
func TestAuditInTransaction(t *testing.T) {
	t.Parallel()
	f := newFixture(t, fixtureOptions{opts: []connect.Option{connect.WithAudit()}})
	admin := f.tt.AdminA
	id := f.connect(admin, "calendar", "fake-account-1")
	execSQL(t, f.pool, `CREATE FUNCTION test_audit_down() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'audit down'; END $$`)
	execSQL(t, f.pool, `CREATE TRIGGER test_audit_down BEFORE INSERT ON audit_events FOR EACH ROW EXECUTE FUNCTION test_audit_down()`)
	if _, err := f.svc.Remove(t.Context(), f.tt.TenantA, id); err == nil {
		t.Fatal("Remove passes with no audit write")
	}
	if r := f.row(id); r.Status != "active" || r.Access == nil {
		t.Errorf("the removal changed the row with no event: %+v", r)
	}
	if code := f.failFlow(admin, "fake-account-2"); code != "store" {
		t.Errorf("a connect with no audit write: %s", code)
	}
	if n := f.count(`SELECT count(*) FROM connect_connections`); n != 1 {
		t.Errorf("%d rows, want 1", n)
	}
	f.fake.EndGrant("fake-account-1")
	f.clock.Add(time.Hour)
	if _, err := f.svc.Token(t.Context(), f.tt.TenantA, id); err == nil || errors.Is(err, connect.ErrNeedsReconnect) {
		t.Errorf("Token with no audit write = %v", err)
	}
	if r := f.row(id); r.Status != "active" {
		t.Errorf("the mark changed the row with no event: %+v", r)
	}
}

func TestNoAuditWithoutOption(t *testing.T) {
	t.Parallel()
	f := newFixture(t, fixtureOptions{})
	id := f.connect(f.tt.AdminA, "calendar", "fake-account-1")
	if _, err := f.svc.Remove(t.Context(), f.tt.TenantA, id); err != nil {
		t.Fatal(err)
	}
	if n := f.count(`SELECT count(*) FROM audit_events WHERE table_name = 'connect_connections'`); n != 0 {
		t.Errorf("%d events with no WithAudit", n)
	}
}

// TestRotator covers ADR 0048 section 8 for the two token columns.
func TestRotator(t *testing.T) {
	t.Parallel()
	f := newFixture(t, fixtureOptions{})
	id := f.connect(f.tt.AdminA, "calendar", "fake-account-1")
	first, err := f.svc.Token(t.Context(), f.tt.TenantA, id)
	if err != nil {
		t.Fatal(err)
	}
	both := keyring(t, "k2:"+testKey(2)+",k1:"+testKey(1))
	if err := crypt.Command(both, f.svc.Rotator())(t.Context(), []string{"rotate"}); err != nil {
		t.Fatal(err)
	}
	r := f.row(id)
	if !strings.HasPrefix(*r.Access, "sc1.k2.") || !strings.HasPrefix(*r.Refresh, "sc1.k2.") {
		t.Fatalf("the columns after the rotation: %s", r.JSON)
	}
	f.keys = keyring(t, "k2:"+testKey(2))
	svc := f.service(f.pool)
	if tok, err := svc.Token(t.Context(), f.tt.TenantA, id); err != nil || tok != first {
		t.Errorf("Token with the new key = %v", err)
	}
	f.clock.Add(time.Hour)
	if tok, err := svc.Token(t.Context(), f.tt.TenantA, id); err != nil || tok == first {
		t.Errorf("a refresh with the new key = %v", err)
	}
	if name := f.svc.Rotator().Name(); name == "" {
		t.Error("the rotator has no name")
	}
}
