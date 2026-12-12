package connect_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stopyellingatme/spinup/kit/x/connect"
)

// watchTransport runs a check before each revoke call.
type watchTransport struct {
	next     http.RoundTripper
	onRevoke func()
}

func (w watchTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Path == "/revoke" && w.onRevoke != nil {
		w.onRevoke()
	}
	return w.next.RoundTrip(r)
}

func removeResult(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	expectStatus(t, w, http.StatusOK)
	return w.Body.String()
}

func TestRemove(t *testing.T) {
	t.Parallel()
	var (
		mu       sync.Mutex
		seen     []dbRow
		fixtureP *fixture
	)
	f := newFixture(t, fixtureOptions{providers: func(f *fixture) []connect.Provider {
		fixtureP = f
		o := genericOptions("calendar", f.fake)
		o.Transport = watchTransport{next: f.fake.Transport(), onRevoke: func() {
			mu.Lock()
			defer mu.Unlock()
			rows, _ := fixtureP.svc.List(t.Context(), fixtureP.tt.TenantA)
			for _, c := range rows {
				seen = append(seen, fixtureP.row(c.ID))
			}
		}}
		norevoke := genericOptions("mail", f.fake)
		norevoke.RevokeURL, norevoke.RevokeScope = "", "scope-mail"
		return []connect.Provider{f.generic(o), f.generic(norevoke)}
	}})
	admin := f.tt.AdminA
	id := f.connect(admin, "calendar", "fake-account-1")
	body := removeResult(t, f.do(&admin, "DELETE", connect.SessionPrefix+"connections/"+itoa(id)))
	if body != `{"deleted":true,"revoke":"done"}`+"\n" {
		t.Errorf("the delete answer = %q", body)
	}
	mu.Lock()
	if len(seen) != 1 || seen[0].Status != "revoked" || seen[0].Access != nil || seen[0].Refresh != nil {
		t.Errorf("the row during the revoke call: %+v", seen)
	}
	mu.Unlock()
	if f.row(id).Exists || f.fake.Calls("/revoke") != 1 || len(f.fake.Revoked()) != 1 {
		t.Errorf("after the removal: row %v, calls %d", f.row(id).Exists, f.fake.Calls("/revoke"))
	}

	// A failed revoke call still deletes the row.
	id = f.connect(admin, "calendar", "fake-account-1")
	f.fake.FailNext("/revoke", 500, "")
	res, err := f.svc.Remove(t.Context(), f.tt.TenantA, id)
	if err != nil || res != (connect.RemoveResult{Deleted: true, Revoke: "not_confirmed"}) || f.row(id).Exists {
		t.Errorf("a failed revoke: %+v, %v", res, err)
	}
	// A provider with no revoke call.
	id = f.connect(admin, "mail", "fake-account-1")
	calls := f.fake.Calls("/revoke")
	res, err = f.svc.Remove(t.Context(), f.tt.TenantA, id)
	if err != nil || res != (connect.RemoveResult{Deleted: true, Revoke: "not_confirmed"}) || f.fake.Calls("/revoke") != calls {
		t.Errorf("no revoke call: %+v, %v", res, err)
	}
	// A row with no token.
	id = f.connect(admin, "calendar", "fake-account-2")
	execSQL(t, f.pool, `UPDATE connect_connections SET status = 'needs_reconnect', reason = 'invalid_grant', access_token = NULL, refresh_token = NULL WHERE id = $1`, id)
	res, err = f.svc.Remove(t.Context(), f.tt.TenantA, id)
	if err != nil || res != (connect.RemoveResult{Deleted: true, Revoke: "not_confirmed"}) || f.fake.Calls("/revoke") != calls {
		t.Errorf("a row with no token: %+v, %v", res, err)
	}
	if _, err := f.svc.Remove(t.Context(), f.tt.TenantA, id); !errors.Is(err, connect.ErrNotFound) {
		t.Errorf("a second Remove = %v", err)
	}
	expectStatus(t, f.do(&admin, "DELETE", connect.SessionPrefix+"connections/"+itoa(id)), http.StatusNotFound)
}

func shareProviders(scopeB string) func(f *fixture) []connect.Provider {
	return func(f *fixture) []connect.Provider {
		mail := genericOptions("mail", f.fake)
		mail.RevokeScope = scopeB
		return []connect.Provider{f.generic(genericOptions("calendar", f.fake)), f.generic(mail)}
	}
}

