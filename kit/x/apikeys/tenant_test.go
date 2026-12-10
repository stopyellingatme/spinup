package apikeys

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/stopyellingatme/spinup/kit/auth"
	"github.com/stopyellingatme/spinup/kit/auth/authtest"
	"github.com/stopyellingatme/spinup/kit/httpx"
)

// sqlTracer records the SQL text of each query of a pool.
type sqlTracer struct {
	mu  sync.Mutex
	sql []string
}

func (s *sqlTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	s.mu.Lock()
	s.sql = append(s.sql, data.SQL)
	s.mu.Unlock()
	return ctx
}
func (s *sqlTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}
func (s *sqlTracer) take() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.sql
	s.sql = nil
	return out
}

// tracedPool opens a second pool on the database of pool with a tracer.
func tracedPool(t *testing.T, pool *pgxpool.Pool) (*pgxpool.Pool, *sqlTracer) {
	t.Helper()
	cfg := pool.Config()
	tracer := &sqlTracer{}
	cfg.ConnConfig.Tracer = tracer
	traced, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(traced.Close)
	return traced, tracer
}

// TestBearerLookupIsTheKey checks ADR 0043 section 9.4: one query, no row of
// users or memberships, and the role and the tenant of the key.
func TestBearerLookupIsTheKey(t *testing.T) {
	pool := keyDB(t, false)
	ctx := t.Context()
	maker, tenant := keyMember(t, pool, "maker@example.com", "manager")
	_, token, err := dbStore(t, pool, testConfig()).Create(ctx, maker, CreateInput{Role: "staff", Name: "lookup", Scope: ScopeRead})
	if err != nil {
		t.Fatal(err)
	}
	// The user row and the membership no longer agree with the key.
	if _, err = pool.Exec(ctx, `UPDATE users SET role='manager' WHERE id=$1`, maker); err != nil {
		t.Fatal(err)
	}
	traced, tracer := tracedPool(t, pool)
	s := dbStore(t, traced, testConfig())
	tracer.take()
	_, u, err := s.AuthenticateBearer(ctx, token)
	if err != nil || u != (auth.User{ID: maker, Role: "staff", TenantID: tenant}) {
		t.Fatalf("user = %+v %v", u, err)
	}
	queries := tracer.take()
	if len(queries) != 1 {
		t.Fatalf("the lookup ran %d queries: %q", len(queries), queries)
	}
	if regexp.MustCompile(`\b(users|memberships)\b`).MatchString(queries[0]) {
		t.Fatalf("the lookup reads users or memberships: %s", queries[0])
	}
	if !strings.Contains(queries[0], "tenant_id") {
		t.Fatalf("the lookup does not join the plan on the tenant: %s", queries[0])
	}

	// An empty key role reads as the default role of the declared roles.
	if _, err = pool.Exec(ctx, `UPDATE api_keys SET role=''`); err != nil {
		t.Fatal(err)
	}
	if _, u, err = s.AuthenticateBearer(ctx, token); err != nil || u.Role != "staff" {
		t.Fatalf("empty role: %+v %v", u, err)
	}
	custom := dbStore(t, pool, testConfig(), WithRoles(auth.Roles{Names: []string{"owner", "viewer"}, Admin: "owner", Default: "viewer"}))
	if _, u, err = custom.AuthenticateBearer(ctx, token); err != nil || u.Role != "viewer" {
		t.Fatalf("empty role with declared roles: %+v %v", u, err)
	}
	keys, err := s.List(ctx, tenant, 0)
	if err != nil || len(keys) != 1 || keys[0].Role != "staff" {
		t.Fatalf("list with an empty role: %+v %v", keys, err)
	}
}

type tenantFixture struct {
	authtest.Fixture
	t     *testing.T
	pool  *pgxpool.Pool
	auth  *auth.Auth
	store *Store
	mux   *http.ServeMux
}

func newTenantFixture(t *testing.T, cfg Config) *tenantFixture {
	t.Helper()
	t.Setenv("AUTH_RATE_LIMIT", "off")
	pool := keyDB(t, false)
	s := dbStore(t, pool, cfg)
	a, err := auth.New(pool, auth.WithSecureCookie(false), auth.WithBearer(s))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close(context.Background()) })
	mux := http.NewServeMux()
	s.Routes(a)(mux)
	mux.HandleFunc("GET /api/ping", func(w http.ResponseWriter, r *http.Request) {
		u, _ := auth.UserFrom(r.Context())
		_ = httpx.WriteJSON(w, 200, u)
	})
	return &tenantFixture{Fixture: authtest.TwoTenants(t, pool, auth.DefaultRoles()), t: t, pool: pool, auth: a, store: s, mux: mux}
}

