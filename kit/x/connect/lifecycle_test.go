package connect_test

import (
	"context"
	"strings"
	"testing"

	"github.com/stopyellingatme/spinup/kit/x/connect"
	"github.com/stopyellingatme/spinup/kit/x/tenants"
)

func TestLifecycleCallbackAdmission(t *testing.T) {
	for _, state := range []string{"marked", "removing"} {
		t.Run(state, func(t *testing.T) {
			f := newFixture(t, fixtureOptions{})
			admin := f.tt.AdminA
			redirect, err := f.fake.Approve(f.start(admin, "calendar"), "fake-account-1")
			if err != nil {
				t.Fatal(err)
			}
			execSQL(t, f.pool, `UPDATE tenants SET state=$2, delete_after=now(),
 removing_at=CASE WHEN $2='removing' THEN now() ELSE NULL END WHERE id=$1`, admin.TenantID, state)
			q := f.location(f.callback(&admin, redirect))
			if q.Get("connect_error") != "session" {
				t.Errorf("callback result: %v", q)
			}
			if f.count(`SELECT count(*) FROM connect_connections WHERE tenant_id=$1`, admin.TenantID) != 0 {
				t.Error("the callback stored a grant")
			}
			if f.count(`SELECT count(*) FROM connect_states WHERE tenant_id=$1`, admin.TenantID) != 0 {
				t.Error("the callback retained its state")
			}
			if f.fake.Calls("/token") != 1 || f.fake.Calls("/userinfo") != 1 || f.fake.Calls("/revoke") != 0 {
				t.Error("the callback did not drop the exchanged tokens")
			}
		})
	}
}

func removingTenant(t *testing.T, f *fixture) {
	t.Helper()
	execSQL(t, f.pool, `UPDATE tenants SET state='removing', delete_after=now(), removing_at=now() WHERE id=$1`, f.tt.TenantA)
}

func TestLifecycleStrictRevokeRetry(t *testing.T) {
	var held *fixture
	var expected dbRow
	seen := 0
	f := newFixture(t, fixtureOptions{opts: []connect.Option{connect.WithAudit()}, providers: func(f *fixture) []connect.Provider {
		held = f
		o := genericOptions("calendar", f.fake)
		o.Transport = watchTransport{next: f.fake.Transport(), onRevoke: func() {
			seen++
			got := held.row(held.connectionID(held.tt.TenantA, "calendar", "fake-account-1"))
			if got.JSON != expected.JSON {
				t.Error("the revoke call lost the row or its sealed tokens")
			}
		}}
		return []connect.Provider{f.generic(o)}
	}})
	id := f.connect(f.tt.AdminA, "calendar", "fake-account-1")
	expected = f.row(id)
	access := f.open(expected, "access_token", expected.Access)
	refresh := f.open(expected, "refresh_token", expected.Refresh)
	removingTenant(t, f)
	f.fake.FailNext("/revoke", 500, "synthetic_failure")
	n, err := f.svc.RemoveTenantStrict(t.Context(), f.tt.TenantA)
	if err == nil || n != 0 {
		t.Fatalf("failed revoke: count %d, error %v", n, err)
	}
	expectTry(t, err)
	for _, value := range []string{access, refresh, *expected.Access, *expected.Refresh, "fake-account-1"} {
		if strings.Contains(err.Error(), value) {
			t.Error("the error exposed a token or an account ID")
		}
	}
	if got := f.row(id); got.JSON != expected.JSON {
		t.Error("the failed revoke changed the row")
	}
	if f.count(`SELECT count(*) FROM audit_events WHERE action='connect.removed'`) != 0 {
		t.Error("the failed revoke recorded a removal")
	}
	// This adapter matches the hook of the tenant service.
	hook := tenants.Hook{Name: "connect.accounts", Run: func(ctx context.Context, tenantID int64) error {
		count, err := f.svc.RemoveTenantStrict(ctx, tenantID)
		if count != 1 {
			t.Errorf("removed %d connections", count)
		}
		return err
	}}
	if err := hook.Run(t.Context(), f.tt.TenantA); err != nil {
		t.Fatal(err)
	}
	if f.row(id).Exists || seen != 2 || f.fake.Calls("/revoke") != 2 || len(f.fake.Revoked()) != 1 {
		t.Fatal("the retry did not revoke and delete the connection")
	}
	if f.count(`SELECT count(*) FROM audit_events WHERE action='connect.removed'`) != 1 {
		t.Error("the removal has no audit event")
	}
	if n, err := f.svc.RemoveTenantStrict(t.Context(), f.tt.TenantA); err != nil || n != 0 {
		t.Fatalf("repeat: %d, %v", n, err)
	}
}

func TestLifecycleStrictShared(t *testing.T) {
	f := newFixture(t, fixtureOptions{providers: shareProviders("")})
	id := f.connect(f.tt.AdminA, "calendar", "fake-account-1")
	other := f.connect(f.tt.AdminB, "mail", "fake-account-1")
	before := f.row(other)
	removingTenant(t, f)
	n, err := f.svc.RemoveTenantStrict(t.Context(), f.tt.TenantA)
	if err != nil || n != 1 || f.row(id).Exists || f.fake.Calls("/revoke") != 0 {
		t.Fatalf("shared removal: %d, %v", n, err)
	}
	if f.row(other).JSON != before.JSON {
		t.Fatal("the removal changed the other tenant")
	}
}

func TestLifecycleStrictNoRevoke(t *testing.T) {
	for _, mode := range []string{"no_token", "no_revoke"} {
		t.Run(mode, func(t *testing.T) {
			f := newFixture(t, fixtureOptions{providers: func(f *fixture) []connect.Provider {
				o := genericOptions("calendar", f.fake)
				if mode == "no_revoke" {
					o.RevokeURL = ""
				}
				return []connect.Provider{f.generic(o)}
			}})
			id := f.connect(f.tt.AdminA, "calendar", "fake-account-1")
			if mode == "no_token" {
				execSQL(t, f.pool, `UPDATE connect_connections SET status='revoked', access_token=NULL, refresh_token=NULL WHERE id=$1`, id)
			}
			removingTenant(t, f)
			n, err := f.svc.RemoveTenantStrict(t.Context(), f.tt.TenantA)
			if err != nil || n != 1 || f.row(id).Exists || f.fake.Calls("/revoke") != 0 {
				t.Fatalf("%s removal: %d, %v", mode, n, err)
			}
		})
	}
}

func TestLifecycleStrictCannotOpen(t *testing.T) {
	f := newFixture(t, fixtureOptions{})
	id := f.connect(f.tt.AdminA, "calendar", "fake-account-1")
	execSQL(t, f.pool, `UPDATE connect_connections SET access_token='sc1.missing.synthetic' WHERE id=$1`, id)
	before := f.row(id)
	removingTenant(t, f)
	n, err := f.svc.RemoveTenantStrict(t.Context(), f.tt.TenantA)
	if err == nil || n != 0 || f.row(id).JSON != before.JSON || f.fake.Calls("/revoke") != 0 {
		t.Fatalf("unreadable token: %d, %v", n, err)
	}
	expectTry(t, err)
	if strings.Contains(err.Error(), before.Account) || strings.Contains(err.Error(), *before.Access) {
		t.Fatal("the error exposed the account or sealed token")
	}
}
