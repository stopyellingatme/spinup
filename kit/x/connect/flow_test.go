package connect_test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stopyellingatme/spinup/kit/auth"
	"github.com/stopyellingatme/spinup/kit/auth/authtest"
	"github.com/stopyellingatme/spinup/kit/crypt"
	"github.com/stopyellingatme/spinup/kit/httpx"
	"github.com/stopyellingatme/spinup/kit/x/apikeys"
	"github.com/stopyellingatme/spinup/kit/x/connect"
	"github.com/stopyellingatme/spinup/kit/x/connect/oauthfake"
)

func TestFlow(t *testing.T) {
	t.Parallel()
	f := newFixture(t, fixtureOptions{})
	admin := f.tt.AdminA
	w := f.do(&admin, "POST", connect.SessionPrefix+"calendar/start")
	expectStatus(t, w, http.StatusOK)
	var start struct {
		URL string `json:"url"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &start); err != nil {
		t.Fatal(err)
	}
	redirect, err := f.fake.Approve(start.URL, "fake-account-1")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(redirect, origin+"/api/connect/calendar/callback?") {
		t.Fatalf("the redirect URL of the provider = %q", redirect)
	}
	w = f.callback(&admin, redirect)
	expectStatus(t, w, http.StatusSeeOther)
	if got := w.Header().Get("Location"); got != returnTo+"?connected=calendar" {
		t.Errorf("Location = %q", got)
	}
	list, err := f.svc.List(t.Context(), f.tt.TenantA)
	if err != nil || len(list) != 1 {
		t.Fatalf("List = %v, %v", list, err)
	}
	r := f.row(list[0].ID)
	if r.Status != "active" || r.Account != "fake-account-1" || r.Label != "account-1@example.com" || !slices.Equal(r.Scopes, []string{"read", "write"}) ||
		r.Generation != 1 || r.ConnectedBy == nil || *r.ConnectedBy != admin.ID || r.Expires == nil || !r.Expires.Equal(testStart.Add(time.Hour)) {
		t.Errorf("the row: %+v", r)
	}
	for _, sealed := range []*string{r.Access, r.Refresh} {
		if sealed == nil || !strings.HasPrefix(*sealed, "sc1.k1.") {
			t.Fatalf("a token column is not a value of crypt.Seal: %v", sealed)
		}
	}
	access, refresh := f.open(r, "access_token", r.Access), f.open(r, "refresh_token", r.Refresh)
	if acc, _, ok := f.fake.Lookup(access); !ok || acc != "fake-account-1" {
		t.Errorf("the stored access token is not the token of the fake: %v", ok)
	}
	if !strings.HasPrefix(refresh, "fake-refresh-") {
		t.Errorf("the stored refresh token is %q", refresh)
	}
	// A value of another column of the same row does not open in the place of the access token.
	if _, err := f.keys.Open(crypt.Context{Table: "connect_connections", Column: "access_token", TenantID: r.TenantID, Row: r.Provider + ":" + r.Account}, *r.Refresh); err == nil {
		t.Error("the refresh token opens as the access token")
	}
	if strings.Contains(r.JSON, access) || strings.Contains(r.JSON, refresh) {
		t.Errorf("a column holds a plaintext token: %s", r.JSON)
	}
	if n := f.count(`SELECT count(*) FROM connect_states`); n != 0 {
		t.Errorf("%d states stay after the flow", n)
	}
	w = f.do(&admin, "GET", connect.SessionPrefix+"connections")
	expectStatus(t, w, http.StatusOK)
	body := w.Body.String()
	if strings.Contains(body, access) || strings.Contains(body, refresh) || strings.Contains(body, "sc1.") || strings.Contains(body, "token") {
		t.Errorf("the list answer holds a token: %s", body)
	}
	var out struct {
		Providers   []string             `json:"providers"`
		Connections []connect.Connection `json:"connections"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || !slices.Equal(out.Providers, []string{"calendar"}) || len(out.Connections) != 1 ||
		out.Connections[0].ID != list[0].ID || out.Connections[0].Status != "active" {
		t.Errorf("the list answer: %s %v", body, err)
	}
	if tok, err := f.svc.Token(t.Context(), f.tt.TenantA, list[0].ID); err != nil || tok != access {
		t.Errorf("Token = %v", err)
	}
	if h, err := f.svc.Header(t.Context(), f.tt.TenantA, list[0].ID); err != nil || h.Get("Authorization") != "Bearer "+access {
		t.Errorf("Header = %v", err)
	}
	// The start route of a provider that the service does not hold.
	expectStatus(t, f.do(&admin, "POST", connect.SessionPrefix+"other/start"), http.StatusNotFound)
	expectStatus(t, f.do(&admin, "DELETE", connect.SessionPrefix+"connections/abc"), http.StatusNotFound)
}

func TestGuards(t *testing.T) {
	t.Parallel()
	f := newFixture(t, fixtureOptions{})
	id := f.connect(f.tt.AdminA, "calendar", "fake-account-1")
	member := f.tt.MemberA
	routes := []struct{ method, path string }{
		{"GET", connect.SessionPrefix + "connections"},
		{"POST", connect.SessionPrefix + "calendar/start"},
		{"DELETE", connect.SessionPrefix + "connections/" + itoa(id)},
	}
	for _, r := range routes {
		expectStatus(t, f.do(&member, r.method, r.path), http.StatusForbidden)
		expectStatus(t, f.do(nil, r.method, r.path), http.StatusUnauthorized)
	}
	redirect, err := f.fake.Approve(f.start(f.tt.AdminA, "calendar"), "fake-account-1")
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range []*auth.User{&member, nil, {ID: f.tt.AdminA.ID, Role: "admin"}} {
		w := f.callback(u, redirect)
		expectStatus(t, w, http.StatusSeeOther)
		if q := f.location(w); q.Get("connect_error") != "session" {
			t.Errorf("the callback as %+v: %v", u, q)
		}
	}
	if !f.row(id).Exists || f.row(id).Generation != 1 || f.fake.Calls("/token") != 1 {
		t.Error("a refused request changed the row or made a token call")
	}
	// The state is still open: the admin can finish the flow.
	if q := f.location(f.callback(&f.tt.AdminA, redirect)); q.Get("connected") != "calendar" {
		t.Errorf("the admin callback: %v", q)
	}
}

func itoa(n int64) string {
	b, _ := json.Marshal(n)
	return string(b)
}

// TestAPIKeyRefused checks that a Bearer API key does not pass a route of the module.
func TestAPIKeyRefused(t *testing.T) {
	t.Setenv("AUTH_RATE_LIMIT", "off")
	for _, sessionOnly := range []bool{true, false} {
		t.Run(map[bool]string{true: "session only", false: "no session only rule"}[sessionOnly], func(t *testing.T) {
			f := newFixture(t, fixtureOptions{})
			id := f.connect(f.tt.AdminA, "calendar", "fake-account-1")
			var opts []apikeys.StoreOption
			if sessionOnly {
				opts = append(opts, apikeys.WithSessionOnly(connect.SessionPrefix))
			}
			keys, err := apikeys.NewStore(f.pool, apikeys.Config{Prefix: "app", DefaultPlan: "free", MaxKeys: 5,
				Plans: map[string]apikeys.Plan{"free": {PerMinute: 60, PerDay: 1000}}}, opts...)
			if err != nil {
				t.Fatal(err)
			}
			a, err := auth.New(f.pool, auth.WithSecureCookie(false), auth.WithRoles(testRoles), auth.WithBearer(keys))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = a.Close(context.Background()) })
			_, token, err := keys.Create(t.Context(), f.tt.AdminA.ID, apikeys.CreateInput{TenantID: f.tt.TenantA, Name: "test key", Scope: apikeys.ScopeWrite})
			if err != nil {
				t.Fatal(err)
			}
			mux := http.NewServeMux()
			f.svc.Routes(a)(mux)
			h := httpx.Chain(mux, a.Middleware(), keys.Middleware())
			send := func(method, path string) *httptest.ResponseRecorder {
				r := httptest.NewRequestWithContext(t.Context(), method, origin+path, nil)
				r.Header.Set("Authorization", "Bearer "+token)
				w := httptest.NewRecorder()
				h.ServeHTTP(w, r)
				return w
			}
			for _, r := range []struct{ method, path string }{
				{"GET", connect.SessionPrefix + "connections"},
				{"POST", connect.SessionPrefix + "calendar/start"},
				{"DELETE", connect.SessionPrefix + "connections/" + itoa(id)},
			} {
				if w := send(r.method, r.path); w.Code != http.StatusUnauthorized && w.Code != http.StatusForbidden {
					t.Errorf("%s %s with an API key: %d %s", r.method, r.path, w.Code, w.Body)
				}
			}
			redirect, err := f.fake.Approve(f.start(f.tt.AdminA, "calendar"), "fake-account-1")
			if err != nil {
				t.Fatal(err)
			}
			u, _ := url.Parse(redirect)
			// The session-only rule refuses the key before the route. Without it the route refuses the key.
			w := send("GET", u.RequestURI())
			refused := w.Code == http.StatusUnauthorized || w.Code == http.StatusForbidden
			redirected := w.Code == http.StatusSeeOther && w.Header().Get("Location") == returnTo+"?connect_error=session"
			if !redirected && (!sessionOnly || !refused) {
				t.Errorf("the callback with an API key: %d %q", w.Code, w.Header().Get("Location"))
			}
			if !f.row(id).Exists || f.row(id).Generation != 1 || f.fake.Calls("/revoke") != 0 {
				t.Error("a request with an API key changed the connection")
			}
		})
	}
}