// as sends a request as the member u in the tenant of u.
func (f *tenantFixture) as(u auth.User, method, path, body string) *httptest.ResponseRecorder {
	f.t.Helper()
	r := httptest.NewRequestWithContext(f.t.Context(), method, "http://api.test"+path, strings.NewReader(body))
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	f.auth.Middleware()(authtest.AsMember(f.mux, u.ID, u.TenantID, u.Role)).ServeHTTP(w, r)
	return w
}

// bearer sends GET /api/ping with the token through the auth and key middleware.
func (f *tenantFixture) bearer(token string) *httptest.ResponseRecorder {
	f.t.Helper()
	r := httptest.NewRequestWithContext(f.t.Context(), "GET", "http://api.test/api/ping", nil)
	r.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	httpx.Chain(f.mux, f.auth.Middleware(), f.store.Middleware()).ServeHTTP(w, r)
	return w
}

func (f *tenantFixture) create(u auth.User, body string) (id, token string) {
	f.t.Helper()
	w := f.as(u, "POST", "/api/me/keys", body)
	if w.Code != 201 {
		f.t.Fatalf("create as %s: %d %s", u.Email, w.Code, w.Body)
	}
	got := decode(f.t, w)
	return strconv.FormatInt(int64(got["key"].(map[string]any)["id"].(float64)), 10), got["token"].(string)
}

type keyList struct {
	Keys []struct {
		ID         int64  `json:"id"`
		Role       string `json:"role"`
		MakerEmail string `json:"maker_email"`
		Mine       bool   `json:"mine"`
	} `json:"keys"`
	Assignable []string `json:"assignable_roles"`
}

func (f *tenantFixture) list(u auth.User) keyList {
	f.t.Helper()
	w := f.as(u, "GET", "/api/me/keys", "")
	if w.Code != 200 {
		f.t.Fatalf("list as %s: %d %s", u.Email, w.Code, w.Body)
	}
	var out keyList
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		f.t.Fatal(err)
	}
	return out
}

// TestKeyAfterTheMakerLeaves checks that a key works after its maker leaves the
// tenant, and that a member with the admin role revokes it (ADR 0043 section 9.8).
func TestKeyAfterTheMakerLeaves(t *testing.T) {
	f := newTenantFixture(t, testConfig())
	id, token := f.create(f.MemberA, `{"name":"left","scope":"read"}`)
	if err := f.auth.RemoveMember(t.Context(), f.TenantA, f.MemberA.Email); err != nil {
		t.Fatal(err)
	}
	_, u, err := f.store.AuthenticateBearer(t.Context(), token)
	if err != nil || u != (auth.User{ID: f.MemberA.ID, Role: "staff", TenantID: f.TenantA}) {
		t.Fatalf("the key after the maker left: %+v %v", u, err)
	}
	if w := f.bearer(token); w.Code != 200 || !strings.Contains(w.Body.String(), `"tenant_id":`+strconv.FormatInt(f.TenantA, 10)) {
		t.Fatalf("request with the key: %d %s", w.Code, w.Body)
	}
	// The admin of tenant A sees the key and revokes it.
	if keys := f.list(f.AdminA).Keys; len(keys) != 1 || keys[0].MakerEmail != f.MemberA.Email || keys[0].Mine {
		t.Fatalf("keys of the admin = %+v", keys)
	}
	if w := f.as(f.AdminA, "DELETE", "/api/me/keys/"+id, ""); w.Code != 204 {
		t.Fatalf("revoke as the admin: %d %s", w.Code, w.Body)
	}
	if w := f.bearer(token); w.Code != 401 {
		t.Fatalf("the revoked key: %d %s", w.Code, w.Body)
	}
}