// TestRemoveShared covers the share rule of ADR 0049 section 9.3.
func TestRemoveShared(t *testing.T) {
	t.Parallel()
	f := newFixture(t, fixtureOptions{providers: shareProviders("")})
	a, b := f.tt.AdminA, f.tt.AdminB
	notConfirmed := connect.RemoveResult{Deleted: true, Revoke: "not_confirmed"}
	remove := func(name string, tenant, id int64, want connect.RemoveResult, revokeCalls int) {
		t.Helper()
		before := f.fake.Calls("/revoke")
		res, err := f.svc.Remove(t.Context(), tenant, id)
		if err != nil || res != want {
			t.Errorf("%s: %+v, %v, want %+v", name, res, err, want)
		}
		if got := f.fake.Calls("/revoke") - before; got != revokeCalls {
			t.Errorf("%s: %d revoke calls, want %d", name, got, revokeCalls)
		}
	}
	cal := f.connect(a, "calendar", "fake-account-1")
	mailA := f.connect(a, "mail", "fake-account-1")
	remove("the same tenant", f.tt.TenantA, cal, notConfirmed, 0)
	mailB := f.connect(b, "mail", "fake-account-1")
	remove("a second tenant", f.tt.TenantA, mailA, notConfirmed, 0)
	calA := f.connect(a, "calendar", "fake-account-1")
	remove("the other name in a second tenant", f.tt.TenantB, mailB, notConfirmed, 0)
	remove("the last connection", f.tt.TenantA, calA, connect.RemoveResult{Deleted: true, Revoke: "done"}, 1)

	// A row whose provider is not in the service stops the revoke call for its account.
	execSQL(t, f.pool, `INSERT INTO connect_connections (tenant_id, provider, account_id, access_token) VALUES ($1, 'legacy', 'fake-account-2', 'sc1.k1.x')`, f.tt.TenantB)
	remove("a row of an unknown provider", f.tt.TenantA, f.connect(a, "calendar", "fake-account-2"), notConfirmed, 0)
	// A row that is not active does not stop it.
	execSQL(t, f.pool, `UPDATE connect_connections SET status = 'needs_reconnect', access_token = NULL WHERE provider = 'legacy'`)
	remove("a row that needs a reconnect", f.tt.TenantA, f.connect(a, "calendar", "fake-account-2"), connect.RemoveResult{Deleted: true, Revoke: "done"}, 1)
}

func TestRemoveTwoScopes(t *testing.T) {
	t.Parallel()
	f := newFixture(t, fixtureOptions{providers: shareProviders("scope-b")})
	cal := f.connect(f.tt.AdminA, "calendar", "fake-account-1")
	f.connect(f.tt.AdminA, "mail", "fake-account-1")
	res, err := f.svc.Remove(t.Context(), f.tt.TenantA, cal)
	if err != nil || res != (connect.RemoveResult{Deleted: true, Revoke: "done"}) || f.fake.Calls("/revoke") != 1 {
		t.Errorf("two scopes: %+v, %v, calls %d", res, err, f.fake.Calls("/revoke"))
	}
}

// TestRemoveSharedLooksFailed covers ADR 0049 section 9.5: the answer for a shared grant is the
// answer for a failed revoke call, and only one log line holds the case.
func TestRemoveSharedLooksFailed(t *testing.T) {
	t.Parallel()
	f := newFixture(t, fixtureOptions{providers: shareProviders(""), opts: []connect.Option{connect.WithAudit()}})
	admin := f.tt.AdminA
	shared := f.connect(admin, "calendar", "fake-account-1")
	f.connect(admin, "mail", "fake-account-1")
	failed := f.connect(admin, "calendar", "fake-account-2")
	sharedBody := removeResult(t, f.do(&admin, "DELETE", connect.SessionPrefix+"connections/"+itoa(shared)))
	f.fake.FailNext("/revoke", 500, "server_error")
	failedBody := removeResult(t, f.do(&admin, "DELETE", connect.SessionPrefix+"connections/"+itoa(failed)))
	if sharedBody != failedBody || sharedBody != `{"deleted":true,"revoke":"not_confirmed"}`+"\n" {
		t.Errorf("the answers differ:\nshared %q\nfailed %q", sharedBody, failedBody)
	}
	if f.fake.Calls("/revoke") != 1 {
		t.Errorf("revoke calls = %d, want 1", f.fake.Calls("/revoke"))
	}
	var changes []string
	for _, e := range f.auditEvents() {
		if strings.Contains(e.JSON, "shared") {
			t.Errorf("an audit event names the share check: %s", e.JSON)
		}
		if e.Action == "connect.removed" {
			changes = append(changes, e.Changes)
		}
	}
	if len(changes) != 2 || changes[0] != changes[1] {
		t.Errorf("the removal events differ: %v", changes)
	}
	lines := 0
	for line := range strings.SplitSeq(f.logs.String(), "\n") {
		if strings.Contains(line, "shared") {
			lines++
			if !strings.Contains(line, `"revoke":"shared"`) || strings.Contains(line, "fake-account") {
				t.Errorf("the log line: %s", line)
			}
		}
	}
	if lines != 1 {
		t.Errorf("%d log lines hold the case, want 1:\n%s", lines, f.logs.String())
	}
}

