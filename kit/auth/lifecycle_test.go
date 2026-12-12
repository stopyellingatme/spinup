package auth

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/stopyellingatme/spinup/kit/db"
	"github.com/stopyellingatme/spinup/kit/internal/packsql"
	"github.com/stopyellingatme/spinup/kit/testkit"
)

var lifecycleDate = time.Date(2027, 1, 5, 1, 0, 0, 0, time.FixedZone("test", 2*60*60))

func setTenantState(t *testing.T, f *fixture, tenant int64, state string) {
	t.Helper()
	exec(t, f.pool, `UPDATE tenants SET state=$2, delete_after=$3,
 removing_at=CASE WHEN $2='removing' THEN now() ELSE NULL END WHERE id=$1`, tenant, state, lifecycleDate)
}

func TestLifecycleMigration(t *testing.T) {
	requireDB(t)
	kit := packsql.Before(packsql.Kit(t, "auth"), "00028")
	if _, ok := kit["00027_tenant_lifecycle.sql"]; !ok {
		t.Fatal("the auth pack lacks migration 00027")
	}
	pool := testkit.DBWithMigrations(t, fstest.MapFS{}, testkit.WithKitMigrations(packsql.Before(kit, "00027")))
	columns := queryInt(t, pool, `SELECT count(*) FROM information_schema.columns WHERE table_name='tenants'`)
	m, err := db.NewMigrator(testkit.URL(t, pool), fstest.MapFS{}, db.WithKitMigrations(kit), db.WithOutput(io.Discard))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close() })
	if err := m.KitUp(t.Context()); err != nil {
		t.Fatal(err)
	}
	if n := queryInt(t, pool, `SELECT count(*) FROM information_schema.columns WHERE table_name='tenants'`); n != columns {
		t.Fatal("00027 changed the tenant columns")
	}
	tenant := queryInt(t, pool, `INSERT INTO tenants(name) VALUES ('Synthetic tenant') RETURNING id`)
	export := queryInt(t, pool, `INSERT INTO tenant_exports(tenant_id,requested_by) VALUES ($1,'user:1') RETURNING id`, tenant)
	fail := func(code, sql string, args ...any) {
		t.Helper()
		_, err := pool.Exec(t.Context(), sql, args...)
		if pgCode(err) != code {
			t.Fatalf("%s: got %v, want %s", sql, err, code)
		}
	}
	if n := queryInt(t, pool, `SELECT count(*) FROM tenant_exports WHERE id=$1 AND state='queued' AND error IS NULL AND created_at IS NOT NULL`, export); n != 1 {
		t.Fatal("the export defaults differ")
	}
	if n := queryInt(t, pool, `SELECT count(*) FROM pg_constraint WHERE conrelid='tenant_exports'::regclass AND conname='tenant_exports_tenant_id_id_key' AND contype='u'`); n != 1 {
		t.Fatal("exports lack the tenant and ID constraint")
	}
	fail("23505", `INSERT INTO tenant_exports(tenant_id,requested_by) VALUES ($1,'user:2')`, tenant)
	exec(t, pool, `UPDATE tenant_exports SET state='running' WHERE id=$1`, export)
	fail("23505", `INSERT INTO tenant_exports(tenant_id,requested_by) VALUES ($1,'user:2')`, tenant)
	fail("23514", `UPDATE tenant_exports SET state='invalid' WHERE id=$1`, export)
	fail("23514", `UPDATE tenant_exports SET error='invalid' WHERE id=$1`, export)
	for _, state := range []string{"ready", "failed"} {
		exec(t, pool, `UPDATE tenant_exports SET state=$2, error='too_large' WHERE id=$1`, export, state)
	}
	exec(t, pool, `UPDATE tenant_exports SET error='failed' WHERE id=$1`, export)
	exec(t, pool, `INSERT INTO tenant_exports(tenant_id,requested_by) VALUES ($1,'command:test')`, tenant)
	fail("23505", `INSERT INTO tenant_exports(tenant_id,requested_by,state) VALUES ($1,'user:2','running')`, tenant)
	exec(t, pool, `INSERT INTO tenant_export_parts(export_id,seq,data) VALUES ($1,0,'\x01')`, export)
	fail("23505", `INSERT INTO tenant_export_parts(export_id,seq,data) VALUES ($1,0,'\x01')`, export)
	fail("23514", `INSERT INTO tenant_export_parts(export_id,seq,data) VALUES ($1,1,''::bytea)`, export)
	fail("23514", `INSERT INTO tenant_export_parts(export_id,seq,data) VALUES ($1,1,decode(repeat('00',1048577),'hex'))`, export)
	exec(t, pool, `INSERT INTO tenant_export_parts(export_id,seq,data) VALUES ($1,1,decode(repeat('00',1048576),'hex'))`, export)
	exec(t, pool, `INSERT INTO tenant_removal_skips(tenant_id,hook,reason,skipped_by) VALUES ($1,'test.hook','Synthetic reason','command:test')`, tenant)
	fail("23505", `INSERT INTO tenant_removal_skips(tenant_id,hook,reason,skipped_by) VALUES ($1,'test.hook','Synthetic reason','command:test')`, tenant)
	for _, table := range []string{"tenant_exports", "tenant_removal_skips"} {
		if n := queryInt(t, pool, `SELECT count(*) FROM pg_constraint WHERE conrelid=$1::regclass AND contype='f' AND confrelid='tenants'::regclass AND confdeltype='c'`, table); n != 1 {
			t.Fatalf("%s lacks a cascade", table)
		}
	}
	if n := queryInt(t, pool, `SELECT count(*) FROM pg_constraint WHERE conrelid='tenant_removals'::regclass AND contype='f'`); n != 0 {
		t.Fatal("tenant_removals has a foreign key")
	}
	exec(t, pool, `INSERT INTO tenant_removals(tenant_id,removed_at) VALUES ($1,now())`, tenant)
	exec(t, pool, `DELETE FROM tenants WHERE id=$1`, tenant)
	for _, table := range []string{"tenant_exports", "tenant_export_parts", "tenant_removal_skips"} {
		if n := queryInt(t, pool, `SELECT count(*) FROM `+table); n != 0 {
			t.Fatalf("%s kept %d rows", table, n)
		}
	}
	if n := queryInt(t, pool, `SELECT count(*) FROM tenant_removals WHERE tenant_id=$1`, tenant); n != 1 {
		t.Fatal("removal record did not survive")
	}
	if err := m.KitDown(t.Context()); err != nil {
		t.Fatal(err)
	}
	if n := queryInt(t, pool, `SELECT count(*) FROM information_schema.tables WHERE table_name IN ('tenant_exports','tenant_export_parts','tenant_removal_skips','tenant_removals')`); n != 0 {
		t.Fatal("Down kept lifecycle tables")
	}
	if n := queryInt(t, pool, `SELECT count(*) FROM information_schema.columns WHERE table_name='tenants'`); n != columns {
		t.Fatal("Down changed the tenant columns")
	}
}

