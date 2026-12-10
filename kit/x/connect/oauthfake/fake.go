// Package oauthfake is an in-memory OAuth 2.0 authorization server for tests and dev
// (ADR 0049 section 13). It is one generic server, not the fake of a vendor. Each
// account, token, and code is synthetic. Each behavior has an entry in [Provenance].
//
// A test passes [Fake.Transport] to the provider, so no socket is bound. In dev the
// program api/cmd/fakes/main.go serves [Fake.Handler] under the prefix "oauth".
package oauthfake

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"mime"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/stopyellingatme/spinup/kit/x/connect"
)

// Options configure the fake.
type Options struct {
	// ClientID and ClientSecret are the credentials that the fake accepts. Empty means the dev values of connect.
	ClientID     string
	ClientSecret string
	// Now is the clock. Zero means time.Now.
	Now func() time.Time
	// AccessTTL is the life of an access token. Zero means one hour.
	AccessTTL time.Duration
	// RotateRefresh makes each refresh answer with a new refresh token and end the old one.
	RotateRefresh bool
	// OmitScope leaves the field scope out of each token answer.
	OmitScope bool
}

// Request is one request that the fake got. The header and the body hold secrets of the test.
type Request struct {
	Method string
	Path   string
	Header http.Header
	Body   []byte
}

// codeLife is the life of an authorization code (O3).
const codeLife = 10 * time.Minute

type account struct{ id, label string }

type grant struct {
	account string
	scopes  []string
	ended   bool
}

type code struct {
	account   string
	scopes    []string
	redirect  string
	challenge string
	expires   time.Time
	used      bool
	// grant is the grant that the first use made. A second use ends it (O3).
	grant *grant
}

type accessToken struct {
	grant   *grant
	expires time.Time
	ended   bool
}

type failure struct {
	path   string
	status int
	code   string
}

// Fake is a concurrent, in-memory authorization server.
type Fake struct {
	mu       sync.Mutex
	o        Options
	accounts []account
	codes    map[string]*code
	refresh  map[string]*grant
	access   map[string]*accessToken
	requests []Request
	failures []failure
	revoked  []string
}

// New returns a fake with the account "fake-account-1" and no listener.
func New(o Options) *Fake {
	if o.ClientID == "" {
		o.ClientID = connect.DevClientID
	}
	if o.ClientSecret == "" {
		o.ClientSecret = connect.DevClientSecret
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.AccessTTL <= 0 {
		o.AccessTTL = time.Hour
	}
	return &Fake{
		o:        o,
		accounts: []account{{"fake-account-1", "account-1@example.com"}},
		codes:    map[string]*code{},
		refresh:  map[string]*grant{},
		access:   map[string]*accessToken{},
	}
}

// route is one route of the fake. Each one has an entry in Provenance.
type route struct {
	method, pattern string
	serve           func(f *Fake, w http.ResponseWriter, r *http.Request, body []byte)
}

var routes = []route{
	{http.MethodGet, "/authorize", (*Fake).consent},
	{http.MethodPost, "/token", (*Fake).token},
	{http.MethodPost, "/revoke", (*Fake).revoke},
	{http.MethodGet, "/userinfo", (*Fake).userinfo},
}

// routeNames returns "METHOD pattern" for each route of Handler. The provenance test passes it to devfakes.CheckFacts.
func routeNames() []string {
	out := make([]string, 0, len(routes))
	for _, r := range routes {
		out = append(out, r.method+" "+r.pattern)
	}
	return out
}

// Handler serves the four endpoints and the consent page.
func (f *Fake) Handler() http.Handler {
	mux := http.NewServeMux()
	for _, rt := range routes {
		mux.HandleFunc(rt.method+" "+rt.pattern, func(w http.ResponseWriter, r *http.Request) {
			body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
			if err != nil {
				writeError(w, http.StatusBadRequest, "invalid_request")
				return
			}
			if !f.admit(w, r, body) {
				return
			}
			rt.serve(f, w, r, body)
		})
	}
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		if f.admit(w, r, body) {
			writeError(w, http.StatusNotFound, "not_found")
		}
	})
	return mux
}

// admit records the request and answers a failure of FailNext. It reports whether the route runs.
func (f *Fake) admit(w http.ResponseWriter, r *http.Request, body []byte) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, Request{Method: r.Method, Path: r.URL.Path, Header: r.Header.Clone(), Body: slices.Clone(body)})
	for i, fail := range f.failures {
		if fail.path == r.URL.Path {
			f.failures = append(f.failures[:i], f.failures[i+1:]...)
			if fail.code == "" {
				w.Header().Set("Cache-Control", "no-store")
				w.WriteHeader(fail.status)
				return false
			}
			writeError(w, fail.status, fail.code)
			return false
		}
	}
	return true
}