// stateOf returns the state of an authorize URL.
func stateOf(t *testing.T, authURL string) string {
	t.Helper()
	u, err := url.Parse(authURL)
	if err != nil {
		t.Fatal(err)
	}
	return u.Query().Get("state")
}

func TestState(t *testing.T) {
	t.Parallel()
	f := newFixture(t, fixtureOptions{providers: func(f *fixture) []connect.Provider {
		return []connect.Provider{f.generic(genericOptions("calendar", f.fake)), f.generic(genericOptions("mail", f.fake))}
	}})
	admin := f.tt.AdminA
	expectCode := func(name string, u *auth.User, redirect, want string) {
		t.Helper()
		before := f.fake.Calls("/token")
		if q := f.location(f.callback(u, redirect)); q.Get("connect_error") != want || len(q) != 1 {
			t.Errorf("%s: %v, want connect_error=%s", name, q, want)
		}
		if want != "" && f.fake.Calls("/token") != before {
			t.Errorf("%s: the refused callback made a token call", name)
		}
	}

	// The row holds the digest of the state and a sealed verifier.
	authURL := f.start(admin, "calendar")
	state := stateOf(t, authURL)
	raw, err := base64.RawURLEncoding.Strict().DecodeString(state)
	if err != nil || len(raw) != 32 {
		t.Fatalf("the state %q is not 32 bytes in base64url: %v", state, err)
	}
	var (
		digest   []byte
		sealed   string
		rowJSON  string
		expires  time.Time
		tenantID int64
	)
	if err := f.pool.QueryRow(t.Context(), `SELECT state_digest, verifier, expires_at, tenant_id, row_to_json(s)::text FROM connect_states s`).Scan(&digest, &sealed, &expires, &tenantID, &rowJSON); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	if string(digest) != string(sum[:]) || strings.Contains(rowJSON, state) || !expires.Equal(testStart.Add(10*time.Minute)) || tenantID != f.tt.TenantA {
		t.Errorf("the state row: %s", rowJSON)
	}
	plain, err := f.keys.Open(crypt.Context{Table: "connect_states", Column: "verifier", TenantID: f.tt.TenantA, Row: hexOf(sum[:])}, sealed)
	if err != nil {
		t.Fatalf("the verifier does not open: %v", err)
	}
	u, _ := url.Parse(authURL)
	if len(plain) != 43 || challengeOf(string(plain)) != u.Query().Get("code_challenge") || strings.Contains(rowJSON, string(plain)) {
		t.Errorf("the verifier %q does not match the challenge", plain)
	}

	// A new start of the same user, tenant, and provider removes the old state.
	old, err := f.fake.Approve(authURL, "fake-account-1")
	if err != nil {
		t.Fatal(err)
	}
	fresh, err := f.fake.Approve(f.start(admin, "calendar"), "fake-account-1")
	if err != nil {
		t.Fatal(err)
	}
	if n := f.count(`SELECT count(*) FROM connect_states`); n != 1 {
		t.Errorf("%d states after two starts, want 1", n)
	}
	expectCode("an old state", &admin, old, "state")
	// A state works one time.
	expectCode("the first use", &admin, fresh, "")
	expectCode("the second use", &admin, fresh, "state")

	// A state past 10 minutes.
	late, err := f.fake.Approve(f.start(admin, "calendar"), "fake-account-1")
	if err != nil {
		t.Fatal(err)
	}
	f.clock.Add(10*time.Minute + time.Second)
	expectCode("a state past its end", &admin, late, "state")

	// A state of tenant A in a session whose active tenant is B.
	cross, err := f.fake.Approve(f.start(admin, "calendar"), "fake-account-2")
	if err != nil {
		t.Fatal(err)
	}
	authtest.AddMember(t, f.pool, f.tt.TenantB, admin.ID, "admin")
	inB := auth.User{ID: admin.ID, Email: admin.Email, Role: "admin", TenantID: f.tt.TenantB}
	expectCode("a state of another tenant", &inB, cross, "state")
	if n := f.count(`SELECT count(*) FROM connect_connections WHERE tenant_id = $1`, f.tt.TenantB); n != 0 {
		t.Errorf("tenant B has %d rows", n)
	}

	// A state of another user.
	authtest.AddMember(t, f.pool, f.tt.TenantA, f.tt.AdminB.ID, "admin")
	other := auth.User{ID: f.tt.AdminB.ID, Email: f.tt.AdminB.Email, Role: "admin", TenantID: f.tt.TenantA}
	byOther, err := f.fake.Approve(f.start(admin, "calendar"), "fake-account-2")
	if err != nil {
		t.Fatal(err)
	}
	expectCode("a state of another user", &other, byOther, "state")

	// A state for another provider path.
	wrongPath, err := f.fake.Approve(f.start(admin, "calendar"), "fake-account-2")
	if err != nil {
		t.Fatal(err)
	}
	expectCode("a state of another provider", &admin, strings.Replace(wrongPath, "/calendar/callback", "/mail/callback", 1), "state")

	// No state, and a state of another form.
	expectCode("no state", &admin, origin+"/api/connect/calendar/callback?code=c", "state")
	expectCode("a short state", &admin, origin+"/api/connect/calendar/callback?code=c&state=abc", "state")

	// A denial makes no token call.
	denied, err := f.fake.Deny(f.start(admin, "calendar"))
	if err != nil {
		t.Fatal(err)
	}
	expectCode("a denial", &admin, denied, "denied")
	if n := f.count(`SELECT count(*) FROM connect_states`); n != 0 {
		t.Errorf("%d states stay", n)
	}
	if n := f.count(`SELECT count(*) FROM connect_connections`); n != 1 {
		t.Errorf("%d connections, want the one of the first use", n)
	}
}