func assertMarked(t *testing.T, f *fixture, req request) {
	t.Helper()
	res := f.do(t, req)
	wantProblem(t, "marked write", res, http.StatusForbidden, "This tenant is marked for removal on 2027-01-04. Try: cancel the removal in the settings, or export the data.")
	if !strings.HasSuffix(problemOf(t, res).Type, "tenant_marked") || res.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("marked problem: %s", res.Body)
	}
}

func TestLifecycleMarkedSession(t *testing.T) {
	f := newFixture(t, WithIdleTimeout(time.Hour))
	f.register(t, "reader@example.com")
	tenant, _ := f.personalTenant(t, f.userID(t, "reader@example.com"))
	setTenantState(t, f, tenant, "marked")
	_, cookie := f.login(t, "reader@example.com")
	base := f.handler
	f.handler = f.auth.Middleware()(f.auth.RequireUser(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })))
	for _, method := range []string{"GET", "HEAD", "OPTIONS"} {
		if res := f.do(t, request{method: method, path: "/api/record", cookie: cookie}); res.Code != 204 {
			t.Fatalf("%s: %d %s", method, res.Code, res.Body)
		}
	}
	trace := f.traced(t)
	for _, method := range []string{"POST", "PUT", "PATCH", "DELETE"} {
		assertMarked(t, f, request{method: method, path: "/api/record", cookie: cookie})
		if queries := trace.take(); len(queries) != 1 || queries[0] != findSessionSQL {
			t.Fatalf("session refusal queries: %v", queries)
		}
	}
	for _, path := range []string{"/api/tenant/delete", "/api/tenant/exports"} {
		for _, method := range []string{"POST", "DELETE"} {
			if res := f.do(t, request{method: method, path: path, cookie: cookie}); res.Code != 204 {
				t.Fatalf("allowed %s %s: %d %s", method, path, res.Code, res.Body)
			}
		}
		assertMarked(t, f, request{method: "POST", path: path + "/other", cookie: cookie})
	}
	f.handler = base
	team := f.newTeam(t, "Synthetic team")
	exec(t, f.pool, `INSERT INTO memberships(tenant_id,user_id,role) VALUES ($1,$2,$3)`, team, f.userID(t, "reader@example.com"), f.auth.roles.Admin)
	switched := f.switchTenant(t, cookie, map[string]any{"tenant_id": team})
	if switched.Code != http.StatusOK {
		t.Fatalf("switch: %d %s", switched.Code, switched.Body)
	}
	cookie = f.enter(t, sessionCookie(switched).Value, tenant)
	if res := f.do(t, request{method: "POST", path: "/api/auth/logout", cookie: cookie}); res.Code != 204 {
		t.Fatalf("sign-out: %d %s", res.Code, res.Body)
	}
}