type transport struct{ h http.Handler }

func (t transport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Body != nil {
		defer func() { _ = r.Body.Close() }()
	}
	if err := r.Context().Err(); err != nil {
		return nil, err
	}
	// A server request always has a body. A client request with no body has a nil Body.
	in := r.Clone(r.Context())
	if in.Body == nil {
		in.Body = http.NoBody
	}
	rec := httptest.NewRecorder()
	t.h.ServeHTTP(rec, in)
	res := rec.Result()
	res.Request = r
	return res, nil
}

// Transport returns a transport that serves each request from the fake with no socket.
func (f *Fake) Transport() http.RoundTripper { return transport{f.Handler()} }

// Requests returns each request that the fake got: the method, the path, the header, and the body.
// The bodies hold secrets of the test.
func (f *Fake) Requests() []Request {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]Request, len(f.requests))
	for i, r := range f.requests {
		out[i] = Request{Method: r.Method, Path: r.Path, Header: r.Header.Clone(), Body: slices.Clone(r.Body)}
	}
	return out
}

// Calls returns the number of requests on path, for example "/token".
func (f *Fake) Calls(path string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, r := range f.requests {
		if r.Path == path {
			n++
		}
	}
	return n
}

// FailNext makes the next request on path answer with status and, when code is not empty, the error code.
func (f *Fake) FailNext(path string, status int, code string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failures = append(f.failures, failure{path, status, code})
}

// AddAccount makes an account that a consent can pick. A new fake has the account "fake-account-1".
// A second call for one ID changes the label.
func (f *Fake) AddAccount(id, label string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := range f.accounts {
		if f.accounts[i].id == id {
			f.accounts[i].label = label
			return
		}
	}
	f.accounts = append(f.accounts, account{id, label})
}

// authRequest is one parsed authorize request.
type authRequest struct {
	redirect  string
	state     string
	challenge string
	scopes    []string
}

// parseAuth applies O1 and O8 to the query of an authorize request.
func (f *Fake) parseAuth(q url.Values) (authRequest, error) {
	if q.Get("response_type") != "code" {
		return authRequest{}, errors.New("oauthfake: the authorize request needs response_type=code")
	}
	if q.Get("client_id") != f.o.ClientID {
		return authRequest{}, errors.New("oauthfake: the authorize request has an unknown client_id")
	}
	a := authRequest{redirect: q.Get("redirect_uri"), state: q.Get("state"), challenge: q.Get("code_challenge"), scopes: strings.Fields(q.Get("scope"))}
	if a.redirect == "" {
		return authRequest{}, errors.New("oauthfake: the authorize request has no redirect_uri, and the fake has no registered one")
	}
	if u, err := url.Parse(a.redirect); err != nil || !u.IsAbs() {
		return authRequest{}, errors.New("oauthfake: the redirect_uri is not an absolute URL")
	}
	if a.challenge != "" && q.Get("code_challenge_method") != "S256" {
		return authRequest{}, errors.New("oauthfake: the fake accepts only code_challenge_method=S256")
	}
	return a, nil
}

func parseAuthURL(authURL string) (url.Values, error) {
	u, err := url.Parse(authURL)
	if err != nil {
		return nil, errors.New("oauthfake: the authorize URL does not parse")
	}
	return u.Query(), nil
}