func hexOf(b []byte) string {
	const digits = "0123456789abcdef"
	out := make([]byte, 0, 2*len(b))
	for _, c := range b {
		out = append(out, digits[c>>4], digits[c&15])
	}
	return string(out)
}

// stripper removes the refresh token from the token answer when strip is set.
type stripper struct {
	*connect.Generic
	strip *atomic.Bool
}

func (s stripper) Exchange(ctx context.Context, p connect.ExchangeParams) (connect.Token, error) {
	t, err := s.Generic.Exchange(ctx, p)
	if s.strip.Load() {
		t.Refresh = ""
	}
	return t, err
}

// TestGrantChecks covers ADR 0049 sections 6.5 and 6.6.
func TestGrantChecks(t *testing.T) {
	t.Parallel()
	strip := &atomic.Bool{}
	f := newFixture(t, fixtureOptions{providers: func(f *fixture) []connect.Provider {
		return []connect.Provider{stripper{f.generic(genericOptions("calendar", f.fake)), strip}}
	}})
	admin := f.tt.AdminA

	// A missing scope.
	redirect, err := f.fake.Approve(f.start(admin, "calendar"), "fake-account-1", "read")
	if err != nil {
		t.Fatal(err)
	}
	if q := f.location(f.callback(&admin, redirect)); q.Get("connect_error") != "scope" {
		t.Errorf("a missing scope: %v", q)
	}

	// A token with an end and no refresh token, for a new account. The identity call runs first.
	strip.Store(true)
	userinfo := f.fake.Calls("/userinfo")
	if code := f.failFlow(admin, "fake-account-1"); code != "no_refresh" {
		t.Errorf("no refresh token: %s", code)
	}
	if got := f.fake.Calls("/userinfo") - userinfo; got != 1 {
		t.Errorf("the refused flow made %d calls at /userinfo, want 1", got)
	}
	if n := f.count(`SELECT count(*) FROM connect_connections`); n != 0 {
		t.Fatalf("a refused flow stored %d rows", n)
	}

	// An active row with a refresh token keeps it on a reconnect with no refresh token.
	strip.Store(false)
	id := f.connect(admin, "calendar", "fake-account-1")
	first := f.row(id)
	strip.Store(true)
	if again := f.connect(admin, "calendar", "fake-account-1"); again != id {
		t.Fatalf("the reconnect changed the ID: %d, want %d", again, id)
	}
	second := f.row(id)
	if second.Generation != 2 || f.open(second, "refresh_token", second.Refresh) != f.open(first, "refresh_token", first.Refresh) ||
		f.open(second, "access_token", second.Access) == f.open(first, "access_token", first.Access) {
		t.Errorf("the reconnect: generation %d, the refresh token kept %v", second.Generation,
			f.open(second, "refresh_token", second.Refresh) == f.open(first, "refresh_token", first.Refresh))
	}

	// A row that needs a reconnect has no refresh token, so the same answer is refused.
	execSQL(t, f.pool, `UPDATE connect_connections SET status = 'needs_reconnect', reason = 'invalid_grant', access_token = NULL, refresh_token = NULL WHERE id = $1`, id)
	if code := f.failFlow(admin, "fake-account-1"); code != "no_refresh" {
		t.Errorf("a reconnect of a needs_reconnect row with no refresh token: %s", code)
	}
	if r := f.row(id); r.Status != "needs_reconnect" || r.Generation != 2 {
		t.Errorf("the refused reconnect changed the row: %+v", r)
	}
	// A failed exchange and a failed identity call.
	strip.Store(false)
	f.fake.FailNext("/token", 500, "server_error")
	if code := f.failFlow(admin, "fake-account-1"); code != "exchange" {
		t.Errorf("a failed exchange: %s", code)
	}
	f.fake.FailNext("/userinfo", 500, "")
	if code := f.failFlow(admin, "fake-account-1"); code != "identity" {
		t.Errorf("a failed identity call: %s", code)
	}
	if n := f.fake.Calls("/revoke"); n != 0 {
		t.Errorf("a failed grant made %d calls at /revoke", n)
	}
}