// TestRoutesAcrossTenants checks the list, revoke, and role rules of the
// session routes (ADR 0043 sections 9.3, 9.5, and 9.8).
func TestRoutesAcrossTenants(t *testing.T) {
	f := newTenantFixture(t, testConfig())
	adminKey, adminToken := f.create(f.AdminA, `{"name":"admin","scope":"write"}`)
	memberKey, _ := f.create(f.MemberA, `{"name":"member","scope":"read"}`)
	staffKey, _ := f.create(f.AdminA, `{"name":"staff","scope":"read","role":"staff"}`)

	// With no role, a key gets the membership role of its maker, in the active tenant.
	_, u, err := f.store.AuthenticateBearer(t.Context(), adminToken)
	if err != nil || u != (auth.User{ID: f.AdminA.ID, Role: "manager", TenantID: f.TenantA}) {
		t.Fatalf("key of the admin: %+v %v", u, err)
	}

	// A member sees only the keys of the member. The admin sees each key of the tenant.
	member := f.list(f.MemberA)
	if len(member.Keys) != 1 || strconv.FormatInt(member.Keys[0].ID, 10) != memberKey || !member.Keys[0].Mine || member.Keys[0].Role != "staff" || member.Keys[0].MakerEmail != f.MemberA.Email {
		t.Fatalf("keys of the member = %+v", member.Keys)
	}
	if strings.Join(member.Assignable, ",") != "staff" {
		t.Fatalf("assignable roles of the member = %v", member.Assignable)
	}
	admin := f.list(f.AdminA)
	if len(admin.Keys) != 3 || strings.Join(admin.Assignable, ",") != "manager,staff" {
		t.Fatalf("keys of the admin = %+v", admin)
	}
	roles := map[string]string{}
	for _, k := range admin.Keys {
		roles[strconv.FormatInt(k.ID, 10)] = k.Role
		if k.Mine != (k.MakerEmail == f.AdminA.Email) {
			t.Errorf("key %d: mine=%v maker=%s", k.ID, k.Mine, k.MakerEmail)
		}
	}
	if roles[adminKey] != "manager" || roles[memberKey] != "staff" || roles[staffKey] != "staff" {
		t.Fatalf("roles = %v", roles)
	}

	// A member of tenant B cannot list or revoke a key of tenant A.
	if keys := f.list(f.AdminB).Keys; len(keys) != 0 {
		t.Fatalf("keys of tenant B = %+v", keys)
	}
	for _, id := range []string{adminKey, memberKey} {
		if w := f.as(f.AdminB, "DELETE", "/api/me/keys/"+id, ""); w.Code != 404 {
			t.Fatalf("revoke from tenant B: %d %s", w.Code, w.Body)
		}
	}
	// A member cannot revoke the key of another member.
	if w := f.as(f.MemberA, "DELETE", "/api/me/keys/"+adminKey, ""); w.Code != 404 {
		t.Fatalf("revoke of the key of the admin: %d %s", w.Code, w.Body)
	}
	if w := f.as(f.MemberA, "DELETE", "/api/me/keys/"+memberKey, ""); w.Code != 204 {
		t.Fatalf("revoke of an own key: %d %s", w.Code, w.Body)
	}

	// A member with the default role cannot make a key with the admin role.
	w := f.as(f.MemberA, "POST", "/api/me/keys", `{"name":"x","scope":"read","role":"manager"}`)
	if w.Code != 422 || !strings.Contains(w.Body.String(), "The role manager is higher than your role. Try: pick your role or a lower one.") {
		t.Fatalf("a higher role: %d %s", w.Code, w.Body)
	}
	w = f.as(f.MemberA, "POST", "/api/me/keys", `{"name":"x","scope":"read","role":"owner"}`)
	if w.Code != 422 || fieldsOf(t, w) != "role" {
		t.Fatalf("an undeclared role: %d %s", w.Code, w.Body)
	}
	if _, _, err := f.store.Create(t.Context(), f.MemberA.ID, CreateInput{TenantID: f.TenantA, Role: "manager", Name: "x", Scope: ScopeRead}); !errors.Is(err, ErrRoleTooHigh) {
		t.Fatalf("store create with a higher role: %v", err)
	}
	if _, _, err := f.store.Create(t.Context(), f.AdminB.ID, CreateInput{TenantID: f.TenantA, Name: "x", Scope: ScopeRead}); !errors.Is(err, ErrNotMember) {
		t.Fatalf("store create in another tenant: %v", err)
	}

	// A session with no active tenant gets 401.
	r := httptest.NewRequestWithContext(t.Context(), "GET", "http://api.test/api/me/keys", nil)
	rec := httptest.NewRecorder()
	f.auth.Middleware()(authtest.AsUser(f.mux, auth.User{ID: f.MemberA.ID, Role: "staff"})).ServeHTTP(rec, r)
	if rec.Code != 401 || !strings.Contains(rec.Body.String(), "Try:") {
		t.Fatalf("no active tenant: %d %s", rec.Code, rec.Body)
	}
}

// TestQuotaCountsForTheTenant checks that the keys of two makers in one tenant
// share the quota, and that the key limit counts for the tenant (ADR 0043 section 9.6).
func TestQuotaCountsForTheTenant(t *testing.T) {
	cfg := testConfig()
	cfg.Plans["free"] = Plan{PerMinute: 2, PerDay: 1000}
	cfg.MaxKeys = 2
	f := newTenantFixture(t, cfg)
	_, adminToken := f.create(f.AdminA, `{"name":"a","scope":"read"}`)
	_, memberToken := f.create(f.MemberA, `{"name":"b","scope":"read"}`)
	_, otherToken := f.create(f.AdminB, `{"name":"c","scope":"read"}`)
	for i, token := range []string{adminToken, memberToken} {
		if w := f.bearer(token); w.Code != 200 {
			t.Fatalf("request %d: %d %s", i, w.Code, w.Body)
		}
	}
	if w := f.bearer(adminToken); w.Code != 429 {
		t.Fatalf("third request of the tenant: %d %s", w.Code, w.Body)
	}
	if w := f.bearer(otherToken); w.Code != 200 {
		t.Fatalf("request of another tenant: %d %s", w.Code, w.Body)
	}
	// The tenant has two keys, so a third key of either maker fails.
	if w := f.as(f.MemberA, "POST", "/api/me/keys", `{"name":"x","scope":"read"}`); w.Code != 422 || !strings.Contains(w.Body.String(), "maximum of 2 keys") {
		t.Fatalf("key limit: %d %s", w.Code, w.Body)
	}
}

