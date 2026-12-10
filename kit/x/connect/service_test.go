package connect_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/stopyellingatme/spinup/kit/x/connect"
	"github.com/stopyellingatme/spinup/kit/x/connect/oauthfake"
)

// lazyPool returns a pool that never connects. New does not use the database.
func lazyPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool, err := pgxpool.New(t.Context(), "postgres://user@db.invalid:5432/none?sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func TestNewChecks(t *testing.T) {
	t.Parallel()
	fake := oauthfake.New(oauthfake.Options{})
	gen := func(name string, mod func(*connect.GenericOptions)) connect.Provider {
		o := genericOptions(name, fake)
		if mod != nil {
			mod(&o)
		}
		return newGeneric(t, nil, o)
	}
	keys := keyring(t, "k1:"+testKey(1))
	for _, c := range []struct {
		name      string
		providers []connect.Provider
		opts      []connect.Option
		want      string
	}{
		{"two providers of one name", []connect.Provider{gen("calendar", nil), gen("calendar", nil)}, nil, "listed twice"},
		{"a name outside the pattern", []connect.Provider{namedProvider{gen("calendar", nil), "bad-name"}}, nil, "not valid"},
		{"one scope with another IdentityURL", []connect.Provider{gen("calendar", nil), gen("mail", func(o *connect.GenericOptions) {
			o.IdentityURL = vendorBase + "/me"
		})}, nil, "read the identity in different ways"},
		{"one scope with another IdentityID", []connect.Provider{gen("calendar", nil), gen("mail", func(o *connect.GenericOptions) {
			o.IdentityID = "id"
		})}, nil, "read the identity in different ways"},
		{"a nil provider", []connect.Provider{nil}, nil, "nil"},
		{"a return path of another origin", nil, []connect.Option{connect.WithReturnPath("//evil.example.com/x")}, "return path"},
		{"a negative early refresh", nil, []connect.Option{connect.WithEarlyRefresh(-1)}, "negative"},
	} {
		_, err := connect.New(lazyPool(t), keys, c.providers, c.opts...)
		if err == nil || !strings.Contains(err.Error(), c.want) || !strings.Contains(err.Error(), "\nTry: ") {
			t.Errorf("%s: New = %v", c.name, err)
		}
	}
	// Two scopes may read the identity in different ways, and one scope with one rule passes.
	ok := [][]connect.Provider{
		{gen("calendar", nil), gen("mail", func(o *connect.GenericOptions) { o.IdentityURL, o.RevokeScope = "", "scope-b" })},
		{gen("calendar", nil), gen("mail", nil)},
	}
	for i, list := range ok {
		if _, err := connect.New(lazyPool(t), keys, list); err != nil {
			t.Errorf("case %d: New = %v", i, err)
		}
	}
	if _, err := connect.New(nil, keys, nil); err == nil || !strings.Contains(err.Error(), "\nTry: ") {
		t.Errorf("New with no pool = %v", err)
	}
}

// namedProvider gives a provider another name.
type namedProvider struct {
	connect.Provider
	name string
}

func (n namedProvider) Name() string { return n.name }

// TestNilKeyring covers ADR 0049 section 5.2: with no data key the service fails closed.
func TestNilKeyring(t *testing.T) {
	t.Parallel()
	f := newFixture(t, fixtureOptions{noKeys: true})
	ctx := t.Context()
	// A row that an earlier start with a key stored.
	var id int64
	if err := f.pool.QueryRow(ctx, `INSERT INTO connect_connections (tenant_id, provider, account_id, access_token) VALUES ($1, 'calendar', 'fake-account-1', 'sc1.k1.x') RETURNING id`,
		f.tt.TenantA).Scan(&id); err != nil {
		t.Fatal(err)
	}
	admin := f.tt.AdminA
	for _, c := range []struct{ method, path string }{
		{"GET", connect.SessionPrefix + "connections"},
		{"POST", connect.SessionPrefix + "calendar/start"},
		{"DELETE", connect.SessionPrefix + "connections/1"},
		{"GET", connect.SessionPrefix + "calendar/callback?code=c&state=s"},
	} {
		w := f.do(&admin, c.method, c.path)
		expectStatus(t, w, http.StatusServiceUnavailable)
		if !strings.Contains(w.Body.String(), "DATA_KEYS") || !strings.Contains(w.Body.String(), "Try:") {
			t.Errorf("%s %s: %s", c.method, c.path, w.Body)
		}
	}
	if _, err := f.svc.Token(ctx, f.tt.TenantA, id); !errors.Is(err, connect.ErrNotConfigured) || !strings.Contains(err.Error(), "\nTry: ") {
		t.Errorf("Token = %v", err)
	}
	if _, err := f.svc.Header(ctx, f.tt.TenantA, id); !errors.Is(err, connect.ErrNotConfigured) {
		t.Errorf("Header = %v", err)
	}
	if _, err := f.svc.Renew(ctx, f.tt.TenantA, id, "x"); !errors.Is(err, connect.ErrNotConfigured) {
		t.Errorf("Renew = %v", err)
	}
	list, err := f.svc.List(ctx, f.tt.TenantA)
	if err != nil || len(list) != 1 || list[0].ID != id {
		t.Errorf("List = %v, %v", list, err)
	}
	if c, err := f.svc.Get(ctx, f.tt.TenantA, id); err != nil || c.Provider != "calendar" || c.Status != "active" {
		t.Errorf("Get = %+v, %v", c, err)
	}
	if f.fake.Calls("/token")+f.fake.Calls("/revoke") != 0 {
		t.Error("the service made a call with no data key")
	}
}

// TestConnectionJSON checks that a connection in JSON holds no token and no tenant (ADR 0049 section 5.4).
func TestConnectionJSON(t *testing.T) {
	t.Parallel()
	data, err := json.Marshal(connect.Connection{ID: 1, TenantID: 7, Provider: "calendar", AccountID: "a", Scopes: []string{"read"}, Status: "active"})
	if err != nil {
		t.Fatal(err)
	}
	var keys map[string]any
	_ = json.Unmarshal(data, &keys)
	for k := range keys {
		if strings.Contains(k, "token") || strings.Contains(k, "tenant") {
			t.Errorf("the JSON has the field %s", k)
		}
	}
}

// TestLockKey checks that the key of the account lock is a stable hash of the scope and the account (ADR 0049 section 9.2).
func TestLockKey(t *testing.T) {
	t.Parallel()
	k := connect.LockKey("scope:"+vendorBase+"/token", "fake-account-1")
	if k != connect.LockKey("scope:"+vendorBase+"/token", "fake-account-1") {
		t.Fatal("the lock key is not stable")
	}
	for _, other := range []int64{
		connect.LockKey("scope:"+vendorBase+"/token", "fake-account-2"),
		connect.LockKey("scope:other", "fake-account-1"),
		connect.LockKey("scope:"+vendorBase+"/tokenfake-account-1", ""),
	} {
		if other == k {
			t.Error("two places have one lock key")
		}
	}
}