func TestLifecycleBearer(t *testing.T) {
	var user User
	resolver := fakeBearer(func(ctx context.Context, _ string) (context.Context, User, error) { return ctx, user, nil })
	f := newFixture(t, WithBearer(resolver))
	cookie := f.register(t, "key@example.com")
	tenant, _ := f.personalTenant(t, f.userID(t, "key@example.com"))
	user = User{ID: f.userID(t, "key@example.com"), TenantID: tenant, Email: "key@example.com", Role: f.auth.roles.Admin}
	setTenantState(t, f, tenant, "marked")
	f.handler = f.auth.Middleware()(f.auth.RequireUser(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })))
	trace := f.traced(t)
	for _, method := range []string{"GET", "HEAD", "OPTIONS"} {
		res := f.do(t, request{method: method, path: "/api/record", cookie: cookie, headers: map[string]string{"Authorization": "Bearer synthetic"}})
		if res.Code != 204 {
			t.Fatalf("read: %d %s", res.Code, res.Body)
		}
		if queries := trace.take(); len(queries) != 0 {
			t.Fatalf("bearer read queried the database: %v", queries)
		}
	}
	for _, method := range []string{"POST", "PUT", "PATCH", "DELETE"} {
		assertMarked(t, f, request{method: method, path: "/api/record", headers: map[string]string{"Authorization": "Bearer synthetic"}})
		if queries := trace.take(); len(queries) != 1 {
			t.Fatalf("bearer write queries: %v", queries)
		}
	}
}

func TestLifecycleRemovingSession(t *testing.T) {
	f := newFixture(t)
	cookie := f.register(t, "removed@example.com")
	user := f.userID(t, "removed@example.com")
	tenant, _ := f.personalTenant(t, user)
	setTenantState(t, f, tenant, "removing")
	if res := f.do(t, request{method: "GET", path: "/api/session", cookie: cookie}); res.Code != 401 {
		t.Fatalf("removing session: %d %s", res.Code, res.Body)
	}
	if n := queryInt(t, f.pool, `SELECT count(*) FROM sessions WHERE user_id=$1`, user); n != 0 {
		t.Fatal("removing session stayed live")
	}
	other := f.newTeam(t, "Available team")
	exec(t, f.pool, `INSERT INTO memberships(tenant_id,user_id,role) VALUES ($1,$2,$3)`, other, user, f.auth.roles.Admin)
	got, current := f.login(t, "removed@example.com")
	if got.TenantID != other {
		t.Fatalf("sign-in selected tenant %d, want %d", got.TenantID, other)
	}
	if res := f.switchTenant(t, current, map[string]any{"tenant_id": tenant}); res.Code != 404 {
		t.Fatalf("switch to removing tenant: %d %s", res.Code, res.Body)
	}
}

