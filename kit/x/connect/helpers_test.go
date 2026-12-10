package connect_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/stopyellingatme/spinup/kit/auth"
	"github.com/stopyellingatme/spinup/kit/auth/authtest"
	"github.com/stopyellingatme/spinup/kit/config"
	"github.com/stopyellingatme/spinup/kit/crypt"
	"github.com/stopyellingatme/spinup/kit/internal/packsql"
	"github.com/stopyellingatme/spinup/kit/testkit"
	"github.com/stopyellingatme/spinup/kit/x/connect"
	"github.com/stopyellingatme/spinup/kit/x/connect/oauthfake"
)

const (
	fakeBase   = "https://auth.example.com"
	vendorBase = "https://provider.example.com"
	origin     = "https://app.example.com"
	returnTo   = origin + "/settings/connections"
)

var (
	testStart = time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	testRoles = auth.Roles{Names: []string{"admin", "member"}, Admin: "admin", Default: "member"}
	testEnv   = config.Base{Env: "test"}
)

// testKey returns a synthetic data key in standard base64.
func testKey(seed byte) string {
	raw := make([]byte, 32)
	for i := range raw {
		raw[i] = seed*29 + byte(i)*11 + 3
	}
	return base64.StdEncoding.EncodeToString(raw)
}

func keyring(t testing.TB, value string) *crypt.Keyring {
	t.Helper()
	k, err := crypt.Parse(value)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// clock is a settable test clock.
type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.now }
func (c *clock) Add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// logBuffer is a buffer that many goroutines can write.
type logBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *logBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *logBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// testDB returns a pool on a new database with the kit migrations of auth, apikeys, audit, and connect.
func testDB(t *testing.T) *pgxpool.Pool {
	t.Helper()
	if os.Getenv("DATABASE_URL") == "" {
		t.Skip("DATABASE_URL is empty")
	}
	kit := packsql.Kit(t, "auth", "apikeys", "audit", "connect")
	return testkit.DBWithMigrations(t, fstest.MapFS{}, testkit.WithKitMigrations(kit))
}

// genericOptions returns the options of a provider that the fake serves through a base URL.
func genericOptions(name string, fake *oauthfake.Fake) connect.GenericOptions {
	return connect.GenericOptions{
		Name: name, Env: connect.ProviderEnv{APIBase: fakeBase},
		AuthorizeURL: vendorBase + "/authorize", TokenURL: vendorBase + "/token", RevokeURL: vendorBase + "/revoke",
		IdentityURL: vendorBase + "/userinfo", IdentityID: "user_ref", IdentityLabel: "user_mail",
		Scopes: []string{"read", "write"}, ClientAuth: connect.AuthBasic, Transport: fake.Transport(),
	}
}

func newGeneric(t testing.TB, now func() time.Time, o connect.GenericOptions) *connect.Generic {
	t.Helper()
	g, err := connect.NewGeneric(testEnv, o)
	if err != nil {
		t.Fatal(err)
	}
	if now != nil {
		connect.SetGenericClock(g, now)
	}
	return g
}

// fixture is a database, two tenants, the fake, and a service.
type fixture struct {
	t     *testing.T
	pool  *pgxpool.Pool
	clock *clock
	fake  *oauthfake.Fake
	keys  *crypt.Keyring
	logs  *logBuffer
	auth  *auth.Auth
	tt    authtest.Fixture
	svc   *connect.Service
	mux   *http.ServeMux
	// providers are the providers of svc.
	providers []connect.Provider
}

type fixtureOptions struct {
	fake oauthfake.Options
	// providers returns the providers. The default is one generic provider "calendar".
	providers func(f *fixture) []connect.Provider
	opts      []connect.Option
	noKeys    bool
	pool      *pgxpool.Pool
}