// TestRemoveSerial covers ADR 0049 sections 9.1 and 9.2: a removal and a reconnect are serial.
func TestRemoveSerial(t *testing.T) {
	t.Parallel()
	t.Run("a callback between step 1 and step 2", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, fixtureOptions{})
		admin := f.tt.AdminA
		id := f.connect(admin, "calendar", "fake-account-1")
		before := f.row(id)
		connect.SetRemoveHooks(f.svc, func() {
			if got := f.row(id); got.Status != "revoked" || got.Access != nil {
				t.Errorf("the row after step 1: %+v", got)
			}
			if again := f.connect(admin, "calendar", "fake-account-1"); again != id {
				t.Errorf("the callback made the row %d", again)
			}
		}, nil)
		res, err := f.svc.Remove(t.Context(), f.tt.TenantA, id)
		connect.SetRemoveHooks(f.svc, nil, nil)
		if err != nil || res != (connect.RemoveResult{Deleted: false, Revoke: "not_confirmed"}) {
			t.Errorf("Remove = %+v, %v", res, err)
		}
		after := f.row(id)
		if after.Status != "active" || after.Generation <= before.Generation || after.Access == nil || after.Refresh == nil ||
			f.open(after, "access_token", after.Access) == f.open(before, "access_token", before.Access) {
			t.Errorf("the row after the removal: %+v", after)
		}
		if f.fake.Calls("/revoke") != 0 {
			t.Error("the removal made a revoke call")
		}
		if _, err := f.svc.Token(t.Context(), f.tt.TenantA, id); err != nil {
			t.Errorf("Token = %v", err)
		}
	})
	t.Run("a newer generation that is revoked again before step 2", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, fixtureOptions{})
		admin := f.tt.AdminA
		id := f.connect(admin, "calendar", "fake-account-1")
		if g := f.row(id).Generation; g != 1 {
			t.Fatalf("the generation after the connect = %d, want 1", g)
		}
		connect.SetRemoveHooks(f.svc, func() {
			if again := f.connect(admin, "calendar", "fake-account-1"); again != id {
				t.Errorf("the callback made the row %d", again)
			}
			if g := f.row(id).Generation; g != 2 {
				t.Errorf("the generation after the reconnect = %d, want 2", g)
			}
			// Only the generation tells this row from the row of step 1.
			execSQL(t, f.pool, `UPDATE connect_connections SET status = 'revoked', access_token = NULL, refresh_token = NULL WHERE id = $1`, id)
		}, nil)
		res, err := f.svc.Remove(t.Context(), f.tt.TenantA, id)
		connect.SetRemoveHooks(f.svc, nil, nil)
		if err != nil || res.Deleted {
			t.Errorf("Remove = %+v, %v, want Deleted false", res, err)
		}
		if f.fake.Calls("/revoke") != 0 {
			t.Errorf("the removal made %d revoke calls, want 0", f.fake.Calls("/revoke"))
		}
		if r := f.row(id); !r.Exists || r.Generation != 2 || r.Status != "revoked" {
			t.Errorf("the row after the removal: %+v", r)
		}
	})
	t.Run("a callback that waits for the account lock", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, fixtureOptions{})
		admin := f.tt.AdminA
		id := f.connect(admin, "calendar", "fake-account-1")
		redirect, err := f.fake.Approve(f.start(admin, "calendar"), "fake-account-1")
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan *httptest.ResponseRecorder, 1)
		connect.SetRemoveHooks(f.svc, nil, func() {
			go func() { done <- f.callback(&admin, redirect) }()
			deadline := time.Now().Add(10 * time.Second)
			for f.count(`SELECT count(*) FROM pg_locks WHERE locktype = 'advisory' AND NOT granted
AND database = (SELECT oid FROM pg_database WHERE datname = current_database())
AND classid::bigint = (($1::bigint >> 32) & 4294967295)
AND objid::bigint = ($1::bigint & 4294967295) AND objsubid = 1`, connect.LockKey("scope:"+f.providers[0].RevokeScope(), "fake-account-1")) == 0 {
				if time.Now().After(deadline) {
					t.Error("the callback did not wait for the account lock")
					return
				}
				time.Sleep(10 * time.Millisecond)
			}
		})
		res, err := f.svc.Remove(t.Context(), f.tt.TenantA, id)
		connect.SetRemoveHooks(f.svc, nil, nil)
		if err != nil || res != (connect.RemoveResult{Deleted: true, Revoke: "done"}) {
			t.Errorf("Remove = %+v, %v", res, err)
		}
		w := <-done
		if q := f.location(w); q.Get("connected") != "calendar" {
			t.Errorf("the callback: %v", q)
		}
		if f.row(id).Exists {
			t.Error("the removed row exists")
		}
		next := f.connectionID(f.tt.TenantA, "calendar", "fake-account-1")
		if r := f.row(next); next == id || r.Status != "active" || r.Generation != 1 {
			t.Errorf("the new row %d: %+v", next, r)
		}
		if _, err := f.svc.Token(t.Context(), f.tt.TenantA, next); err != nil {
			t.Errorf("Token of the new row = %v", err)
		}
	})
}

