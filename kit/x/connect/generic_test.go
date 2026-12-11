package connect_test

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stopyellingatme/spinup/kit/config"
	"github.com/stopyellingatme/spinup/kit/x/connect"
	"github.com/stopyellingatme/spinup/kit/x/connect/oauthfake"
)

const (
	redirectURL = origin + "/api/connect/calendar/callback"
	verifier    = "synthetic-verifier-0123456789-abcdefghijklmnop"
)

func challengeOf(v string) string {
	sum := sha256.Sum256([]byte(v))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// fields reads the body of a request to the fake: a form or a JSON object.
func fields(t *testing.T, r oauthfake.Request) url.Values {
	t.Helper()
	if strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		var obj map[string]string
		if err := json.Unmarshal(r.Body, &obj); err != nil {
			t.Fatalf("the JSON body %q: %v", r.Body, err)
		}
		out := url.Values{}
		for k, v := range obj {
			out.Set(k, v)
		}
		return out
	}
	v, err := url.ParseQuery(string(r.Body))
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func lastRequest(t *testing.T, f *oauthfake.Fake) oauthfake.Request {
	t.Helper()
	all := f.Requests()
	if len(all) == 0 {
		t.Fatal("the fake got no request")
	}
	return all[len(all)-1]
}

func checkCommonHeader(t *testing.T, r oauthfake.Request) {
	t.Helper()
	if r.Header.Get("Accept") != "application/json" {
		t.Errorf("%s %s: Accept = %q", r.Method, r.Path, r.Header.Get("Accept"))
	}
	for name := range r.Header {
		if strings.Contains(strings.ToLower(name), "idempotency") {
			t.Errorf("%s %s has the header %s", r.Method, r.Path, name)
		}
	}
}

// checkCredentials checks the client credentials of a token call or a revoke call (ADR 0049 section 4.2).
func checkCredentials(t *testing.T, r oauthfake.Request, style connect.AuthStyle, got url.Values) {
	t.Helper()
	user, pass, basic := (&http.Request{Header: r.Header}).BasicAuth()
	switch style {
	case connect.AuthBasic:
		if !basic || user != connect.DevClientID || pass != connect.DevClientSecret {
			t.Errorf("%s: Basic = %q %v", r.Path, user, basic)
		}
		if got.Has("client_id") || got.Has("client_secret") {
			t.Errorf("%s: the body holds the credentials with AuthBasic: %v", r.Path, got)
		}
	case connect.AuthBody:
		if basic {
			t.Errorf("%s: the request has Basic with AuthBody", r.Path)
		}
		if got.Get("client_id") != connect.DevClientID || got.Get("client_secret") != connect.DevClientSecret {
			t.Errorf("%s: the body has no credentials: %v", r.Path, got)
		}
	}
}

// TestGenericCalls covers each row of ADR 0049 section 4.2 in both body forms and both credential forms.
func TestGenericCalls(t *testing.T) {
	t.Parallel()
	for _, body := range []connect.BodyStyle{connect.BodyForm, connect.BodyJSON} {
		for _, style := range []connect.AuthStyle{connect.AuthBasic, connect.AuthBody} {
			t.Run(string(body)+"/"+string(style), func(t *testing.T) {
				t.Parallel()
				c := &clock{now: testStart}
				fake := oauthfake.New(oauthfake.Options{Now: c.Now})
				o := genericOptions("calendar", fake)
				o.TokenBody, o.ClientAuth = body, style
				o.AuthParams = url.Values{"prompt": {"consent"}, "access_type": {"offline"}}
				g := newGeneric(t, c.Now, o)

				authURL, err := g.AuthURL(connect.AuthParams{State: "state-1", RedirectURL: redirectURL, Challenge: challengeOf(verifier)})
				if err != nil {
					t.Fatal(err)
				}
				if !strings.HasPrefix(authURL, fakeBase+"/authorize?") {
					t.Fatalf("AuthURL = %q", authURL)
				}
				q, _ := url.ParseQuery(authURL[strings.Index(authURL, "?")+1:])
				want := url.Values{"response_type": {"code"}, "client_id": {connect.DevClientID}, "redirect_uri": {redirectURL},
					"scope": {"read write"}, "state": {"state-1"}, "prompt": {"consent"}, "access_type": {"offline"},
					"code_challenge": {challengeOf(verifier)}, "code_challenge_method": {"S256"}}
				if q.Encode() != want.Encode() {
					t.Errorf("the authorize query:\n got %s\nwant %s", q.Encode(), want.Encode())
				}
				if len(fake.Requests()) != 0 {
					t.Error("AuthURL sent a request")
				}

				redirect, err := fake.Approve(authURL, "fake-account-1")
				if err != nil {
					t.Fatal(err)
				}
				ru, _ := url.Parse(redirect)
				tok, err := g.Exchange(t.Context(), connect.ExchangeParams{Code: ru.Query().Get("code"), RedirectURL: redirectURL, Verifier: verifier})
				if err != nil {
					t.Fatal(err)
				}
				if tok.Access == "" || tok.Refresh == "" || !tok.Expiry.Equal(testStart.Add(time.Hour)) || !slices.Equal(tok.Scopes, []string{"read", "write"}) {
					t.Errorf("Exchange: access %v, refresh %v, expiry %v, scopes %v", tok.Access != "", tok.Refresh != "", tok.Expiry, tok.Scopes)
				}
				r := lastRequest(t, fake)
				got := fields(t, r)
				checkCommonHeader(t, r)
				checkCredentials(t, r, style, got)
				if r.Method != http.MethodPost || r.Path != "/token" || got.Get("grant_type") != "authorization_code" || got.Get("code") != ru.Query().Get("code") ||
					got.Get("redirect_uri") != redirectURL || got.Get("code_verifier") != verifier {
					t.Errorf("the exchange request: %s %s %v", r.Method, r.Path, got)
				}
				wantType := map[connect.BodyStyle]string{connect.BodyForm: "application/x-www-form-urlencoded", connect.BodyJSON: "application/json"}[body]
				if r.Header.Get("Content-Type") != wantType {
					t.Errorf("Content-Type = %q, want %q", r.Header.Get("Content-Type"), wantType)
				}

				next, err := g.Refresh(t.Context(), tok.Refresh)
				if err != nil || next.Access == "" || next.Access == tok.Access {
					t.Fatalf("Refresh: %v", err)
				}
				r = lastRequest(t, fake)
				got = fields(t, r)
				checkCommonHeader(t, r)
				checkCredentials(t, r, style, got)
				if r.Path != "/token" || got.Get("grant_type") != "refresh_token" || got.Get("refresh_token") != tok.Refresh || r.Header.Get("Content-Type") != wantType {
					t.Errorf("the refresh request: %s %v", r.Path, got)
				}

				acc, err := g.Identity(t.Context(), next)
				if err != nil || acc != (connect.Account{ID: "fake-account-1", Label: "account-1@example.com"}) {
					t.Errorf("Identity = %+v, %v", acc, err)
				}
				r = lastRequest(t, fake)
				checkCommonHeader(t, r)
				if r.Method != http.MethodGet || r.Path != "/userinfo" || r.Header.Get("Authorization") != "Bearer "+next.Access || len(r.Body) != 0 {
					t.Errorf("the identity request: %s %s", r.Method, r.Path)
				}

				if err := g.Revoke(t.Context(), tok); err != nil {
					t.Fatal(err)
				}
				r = lastRequest(t, fake)
				got = fields(t, r)
				checkCommonHeader(t, r)
				checkCredentials(t, r, style, got)
				if r.Path != "/revoke" || got.Get("token") != tok.Refresh || r.Header.Get("Content-Type") != "application/x-www-form-urlencoded" {
					t.Errorf("the revoke request: %s %v", r.Path, got)
				}
				if !slices.Equal(fake.Revoked(), []string{"fake-account-1"}) {
					t.Errorf("Revoked = %v", fake.Revoked())
				}
				// With no refresh token the revoke call sends the access token.
				if err := g.Revoke(t.Context(), connect.Token{Access: "access-only"}); err != nil {
					t.Fatal(err)
				}
				if got := fields(t, lastRequest(t, fake)); got.Get("token") != "access-only" {
					t.Errorf("the revoke with an access token sends %v", got)
				}
				if n := fake.Calls("/token") + fake.Calls("/userinfo") + fake.Calls("/revoke"); n != 5 {
					t.Errorf("the calls made %d requests, want 5", n)
				}
			})
		}
	}
}

func TestGenericPKCEOff(t *testing.T) {
	t.Parallel()
	fake := oauthfake.New(oauthfake.Options{})
	o := genericOptions("calendar", fake)
	o.NoPKCE = true
	g := newGeneric(t, nil, o)
	if g.UsesPKCE() {
		t.Fatal("UsesPKCE is true with NoPKCE")
	}
	authURL, err := g.AuthURL(connect.AuthParams{State: "state-1", RedirectURL: redirectURL})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(authURL, "code_challenge") {
		t.Errorf("AuthURL with NoPKCE = %q", authURL)
	}
	redirect, err := fake.Approve(authURL, "fake-account-1")
	if err != nil {
		t.Fatal(err)
	}
	ru, _ := url.Parse(redirect)
	if _, err := g.Exchange(t.Context(), connect.ExchangeParams{Code: ru.Query().Get("code"), RedirectURL: redirectURL, Verifier: "ignored"}); err != nil {
		t.Fatal(err)
	}
	if got := fields(t, lastRequest(t, fake)); got.Has("code_verifier") {
		t.Errorf("the exchange with NoPKCE sends a verifier: %v", got)
	}

	on := newGeneric(t, nil, genericOptions("calendar", fake))
	if !on.UsesPKCE() {
		t.Fatal("PKCE is off by default")
	}
	if _, err := on.AuthURL(connect.AuthParams{State: "state-1", RedirectURL: redirectURL}); err == nil || !hasTry(err) {
		t.Errorf("AuthURL with PKCE and no challenge: %v", err)
	}
	if _, err := on.AuthURL(connect.AuthParams{RedirectURL: redirectURL, Challenge: "x"}); err == nil {
		t.Error("AuthURL with no state passes")
	}
}

func TestGenericOptionErrors(t *testing.T) {
	t.Parallel()
	fake := oauthfake.New(oauthfake.Options{})
	for _, c := range []struct {
		name string
		mod  func(*connect.GenericOptions)
		want string
	}{
		{"no ClientAuth", func(o *connect.GenericOptions) { o.ClientAuth = "" }, "ClientAuth"},
		{"another ClientAuth", func(o *connect.GenericOptions) { o.ClientAuth = "header" }, "ClientAuth"},
		{"no IdentityID", func(o *connect.GenericOptions) { o.IdentityID = "" }, "IdentityID"},
		{"a name outside the pattern", func(o *connect.GenericOptions) { o.Name = "Calendar-1" }, "name"},
		{"no scope", func(o *connect.GenericOptions) { o.Scopes = nil }, "Scopes"},
		{"a scope with a space", func(o *connect.GenericOptions) { o.Scopes = []string{"read write"} }, "scope"},
		{"no TokenURL", func(o *connect.GenericOptions) { o.TokenURL = "" }, "TokenURL"},
		{"another TokenBody", func(o *connect.GenericOptions) { o.TokenBody = "xml" }, "TokenBody"},
		{"a client ID with no secret", func(o *connect.GenericOptions) { o.Env.ClientID = "client-1" }, "CONNECT_CALENDAR_CLIENT_SECRET"},
		{"a secret with no client ID", func(o *connect.GenericOptions) { o.Env.ClientSecret = "secret-1" }, "CONNECT_CALENDAR_CLIENT_ID"},
		{"a relative TokenURL", func(o *connect.GenericOptions) {
			o.Env.APIBase = ""
			o.Env.ClientID, o.Env.ClientSecret = "a", "b"
			o.TokenURL = "/token"
		}, "TokenURL"},
	} {
		o := genericOptions("calendar", fake)
		c.mod(&o)
		_, err := connect.NewGeneric(testEnv, o)
		if err == nil {
			t.Errorf("%s: NewGeneric passes", c.name)
			continue
		}
		if !strings.Contains(err.Error(), c.want) || !hasTry(err) {
			t.Errorf("%s: %v", c.name, err)
		}
	}
}

func TestGenericRevokeScope(t *testing.T) {
	t.Parallel()
	fake := oauthfake.New(oauthfake.Options{})
	o := genericOptions("calendar", fake)
	if got := newGeneric(t, nil, o).RevokeScope(); got != vendorBase+"/token" {
		t.Errorf("the default RevokeScope with a base URL = %q", got)
	}
	o.Env = connect.ProviderEnv{ClientID: "a", ClientSecret: "b"}
	if got := newGeneric(t, nil, o).RevokeScope(); got != vendorBase+"/token" {
		t.Errorf("the default RevokeScope = %q", got)
	}
	o.RevokeScope = "scope-x"
	if got := newGeneric(t, nil, o).RevokeScope(); got != "scope-x" {
		t.Errorf("RevokeScope = %q", got)
	}
	o.RevokeURL = ""
	if err := newGeneric(t, nil, o).Revoke(t.Context(), connect.Token{Access: "a"}); !errors.Is(err, connect.ErrNoRevoke) {
		t.Errorf("Revoke with no RevokeURL = %v", err)
	}
}

// approveExchange runs one approval and one exchange and returns the token.
func approveExchange(t *testing.T, g *connect.Generic, fake *oauthfake.Fake) connect.Token {
	t.Helper()
	authURL, err := g.AuthURL(connect.AuthParams{State: "state-1", RedirectURL: redirectURL, Challenge: challengeOf(verifier)})
	if err != nil {
		t.Fatal(err)
	}
	redirect, err := fake.Approve(authURL, "fake-account-1")
	if err != nil {
		t.Fatal(err)
	}
	ru, _ := url.Parse(redirect)
	tok, err := g.Exchange(t.Context(), connect.ExchangeParams{Code: ru.Query().Get("code"), RedirectURL: redirectURL, Verifier: verifier})
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

// TestGenericIdentityRows covers both rows of ADR 0049 section 12.5 with an IdentityID that the fake does not send,
// and the identity of the options with no base URL.
func TestGenericIdentityRows(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name         string
		mod          func(*connect.GenericOptions)
		want         connect.Account
		userinfoCall int
	}{
		{"a base URL and IdentityURL", func(*connect.GenericOptions) {}, connect.Account{ID: "fake-account-1", Label: "account-1@example.com"}, 1},
		{"a base URL and no IdentityURL", func(o *connect.GenericOptions) { o.IdentityURL = "" }, connect.Account{ID: "fake-account-1", Label: "account-1@example.com"}, 0},
		{"no base URL and IdentityURL", func(o *connect.GenericOptions) {
			o.Env = connect.ProviderEnv{ClientID: connect.DevClientID, ClientSecret: connect.DevClientSecret}
			o.IdentityID, o.IdentityLabel = "email", "sub"
		}, connect.Account{ID: "account-1@example.com", Label: "fake-account-1"}, 1},
		{"no base URL and no IdentityURL", func(o *connect.GenericOptions) {
			o.Env = connect.ProviderEnv{ClientID: connect.DevClientID, ClientSecret: connect.DevClientSecret}
			o.IdentityURL, o.IdentityID, o.IdentityLabel = "", "account_label", ""
		}, connect.Account{ID: "account-1@example.com"}, 0},
		{"no base URL and a field that the fake does not send", func(o *connect.GenericOptions) {
			o.Env = connect.ProviderEnv{ClientID: connect.DevClientID, ClientSecret: connect.DevClientSecret}
			o.IdentityURL = ""
		}, connect.Account{}, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			fake := oauthfake.New(oauthfake.Options{})
			o := genericOptions("calendar", fake)
			c.mod(&o)
			g := newGeneric(t, nil, o)
			tok := approveExchange(t, g, fake)
			acc, err := g.Identity(t.Context(), tok)
			if c.want == (connect.Account{}) {
				if err == nil || !hasTry(err) {
					t.Errorf("Identity = %+v, %v, want an error", acc, err)
				}
			} else if err != nil || acc != c.want {
				t.Errorf("Identity = %+v, %v, want %+v", acc, err, c.want)
			}
			if got := fake.Calls("/userinfo"); got != c.userinfoCall {
				t.Errorf("calls at /userinfo = %d, want %d", got, c.userinfoCall)
			}
		})
	}
}

