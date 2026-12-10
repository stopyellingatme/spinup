package oauthfake

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stopyellingatme/spinup/kit/x/connect"
)

const (
	base     = "https://auth.example.com"
	redirect = "https://app.example.com/api/connect/calendar/callback"
	verifier = "synthetic-verifier-0123456789-abcdefghijklmnop"
)

type testClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *testClock) Now() time.Time      { c.mu.Lock(); defer c.mu.Unlock(); return c.now }
func (c *testClock) Add(d time.Duration) { c.mu.Lock(); defer c.mu.Unlock(); c.now = c.now.Add(d) }

func challenge(v string) string {
	sum := sha256.Sum256([]byte(v))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func authURL(extra url.Values) string {
	q := url.Values{"response_type": {"code"}, "client_id": {connect.DevClientID}, "redirect_uri": {redirect},
		"scope": {"read write"}, "state": {"state-1"}}
	for k, v := range extra {
		q[k] = v
	}
	return base + "/authorize?" + q.Encode()
}

type answer struct {
	status int
	header http.Header
	body   map[string]any
}

func call(t *testing.T, f *Fake, method, path string, form url.Values, mod func(*http.Request)) answer {
	t.Helper()
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	r, err := http.NewRequestWithContext(t.Context(), method, base+path, body)
	if err != nil {
		t.Fatal(err)
	}
	if form != nil {
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if mod != nil {
		mod(r)
	}
	res, err := (&http.Client{Transport: f.Transport()}).Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	data, _ := io.ReadAll(res.Body)
	a := answer{status: res.StatusCode, header: res.Header}
	if len(data) > 0 && strings.Contains(res.Header.Get("Content-Type"), "json") {
		if err := json.Unmarshal(data, &a.body); err != nil {
			t.Fatalf("decode %q: %v", data, err)
		}
	}
	return a
}

// basic sends the dev client ID and secret with HTTP Basic.
func basic(secret string) func(*http.Request) {
	return func(r *http.Request) { r.SetBasicAuth(url.QueryEscape(connect.DevClientID), url.QueryEscape(secret)) }
}

func codeOf(t *testing.T, redirectURL string) (code, state string) {
	t.Helper()
	u, err := url.Parse(redirectURL)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(redirectURL, redirect+"?") {
		t.Fatalf("redirect %q does not start with the redirect URL", redirectURL)
	}
	return u.Query().Get("code"), u.Query().Get("state")
}

func exchangeForm(code string) url.Values {
	return url.Values{"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {redirect}, "code_verifier": {verifier}}
}

func withBodyCredentials(v url.Values) url.Values {
	v.Set("client_id", connect.DevClientID)
	v.Set("client_secret", connect.DevClientSecret)
	return v
}

func errorOf(a answer) string { s, _ := a.body["error"].(string); return s }

func TestApproveAndExchange(t *testing.T) {
	t.Parallel()
	f := New(Options{})
	auth := authURL(url.Values{"code_challenge": {challenge(verifier)}, "code_challenge_method": {"S256"}})
	redirectURL, err := f.Approve(auth, "fake-account-1")
	if err != nil {
		t.Fatal(err)
	}
	code, state := codeOf(t, redirectURL)
	if code == "" || state != "state-1" {
		t.Fatalf("redirect %q: code %q, state %q", redirectURL, code, state)
	}
	// Each wrong form is refused and the code stays usable.
	wrongVerifier := exchangeForm(code)
	wrongVerifier.Set("code_verifier", "another-verifier-0123456789-abcdefghijklmnopq")
	wrongRedirect := exchangeForm(code)
	wrongRedirect.Set("redirect_uri", "https://app.example.com/other")
	for _, c := range []struct {
		name   string
		form   url.Values
		mod    func(*http.Request)
		status int
		code   string
	}{
		{"a wrong verifier", wrongVerifier, basic(connect.DevClientSecret), 400, "invalid_grant"},
		{"no verifier", url.Values{"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {redirect}}, basic(connect.DevClientSecret), 400, "invalid_grant"},
		{"another redirect URL", wrongRedirect, basic(connect.DevClientSecret), 400, "invalid_grant"},
		{"no client credentials", exchangeForm(code), nil, 401, "invalid_client"},
		{"a wrong secret in Basic", exchangeForm(code), basic("wrong"), 401, "invalid_client"},
		{"a wrong secret in the body", func() url.Values {
			v := withBodyCredentials(exchangeForm(code))
			v.Set("client_secret", "wrong")
			return v
		}(), nil, 401, "invalid_client"},
	} {
		a := call(t, f, "POST", "/token", c.form, c.mod)
		if a.status != c.status || errorOf(a) != c.code {
			t.Errorf("%s: %d %v, want %d %s", c.name, a.status, a.body, c.status, c.code)
		}
	}
	a := call(t, f, "POST", "/token", exchangeForm(code), basic(connect.DevClientSecret))
	if a.status != 200 {
		t.Fatalf("exchange: %d %v", a.status, a.body)
	}
	if a.header.Get("Cache-Control") != "no-store" {
		t.Errorf("Cache-Control = %q", a.header.Get("Cache-Control"))
	}
	for _, k := range []string{"access_token", "token_type", "expires_in", "refresh_token", "scope", "account_id", "account_label"} {
		if _, ok := a.body[k]; !ok {
			t.Errorf("the answer has no %s: %v", k, a.body)
		}
	}
	if a.body["token_type"] != "Bearer" || a.body["scope"] != "read write" || a.body["account_id"] != "fake-account-1" || a.body["expires_in"] != float64(3600) {
		t.Errorf("answer %v", a.body)
	}
	access := a.body["access_token"].(string)
	if acc, scopes, ok := f.Lookup(access); !ok || acc != "fake-account-1" || !slices.Equal(scopes, []string{"read", "write"}) {
		t.Errorf("Lookup = %q %v %v", acc, scopes, ok)
	}
	// O3: a second use answers invalid_grant and ends the tokens of the code.
	a = call(t, f, "POST", "/token", exchangeForm(code), basic(connect.DevClientSecret))
	if a.status != 400 || errorOf(a) != "invalid_grant" {
		t.Errorf("second use: %d %v", a.status, a.body)
	}
	if _, _, ok := f.Lookup(access); ok {
		t.Error("the access token of a code that was used twice still works")
	}
}

func TestExchangeWithBodyCredentialsAndNoChallenge(t *testing.T) {
	t.Parallel()
	f := New(Options{})
	redirectURL, err := f.Approve(authURL(nil), "fake-account-1", "read")
	if err != nil {
		t.Fatal(err)
	}
	code, _ := codeOf(t, redirectURL)
	form := withBodyCredentials(url.Values{"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {redirect}})
	a := call(t, f, "POST", "/token", form, nil)
	if a.status != 200 || a.body["scope"] != "read" {
		t.Fatalf("exchange: %d %v", a.status, a.body)
	}
}

func TestCodeEnds(t *testing.T) {
	t.Parallel()
	clock := &testClock{now: time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)}
	f := New(Options{Now: clock.Now})
	redirectURL, err := f.Approve(authURL(nil), "fake-account-1")
	if err != nil {
		t.Fatal(err)
	}
	code, _ := codeOf(t, redirectURL)
	clock.Add(10*time.Minute + time.Second)
	a := call(t, f, "POST", "/token", withBodyCredentials(exchangeForm(code)), nil)
	if a.status != 400 || errorOf(a) != "invalid_grant" {
		t.Fatalf("an old code: %d %v", a.status, a.body)
	}
}

// grantTokens runs one flow and returns the access token and the refresh token.
func grantTokens(t *testing.T, f *Fake, account string) (string, string) {
	t.Helper()
	redirectURL, err := f.Approve(authURL(nil), account)
	if err != nil {
		t.Fatal(err)
	}
	code, _ := codeOf(t, redirectURL)
	a := call(t, f, "POST", "/token", withBodyCredentials(exchangeForm(code)), nil)
	if a.status != 200 {
		t.Fatalf("exchange: %d %v", a.status, a.body)
	}
	return a.body["access_token"].(string), a.body["refresh_token"].(string)
}

func refreshForm(token string) url.Values {
	return withBodyCredentials(url.Values{"grant_type": {"refresh_token"}, "refresh_token": {token}})
}

func TestRefreshAndRotate(t *testing.T) {
	t.Parallel()
	f := New(Options{})
	_, refresh := grantTokens(t, f, "fake-account-1")
	a := call(t, f, "POST", "/token", refreshForm(refresh), nil)
	if a.status != 200 || a.body["access_token"] == "" {
		t.Fatalf("refresh: %d %v", a.status, a.body)
	}
	if _, ok := a.body["refresh_token"]; ok {
		t.Error("a refresh with no rotation answers with a refresh token")
	}

	r := New(Options{RotateRefresh: true})
	_, old := grantTokens(t, r, "fake-account-1")
	a = call(t, r, "POST", "/token", refreshForm(old), nil)
	next, _ := a.body["refresh_token"].(string)
	if a.status != 200 || next == "" || next == old {
		t.Fatalf("rotate: %d %v", a.status, a.body)
	}
	if a := call(t, r, "POST", "/token", refreshForm(old), nil); a.status != 400 || errorOf(a) != "invalid_grant" {
		t.Errorf("the old refresh token: %d %v", a.status, a.body)
	}
	if a := call(t, r, "POST", "/token", refreshForm(next), nil); a.status != 200 {
		t.Errorf("the new refresh token: %d %v", a.status, a.body)
	}
}

func TestEndGrantAndExpireAccess(t *testing.T) {
	t.Parallel()
	f := New(Options{})
	f.AddAccount("fake-account-2", "account-2@example.com")
	access1, refresh1 := grantTokens(t, f, "fake-account-1")
	access2, refresh2 := grantTokens(t, f, "fake-account-2")
	bearer := func(token string) func(*http.Request) {
		return func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+token) }
	}
	a := call(t, f, "GET", "/userinfo", nil, bearer(access1))
	if a.status != 200 || a.body["sub"] != "fake-account-1" || a.body["email"] != "account-1@example.com" {
		t.Fatalf("userinfo: %d %v", a.status, a.body)
	}
	f.ExpireAccess("fake-account-1")
	if a := call(t, f, "GET", "/userinfo", nil, bearer(access1)); a.status != 401 {
		t.Errorf("an ended access token: %d", a.status)
	}
	a = call(t, f, "POST", "/token", refreshForm(refresh1), nil)
	if a.status != 200 {
		t.Fatalf("the refresh token after ExpireAccess: %d %v", a.status, a.body)
	}
	if a := call(t, f, "GET", "/userinfo", nil, bearer(a.body["access_token"].(string))); a.status != 200 {
		t.Errorf("the new access token: %d", a.status)
	}
	f.EndGrant("fake-account-1")
	if a := call(t, f, "POST", "/token", refreshForm(refresh1), nil); a.status != 400 || errorOf(a) != "invalid_grant" {
		t.Errorf("refresh after EndGrant: %d %v", a.status, a.body)
	}
	if a := call(t, f, "GET", "/userinfo", nil, bearer(access2)); a.status != 200 {
		t.Errorf("the other account after EndGrant: %d", a.status)
	}
	if a := call(t, f, "POST", "/token", refreshForm(refresh2), nil); a.status != 200 {
		t.Errorf("the other account refresh: %d", a.status)
	}
}

func TestDeny(t *testing.T) {
	t.Parallel()
	f := New(Options{})
	got, err := f.Deny(authURL(nil))
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(got)
	if u.Query().Get("error") != "access_denied" || u.Query().Get("state") != "state-1" || u.Query().Get("code") != "" {
		t.Errorf("Deny = %q", got)
	}
	if _, err := f.Approve(authURL(url.Values{"client_id": {"other"}}), "fake-account-1"); err == nil {
		t.Error("Approve accepts an unknown client_id")
	}
	if _, err := f.Approve(authURL(url.Values{"response_type": {"token"}}), "fake-account-1"); err == nil {
		t.Error("Approve accepts response_type=token")
	}
	if _, err := f.Approve(authURL(nil), "no-such-account"); err == nil {
		t.Error("Approve accepts an unknown account")
	}
}

func TestRevoke(t *testing.T) {
	t.Parallel()
	f := New(Options{})
	access, refresh := grantTokens(t, f, "fake-account-1")
	if a := call(t, f, "POST", "/revoke", withBodyCredentials(url.Values{"token": {"unknown-token"}}), nil); a.status != 200 {
		t.Errorf("revoke of an unknown token: %d", a.status)
	}
	if len(f.Revoked()) != 0 {
		t.Errorf("Revoked = %v after an unknown token", f.Revoked())
	}
	if a := call(t, f, "POST", "/revoke", url.Values{"token": {refresh}}, nil); a.status != 401 {
		t.Errorf("revoke with no credentials: %d", a.status)
	}
	if a := call(t, f, "POST", "/revoke", url.Values{"token": {refresh}}, basic(connect.DevClientSecret)); a.status != 200 {
		t.Errorf("revoke: %d", a.status)
	}
	if got := f.Revoked(); !slices.Equal(got, []string{"fake-account-1"}) {
		t.Errorf("Revoked = %v", got)
	}
	if _, _, ok := f.Lookup(access); ok {
		t.Error("the access token works after the revoke of the refresh token")
	}
}

func TestFailNextAndCalls(t *testing.T) {
	t.Parallel()
	f := New(Options{})
	access, refresh := grantTokens(t, f, "fake-account-1")
	for _, c := range []struct {
		method, path string
		form         url.Values
		mod          func(*http.Request)
	}{
		{"GET", "/authorize", nil, nil},
		{"POST", "/token", refreshForm(refresh), nil},
		{"POST", "/revoke", withBodyCredentials(url.Values{"token": {"x"}}), nil},
		{"GET", "/userinfo", nil, func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+access) }},
	} {
		path := c.path
		if path == "/authorize" {
			path = strings.TrimPrefix(authURL(nil), base)
		}
		before := f.Calls(c.path)
		f.FailNext(c.path, 503, "temporarily_unavailable")
		a := call(t, f, c.method, path, c.form, c.mod)
		if a.status != 503 || errorOf(a) != "temporarily_unavailable" {
			t.Errorf("%s: %d %v", c.path, a.status, a.body)
		}
		f.FailNext(c.path, 500, "")
		if a := call(t, f, c.method, path, c.form, c.mod); a.status != 500 {
			t.Errorf("%s with no code: %d", c.path, a.status)
		}
		if a := call(t, f, c.method, path, c.form, c.mod); a.status != 200 {
			t.Errorf("%s after the failures: %d %v", c.path, a.status, a.body)
		}
		if got := f.Calls(c.path); got != before+3 {
			t.Errorf("Calls(%s) = %d, want %d", c.path, got, before+3)
		}
	}
	reqs := f.Requests()
	if len(reqs) == 0 || reqs[0].Method != http.MethodPost || reqs[0].Path != "/token" || len(reqs[0].Body) == 0 {
		t.Errorf("Requests()[0] = %+v", reqs[0])
	}
}

func TestOmitScopeAndAccessTTL(t *testing.T) {
	t.Parallel()
	f := New(Options{OmitScope: true, AccessTTL: 5 * time.Minute})
	redirectURL, err := f.Approve(authURL(nil), "fake-account-1")
	if err != nil {
		t.Fatal(err)
	}
	code, _ := codeOf(t, redirectURL)
	a := call(t, f, "POST", "/token", withBodyCredentials(exchangeForm(code)), nil)
	if _, ok := a.body["scope"]; ok || a.body["expires_in"] != float64(300) {
		t.Errorf("answer %v", a.body)
	}
}

func TestConsentPage(t *testing.T) {
	t.Parallel()
	f := New(Options{})
	f.AddAccount("fake-account-2", `<b>"two"</b>@example.com`)
	r, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, authURL(nil), nil)
	res, err := (&http.Client{Transport: f.Transport()}).Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	page, _ := io.ReadAll(res.Body)
	if res.StatusCode != http.StatusOK || !strings.HasPrefix(res.Header.Get("Content-Type"), "text/html") {
		t.Fatalf("consent: %d %s", res.StatusCode, res.Header.Get("Content-Type"))
	}
	text := string(page)
	for _, want := range []string{"fake-account-1", "account-1@example.com", "fake-account-2", "&lt;b&gt;&#34;two&#34;&lt;/b&gt;@example.com", "error=access_denied"} {
		if !strings.Contains(text, want) {
			t.Errorf("the page has no %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "<b>") {
		t.Errorf("the page writes a label as HTML:\n%s", text)
	}
	if strings.Count(text, "code=") != 2 {
		t.Errorf("the page has %d approve links, want 2", strings.Count(text, "code="))
	}
	r, _ = http.NewRequestWithContext(t.Context(), http.MethodGet, authURL(url.Values{"client_id": {"other"}}), nil)
	res2, err := (&http.Client{Transport: f.Transport()}).Do(r)
	if err != nil {
		t.Fatal(err)
	}
	_ = res2.Body.Close()
	if res2.StatusCode != http.StatusBadRequest {
		t.Errorf("consent with an unknown client: %d", res2.StatusCode)
	}
}