// Approve plays the consent page with no browser: it returns the redirect URL with the code and the state.
// With no scope it grants each requested scope.
func (f *Fake) Approve(authURL, accountID string, scopes ...string) (redirectURL string, err error) {
	q, err := parseAuthURL(authURL)
	if err != nil {
		return "", err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	a, err := f.parseAuth(q)
	if err != nil {
		return "", err
	}
	return f.approveLocked(a, accountID, scopes)
}

func (f *Fake) approveLocked(a authRequest, accountID string, scopes []string) (string, error) {
	known := false
	for _, acc := range f.accounts {
		known = known || acc.id == accountID
	}
	if !known {
		return "", fmt.Errorf("oauthfake: the fake has no account %q", accountID)
	}
	if len(scopes) == 0 {
		scopes = a.scopes
	}
	c := newToken("code")
	f.codes[c] = &code{account: accountID, scopes: slices.Clone(scopes), redirect: a.redirect, challenge: a.challenge, expires: f.o.Now().Add(codeLife)}
	return withQuery(a.redirect, url.Values{"code": {c}, "state": {a.state}}), nil
}

// Deny returns the redirect URL with error=access_denied and the state.
func (f *Fake) Deny(authURL string) (redirectURL string, err error) {
	q, err := parseAuthURL(authURL)
	if err != nil {
		return "", err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	a, err := f.parseAuth(q)
	if err != nil {
		return "", err
	}
	return withQuery(a.redirect, url.Values{"error": {"access_denied"}, "state": {a.state}}), nil
}

// EndGrant ends each grant of the account, as when the user removes the access at the provider.
func (f *Fake) EndGrant(accountID string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, g := range f.refresh {
		if g.account == accountID {
			g.ended = true
		}
	}
	for _, a := range f.access {
		if a.grant.account == accountID {
			a.grant.ended = true
		}
	}
}

// ExpireAccess ends each access token of the account now. The refresh tokens stay.
func (f *Fake) ExpireAccess(accountID string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, a := range f.access {
		if a.grant.account == accountID {
			a.ended = true
		}
	}
}

// Lookup returns the account and the scopes of an access token. A fake of an API of the app uses it.
func (f *Fake) Lookup(accessToken string) (accountID string, scopes []string, ok bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	a, ok := f.validAccess(accessToken)
	if !ok {
		return "", nil, false
	}
	return a.grant.account, slices.Clone(a.grant.scopes), true
}

func (f *Fake) validAccess(token string) (*accessToken, bool) {
	a, ok := f.access[token]
	if !ok || a.ended || a.grant.ended || !f.o.Now().Before(a.expires) {
		return nil, false
	}
	return a, true
}

// Revoked returns the account ID of each grant that a revoke call ended.
func (f *Fake) Revoked() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.revoked)
}

var consentPage = template.Must(template.New("consent").Parse(`<!doctype html>
<html lang="en">
<head><meta charset="utf-8"><title>Fake consent</title></head>
<body>
<h1>Fake consent</h1>
<p>This page is the dev fake of an authorization server. Pick an account to grant: {{.Scopes}}</p>
<ul>
{{range .Accounts}}<li><a href="{{.URL}}">Allow {{.Label}} ({{.ID}})</a></li>
{{end}}</ul>
<p><a href="{{.Deny}}">Deny</a></p>
</body>
</html>
`))

type consentAccount struct{ ID, Label, URL string }

// consent serves the consent page of O14. Each link carries a new code for its account.
func (f *Fake) consent(w http.ResponseWriter, r *http.Request, _ []byte) {
	f.mu.Lock()
	a, err := f.parseAuth(r.URL.Query())
	if err != nil {
		f.mu.Unlock()
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, err.Error()+"\n")
		return
	}
	data := struct {
		Scopes   string
		Accounts []consentAccount
		Deny     string
	}{Scopes: strings.Join(a.scopes, " "), Deny: withQuery(a.redirect, url.Values{"error": {"access_denied"}, "state": {a.state}})}
	for _, acc := range f.accounts {
		link, err := f.approveLocked(a, acc.id, nil)
		if err != nil {
			continue
		}
		data.Accounts = append(data.Accounts, consentAccount{ID: acc.id, Label: acc.label, URL: link})
	}
	f.mu.Unlock()
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = consentPage.Execute(w, data)
}

// params reads a form body or a JSON object of texts.
func params(r *http.Request, body []byte) (url.Values, error) {
	mediaType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if mediaType == "application/json" {
		var raw map[string]any
		if err := json.Unmarshal(body, &raw); err != nil {
			return nil, err
		}
		out := url.Values{}
		for k, v := range raw {
			s, ok := v.(string)
			if !ok {
				return nil, fmt.Errorf("the field %s is not a text", k)
			}
			out.Set(k, s)
		}
		return out, nil
	}
	return url.ParseQuery(string(body))
}

// client applies O5: HTTP Basic or the body.
func (f *Fake) client(r *http.Request, p url.Values) bool {
	id, secret := p.Get("client_id"), p.Get("client_secret")
	if user, pass, ok := r.BasicAuth(); ok {
		var err1, err2 error
		id, err1 = url.QueryUnescape(user)
		secret, err2 = url.QueryUnescape(pass)
		if err1 != nil || err2 != nil {
			return false
		}
	}
	return subtle.ConstantTimeCompare([]byte(id), []byte(f.o.ClientID)) == 1 &&
		subtle.ConstantTimeCompare([]byte(secret), []byte(f.o.ClientSecret)) == 1
}