// TestGenericEnv covers the table of ADR 0049 section 12.2 over LoadEnv and the environment.
func TestGenericEnv(t *testing.T) {
	setEnv := func(t *testing.T, id, secret, base, fakes string) connect.ProviderEnv {
		t.Helper()
		t.Setenv("CONNECT_CALENDAR_CLIENT_ID", id)
		t.Setenv("CONNECT_CALENDAR_CLIENT_SECRET", secret)
		t.Setenv("CONNECT_CALENDAR_API_BASE", base)
		t.Setenv("SPINUP_DEV_FAKES", fakes)
		env, err := connect.LoadEnv("calendar")
		if err != nil {
			t.Fatal(err)
		}
		return env
	}
	build := func(t *testing.T, env string, e connect.ProviderEnv, fake *oauthfake.Fake) (*connect.Generic, error) {
		t.Helper()
		o := genericOptions("calendar", fake)
		o.Env = e
		return connect.NewGeneric(config.Base{Env: env}, o)
	}
	clientOf := func(t *testing.T, g *connect.Generic) (string, string) {
		t.Helper()
		authURL, err := g.AuthURL(connect.AuthParams{State: "s", RedirectURL: redirectURL, Challenge: "c"})
		if err != nil {
			t.Fatal(err)
		}
		u, _ := url.Parse(authURL)
		return u.Scheme + "://" + u.Host + u.Path, u.Query().Get("client_id")
	}

	t.Run("a base URL with the dev values", func(t *testing.T) {
		fake := oauthfake.New(oauthfake.Options{})
		g, err := build(t, "dev", setEnv(t, "", "", fakeBase+"/", ""), fake)
		if err != nil {
			t.Fatal(err)
		}
		if at, id := clientOf(t, g); at != fakeBase+"/authorize" || id != connect.DevClientID {
			t.Errorf("AuthURL at %s with client %s", at, id)
		}
		approveExchange(t, g, fake)
		if g.RevokeScope() != vendorBase+"/token" {
			t.Errorf("RevokeScope = %q", g.RevokeScope())
		}
	})
	t.Run("a base URL with the two variables", func(t *testing.T) {
		fake := oauthfake.New(oauthfake.Options{ClientID: "client-x", ClientSecret: "secret-x"})
		g, err := build(t, "staging", setEnv(t, " client-x ", "secret-x", fakeBase, ""), fake)
		if err != nil {
			t.Fatal(err)
		}
		if _, id := clientOf(t, g); id != "client-x" {
			t.Errorf("client_id = %q", id)
		}
		approveExchange(t, g, fake)
	})
	t.Run("a base URL in production", func(t *testing.T) {
		_, err := build(t, "production", setEnv(t, "client-x", "secret-x", fakeBase, ""), oauthfake.New(oauthfake.Options{}))
		if err == nil || !strings.Contains(err.Error(), "CONNECT_CALENDAR_API_BASE") || !hasTry(err) {
			t.Errorf("NewGeneric = %v", err)
		}
	})
	t.Run("a base URL with plain HTTP to a remote host", func(t *testing.T) {
		if _, err := build(t, "dev", setEnv(t, "", "", "http://auth.example.com", ""), oauthfake.New(oauthfake.Options{})); err == nil {
			t.Error("NewGeneric passes")
		}
	})
	t.Run("the two variables", func(t *testing.T) {
		fake := oauthfake.New(oauthfake.Options{ClientID: "client-x", ClientSecret: "secret-x"})
		g, err := build(t, "production", setEnv(t, "client-x", "secret-x", "", "http://127.0.0.1:7999"), fake)
		if err != nil {
			t.Fatal(err)
		}
		if at, id := clientOf(t, g); at != vendorBase+"/authorize" || id != "client-x" {
			t.Errorf("AuthURL at %s with client %s", at, id)
		}
		// The token call goes to the path of the options. The fake serves it through Transport.
		tok := approveExchange(t, g, fake)
		if acc, err := g.Identity(t.Context(), tok); err == nil {
			t.Errorf("Identity reads the field user_ref that the fake does not send: %+v", acc)
		}
	})
	t.Run("the dev fakes in dev", func(t *testing.T) {
		g, err := build(t, "dev", setEnv(t, "", "", "", "http://127.0.0.1:7999/"), oauthfake.New(oauthfake.Options{}))
		if err != nil {
			t.Fatal(err)
		}
		if at, id := clientOf(t, g); at != "http://127.0.0.1:7999/oauth/authorize" || id != connect.DevClientID {
			t.Errorf("AuthURL at %s with client %s", at, id)
		}
	})
	for _, env := range []string{"test", "staging", "production"} {
		t.Run("the dev fakes in "+env, func(t *testing.T) {
			_, err := build(t, env, setEnv(t, "", "", "", "http://127.0.0.1:7999"), oauthfake.New(oauthfake.Options{}))
			if !errors.Is(err, connect.ErrNotConfigured) || !hasTry(err) {
				t.Errorf("NewGeneric = %v, want ErrNotConfigured", err)
			}
		})
	}
	t.Run("no variable", func(t *testing.T) {
		_, err := build(t, "dev", setEnv(t, "", "", "", ""), oauthfake.New(oauthfake.Options{}))
		if !errors.Is(err, connect.ErrNotConfigured) || !strings.Contains(err.Error(), "CONNECT_CALENDAR_CLIENT_ID") {
			t.Errorf("NewGeneric = %v, want ErrNotConfigured", err)
		}
	})
	t.Run("a name outside the pattern", func(t *testing.T) {
		if _, err := connect.LoadEnv("Calendar"); err == nil || !hasTry(err) {
			t.Errorf("LoadEnv = %v", err)
		}
	})
}