func newFixture(t *testing.T, o fixtureOptions) *fixture {
	t.Helper()
	f := &fixture{t: t, clock: &clock{now: testStart}, logs: &logBuffer{}}
	f.pool = o.pool
	if f.pool == nil {
		f.pool = testDB(t)
	}
	if o.fake.Now == nil {
		o.fake.Now = f.clock.Now
	}
	f.fake = oauthfake.New(o.fake)
	f.fake.AddAccount("fake-account-2", "account-2@example.com")
	if !o.noKeys {
		f.keys = keyring(t, "k1:"+testKey(1))
	}
	a, err := auth.New(f.pool, auth.WithSecureCookie(false), auth.WithRoles(testRoles))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close(context.Background()) })
	f.auth = a
	f.tt = authtest.TwoTenants(t, f.pool, testRoles)
	if o.providers == nil {
		o.providers = func(f *fixture) []connect.Provider {
			return []connect.Provider{f.generic(genericOptions("calendar", f.fake))}
		}
	}
	f.providers = o.providers(f)
	f.svc = f.service(f.pool, o.opts...)
	f.mux = http.NewServeMux()
	f.svc.Routes(f.auth)(f.mux)
	return f
}

// generic returns a generic provider on the clock of the fixture.
func (f *fixture) generic(o connect.GenericOptions) *connect.Generic {
	return newGeneric(f.t, f.clock.Now, o)
}

// service returns a service with the providers and keys of the fixture on pool.
func (f *fixture) service(pool *pgxpool.Pool, opts ...connect.Option) *connect.Service {
	f.t.Helper()
	all := append([]connect.Option{connect.WithPublicOrigin(origin), connect.WithRoles(testRoles), connect.WithClock(f.clock.Now),
		connect.WithLogger(slog.New(slog.NewJSONHandler(f.logs, &slog.HandlerOptions{Level: slog.LevelDebug})))}, opts...)
	svc, err := connect.New(pool, f.keys, f.providers, all...)
	if err != nil {
		f.t.Fatal(err)
	}
	return svc
}

// do sends one request to the routes. With u nil the request has no session.
func (f *fixture) do(u *auth.User, method, target string) *httptest.ResponseRecorder {
	f.t.Helper()
	r := httptest.NewRequestWithContext(f.t.Context(), method, origin+target, nil)
	w := httptest.NewRecorder()
	var h http.Handler = f.mux
	if u != nil {
		h = authtest.AsUser(h, *u)
	}
	h.ServeHTTP(w, r)
	return w
}