func (f *Fake) token(w http.ResponseWriter, r *http.Request, body []byte) {
	p, err := params(r, body)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request")
		return
	}
	if !f.client(r, p) {
		writeError(w, http.StatusUnauthorized, "invalid_client")
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	switch p.Get("grant_type") {
	case "authorization_code":
		f.exchange(w, p)
	case "refresh_token":
		f.refreshGrant(w, p)
	default:
		writeError(w, http.StatusBadRequest, "unsupported_grant_type")
	}
}

// exchange applies O3, O8, and O9.
func (f *Fake) exchange(w http.ResponseWriter, p url.Values) {
	c, ok := f.codes[p.Get("code")]
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid_grant")
		return
	}
	if c.used {
		if c.grant != nil {
			c.grant.ended = true
		}
		writeError(w, http.StatusBadRequest, "invalid_grant")
		return
	}
	if !f.o.Now().Before(c.expires) || p.Get("redirect_uri") != c.redirect {
		writeError(w, http.StatusBadRequest, "invalid_grant")
		return
	}
	if c.challenge != "" {
		sum := sha256.Sum256([]byte(p.Get("code_verifier")))
		if subtle.ConstantTimeCompare([]byte(base64.RawURLEncoding.EncodeToString(sum[:])), []byte(c.challenge)) != 1 {
			writeError(w, http.StatusBadRequest, "invalid_grant")
			return
		}
	}
	c.used = true
	g := &grant{account: c.account, scopes: slices.Clone(c.scopes)}
	c.grant = g
	refresh := newToken("refresh")
	f.refresh[refresh] = g
	f.answer(w, g, refresh)
}

// refreshGrant applies O7.
func (f *Fake) refreshGrant(w http.ResponseWriter, p url.Values) {
	old := p.Get("refresh_token")
	g, ok := f.refresh[old]
	if !ok || g.ended {
		writeError(w, http.StatusBadRequest, "invalid_grant")
		return
	}
	refresh := ""
	if f.o.RotateRefresh {
		delete(f.refresh, old)
		refresh = newToken("refresh")
		f.refresh[refresh] = g
	}
	f.answer(w, g, refresh)
}

// answer writes the token answer of O4, O12, and O13 with a new access token.
func (f *Fake) answer(w http.ResponseWriter, g *grant, refresh string) {
	access := newToken("access")
	f.access[access] = &accessToken{grant: g, expires: f.o.Now().Add(f.o.AccessTTL)}
	out := map[string]any{
		"access_token": access,
		"token_type":   "Bearer",
		"expires_in":   int64(f.o.AccessTTL / time.Second),
		"account_id":   g.account,
	}
	for _, acc := range f.accounts {
		if acc.id == g.account {
			out["account_label"] = acc.label
		}
	}
	if refresh != "" {
		out["refresh_token"] = refresh
	}
	if !f.o.OmitScope {
		out["scope"] = strings.Join(g.scopes, " ")
	}
	writeJSON(w, http.StatusOK, out)
}

// revoke applies O10.
func (f *Fake) revoke(w http.ResponseWriter, r *http.Request, body []byte) {
	p, err := url.ParseQuery(string(body))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request")
		return
	}
	if !f.client(r, p) {
		writeError(w, http.StatusUnauthorized, "invalid_client")
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	token := p.Get("token")
	var g *grant
	if rg, ok := f.refresh[token]; ok {
		g = rg
	} else if a, ok := f.access[token]; ok {
		g = a.grant
	}
	if g != nil && !g.ended {
		g.ended = true
		f.revoked = append(f.revoked, g.account)
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
}

// userinfo applies O11.
func (f *Fake) userinfo(w http.ResponseWriter, r *http.Request, _ []byte) {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	f.mu.Lock()
	defer f.mu.Unlock()
	a, valid := f.validAccess(token)
	if !ok || !valid {
		w.Header().Set("WWW-Authenticate", `Bearer error="invalid_token"`)
		writeError(w, http.StatusUnauthorized, "invalid_token")
		return
	}
	out := map[string]string{"sub": a.grant.account}
	for _, acc := range f.accounts {
		if acc.id == a.grant.account {
			out["email"] = acc.label
		}
	}
	writeJSON(w, http.StatusOK, out)
}

func withQuery(raw string, add url.Values) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	q := u.Query()
	for k, v := range add {
		q[k] = v
	}
	u.RawQuery = q.Encode()
	return u.String()
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	data, _ := json.Marshal(v)
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write(data)
}

func writeError(w http.ResponseWriter, status int, code string) {
	writeJSON(w, status, map[string]string{"error": code})
}

// newToken returns a synthetic value with a random part, for example "fake-access-3f9a...".
func newToken(kind string) string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return "fake-" + kind + "-" + hex.EncodeToString(b[:])
}
