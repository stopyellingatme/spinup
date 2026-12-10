package connect_test

import (
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/stopyellingatme/spinup/kit/crypt"
	"github.com/stopyellingatme/spinup/kit/testkit"
	"github.com/stopyellingatme/spinup/kit/x/connect"
	"github.com/stopyellingatme/spinup/kit/x/connect/oauthfake"
)

// slowTransport waits before each token call, so two refreshes overlap.
type slowTransport struct {
	next  http.RoundTripper
	delay time.Duration
}

func (s slowTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Path == "/token" {
		time.Sleep(s.delay)
	}
	return s.next.RoundTrip(r)
}

func TestRefreshEarly(t *testing.T) {
	t.Parallel()
	f := newFixture(t, fixtureOptions{})
	id := f.connect(f.tt.AdminA, "calendar", "fake-account-1")
	first, err := f.svc.Token(t.Context(), f.tt.TenantA, id)
	if err != nil {
		t.Fatal(err)
	}
	f.clock.Add(58 * time.Minute)
	if tok, err := f.svc.Token(t.Context(), f.tt.TenantA, id); err != nil || tok != first || f.fake.Calls("/token") != 1 {
		t.Fatalf("a token before its early-refresh time: %v, calls %d", err, f.fake.Calls("/token"))
	}
	f.clock.Add(90 * time.Second)
	next, err := f.svc.Token(t.Context(), f.tt.TenantA, id)
	if err != nil || next == first || f.fake.Calls("/token") != 2 {
		t.Fatalf("a token in the early-refresh time: %v, calls %d", err, f.fake.Calls("/token"))
	}
	r := f.row(id)
	if f.open(r, "access_token", r.Access) != next || r.RefreshedAt == nil || !r.RefreshedAt.Equal(f.clock.Now()) ||
		!r.Expires.Equal(f.clock.Now().Add(time.Hour)) || r.Generation != 1 {
		t.Errorf("the row after the refresh: %+v", r)
	}
	if _, _, ok := f.fake.Lookup(next); !ok {
		t.Error("the new token does not work at the fake")
	}
}

// TestRefreshTwoPools covers ADR 0049 section 7.2: two refreshes at once make one call.
func TestRefreshTwoPools(t *testing.T) {
	t.Parallel()
	f := newFixture(t, fixtureOptions{providers: func(f *fixture) []connect.Provider {
		o := genericOptions("calendar", f.fake)
		o.Transport = slowTransport{next: f.fake.Transport(), delay: 300 * time.Millisecond}
		return []connect.Provider{f.generic(o)}
	}})
	id := f.connect(f.tt.AdminA, "calendar", "fake-account-1")
	pool2, err := pgxpool.New(t.Context(), testkit.URL(t, f.pool))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool2.Close)
	svc2 := f.service(pool2)
	f.clock.Add(time.Hour + time.Minute)
	var (
		wg     sync.WaitGroup
		tokens [2]string
		errs   [2]error
	)
	for i, svc := range []*connect.Service{f.svc, svc2} {
		wg.Go(func() { tokens[i], errs[i] = svc.Token(t.Context(), f.tt.TenantA, id) })
	}
	wg.Wait()
	if errs[0] != nil || errs[1] != nil || tokens[0] != tokens[1] || tokens[0] == "" {
		t.Fatalf("Token = %v %v, equal %v", errs[0], errs[1], tokens[0] == tokens[1])
	}
	if n := f.fake.Calls("/token"); n != 2 {
		t.Errorf("calls at /token = %d, want the exchange and one refresh", n)
	}
	if r := f.row(id); f.open(r, "access_token", r.Access) != tokens[0] {
		t.Error("the row does not hold the new token")
	}
}

func TestRefreshRotates(t *testing.T) {
	t.Parallel()
	f := newFixture(t, fixtureOptions{fake: oauthfake.Options{RotateRefresh: true}})
	id := f.connect(f.tt.AdminA, "calendar", "fake-account-1")
	before := f.row(id)
	old := f.open(before, "refresh_token", before.Refresh)
	f.clock.Add(time.Hour)
	if _, err := f.svc.Token(t.Context(), f.tt.TenantA, id); err != nil {
		t.Fatal(err)
	}
	after := f.row(id)
	next := f.open(after, "refresh_token", after.Refresh)
	if next == old {
		t.Fatal("the row keeps the old refresh token")
	}
	g := f.providers[0].(*connect.Generic)
	if _, err := g.Refresh(t.Context(), old); !errors.Is(err, connect.ErrInvalidGrant) {
		t.Errorf("the old refresh token: %v", err)
	}
	if _, err := g.Refresh(t.Context(), next); err != nil {
		t.Errorf("the stored refresh token: %v", err)
	}
}

