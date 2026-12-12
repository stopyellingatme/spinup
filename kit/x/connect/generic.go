package connect

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/stopyellingatme/spinup/kit/config"
	"github.com/stopyellingatme/spinup/kit/httpc"
)

// BodyStyle is the form of the body of a token call.
type BodyStyle string

const (
	// BodyForm sends application/x-www-form-urlencoded (RFC 6749).
	BodyForm BodyStyle = "form"
	// BodyJSON sends a JSON object with the same names.
	BodyJSON BodyStyle = "json"
)

// AuthStyle is the way of the client credentials in a token call.
type AuthStyle string

const (
	// AuthBasic sends the client ID and the client secret with HTTP Basic.
	AuthBasic AuthStyle = "basic"
	// AuthBody sends client_id and client_secret in the body.
	AuthBody AuthStyle = "body"
)

// GenericOptions declares one provider with its endpoints and scopes.
type GenericOptions struct {
	// Name is the provider name (ADR 0049 section 3). Required.
	Name string
	// Env holds the client ID, the client secret, and the base URL of a fake (section 12). Load it with LoadEnv.
	Env ProviderEnv
	// AuthorizeURL and TokenURL are required.
	AuthorizeURL string
	TokenURL     string
	// RevokeURL can be empty. Then Revoke returns ErrNoRevoke.
	RevokeURL string
	// RevokeScope is the revocation scope (9.3). Empty means TokenURL: each provider with that token endpoint.
	RevokeScope string
	// Scopes are sent in the authorize URL, and each one is required in the grant. At least one.
	Scopes []string
	// AuthParams holds more query parameters of the authorize URL.
	AuthParams url.Values
	// NoPKCE turns the code challenge off (4.4).
	NoPKCE bool
	// TokenBody is the body form of each token call. The zero value means BodyForm.
	TokenBody BodyStyle
	// ClientAuth is required. The zero value is refused (4.5).
	ClientAuth AuthStyle
	// IdentityURL is a GET endpoint that answers a Bearer token with a JSON object.
	// Empty means that the identity is in the token answer (Token.Fields).
	IdentityURL string
	// IdentityID is the name of the field with the stable ID of the account. Required.
	IdentityID string
	// IdentityLabel is the name of a field with a text for a person. It can be empty.
	IdentityLabel string
	// IsInvalidGrant reads an answer of the token endpoint with a status outside 2xx.
	// Zero means the rule of RFC 6749: the field error is "invalid_grant".
	IsInvalidGrant func(status int, body []byte) bool
	// Timeout is the limit of one call. Zero means 15 seconds.
	Timeout time.Duration
	// Transport replaces the network. A test passes the transport of the fake.
	Transport http.RoundTripper
}

// endpoint is one URL of a provider with its client.
type endpoint struct {
	client *httpc.Client
	path   string
	query  url.Values
}

// Generic is a provider that follows the standards (ADR 0049 section 4). It implements Provider.
// A provider that needs another revoke call or another identity call embeds *Generic and
// replaces that one method.
type Generic struct {
	name         string
	scopes       []string
	authorize    *url.URL
	authParams   url.Values
	token        endpoint
	revoke       *endpoint
	identity     *endpoint
	idField      string
	labelField   string
	clientID     string
	clientSecret string
	pkce         bool
	body         BodyStyle
	auth         AuthStyle
	invalidGrant func(int, []byte) bool
	scope        string
	// optIdentityURL and optIdentityID are the values of the options, for the check of New (9.3).
	optIdentityURL, optIdentityID string
	// now is the clock of expires_in. Only a test changes it.
	now func() time.Time
}

// String prints the provider name and no credential.
func (g *Generic) String() string { return "connect.Generic(" + g.name + ")" }

// GoString prints the same text as String.
func (g *Generic) GoString() string { return g.String() }

// LogValue prints the same text as String.
func (g *Generic) LogValue() slog.Value { return slog.StringValue(g.String()) }

func optionError(name, why, try string) error {
	return fmt.Errorf("connect: the provider %s is not valid: %s\nTry: %s", name, why, try)
}