// TestCreateLimitIsSerial checks that two creates at the limit of a tenant make
// one key.
func TestCreateLimitIsSerial(t *testing.T) {
	cfg := testConfig()
	cfg.MaxKeys = 1
	f := newTenantFixture(t, cfg)
	for round := range 5 {
		if _, err := f.pool.Exec(t.Context(), `DELETE FROM api_keys`); err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		errs := make([]error, 2)
		for i, u := range []auth.User{f.AdminA, f.MemberA} {
			wg.Go(func() {
				_, _, errs[i] = f.store.Create(t.Context(), u.ID, CreateInput{TenantID: f.TenantA, Name: "race", Scope: ScopeRead})
			})
		}
		wg.Wait()
		var count int
		if err := f.pool.QueryRow(t.Context(), `SELECT count(*) FROM api_keys WHERE tenant_id=$1`, f.TenantA).Scan(&count); err != nil || count != 1 {
			t.Fatalf("round %d: keys=%d %v errors=%v", round, count, err, errs)
		}
		if (errs[0] == nil) == (errs[1] == nil) || !errors.Is(errs[0], ErrTooManyKeys) && !errors.Is(errs[1], ErrTooManyKeys) {
			t.Fatalf("round %d: errors=%v", round, errs)
		}
	}
}

// TestSetPlanForUserWrapper checks the wrapper that kit/x/billing calls until M1f.
func TestSetPlanForUserWrapper(t *testing.T) {
	pool := keyDB(t, false)
	cfg := testConfig()
	cfg.Plans["pro"] = Plan{PerMinute: 100, PerDay: 5000}
	s := dbStore(t, pool, cfg)
	id, tenant := keyMember(t, pool, "wrapper@example.com", "manager")
	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err = s.SetPlanForUser(t.Context(), tx, id, "pro"); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if name, _, err := s.PlanOfTenant(t.Context(), tenant); err != nil || name != "pro" {
		t.Fatalf("plan of the tenant = %s %v", name, err)
	}
	if name, _, err := s.PlanOf(t.Context(), id); err != nil || name != "pro" {
		t.Fatalf("plan of the user = %s %v", name, err)
	}
	if err = pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error { return s.SetPlanForTenant(t.Context(), tx, tenant, "free") }); err != nil {
		t.Fatal(err)
	}
	if name, _, err := s.PlanOf(t.Context(), id); err != nil || name != "free" {
		t.Fatalf("plan after SetPlanForTenant = %s %v", name, err)
	}
}

// TestWrappersMakeThePersonalTenant checks a user row with no personal tenant,
// as a test inserts it. The user wrappers make the tenant and the membership.
func TestWrappersMakeThePersonalTenant(t *testing.T) {
	pool := keyDB(t, false)
	cfg := testConfig()
	cfg.Plans["pro"] = Plan{PerMinute: 100, PerDay: 5000}
	s := dbStore(t, pool, cfg)
	ctx := t.Context()
	var id int64
	if err := pool.QueryRow(ctx, `INSERT INTO users(email,password_hash,role) VALUES('bare@example.com','unused','staff') RETURNING id`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if name, _, err := s.PlanOf(ctx, id); err != nil || name != "free" {
		t.Fatalf("plan of a user with no tenant = %s %v", name, err)
	}
	k, token, err := s.Create(ctx, id, CreateInput{Name: "bare", Scope: ScopeRead})
	if err != nil || k.Role != "staff" {
		t.Fatalf("create = %+v %v", k, err)
	}
	tenant := personalTenant(t, pool, id)
	if _, u, err := s.AuthenticateBearer(ctx, token); err != nil || u != (auth.User{ID: id, Role: "staff", TenantID: tenant}) {
		t.Fatalf("user = %+v %v", u, err)
	}
	if err = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error { return s.SetPlanForUser(ctx, tx, id, "pro") }); err != nil {
		t.Fatal(err)
	}
	if name, _, err := s.PlanOfTenant(ctx, tenant); err != nil || name != "pro" {
		t.Fatalf("plan = %s %v", name, err)
	}
	if err = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error { return s.SetPlanForUser(ctx, tx, 999999, "pro") }); !errors.Is(err, ErrUserNotFound) {
		t.Fatalf("missing user: %v", err)
	}
}