func TestRefreshInvalidGrant(t *testing.T) {
	t.Parallel()
	f := newFixture(t, fixtureOptions{})
	id := f.connect(f.tt.AdminA, "calendar", "fake-account-1")
	f.fake.EndGrant("fake-account-1")
	f.clock.Add(time.Hour)
	_, err := f.svc.Token(t.Context(), f.tt.TenantA, id)
	if !errors.Is(err, connect.ErrNeedsReconnect) || !strings.Contains(err.Error(), "\nTry: ") {
		t.Fatalf("Token = %v", err)
	}
	r := f.row(id)
	if r.Status != "needs_reconnect" || r.Reason != "invalid_grant" || r.Access != nil || r.Refresh != nil || r.Expires != nil {
		t.Errorf("the row: %+v", r)
	}
	calls := f.fake.Calls("/token")
	for range 2 {
		if _, err := f.svc.Token(t.Context(), f.tt.TenantA, id); !errors.Is(err, connect.ErrNeedsReconnect) {
			t.Errorf("Token = %v", err)
		}
		if _, err := f.svc.Renew(t.Context(), f.tt.TenantA, id, "x"); !errors.Is(err, connect.ErrNeedsReconnect) {
			t.Errorf("Renew = %v", err)
		}
	}
	if f.fake.Calls("/token") != calls {
		t.Error("a connection that needs a reconnect made a token call")
	}
	if c, err := f.svc.Get(t.Context(), f.tt.TenantA, id); err != nil || c.Status != "needs_reconnect" || c.Reason != "invalid_grant" {
		t.Errorf("Get = %+v, %v", c, err)
	}
}

func TestRefreshNoRefreshToken(t *testing.T) {
	t.Parallel()
	f := newFixture(t, fixtureOptions{})
	id := f.connect(f.tt.AdminA, "calendar", "fake-account-1")
	execSQL(t, f.pool, `UPDATE connect_connections SET refresh_token = NULL WHERE id = $1`, id)
	f.clock.Add(59*time.Minute + 30*time.Second)
	// The token still works, so it comes back with no call.
	if _, err := f.svc.Token(t.Context(), f.tt.TenantA, id); err != nil || f.fake.Calls("/token") != 1 {
		t.Fatalf("Token in the early-refresh time with no refresh token: %v", err)
	}
	f.clock.Add(time.Minute)
	if _, err := f.svc.Token(t.Context(), f.tt.TenantA, id); !errors.Is(err, connect.ErrNeedsReconnect) {
		t.Fatalf("Token = %v", err)
	}
	if r := f.row(id); r.Status != "needs_reconnect" || r.Reason != "no_refresh_token" || r.Access != nil {
		t.Errorf("the row: %+v", r)
	}
	if f.fake.Calls("/token") != 1 {
		t.Error("the service made a token call with no refresh token")
	}
}

// TestRefreshFailure covers ADR 0049 section 7.6.
func TestRefreshFailure(t *testing.T) {
	t.Parallel()
	f := newFixture(t, fixtureOptions{})
	id := f.connect(f.tt.AdminA, "calendar", "fake-account-1")
	first := f.row(id)
	old := f.open(first, "access_token", first.Access)
	f.clock.Add(59*time.Minute + 50*time.Second)
	f.fake.FailNext("/token", 500, "server_error")
	tok, err := f.svc.Token(t.Context(), f.tt.TenantA, id)
	if err != nil || tok != old || f.fake.Calls("/token") != 2 {
		t.Fatalf("Token while the old token works: %v, calls %d", err, f.fake.Calls("/token"))
	}
	r := f.row(id)
	if r.Status != "active" || *r.Access != *first.Access || *r.Refresh != *first.Refresh || r.Retry == nil || !r.Retry.Equal(f.clock.Now().Add(30*time.Second)) {
		t.Errorf("the row after a failed refresh: %+v", r)
	}
	if tok, err := f.svc.Token(t.Context(), f.tt.TenantA, id); err != nil || tok != old || f.fake.Calls("/token") != 2 {
		t.Errorf("Token before retry_at: %v, calls %d", err, f.fake.Calls("/token"))
	}
	// After the end of the token, and before retry_at.
	f.clock.Add(20 * time.Second)
	if _, err := f.svc.Token(t.Context(), f.tt.TenantA, id); !errors.Is(err, connect.ErrRefreshFailed) || !strings.Contains(err.Error(), "\nTry: ") || f.fake.Calls("/token") != 2 {
		t.Errorf("Token after the end before retry_at: %v, calls %d", err, f.fake.Calls("/token"))
	}
	// After retry_at the next call goes out. It fails again.
	f.clock.Add(30 * time.Second)
	f.fake.FailNext("/token", 503, "temporarily_unavailable")
	if _, err := f.svc.Token(t.Context(), f.tt.TenantA, id); !errors.Is(err, connect.ErrRefreshFailed) || f.fake.Calls("/token") != 3 {
		t.Errorf("Token after the end: %v, calls %d", err, f.fake.Calls("/token"))
	}
	if r := f.row(id); r.Status != "active" || *r.Access != *first.Access {
		t.Errorf("a failed refresh changed the token or the status: %+v", r)
	}
	f.clock.Add(31 * time.Second)
	if tok, err := f.svc.Token(t.Context(), f.tt.TenantA, id); err != nil || tok == old {
		t.Errorf("Token after the failures: %v", err)
	}
	if r := f.row(id); r.Retry != nil {
		t.Error("a refresh did not clear retry_at")
	}
}