// stubTransport answers each request with one status and one body, or with an error after the request left.
type stubTransport struct {
	mu     sync.Mutex
	status int
	body   string
	err    error
	sent   []string
}

func (s *stubTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	data := ""
	if r.Body != nil {
		b, _ := io.ReadAll(r.Body)
		_ = r.Body.Close()
		data = string(b)
	}
	s.sent = append(s.sent, r.Method+" "+r.URL.RequestURI()+" "+data)
	if s.err != nil {
		return nil, s.err
	}
	return &http.Response{StatusCode: s.status, Header: http.Header{"Content-Type": {"application/json"}},
		Body: io.NopCloser(strings.NewReader(s.body)), Request: r}, nil
}

func (s *stubTransport) requests() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.sent)
}

func stubGeneric(t *testing.T, stub *stubTransport, mod func(*connect.GenericOptions)) *connect.Generic {
	t.Helper()
	o := connect.GenericOptions{
		Name: "calendar", Env: connect.ProviderEnv{ClientID: "client-1", ClientSecret: "MARKER-secret-1"},
		AuthorizeURL: vendorBase + "/authorize", TokenURL: vendorBase + "/oauth/token?tenant=common", RevokeURL: vendorBase + "/revoke",
		IdentityURL: vendorBase + "/me", IdentityID: "id", Scopes: []string{"read"}, ClientAuth: connect.AuthBody, Transport: stub,
	}
	if mod != nil {
		mod(&o)
	}
	return newGeneric(t, func() time.Time { return testStart }, o)
}