// NewGeneric checks the options and returns the provider.
// It returns ErrNotConfigured when no rule of section 12 gives a client ID.
func NewGeneric(cfg config.Base, o GenericOptions) (*Generic, error) {
	if !namePattern.MatchString(o.Name) {
		return nil, fmt.Errorf("connect: the provider name %q is not valid, because a name is one path segment\nTry: use a name that matches %s, for example calendar", o.Name, namePattern)
	}
	name := o.Name
	switch {
	case o.AuthorizeURL == "" || o.TokenURL == "":
		return nil, optionError(name, "AuthorizeURL or TokenURL is empty", "set both URLs of the provider in GenericOptions")
	case len(o.Scopes) == 0:
		return nil, optionError(name, "Scopes is empty", "list at least one scope that the app needs")
	case o.ClientAuth != AuthBasic && o.ClientAuth != AuthBody:
		return nil, optionError(name, "ClientAuth is not set to AuthBasic or AuthBody, and it has no default", "set ClientAuth to the form that the provider documents, connect.AuthBasic or connect.AuthBody")
	case o.TokenBody != "" && o.TokenBody != BodyForm && o.TokenBody != BodyJSON:
		return nil, optionError(name, "TokenBody is not BodyForm or BodyJSON", "leave TokenBody empty for a form body, or set connect.BodyJSON")
	case strings.TrimSpace(o.IdentityID) == "":
		return nil, optionError(name, "IdentityID is empty, and a connection needs a stable account ID", "set IdentityID to the field that holds the stable ID of the account")
	case o.Timeout < 0:
		return nil, optionError(name, "Timeout is negative", "use a positive Timeout, or zero for 15 seconds")
	}
	for _, s := range o.Scopes {
		if strings.TrimSpace(s) == "" || strings.ContainsAny(s, " \t\n") {
			return nil, optionError(name, "a scope is empty or holds a space", "list each scope as one word")
		}
	}
	if (o.Env.ClientID == "") != (o.Env.ClientSecret == "") {
		return nil, fmt.Errorf("connect: the provider %s has only one of %s and %s\nTry: set both variables, or neither in dev", name, envName(name, "CLIENT_ID"), envName(name, "CLIENT_SECRET"))
	}
	g := &Generic{
		name: name, scopes: append([]string(nil), o.Scopes...), authParams: cloneValues(o.AuthParams),
		pkce: !o.NoPKCE, body: o.TokenBody, auth: o.ClientAuth, invalidGrant: o.IsInvalidGrant,
		scope: o.RevokeScope, optIdentityURL: o.IdentityURL, optIdentityID: o.IdentityID,
		idField: o.IdentityID, labelField: o.IdentityLabel, now: time.Now,
	}
	if g.body == "" {
		g.body = BodyForm
	}
	if g.scope == "" {
		g.scope = o.TokenURL
	}
	if g.invalidGrant == nil {
		g.invalidGrant = func(_ int, body []byte) bool { return errorCode(body) == "invalid_grant" }
	}
	authorizeURL, tokenURL, revokeURL, identityURL := o.AuthorizeURL, o.TokenURL, o.RevokeURL, o.IdentityURL
	base := ""
	switch {
	case o.Env.APIBase != "":
		variable := envName(name, "API_BASE")
		b, err := httpc.APIBase(cfg.Env, variable, o.Env.APIBase, "")
		if err != nil {
			return nil, fmt.Errorf("connect: %w", err)
		}
		base = b
		g.clientID, g.clientSecret = o.Env.ClientID, o.Env.ClientSecret
		if g.clientID == "" {
			g.clientID, g.clientSecret = DevClientID, DevClientSecret
		}
	case o.Env.ClientID != "":
		g.clientID, g.clientSecret = o.Env.ClientID, o.Env.ClientSecret
	case cfg.Env == "dev" && o.Env.DevFakes != "":
		b, err := httpc.APIBase(cfg.Env, "SPINUP_DEV_FAKES", strings.TrimRight(o.Env.DevFakes, "/")+"/oauth", "")
		if err != nil {
			return nil, fmt.Errorf("connect: %w", err)
		}
		base = b
		g.clientID, g.clientSecret = DevClientID, DevClientSecret
	default:
		return nil, fmt.Errorf("connect: the provider %s: %w: %s is empty\nTry: set %s and %s, or in dev start the fakes and set SPINUP_DEV_FAKES",
			name, ErrNotConfigured, envName(name, "CLIENT_ID"), envName(name, "CLIENT_ID"), envName(name, "CLIENT_SECRET"))
	}
	if cfg.Env == "production" && (g.clientID == DevClientID || g.clientSecret == DevClientSecret) {
		return nil, optionError(name, "a public dev credential cannot authenticate the app in production", "set "+envName(name, "CLIENT_ID")+" and "+envName(name, "CLIENT_SECRET")+" to the credentials of the app")
	}
	if base != "" {
		// A base URL means that the fake of ADR 0049 section 13 answers (section 12.5). The mode of the
		// options stays: one identity call or none, a revoke call or none.
		base = strings.TrimRight(base, "/")
		authorizeURL, tokenURL = base+"/authorize", base+"/token"
		if revokeURL != "" {
			revokeURL = base + "/revoke"
		}
		if identityURL != "" {
			identityURL = base + "/userinfo"
			g.idField, g.labelField = "sub", "email"
		} else {
			g.idField, g.labelField = "account_id", "account_label"
		}
	}
	timeout := o.Timeout
	if timeout == 0 {
		timeout = 15 * time.Second
	}
	u, err := url.Parse(authorizeURL)
	if err != nil || !u.IsAbs() || u.Host == "" || u.Fragment != "" {
		return nil, optionError(name, "AuthorizeURL is not an absolute URL", "set AuthorizeURL to the HTTPS address of the consent page")
	}
	g.authorize = u
	if g.token, err = newEndpoint(name, "TokenURL", tokenURL, timeout, o.Transport); err != nil {
		return nil, err
	}
	if revokeURL != "" {
		ep, err := newEndpoint(name, "RevokeURL", revokeURL, timeout, o.Transport)
		if err != nil {
			return nil, err
		}
		g.revoke = &ep
	}
	if identityURL != "" {
		ep, err := newEndpoint(name, "IdentityURL", identityURL, timeout, o.Transport)
		if err != nil {
			return nil, err
		}
		g.identity = &ep
	}
	return g, nil
}