func TestOmitScope(t *testing.T) {
	t.Parallel()
	f := newFixture(t, fixtureOptions{fake: oauthfake.Options{OmitScope: true}})
	id := f.connect(f.tt.AdminA, "calendar", "fake-account-1")
	if r := f.row(id); !slices.Equal(r.Scopes, []string{"read", "write"}) {
		t.Errorf("scopes = %v", r.Scopes)
	}
}

// TestSecondAccountAndReconnect covers ADR 0049 sections 2.4, 2.12, and 6.9.
func TestSecondAccountAndReconnect(t *testing.T) {
	t.Parallel()
	f := newFixture(t, fixtureOptions{})
	admin := f.tt.AdminA
	first := f.connect(admin, "calendar", "fake-account-1")
	second := f.connect(admin, "calendar", "fake-account-2")
	if first == second || !f.row(first).Exists || f.row(second).Account != "fake-account-2" {
		t.Fatalf("the second account: %d %d", first, second)
	}
	execSQL(t, f.pool, `UPDATE connect_connections SET status = 'needs_reconnect', reason = 'invalid_grant', access_token = NULL, refresh_token = NULL WHERE id = $1`, first)
	if again := f.connect(admin, "calendar", "fake-account-1"); again != first {
		t.Fatalf("the reconnect made the row %d, want %d", again, first)
	}
	r := f.row(first)
	if r.Status != "active" || r.Reason != "" || r.Generation != 2 || r.Access == nil || r.Refresh == nil {
		t.Errorf("the reconnected row: %+v", r)
	}
	if f.row(second).Generation != 1 {
		t.Error("the reconnect changed the other row")
	}
	if n := f.count(`SELECT count(*) FROM connect_connections`); n != 2 {
		t.Errorf("%d rows, want 2", n)
	}
}