// TestGenericAnswerRules covers ADR 0049 section 4.3.
func TestGenericAnswerRules(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, body string
		check      func(t *testing.T, tok connect.Token)
		fail       bool
	}{
		{"all fields", `{"access_token":"a-1","token_type":"BeArEr","expires_in":120,"refresh_token":"r-1","scope":"read  write","account_id":42,"name":"Ann","id_token":"x","nested":{"a":1}}`,
			func(t *testing.T, tok connect.Token) {
				if tok.Access != "a-1" || tok.Refresh != "r-1" || !tok.Expiry.Equal(testStart.Add(120*time.Second)) || !slices.Equal(tok.Scopes, []string{"read", "write"}) {
					t.Errorf("token: %q %q %v %v", tok.Access, tok.Refresh, tok.Expiry, tok.Scopes)
				}
				if len(tok.Fields) != 2 || tok.Fields["account_id"] != "42" || tok.Fields["name"] != "Ann" {
					t.Errorf("Fields = %v", tok.Fields)
				}
			}, false},
		{"expires_in as a text", `{"access_token":"a","expires_in":"3599"}`, func(t *testing.T, tok connect.Token) {
			if !tok.Expiry.Equal(testStart.Add(3599 * time.Second)) {
				t.Errorf("Expiry = %v", tok.Expiry)
			}
		}, false},
		{"expires_at", `{"access_token":"a","expires_at":"2026-12-10T13:30:00Z"}`, func(t *testing.T, tok connect.Token) {
			if !tok.Expiry.Equal(time.Date(2026, 12, 10, 13, 30, 0, 0, time.UTC)) {
				t.Errorf("Expiry = %v", tok.Expiry)
			}
		}, false},
		{"no end, no scope, no type", `{"access_token":"a"}`, func(t *testing.T, tok connect.Token) {
			if !tok.Expiry.IsZero() || tok.Scopes != nil || tok.Refresh != "" {
				t.Errorf("token: %v %v %q", tok.Expiry, tok.Scopes, tok.Refresh)
			}
		}, false},
		{"an empty scope", `{"access_token":"a","scope":""}`, func(t *testing.T, tok connect.Token) {
			if tok.Scopes == nil || len(tok.Scopes) != 0 {
				t.Errorf("Scopes = %#v", tok.Scopes)
			}
		}, false},
		{"no access_token", `{"token_type":"bearer","refresh_token":"r"}`, nil, true},
		{"an empty access_token", `{"access_token":""}`, nil, true},
		{"another token_type", `{"access_token":"a","token_type":"mac"}`, nil, true},
		{"expires_in at the limit of ten years", `{"access_token":"a","expires_in":315360000}`, func(t *testing.T, tok connect.Token) {
			if !tok.Expiry.Equal(testStart.Add(315360000 * time.Second)) {
				t.Errorf("Expiry = %v", tok.Expiry)
			}
		}, false},
		{"expires_in as a text at the limit", `{"access_token":"a","expires_in":"315360000"}`, func(t *testing.T, tok connect.Token) {
			if !tok.Expiry.Equal(testStart.Add(315360000 * time.Second)) {
				t.Errorf("Expiry = %v", tok.Expiry)
			}
		}, false},
		{"a negative expires_in", `{"access_token":"a","expires_in":-1}`, nil, true},
		{"a negative expires_in as a text", `{"access_token":"a","expires_in":"-1"}`, nil, true},
		{"an expires_in above the limit", `{"access_token":"a","expires_in":315360001}`, nil, true},
		{"an expires_in of 10000000000", `{"access_token":"a","expires_in":10000000000}`, nil, true},
		{"an expires_in of 10000000000 as a text", `{"access_token":"a","expires_in":"10000000000"}`, nil, true},
		{"an expires_in that is too large for a float", `{"access_token":"a","expires_in":1e400}`, nil, true},
		{"a bad expires_at", `{"access_token":"a","expires_at":"tomorrow"}`, nil, true},
		{"a scope that is a list", `{"access_token":"a","scope":["read"]}`, nil, true},
		{"not an object", `["a"]`, nil, true},
		{"not JSON", `access_token=a`, nil, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			stub := &stubTransport{status: 200, body: c.body}
			tok, err := stubGeneric(t, stub, nil).Refresh(t.Context(), "r-0")
			if c.fail {
				expectTry(t, err)
				if strings.Contains(c.name, "expires_in") && (err == nil || !strings.Contains(err.Error(), "the field expires_in is not a number of seconds")) {
					t.Errorf("Refresh = %v, want the error of a negative expires_in", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			c.check(t, tok)
			if stub.sent[0] != "POST /oauth/token?tenant=common client_id=client-1&client_secret=MARKER-secret-1&grant_type=refresh_token&refresh_token=r-0" {
				t.Errorf("the request = %q", stub.sent[0])
			}
		})
	}
}

// TestGenericErrors covers the error rule of ADR 0049 section 3.3: no error text holds a marker of
// error_description, a token, the code, the verifier, or the client secret. Each call is one request.
func TestGenericErrors(t *testing.T) {
	t.Parallel()
	const marker = "MARKER"
	exchange := func(g *connect.Generic) error {
		_, err := g.Exchange(t.Context(), connect.ExchangeParams{Code: marker + "-code", RedirectURL: redirectURL, Verifier: marker + "-verifier"})
		return err
	}
	refresh := func(g *connect.Generic) error {
		_, err := g.Refresh(t.Context(), marker+"-refresh")
		return err
	}
	revoke := func(g *connect.Generic) error {
		return g.Revoke(t.Context(), connect.Token{Access: marker + "-access", Refresh: marker + "-refresh"})
	}
	identity := func(g *connect.Generic) error {
		_, err := g.Identity(t.Context(), connect.Token{Access: marker + "-access"})
		return err
	}
	for _, c := range []struct {
		name    string
		stub    *stubTransport
		mod     func(*connect.GenericOptions)
		call    func(*connect.Generic) error
		invalid bool
		code    string
	}{
		{"exchange invalid_grant", &stubTransport{status: 400, body: `{"error":"invalid_grant","error_description":"MARKER-description"}`}, nil, exchange, true, "invalid_grant"},
		{"refresh invalid_grant", &stubTransport{status: 400, body: `{"error":"invalid_grant","error_description":"code MARKER-code was used"}`}, nil, refresh, true, "invalid_grant"},
		{"refresh invalid_client", &stubTransport{status: 401, body: `{"error":"invalid_client","error_description":"MARKER-secret-1 is wrong"}`}, nil, refresh, false, "invalid_client"},
		{"a code that is no code", &stubTransport{status: 400, body: `{"error":"MARKER-refresh"}`}, nil, refresh, false, ""},
		{"a server error", &stubTransport{status: 500, body: `MARKER-refresh`}, nil, refresh, false, ""},
		{"a custom invalid grant rule", &stubTransport{status: 401, body: `{"message":"MARKER"}`}, func(o *connect.GenericOptions) {
			o.IsInvalidGrant = func(status int, _ []byte) bool { return status == 401 }
		}, refresh, true, ""},
		{"a 2xx answer that is not valid", &stubTransport{status: 200, body: `{"access_token":"MARKER-access","token_type":"MARKER"}`}, nil, exchange, false, ""},
		{"a transport error after the request left", &stubTransport{err: errors.New("connection reset by peer")}, nil, exchange, false, ""},
		{"a transport error of a refresh", &stubTransport{err: errors.New("connection reset by peer")}, func(o *connect.GenericOptions) { o.TokenBody = connect.BodyJSON }, refresh, false, ""},
		{"revoke", &stubTransport{status: 400, body: `{"error":"invalid_request","error_description":"MARKER-refresh"}`}, nil, revoke, false, "invalid_request"},
		{"identity", &stubTransport{status: 401, body: `{"error":"MARKER-access"}`}, nil, identity, false, ""},
		{"identity with no ID", &stubTransport{status: 200, body: `{"name":"MARKER-access"}`}, nil, identity, false, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			stub := c.stub
			err := c.call(stubGeneric(t, stub, c.mod))
			if err == nil {
				t.Fatal("the call passes")
			}
			text := err.Error()
			if strings.Contains(text, marker) {
				t.Errorf("the error holds the marker: %s", text)
			}
			expectTry(t, err)
			if errors.Is(err, connect.ErrInvalidGrant) != c.invalid {
				t.Errorf("errors.Is(ErrInvalidGrant) = %v: %s", !c.invalid, text)
			}
			if c.code != "" && !strings.Contains(text, c.code) {
				t.Errorf("the error does not name the code %s: %s", c.code, text)
			}
			if n := stub.requests(); n != 1 {
				t.Errorf("the call sent %d requests, want 1", n)
			}
		})
	}
}