// TestUnknownKey checks a value under a key that is not in the keyring.
func TestUnknownKey(t *testing.T) {
	t.Parallel()
	f := newFixture(t, fixtureOptions{})
	id := f.connect(f.tt.AdminA, "calendar", "fake-account-1")
	other := keyring(t, "k9:"+testKey(9))
	r := f.row(id)
	place := func(column string) crypt.Context {
		return crypt.Context{Table: "connect_connections", Column: column, TenantID: r.TenantID, Row: r.Provider + ":" + r.Account}
	}
	access, err := other.Seal(place("access_token"), []byte("fake-access-other"))
	if err != nil {
		t.Fatal(err)
	}
	execSQL(t, f.pool, `UPDATE connect_connections SET access_token = $2 WHERE id = $1`, id, access)
	before := f.row(id).JSON
	_, err = f.svc.Token(t.Context(), f.tt.TenantA, id)
	if !errors.Is(err, crypt.ErrUnknownKey) {
		t.Fatalf("Token = %v, want crypt.ErrUnknownKey", err)
	}
	if f.row(id).JSON != before || f.fake.Calls("/token") != 1 {
		t.Error("a value under an unknown key changed the row or made a call")
	}
	// A refresh token under an unknown key: the refresh waits until retry_at (7.6), and the tokens stay.
	refresh, err := other.Seal(place("refresh_token"), []byte("fake-refresh-other"))
	if err != nil {
		t.Fatal(err)
	}
	execSQL(t, f.pool, `UPDATE connect_connections SET access_token = $2, refresh_token = $3 WHERE id = $1`, id, *r.Access, refresh)
	f.clock.Add(time.Hour)
	_, err = f.svc.Token(t.Context(), f.tt.TenantA, id)
	if !errors.Is(err, crypt.ErrUnknownKey) || !errors.Is(err, connect.ErrRefreshFailed) {
		t.Fatalf("Token with a refresh token under an unknown key = %v", err)
	}
	after := f.row(id)
	if after.Status != "active" || *after.Access != *r.Access || *after.Refresh != refresh || after.Retry == nil || f.fake.Calls("/token") != 1 {
		t.Errorf("the row: %+v", after)
	}
}

// TestRenew covers ADR 0049 section 7.7.
func TestRenew(t *testing.T) {
	t.Parallel()
	f := newFixture(t, fixtureOptions{})
	id := f.connect(f.tt.AdminA, "calendar", "fake-account-1")
	first, err := f.svc.Token(t.Context(), f.tt.TenantA, id)
	if err != nil {
		t.Fatal(err)
	}
	next, err := f.svc.Renew(t.Context(), f.tt.TenantA, id, first)
	if err != nil || next == first || f.fake.Calls("/token") != 2 {
		t.Fatalf("Renew with the stored token: %v, calls %d", err, f.fake.Calls("/token"))
	}
	again, err := f.svc.Renew(t.Context(), f.tt.TenantA, id, first)
	if err != nil || again != next || f.fake.Calls("/token") != 2 {
		t.Errorf("Renew with an older token: %v, calls %d", err, f.fake.Calls("/token"))
	}
	if tok, err := f.svc.Token(t.Context(), f.tt.TenantA, id); err != nil || tok != next {
		t.Errorf("Token after Renew: %v", err)
	}
}