func TestLifecycleInvitations(t *testing.T) {
	for _, state := range []string{"marked", "removing"} {
		for _, mode := range []string{"same session", "other session", "existing account", "new account"} {
			t.Run(state+"/"+mode, func(t *testing.T) {
				f := teamFixture(t, nil)
				cookie := f.register(t, "inviter@example.com")
				inviter := f.userID(t, "inviter@example.com")
				tenant, _ := f.personalTenant(t, inviter)
				var acceptCookie string
				if mode != "new account" {
					existing := f.register(t, "invitee@example.com")
					if mode == "same session" {
						acceptCookie = existing
					}
					if mode == "other session" {
						acceptCookie = cookie
					}
				}
				token, _ := f.insertInvitation(t, tenant, inviter, "invitee@example.com", f.auth.roles.Default)
				setTenantState(t, f, tenant, state)
				users := queryInt(t, f.pool, `SELECT count(*) FROM users`)
				members := queryInt(t, f.pool, `SELECT count(*) FROM memberships`)
				if state == "removing" {
					wantProblem(t, "lookup", f.lookup(t, token), 404, inviteInvalidDetail)
				} else if res := f.lookup(t, token); res.Code != http.StatusOK {
					t.Fatalf("marked lookup: %d %s", res.Code, res.Body)
				}
				res := f.accept(t, acceptCookie, token, goodPassword)
				if state == "marked" {
					wantProblem(t, "accept", res, 409, "This team is marked for removal. Try: ask an admin of the team to cancel the removal, then open the link again.")
				} else {
					wantProblem(t, "accept", res, 404, inviteInvalidDetail)
				}
				if n := queryInt(t, f.pool, `SELECT count(*) FROM users`); n != users {
					t.Fatal("refusal added a user")
				}
				if n := queryInt(t, f.pool, `SELECT count(*) FROM memberships`); n != members {
					t.Fatal("refusal added a membership")
				}
				if n := queryInt(t, f.pool, `SELECT count(*) FROM invitations WHERE accepted_at IS NOT NULL`); n != 0 {
					t.Fatal("refusal accepted an invitation")
				}
			})
		}
	}
}

func TestLifecycleSessionFields(t *testing.T) {
	f := newFixture(t)
	cookie := f.register(t, "state@example.com")
	tenant, _ := f.personalTenant(t, f.userID(t, "state@example.com"))
	for _, state := range []string{"active", "marked"} {
		if state == "marked" {
			setTenantState(t, f, tenant, state)
		}
		res := f.do(t, request{method: "GET", path: "/api/session", cookie: cookie})
		if res.Code != 200 {
			t.Fatalf("session: %d %s", res.Code, res.Body)
		}
		var body map[string]json.RawMessage
		if err := json.Unmarshal(res.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if string(body["tenant_state"]) != `"`+state+`"` {
			t.Fatalf("tenant_state: %s", res.Body)
		}
		if state == "active" && string(body["delete_after"]) != "null" {
			t.Fatalf("delete_after: %s", res.Body)
		}
		if state == "marked" {
			var date time.Time
			if err := json.Unmarshal(body["delete_after"], &date); err != nil || !date.Equal(lifecycleDate) {
				t.Fatalf("delete_after: %s (%v)", res.Body, err)
			}
		}
	}
}

func TestLifecycleMigrationSource(t *testing.T) {
	data, err := os.ReadFile("../../internal/templates/packs/auth/files/api/db/kit/00027_tenant_lifecycle.sql")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.ToUpper(string(data)), "ALTER TABLE TENANTS") {
		t.Fatal("00027 changes tenants")
	}
}

// The later lifecycle packages share this list with the auth middleware.
func TestLifecycleAllowedPaths(t *testing.T) {
	for _, path := range []string{"/api/tenant/delete", "/api/tenant/exports"} {
		if !slices.Contains(MarkedTenantWritePaths, path) {
			t.Fatalf("missing allowed path %s", path)
		}
	}
}