// TestLoadEnvSecretFiles proves that a mounted client secret works (SECRETS_DIR and NAME_FILE).
func TestLoadEnvSecretFiles(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "CONNECT_CALENDAR_CLIENT_SECRET"), []byte("dir-secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SECRETS_DIR", dir)
	t.Setenv("CONNECT_CALENDAR_CLIENT_ID", "id")
	for _, name := range []string{"CONNECT_CALENDAR_CLIENT_SECRET", "CONNECT_CALENDAR_CLIENT_SECRET_FILE", "CONNECT_CALENDAR_API_BASE"} {
		t.Setenv(name, "")
		if err := os.Unsetenv(name); err != nil {
			t.Fatal(err)
		}
	}
	env, err := connect.LoadEnv("calendar")
	if err != nil || env.ClientID != "id" || env.ClientSecret != "dir-secret" {
		t.Fatalf("SECRETS_DIR: env=%+v err=%v", env, err)
	}
	file := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(file, []byte("file-secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CONNECT_CALENDAR_CLIENT_SECRET_FILE", file)
	env, err = connect.LoadEnv("calendar")
	if err != nil || env.ClientSecret != "file-secret" {
		t.Fatalf("NAME_FILE: env=%+v err=%v", env, err)
	}
	t.Setenv("CONNECT_CALENDAR_CLIENT_SECRET", "env-secret")
	if _, err := connect.LoadEnv("calendar"); err == nil || !hasTry(err) {
		t.Fatalf("both NAME and NAME_FILE: err=%v", err)
	}
}