func cloneValues(v url.Values) url.Values {
	out := url.Values{}
	for k, list := range v {
		out[k] = append([]string(nil), list...)
	}
	return out
}

// newEndpoint makes one httpc client for the origin of raw.
func newEndpoint(provider, field, raw string, timeout time.Duration, transport http.RoundTripper) (endpoint, error) {
	u, err := url.Parse(raw)
	if err != nil || !u.IsAbs() || u.Host == "" || u.User != nil || u.Fragment != "" {
		return endpoint{}, optionError(provider, field+" is not an absolute URL with no user part", "set "+field+" to an HTTPS URL")
	}
	path := u.EscapedPath()
	if path == "" {
		path = "/"
	}
	client, err := httpc.New(httpc.Options{Name: "connect-" + provider, BaseURL: u.Scheme + "://" + u.Host, Timeout: timeout, MaxResponseBytes: 1 << 20, Transport: transport})
	if err != nil {
		return endpoint{}, fmt.Errorf("connect: the provider %s: %s: %w", provider, field, err)
	}
	return endpoint{client: client, path: path, query: u.Query()}, nil
}

// Name returns the provider name.
func (g *Generic) Name() string { return g.name }

// Scopes returns the scopes of the options.
func (g *Generic) Scopes() []string { return append([]string(nil), g.scopes...) }

// UsesPKCE reports whether the flow sends a code challenge. It is true unless NoPKCE is set.
func (g *Generic) UsesPKCE() bool { return g.pkce }

// RevokeScope returns RevokeScope of the options, or TokenURL of the options when it is empty.
func (g *Generic) RevokeScope() string { return g.scope }