// TestRemoveReferenced covers ADR 0049 section 9.4.
func TestRemoveReferenced(t *testing.T) {
	t.Parallel()
	f := newFixture(t, fixtureOptions{})
	id := f.connect(f.tt.AdminA, "calendar", "fake-account-1")
	execSQL(t, f.pool, `CREATE TABLE app_jobs (id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY, tenant_id bigint NOT NULL, connection_id bigint NOT NULL,
    FOREIGN KEY (tenant_id, connection_id) REFERENCES connect_connections (tenant_id, id))`)
	execSQL(t, f.pool, `INSERT INTO app_jobs (tenant_id, connection_id) VALUES ($1, $2)`, f.tt.TenantA, id)
	res, err := f.svc.Remove(t.Context(), f.tt.TenantA, id)
	if err != nil || res != (connect.RemoveResult{Deleted: false, Revoke: "done"}) {
		t.Fatalf("Remove = %+v, %v", res, err)
	}
	if r := f.row(id); r.Status != "revoked" || r.Access != nil || r.Refresh != nil || r.Expires != nil {
		t.Errorf("the referenced row: %+v", r)
	}
	if _, err := f.svc.Token(t.Context(), f.tt.TenantA, id); !errors.Is(err, connect.ErrNeedsReconnect) {
		t.Errorf("Token of a revoked row = %v", err)
	}
	execSQL(t, f.pool, `DELETE FROM app_jobs`)
	res, err = f.svc.Remove(t.Context(), f.tt.TenantA, id)
	if err != nil || res != (connect.RemoveResult{Deleted: true, Revoke: "not_confirmed"}) || f.row(id).Exists || f.fake.Calls("/revoke") != 1 {
		t.Errorf("the second Remove = %+v, %v", res, err)
	}
}

func TestRemoveTenant(t *testing.T) {
	t.Parallel()
	f := newFixture(t, fixtureOptions{})
	f.connect(f.tt.AdminA, "calendar", "fake-account-1")
	f.connect(f.tt.AdminA, "calendar", "fake-account-2")
	inB := f.connect(f.tt.AdminB, "calendar", "fake-account-1")
	n, err := f.svc.RemoveTenant(t.Context(), f.tt.TenantA)
	if err != nil || n != 2 {
		t.Fatalf("RemoveTenant = %d, %v", n, err)
	}
	if f.count(`SELECT count(*) FROM connect_connections WHERE tenant_id = $1`, f.tt.TenantA) != 0 || !f.row(inB).Exists || f.row(inB).Status != "active" {
		t.Error("RemoveTenant left a row of A or changed a row of B")
	}
	// The delete of a tenant with SQL removes its rows and makes no call.
	calls := f.fake.Calls("/revoke")
	execSQL(t, f.pool, `DELETE FROM tenants WHERE id = $1`, f.tt.TenantB)
	if f.row(inB).Exists || f.fake.Calls("/revoke") != calls {
		t.Error("the delete of the tenant left the row or made a call")
	}
}