func TestNewGenericDevCredential(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, environment, id, secret string
		wantError                     bool
	}{
		{"production rejects the dev pair", "production", connect.DevClientID, connect.DevClientSecret, true},
		{"production rejects the dev secret", "production", "client-test", connect.DevClientSecret, true},
		{"production rejects the dev ID", "production", connect.DevClientID, "test-credential", true},
		{"production accepts another pair", "production", "client-test", "test-credential", false},
		{"dev accepts the dev pair", "dev", connect.DevClientID, connect.DevClientSecret, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			o := genericOptions("calendar", oauthfake.New(oauthfake.Options{}))
			o.Env = connect.ProviderEnv{ClientID: tc.id, ClientSecret: tc.secret}
			p, err := connect.NewGeneric(config.Base{Env: tc.environment}, o)
			if !tc.wantError {
				if err != nil || p == nil {
					t.Fatalf("NewGeneric = %v, %v", p, err)
				}
				return
			}
			if err == nil || p != nil {
				t.Fatal("NewGeneric accepted a published dev credential in production")
			}
			lines := strings.Split(err.Error(), "\n")
			if !strings.Contains(err.Error(), "CONNECT_CALENDAR_CLIENT_") || !strings.Contains(err.Error(), "production") || !strings.HasPrefix(lines[len(lines)-1], "Try: ") {
				t.Fatalf("NewGeneric returned an incomplete error: %v", err)
			}
			if strings.Contains(err.Error(), tc.secret) {
				t.Fatal("the error contains the secret")
			}
		})
	}
}
