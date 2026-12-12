package connect_test

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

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
	execSQL(t, f.pool, `UPDATE connect_connections SET reason='retry_later', retry_at=$2, refreshed_at=$2 WHERE id=$1`, id, testStart)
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
	if errors.Unwrap(err) != nil {
		t.Error("the error retains its cause")
	}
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
	f.clock.Add(time.Minute)
	hook := tenants.Hook{Name: "connect.accounts", Run: func(ctx context.Context, tenantID int64) error {
		count, err := f.svc.RemoveTenantStrict(ctx, tenantID)
		if count != 1 {
			t.Errorf("sanitized %d connections", count)
		}
		return err
	}}
	if err := hook.Run(t.Context(), f.tt.TenantA); err != nil {
		t.Fatal(err)
	}
	assertStrictSanitized(t, f, id, expected)
	if seen != 2 || f.fake.Calls("/revoke") != 2 || len(f.fake.Revoked()) != 1 {
		t.Fatal("the retry did not revoke the connection")
	}
	if f.count(`SELECT count(*) FROM audit_events WHERE action='connect.removed'`) != 1 {
		t.Error("the removal has no audit event")
	}
	clean := f.row(id)
	f.clock.Add(time.Minute)
	if n, err := f.svc.RemoveTenantStrict(t.Context(), f.tt.TenantA); err != nil || n != 0 {
		t.Fatalf("repeat: %d, %v", n, err)
	}
	if f.row(id).JSON != clean.JSON || f.fake.Calls("/revoke") != 2 ||
		f.count(`SELECT count(*) FROM audit_events WHERE action='connect.removed'`) != 1 {
		t.Fatal("the repeated call changed the row, repeated the revoke, or added an event")
	}
}

func TestLifecycleStrictShared(t *testing.T) {
	f := newFixture(t, fixtureOptions{providers: shareProviders("")})
	id := f.connect(f.tt.AdminA, "calendar", "fake-account-1")
	original := f.row(id)
	other := f.connect(f.tt.AdminB, "mail", "fake-account-1")
	before := f.row(other)
	removingTenant(t, f)
	n, err := f.svc.RemoveTenantStrict(t.Context(), f.tt.TenantA)
	if err != nil || n != 1 || f.fake.Calls("/revoke") != 0 {
		t.Fatalf("shared removal: %d, %v", n, err)
	}
	assertStrictSanitized(t, f, id, original)
	if f.row(other).JSON != before.JSON {
		t.Fatal("the removal changed the other tenant")
	}
}

func TestLifecycleStrictNoRevoke(t *testing.T) {
	for _, mode := range []string{"no_token", "no_revoke", "sanitized", "stale_reason", "stale_refresh"} {
		t.Run(mode, func(t *testing.T) {
			f := newFixture(t, fixtureOptions{opts: []connect.Option{connect.WithAudit()}, providers: func(f *fixture) []connect.Provider {
				o := genericOptions("calendar", f.fake)
				if mode == "no_revoke" {
					o.RevokeURL = ""
				}
				return []connect.Provider{f.generic(o)}
			}})
			id := f.connect(f.tt.AdminA, "calendar", "fake-account-1")
			want := 1
			if mode == "no_token" {
				execSQL(t, f.pool, `UPDATE connect_connections SET status='revoked', access_token=NULL, refresh_token=NULL WHERE id=$1`, id)
			}
			if mode == "sanitized" || mode == "stale_reason" || mode == "stale_refresh" {
				execSQL(t, f.pool, `UPDATE connect_connections SET status='revoked', access_token=NULL, refresh_token=NULL,
 expires_at=NULL, retry_at=NULL, refreshed_at=NULL, reason='' WHERE id=$1`, id)
				switch mode {
				case "sanitized":
					want = 0
				case "stale_reason":
					execSQL(t, f.pool, `UPDATE connect_connections SET reason='invalid_grant' WHERE id=$1`, id)
				case "stale_refresh":
					execSQL(t, f.pool, `UPDATE connect_connections SET refreshed_at=$2 WHERE id=$1`, id, testStart)
				}
			}
			before := f.row(id)
			removingTenant(t, f)
			f.clock.Add(time.Minute)
			n, err := f.svc.RemoveTenantStrict(t.Context(), f.tt.TenantA)
			if err != nil || n != want || f.fake.Calls("/revoke") != 0 {
				t.Fatalf("%s removal: %d, %v", mode, n, err)
			}
			if want == 0 {
				if f.row(id).JSON != before.JSON {
					t.Fatal("the sanitized row changed")
				}
			} else {
				assertStrictSanitized(t, f, id, before)
			}
			if f.count(`SELECT count(*) FROM audit_events WHERE action='connect.removed'`) != want {
				t.Error("the cleanup recorded the wrong event count")
			}
		})
	}
}

func assertStrictSanitized(t *testing.T, f *fixture, id int64, before dbRow) {
	t.Helper()
	got := f.row(id)
	if !got.Exists || got.Status != "revoked" || got.Access != nil || got.Refresh != nil ||
		got.Expires != nil || got.Retry != nil || got.RefreshedAt != nil || got.Reason != "" {
		t.Fatal("the cleanup did not retain a revoked row with cleared credentials and times")
	}
	if got.Generation != before.Generation+1 {
		t.Errorf("generation = %d, want %d", got.Generation, before.Generation+1)
	}
	if got.TenantID != before.TenantID || got.Provider != before.Provider || got.Account != before.Account ||
		got.Label != before.Label || !reflect.DeepEqual(got.Scopes, before.Scopes) || !reflect.DeepEqual(got.ConnectedBy, before.ConnectedBy) {
		t.Error("the cleanup changed the connection metadata")
	}
	var updated time.Time
	if err := f.pool.QueryRow(t.Context(), `SELECT updated_at FROM connect_connections WHERE id=$1`, id).Scan(&updated); err != nil {
		t.Fatal(err)
	}
	if !updated.Equal(f.clock.Now()) {
		t.Errorf("updated_at = %v, want %v", updated, f.clock.Now())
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