// The accept must keep the tenant state stable until the membership commits.
func TestLifecycleAcceptLocksTenant(t *testing.T) {
	for _, signedIn := range []bool{false, true} {
		t.Run(map[bool]string{false: "new account", true: "session"}[signedIn], func(t *testing.T) {
			var f *fixture
			checked := false
			sink := func(ctx context.Context, _ Execer, e Event) error {
				if e.Name != EventInvitationAccept {
					return nil
				}
				checked = true
				tx, err := f.pool.Begin(ctx)
				if err != nil {
					return err
				}
				defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
				if _, err := tx.Exec(ctx, `SET LOCAL lock_timeout='100ms'`); err != nil {
					return err
				}
				_, err = tx.Exec(ctx, `UPDATE tenants SET state='marked',delete_after=now() WHERE id=$1`, e.User.TenantID)
				if pgCode(err) != "55P03" {
					t.Errorf("mark during accept: %v, want a lock timeout", err)
				}
				return nil
			}
			f = teamFixture(t, nil, WithEvents(sink))
			f.register(t, "lock-admin@example.com")
			admin := f.userID(t, "lock-admin@example.com")
			tenant, _ := f.personalTenant(t, admin)
			var cookie string
			if signedIn {
				cookie = f.register(t, "lock-member@example.com")
			}
			token, _ := f.insertInvitation(t, tenant, admin, "lock-member@example.com", f.auth.roles.Default)
			res := f.accept(t, cookie, token, goodPassword)
			if res.Code != http.StatusCreated && res.Code != http.StatusOK {
				t.Fatalf("accept: %d %s", res.Code, res.Body)
			}
			if !checked {
				t.Fatal("the accept did not reach its transaction")
			}
		})
	}
}

func TestLifecycleMarkedEntryWrite(t *testing.T) {
	f, home, target := entryFixture(t, nil)
	cookie, _ := enterTenant(t, f, home, target)
	startEntryWrite(t, f, cookie)
	setTenantState(t, f, target, "marked")
	assertMarked(t, f, request{method: "POST", path: "/api/record", cookie: cookie})
	setTenantState(t, f, target, "removing")
	if res := f.do(t, request{method: "GET", path: "/api/session", cookie: cookie}); res.Code != http.StatusUnauthorized {
		t.Fatalf("removing entry: %d %s", res.Code, res.Body)
	}
}

func TestLifecycleRestoreSkipsRemovingTenant(t *testing.T) {
	f := newFixture(t)
	f.register(t, "restore@example.com")
	user := f.userID(t, "restore@example.com")
	tenant, _ := f.personalTenant(t, user)
	exec(t, f.pool, `DELETE FROM memberships WHERE tenant_id=$1`, tenant)
	setTenantState(t, f, tenant, "removing")
	err := f.auth.inTx(t.Context(), func(tx pgx.Tx) error {
		return restorePersonalTenant(t.Context(), tx, user, "restore@example.com", f.auth.roles.Admin)
	})
	if err == nil {
		t.Fatal("restored a membership of a removing tenant")
	}
	if n := queryInt(t, f.pool, `SELECT count(*) FROM memberships WHERE tenant_id=$1`, tenant); n != 0 {
		t.Fatal("the removing tenant regained its membership")
	}
}

func TestLifecycleInvitationUsesTargetState(t *testing.T) {
	for _, state := range []string{"active", "removing"} {
		t.Run(state, func(t *testing.T) {
			f := teamFixture(t, nil)
			cookie := f.register(t, "switcher@example.com")
			user := f.userID(t, "switcher@example.com")
			home, _ := f.personalTenant(t, user)
			target := f.newTeam(t, "Invitation target")
			token, _ := f.insertInvitation(t, target, user, "switcher@example.com", f.auth.roles.Admin)
			setTenantState(t, f, home, "marked")
			if state == "removing" {
				setTenantState(t, f, target, state)
			}
			res := f.accept(t, cookie, token, "")
			if state == "removing" {
				wantProblem(t, "target removing", res, http.StatusNotFound, inviteInvalidDetail)
			} else if res.Code != http.StatusOK {
				t.Fatalf("switch to active invitation: %d %s", res.Code, res.Body)
			}
		})
	}
}