// start runs the start route as u and returns the authorize URL.
func (f *fixture) start(u auth.User, provider string) string {
	f.t.Helper()
	w := f.do(&u, "POST", connect.SessionPrefix+provider+"/start")
	if w.Code != http.StatusOK {
		f.t.Fatalf("start %s: %d %s", provider, w.Code, w.Body)
	}
	var out struct {
		URL string `json:"url"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || out.URL == "" {
		f.t.Fatalf("start %s: %s: %v", provider, w.Body, err)
	}
	return out.URL
}

// callback sends the redirect URL of the fake to the callback route as u.
func (f *fixture) callback(u *auth.User, redirectURL string) *httptest.ResponseRecorder {
	f.t.Helper()
	parsed, err := url.Parse(redirectURL)
	if err != nil {
		f.t.Fatal(err)
	}
	return f.do(u, "GET", parsed.RequestURI())
}

// location returns the query of the redirect of a callback.
func (f *fixture) location(w *httptest.ResponseRecorder) url.Values {
	f.t.Helper()
	loc := w.Header().Get("Location")
	if w.Code != http.StatusSeeOther || !strings.HasPrefix(loc, returnTo+"?") {
		f.t.Fatalf("callback: %d %q, want 303 to %s", w.Code, loc, returnTo)
	}
	q, _ := url.ParseQuery(strings.TrimPrefix(loc, returnTo+"?"))
	return q
}

// connect runs one flow for the account as u and returns the ID of the row.
func (f *fixture) connect(u auth.User, provider, account string) int64 {
	f.t.Helper()
	redirect, err := f.fake.Approve(f.start(u, provider), account)
	if err != nil {
		f.t.Fatal(err)
	}
	if q := f.location(f.callback(&u, redirect)); q.Get("connected") != provider || len(q) != 1 {
		f.t.Fatalf("callback of %s: %v", provider, q)
	}
	return f.connectionID(u.TenantID, provider, account)
}

// failFlow runs one flow of the provider calendar that must fail and returns the error code of the redirect.
func (f *fixture) failFlow(u auth.User, account string) string {
	f.t.Helper()
	redirect, err := f.fake.Approve(f.start(u, "calendar"), account)
	if err != nil {
		f.t.Fatal(err)
	}
	q := f.location(f.callback(&u, redirect))
	if len(q) != 1 || q.Get("connect_error") == "" {
		f.t.Fatalf("callback: %v, want one connect_error", q)
	}
	return q.Get("connect_error")
}

func (f *fixture) connectionID(tenantID int64, provider, account string) int64 {
	f.t.Helper()
	var id int64
	if err := f.pool.QueryRow(f.t.Context(), `SELECT id FROM connect_connections WHERE tenant_id = $1 AND provider = $2 AND account_id = $3`,
		tenantID, provider, account).Scan(&id); err != nil {
		f.t.Fatalf("read the connection %s %s of tenant %d: %v", provider, account, tenantID, err)
	}
	return id
}

// dbRow is one row of connect_connections as stored.
type dbRow struct {
	TenantID    int64
	Provider    string
	Account     string
	Label       string
	Scopes      []string
	Status      string
	Reason      string
	Generation  int64
	Access      *string
	Refresh     *string
	Expires     *time.Time
	Retry       *time.Time
	ConnectedBy *int64
	Exists      bool
	JSON        string
	RefreshedAt *time.Time
}

func (f *fixture) row(id int64) dbRow {
	f.t.Helper()
	var r dbRow
	err := f.pool.QueryRow(f.t.Context(), `SELECT tenant_id, provider, account_id, account_label, scopes, status, reason, generation,
    access_token, refresh_token, expires_at, retry_at, connected_by, refreshed_at, row_to_json(c)::text
FROM connect_connections c WHERE id = $1`, id).Scan(&r.TenantID, &r.Provider, &r.Account, &r.Label, &r.Scopes, &r.Status, &r.Reason,
		&r.Generation, &r.Access, &r.Refresh, &r.Expires, &r.Retry, &r.ConnectedBy, &r.RefreshedAt, &r.JSON)
	if errors.Is(err, pgx.ErrNoRows) {
		return dbRow{}
	}
	if err != nil {
		f.t.Fatal(err)
	}
	r.Exists = true
	return r
}

// open opens one sealed token of a row with the context of ADR 0049 section 2.9.
func (f *fixture) open(r dbRow, column string, sealed *string) string {
	f.t.Helper()
	if sealed == nil {
		f.t.Fatalf("the %s is NULL", column)
	}
	plain, err := f.keys.Open(crypt.Context{Table: "connect_connections", Column: column, TenantID: r.TenantID, Row: r.Provider + ":" + r.Account}, *sealed)
	if err != nil {
		f.t.Fatalf("open the %s: %v", column, err)
	}
	return string(plain)
}

func (f *fixture) count(sql string, args ...any) int {
	f.t.Helper()
	var n int
	if err := f.pool.QueryRow(f.t.Context(), sql, args...).Scan(&n); err != nil {
		f.t.Fatal(err)
	}
	return n
}

// auditEvent is one row of audit_events.
type auditEvent struct {
	Action, Record string
	Tenant         *int64
	Changes        string
	JSON           string
}

func (f *fixture) auditEvents() []auditEvent {
	f.t.Helper()
	rows, err := f.pool.Query(f.t.Context(), `SELECT action, record_id, tenant_id, coalesce(changes::text, ''), row_to_json(a)::text
FROM audit_events a WHERE table_name = 'connect_connections' ORDER BY id`)
	if err != nil {
		f.t.Fatal(err)
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (auditEvent, error) {
		var e auditEvent
		return e, r.Scan(&e.Action, &e.Record, &e.Tenant, &e.Changes, &e.JSON)
	})
	if err != nil {
		f.t.Fatal(err)
	}
	return out
}

func expectStatus(t *testing.T, w *httptest.ResponseRecorder, status int) {
	t.Helper()
	if w.Code != status {
		t.Fatalf("status %d, want %d: %s", w.Code, status, w.Body)
	}
	if got := w.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
}

// hasTry reports whether err is not nil and the last line of its text starts with "Try: ".
func hasTry(err error) bool {
	if err == nil {
		return false
	}
	text := err.Error()
	return strings.HasPrefix(text[strings.LastIndex(text, "\n")+1:], "Try: ")
}

// expectTry fails the test when the last line of err.Error() does not start with "Try: ".
func expectTry(t *testing.T, err error) {
	t.Helper()
	if !hasTry(err) {
		t.Errorf("the last line of the error is not a Try line: %v", err)
	}
}