// identityRule returns IdentityURL and IdentityID of the options (ADR 0049 section 9.3).
func (g *Generic) identityRule() (string, string) { return g.optIdentityURL, g.optIdentityID }

// AuthURL returns the authorize URL with each parameter of ADR 0049 section 4.2.
func (g *Generic) AuthURL(p AuthParams) (string, error) {
	if p.State == "" || p.RedirectURL == "" {
		return "", fmt.Errorf("connect: the provider %s: the authorize URL needs a state and a redirect URL\nTry: start the flow with the start route of the service", g.name)
	}
	u := *g.authorize
	q := u.Query()
	for k, v := range g.authParams {
		q[k] = append([]string(nil), v...)
	}
	q.Set("response_type", "code")
	q.Set("client_id", g.clientID)
	q.Set("redirect_uri", p.RedirectURL)
	q.Set("scope", strings.Join(g.scopes, " "))
	q.Set("state", p.State)
	if g.pkce {
		if p.Challenge == "" {
			return "", fmt.Errorf("connect: the provider %s uses PKCE, and the authorize URL has no code challenge\nTry: start the flow with the start route of the service", g.name)
		}
		q.Set("code_challenge", p.Challenge)
		q.Set("code_challenge_method", "S256")
	}
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// Exchange trades the code for tokens with one POST to the token endpoint.
func (g *Generic) Exchange(ctx context.Context, p ExchangeParams) (Token, error) {
	fields := [][2]string{{"grant_type", "authorization_code"}, {"code", p.Code}, {"redirect_uri", p.RedirectURL}}
	if g.pkce {
		fields = append(fields, [2]string{"code_verifier", p.Verifier})
	}
	return g.tokenCall(ctx, "exchange", fields)
}

// Refresh gets a new access token with one POST to the token endpoint.
func (g *Generic) Refresh(ctx context.Context, refreshToken string) (Token, error) {
	return g.tokenCall(ctx, "refresh", [][2]string{{"grant_type", "refresh_token"}, {"refresh_token", refreshToken}})
}

// credentials adds the client credentials by ClientAuth.
func (g *Generic) credentials(fields [][2]string, header http.Header) [][2]string {
	if g.auth == AuthBasic {
		header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(url.QueryEscape(g.clientID)+":"+url.QueryEscape(g.clientSecret))))
		return fields
	}
	return append(fields, [2]string{"client_id", g.clientID}, [2]string{"client_secret", g.clientSecret})
}

func encodeForm(fields [][2]string) []byte {
	v := url.Values{}
	for _, f := range fields {
		v.Add(f[0], f[1])
	}
	return []byte(v.Encode())
}

// tokenCall sends one token request and reads the answer by ADR 0049 section 4.3.
// No error holds a token, a code, the client secret, or a body (section 3.3).
func (g *Generic) tokenCall(ctx context.Context, action string, fields [][2]string) (Token, error) {
	header := http.Header{"Accept": {"application/json"}}
	fields = g.credentials(fields, header)
	var body []byte
	if g.body == BodyJSON {
		obj := make(map[string]string, len(fields))
		for _, f := range fields {
			obj[f[0]] = f[1]
		}
		body, _ = json.Marshal(obj)
		header.Set("Content-Type", "application/json")
	} else {
		body = encodeForm(fields)
		header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	res, err := g.token.client.Do(ctx, httpc.Request{Method: http.MethodPost, Path: g.token.path, Query: g.token.query, Header: header, Body: body})
	if err != nil {
		return Token{}, fmt.Errorf("connect: the %s call of the provider %s failed: %w", action, g.name, err)
	}
	if res.Status < 200 || res.Status > 299 {
		return Token{}, g.statusError(action, res.Status, res.Body)
	}
	t, err := parseToken(res.Body, g.now())
	if err != nil {
		return Token{}, fmt.Errorf("connect: the %s answer of the provider %s is not valid: %w\nTry: check TokenURL and TokenBody of the provider", action, g.name, err)
	}
	return t, nil
}

var codePattern = regexp.MustCompile(`^[a-z_]{1,40}$`)

// errorCode returns the field error of a JSON answer, or the empty text.
func errorCode(body []byte) string {
	var v struct {
		Error any `json:"error"`
	}
	if json.Unmarshal(body, &v) != nil {
		return ""
	}
	s, _ := v.Error.(string)
	return s
}

// statusError builds the error of a token answer outside 2xx. It holds the provider, the status,
// and the code when the code matches ^[a-z_]{1,40}$. It never holds error_description.
func (g *Generic) statusError(action string, status int, body []byte) error {
	code := errorCode(body)
	text := ""
	if codePattern.MatchString(code) {
		text = " with the error code " + code
	}
	if g.invalidGrant(status, body) {
		return fmt.Errorf("%w: the %s call of the provider %s answered HTTP status %d%s\nTry: connect the account again", ErrInvalidGrant, action, g.name, status, text)
	}
	return fmt.Errorf("connect: the %s call of the provider %s answered HTTP status %d%s\nTry: check the client ID, the client secret, and the status of the provider", action, g.name, status, text)
}

// parseToken reads a token answer (ADR 0049 section 4.3).
func parseToken(body []byte, now time.Time) (Token, error) {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil || raw == nil {
		return Token{}, errors.New("the body is not a JSON object")
	}
	text := func(name string) (string, bool) {
		v, ok := raw[name]
		if !ok || string(v) == "null" {
			return "", false
		}
		var s string
		if json.Unmarshal(v, &s) != nil {
			return "", false
		}
		return s, true
	}
	var t Token
	t.Access, _ = text("access_token")
	if t.Access == "" {
		return Token{}, errors.New("the field access_token is missing")
	}
	if v, ok := raw["token_type"]; ok && string(v) != "null" {
		tt, isText := text("token_type")
		if !isText || !strings.EqualFold(tt, "bearer") {
			return Token{}, errors.New("the field token_type is not bearer")
		}
	}
	if v, ok := raw["refresh_token"]; ok && string(v) != "null" {
		if t.Refresh, ok = text("refresh_token"); !ok {
			return Token{}, errors.New("the field refresh_token is not a text")
		}
	}
	if v, ok := raw["expires_in"]; ok && string(v) != "null" {
		n, err := seconds(v)
		if err != nil {
			return Token{}, errors.New("the field expires_in is not a number of seconds")
		}
		t.Expiry = now.Add(time.Duration(n) * time.Second)
	} else if v, ok := raw["expires_at"]; ok && string(v) != "null" {
		s, isText := text("expires_at")
		at, err := time.Parse(time.RFC3339, s)
		if !isText || err != nil {
			return Token{}, errors.New("the field expires_at is not an RFC 3339 time")
		}
		t.Expiry = at
	}
	if v, ok := raw["scope"]; ok && string(v) != "null" {
		s, isText := text("scope")
		if !isText {
			return Token{}, errors.New("the field scope is not a text")
		}
		t.Scopes = strings.Fields(s)
		if t.Scopes == nil {
			t.Scopes = []string{}
		}
	}
	for name, v := range raw {
		switch name {
		case "access_token", "refresh_token", "token_type", "expires_in", "expires_at", "scope":
			continue
		}
		if strings.Contains(strings.ToLower(name), "token") {
			continue
		}
		var s string
		if json.Unmarshal(v, &s) == nil {
			setField(&t, name, s)
			continue
		}
		var n json.Number
		dec := json.NewDecoder(strings.NewReader(string(v)))
		dec.UseNumber()
		if dec.Decode(&n) == nil {
			setField(&t, name, n.String())
		}
	}
	return t, nil
}

func setField(t *Token, name, value string) {
	if t.Fields == nil {
		t.Fields = map[string]string{}
	}
	t.Fields[name] = value
}

// maxExpiresIn is the largest expires_in that a token answer can hold: ten years in seconds.
// The limit keeps the product with time.Second far below the range of time.Duration.
const maxExpiresIn = 315360000

// seconds reads a number, or a text with a number, of seconds. It refuses a value below zero
// and a value above maxExpiresIn.
func seconds(v json.RawMessage) (int64, error) {
	var n json.Number
	dec := json.NewDecoder(strings.NewReader(string(v)))
	dec.UseNumber()
	if err := dec.Decode(&n); err == nil {
		f, err := strconv.ParseFloat(n.String(), 64)
		if err != nil || f < 0 || f > maxExpiresIn {
			return 0, errors.New("out of range")
		}
		return int64(f), nil
	}
	var s string
	if err := json.Unmarshal(v, &s); err != nil {
		return 0, err
	}
	n2, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
	if err != nil || n2 < 0 || n2 > maxExpiresIn {
		return 0, errors.New("out of range")
	}
	return n2, nil
}

// Revoke ends the grant with one POST of a form body to RevokeURL (RFC 7009). It sends the
// refresh token, or the access token when no refresh token exists. A 200 answer is a success.
func (g *Generic) Revoke(ctx context.Context, t Token) error {
	if g.revoke == nil {
		return ErrNoRevoke
	}
	token := t.Refresh
	if token == "" {
		token = t.Access
	}
	if token == "" {
		return fmt.Errorf("connect: the revoke call of the provider %s has no token to send\nTry: pass the token of the connection", g.name)
	}
	header := http.Header{"Accept": {"application/json"}, "Content-Type": {"application/x-www-form-urlencoded"}}
	fields := g.credentials([][2]string{{"token", token}}, header)
	res, err := g.revoke.client.Do(ctx, httpc.Request{Method: http.MethodPost, Path: g.revoke.path, Query: g.revoke.query, Header: header, Body: encodeForm(fields)})
	if err != nil {
		return fmt.Errorf("connect: the revoke call of the provider %s failed: %w", g.name, err)
	}
	if res.Status != http.StatusOK {
		return g.statusError("revoke", res.Status, res.Body)
	}
	return nil
}

// Identity returns the account of a new token: one GET of IdentityURL, or the fields of the token answer.
func (g *Generic) Identity(ctx context.Context, t Token) (Account, error) {
	if g.identity == nil {
		a := Account{ID: t.Fields[g.idField]}
		if g.labelField != "" {
			a.Label = t.Fields[g.labelField]
		}
		if a.ID == "" {
			return Account{}, fmt.Errorf("connect: the token answer of the provider %s has no account ID in the field %s\nTry: check IdentityID, or set IdentityURL", g.name, g.idField)
		}
		return a, nil
	}
	header := http.Header{"Accept": {"application/json"}, "Authorization": {"Bearer " + t.Access}}
	res, err := g.identity.client.Do(ctx, httpc.Request{Method: http.MethodGet, Path: g.identity.path, Query: g.identity.query, Header: header})
	if err != nil {
		return Account{}, fmt.Errorf("connect: the identity call of the provider %s failed: %w", g.name, err)
	}
	if res.Status != http.StatusOK {
		return Account{}, fmt.Errorf("connect: the identity call of the provider %s answered HTTP status %d\nTry: check IdentityURL and the scopes of the provider", g.name, res.Status)
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(res.Body, &obj) != nil || obj == nil {
		return Account{}, fmt.Errorf("connect: the identity answer of the provider %s is not a JSON object\nTry: check IdentityURL", g.name)
	}
	a := Account{ID: scalar(obj[g.idField])}
	if g.labelField != "" {
		a.Label = scalar(obj[g.labelField])
	}
	if a.ID == "" {
		return Account{}, fmt.Errorf("connect: the identity answer of the provider %s has no account ID in the field %s\nTry: check IdentityID", g.name, g.idField)
	}
	return a, nil
}

// scalar returns a JSON text or number as text, and the empty text for each other value.
func scalar(v json.RawMessage) string {
	if len(v) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(v, &s) == nil {
		return s
	}
	var n json.Number
	dec := json.NewDecoder(strings.NewReader(string(v)))
	dec.UseNumber()
	if dec.Decode(&n) == nil {
		return n.String()
	}
	return ""
}
