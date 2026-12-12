# ADR 0049: Connected accounts, and the tool call of a voice agent

Status: accepted (owner, 2026-12-12).
Date: 2026-12-10
Extends: ADR 0043 (tenancy), ADR 0045 (the outbound HTTP client), ADR 0046 (the voice provider), ADR 0048 (encryption at rest)
Related: ADR 0013 (the OIDC sign-in, which is a different thing), ADR 0044 (the public route and the install path of a pack)

This ADR has two parts. Part 1 is connected accounts: a tenant gives the app access to its account at an outside service. Part 2 is a numbered addition to ADR 0046: the function that a voice agent calls during a call. The two parts are in one ADR because one step of the plan builds both, and the first tool of an app reads an outside account through a connection.

## Context

### Connected accounts

An app that books into the calendar of a tenant, or reads the catalog of a tenant, needs a grant from that tenant at the outside service. The grant is an OAuth 2.0 token pair. The app must store it, refresh it, and remove it.
This is not sign-in. The OIDC sign-in of ADR 0013 proves who a user is and keeps no token. A connection keeps tokens of a tenant and proves nothing about a user.

A study of the code on 2026-12-10 found these facts.

- The kit has no token store. The OIDC code (`kit/auth/oidc.go`) uses the token answer one time and drops it.
- `golang.org/x/oauth2` is a dependency of the kit for the sign-in. Its token call does not pass through the client of ADR 0045, and it hides the status and the error code of the token endpoint behind its own error type.
- The fake OIDC server is test code inside `kit/auth/oidc_test.go`. No other package can use it.
- The session cookie is `SameSite=Lax` (`kit/auth/auth.go`). A browser sends it with a top-level `GET` that comes from another site. So a callback route sees the session of the user.
- `apikeys.WithSessionOnly` blocks each request with an API key under a path prefix (`kit/x/apikeys/store.go`). The billing module uses it for its session routes.
- `audit.Record` writes one event with fixed fields (`kit/audit/store.go`). The row trigger of ADR 0025 writes an event for each update of a row.

The owner fixed these decisions before this ADR. They are not open here.

- A token in the database is ciphertext (ADR 0048).
- A connection has its own neutral ID. The rows of the app reference that ID, not an ID of the vendor.
- One tenant can hold more than one connection of one provider.
- The fake OAuth server is in the kit, with the provenance rule of ADR 0046.
- Dev works with no vendor account.

The vendor facts of two real services were read on their public pages on 2026-12-10. No account was made and no vendor API was called. Section 5.9 lists what the design takes from them. The standards were read on the same day: RFC 6749, RFC 7636, and RFC 7009 at `https://www.rfc-editor.org/`.

### The tool call

ADR 0046 lists the function that an agent calls during a call as not done, because its signature rule was not verified. The page of the vendor was read on 2026-12-10. It states the header, the hash, and the key. It does not state the format of the header value or a time window. Part 2 builds on what the page states and keeps the open part in one function.

## Decisions

### Part 1: Connected accounts

### 1. Promise and limits

1.1 The package is new: `kit/x/connect/`. The fake is new: `kit/x/connect/oauthfake/`. The pack is new: `internal/templates/packs/connect/`.

1.2 The package covers the authorization code grant of OAuth 2.0 with a client secret, with PKCE by default. It covers the store of the tokens, the refresh, the removal, and a token source for the outbound client of ADR 0045.

1.3 The package does not sign a user in, and it makes no user. It does not call an API of the outside service apart from the token endpoint, the revoke endpoint, and one identity call. The adapter of the app makes each other call.

1.4 The package knows no named vendor. Section 5.8 gives the reason.

1.5 The package does not use `golang.org/x/oauth2`. Each token call is one call of the package `httpc` of ADR 0045. Reason: a token call is a write. It must go out one time (ADR 0045 section 2.7), it must have a body limit and a time limit, and the caller must see the error code `invalid_grant` as a fact and not as a text of another library.

### 2. The data model

2.1 Kit migration `00020_connect.sql` is the next free number after ADR 0044. The file is new: `internal/templates/packs/connect/files/api/db/kit/00020_connect.sql`, class `seed`. It carries the lint marker and the audit actor line of ADR 0043 section 3.7.

```sql
CREATE TABLE connect_connections (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    tenant_id bigint NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    provider text NOT NULL CONSTRAINT connect_connections_provider_check CHECK (provider ~ '^[a-z][a-z0-9_]{0,31}$'),
    account_id text NOT NULL CONSTRAINT connect_connections_account_id_check CHECK (octet_length(account_id) BETWEEN 1 AND 200),
    account_label text NOT NULL DEFAULT '' CONSTRAINT connect_connections_account_label_check CHECK (octet_length(account_label) <= 200),
    scopes text[] NOT NULL DEFAULT '{}',
    status text NOT NULL DEFAULT 'active' CONSTRAINT connect_connections_status_check
        CHECK (status IN ('active', 'needs_reconnect', 'revoked')),
    reason text NOT NULL DEFAULT '' CONSTRAINT connect_connections_reason_check CHECK (reason ~ '^([a-z][a-z0-9_]{0,63})?$'),
    generation bigint NOT NULL DEFAULT 1,
    access_token text,
    refresh_token text,
    expires_at timestamptz,
    retry_at timestamptz,
    connected_by bigint REFERENCES users(id) ON DELETE SET NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    refreshed_at timestamptz,
    CONSTRAINT connect_connections_account_key UNIQUE (tenant_id, provider, account_id),
    CONSTRAINT connect_connections_tenant_id_id_key UNIQUE (tenant_id, id),
    CONSTRAINT connect_connections_active_check CHECK (status <> 'active' OR access_token IS NOT NULL),
    CONSTRAINT connect_connections_tokens_check CHECK (status = 'active' OR (access_token IS NULL AND refresh_token IS NULL))
);
CREATE INDEX connect_connections_account_idx ON connect_connections (account_id, provider);

CREATE TABLE connect_states (
    state_digest bytea PRIMARY KEY CONSTRAINT connect_states_digest_check CHECK (octet_length(state_digest) = 32),
    tenant_id bigint NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    user_id bigint NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    provider text NOT NULL,
    verifier text NOT NULL DEFAULT '',
    expires_at timestamptz NOT NULL
);
CREATE INDEX connect_states_user_idx ON connect_states (user_id, tenant_id, provider);
```

The `Down` part drops both tables.

2.2 The ID of a connection is `id`. It is the neutral ID. A table of the app references it with the composite key of ADR 0043: `FOREIGN KEY (tenant_id, connection_id) REFERENCES connect_connections (tenant_id, id)`. Reason: the composite key makes the database refuse a row of tenant A that points at a connection of tenant B.

2.3 The identity of the external account is `account_id`: the stable ID that the provider gives, for example a subject ID or an account ID of a business. `account_label` is a text for a person, for example an email address. The label is for display only. No rule of the kit reads it.

2.4 One row exists for each tenant, provider, and external account. A second flow for the same account updates that row and keeps its ID. A flow for another account of the same provider makes a second row. Reason: the rows of the app point at the ID, so a reconnect must not change it, and the owner decided that one tenant can hold two accounts of one provider.

2.5 The states.

| Status | Meaning | Tokens | Next |
|---|---|---|---|
| `active` | The grant works, as far as the kit knows. | Sealed in the row | `needs_reconnect`, `revoked` |
| `needs_reconnect` | The provider refused the grant, or the grant can no longer be refreshed. `reason` holds the code. | Removed from the row | `active` by a new flow for the same account, `revoked` |
| `revoked` | An admin removed the connection, and the row could not be deleted yet (9.4). | Removed from the row | Deleted. `active` by a new flow for the same account. |

2.6 `needs_reconnect` has no time limit. The row stays until an admin connects the account again or removes the connection. The row holds no token in that state, so it holds no secret. Reason: the rows of the app point at the connection, and the settings page must show the admin what to repair. A delete by age would break those rows without a notice.

2.7 `revoked` has this retention: the row stays only while a row of the app still references it. Section 9.4 states when the kit deletes it. It holds no token.

2.8 `scopes` holds the scopes that the provider granted, sorted. `expires_at` is the end of the access token. It is empty for a token with no stated end. `retry_at` is the earliest time of the next refresh after a failed one (7.6).

2.9 The two token columns hold values of `crypt.Seal` (ADR 0048). The place of a value is:

```go
crypt.Context{Table: "connect_connections", Column: "access_token", TenantID: tenantID, Row: provider + ":" + accountID}
```

and the same with the column `refresh_token`. Reason: the provider name and the account ID are known before the insert, they never change for a row, and they are unique in a tenant (ADR 0048 section 4.4).

2.10 The tables get no audit trigger. The module writes its own audit events (section 10). Reason: a row trigger would write one event for each token refresh, and an explicit event holds exactly the fields that this ADR names. That also keeps each sealed value out of the audit trail (ADR 0048 section 10.1).

2.11 Both tables are kit tables. The schema assertion of ADR 0043 section 8.6 skips them with `SkipTablesOf`. No query of the package is in an sqlc file of an app.

2.12 `generation` counts the grants that the row held. A new row has 1. The callback adds 1 each time it stores a new grant in a row that exists (6.9). The removal reads the value when it marks the row, and it deletes the row only with that value (9.1). Reason: a removal must not delete a grant that a newer flow stored.

### 3. The provider interface

```go
package connect

// Provider is one outside service that gives grants with OAuth 2.0.
type Provider interface {
	// Name is the name of the provider in this app, for example "calendar". It is the path segment
	// of the routes and the value of the column provider. It matches ^[a-z][a-z0-9_]{0,31}$.
	Name() string
	// Scopes returns the scopes that the app needs. Each one must be in the grant.
	Scopes() []string
	// UsesPKCE reports whether the flow sends a code challenge.
	UsesPKCE() bool
	// AuthURL returns the address of the consent page of the provider.
	AuthURL(p AuthParams) (string, error)
	// Exchange trades the code of the callback for tokens. It sends one request.
	Exchange(ctx context.Context, p ExchangeParams) (Token, error)
	// Refresh gets a new access token. It sends one request.
	// It returns an error that wraps ErrInvalidGrant when the provider says that the grant ended.
	Refresh(ctx context.Context, refreshToken string) (Token, error)
	// Revoke ends the grant at the provider. It returns ErrNoRevoke for a provider with no revoke call.
	Revoke(ctx context.Context, t Token) error
	// Identity returns the external account of a new token.
	Identity(ctx context.Context, t Token) (Account, error)
	// RevokeScope names the set of grants that one revoke call can end (9.3). Two providers return the
	// same text when a revoke call for one of them can end a grant of the other. It is never stored.
	RevokeScope() string
}

// AuthParams holds the values of one authorize URL.
type AuthParams struct {
	State       string
	RedirectURL string
	// Challenge is the S256 code challenge. It is empty when UsesPKCE is false.
	Challenge string
}

// ExchangeParams holds the values of one code exchange.
type ExchangeParams struct {
	Code        string
	RedirectURL string
	// Verifier is the code verifier. It is empty when UsesPKCE is false.
	Verifier string
}

// Token is one answer of the token endpoint.
type Token struct {
	Access string
	// Refresh is empty when the answer holds no refresh token.
	Refresh string
	// Expiry is the end of the access token. The zero value means that the answer states none.
	Expiry time.Time
	// Scopes holds the granted scopes. Nil means that the answer does not state them.
	Scopes []string
	// Fields holds each other top-level field of the answer that is a text or a number, as text.
	// It never holds a token.
	Fields map[string]string
}

// Account names the external account of a grant.
type Account struct {
	// ID is stable for the account at the provider. Required.
	ID string
	// Label is a text for a person. It can be empty.
	Label string
}

// ErrInvalidGrant marks a grant that the provider ended. A new flow is the only repair.
var ErrInvalidGrant = errors.New("connect: the provider ended the grant")
// ErrNoRevoke marks a provider with no revoke call.
var ErrNoRevoke = errors.New("connect: the provider has no revoke call")
// ErrNotConfigured marks a provider with no client ID, and a service with no data key.
var ErrNotConfigured = errors.New("connect: the provider or the data key is not configured")
// ErrNotFound marks a connection that the tenant does not have.
var ErrNotFound = errors.New("connect: the tenant has no such connection")
// ErrNeedsReconnect marks a connection that an admin must connect again.
var ErrNeedsReconnect = errors.New("connect: the connection needs a new sign-in at the provider")
// ErrRefreshFailed marks a refresh that failed for a reason that can pass.
var ErrRefreshFailed = errors.New("connect: the token refresh failed")
```

3.1 The name of a provider is a name of the app, not of a vendor. An app with two grants at one vendor declares two providers, for example `calendar` and `reviews`, with the same endpoints and different scopes. Reason: the owner decided that two functions at one vendor use separate connections, so that the removal of one grant does not stop the other function. Two such providers can use one client of the app at the vendor. A revoke call for one of them can then end the grant of the other, so the share rule of 9.3 works on the revocation scope and not on the provider name.

3.2 `Token` has a method set that hides it: `fmt.Stringer`, `fmt.GoStringer`, and `slog.LogValuer` print `connect.Token(redacted)`. Reason: a token struct in a log line with `%v` is a common accident.

3.3 No error of a provider holds a token, a code, a client secret, or the body of a token answer. An error of the token endpoint holds the provider name, the status, and the value of the field `error` when that value matches `^[a-z_]{1,40}$`. It never holds `error_description`. Reason: the description is free text of the provider, and the body of a successful answer is the tokens.

### 4. The generic provider

4.1 One type covers a service that follows the standards.

```go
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
	// Name is the provider name (section 3). Required.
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

// NewGeneric checks the options and returns the provider.
// It returns ErrNotConfigured when no rule of section 12 gives a client ID.
func NewGeneric(cfg config.Base, o GenericOptions) (*Generic, error)
```

`*Generic` implements `Provider`.

4.2 The calls of `Generic`. Each one is one `httpc.Do` call with the header `Accept: application/json` and no idempotency header.

| Method | Request |
|---|---|
| `AuthURL` | No request. It returns `AuthorizeURL` with `response_type=code`, `client_id`, `redirect_uri`, `scope` (the scopes with a space between them), `state`, each entry of `AuthParams`, and with PKCE also `code_challenge` and `code_challenge_method=S256`. |
| `Exchange` | `POST TokenURL` with `grant_type=authorization_code`, `code`, `redirect_uri`, the client credentials by `ClientAuth`, and with PKCE also `code_verifier`. |
| `Refresh` | `POST TokenURL` with `grant_type=refresh_token`, `refresh_token`, and the client credentials. |
| `Revoke` | `POST RevokeURL` with a form body: `token` (the refresh token, or the access token when no refresh token exists), and the client credentials (RFC 7009). A 200 answer is a success. |
| `Identity` | With `IdentityURL`: `GET IdentityURL` with `Authorization: Bearer <access token>`. With no `IdentityURL`: no request. |

4.3 The answer of the token endpoint. `access_token` is required. `token_type`, when present, must be `bearer` in any letter case. The end of the token is `expires_in` (seconds from now, a number or a text with a number), or else `expires_at` (an RFC 3339 time). An `expires_in` below zero or above 315360000 (ten years) is an error. `refresh_token` and `scope` (a text with a space between two scopes) are optional. A 2xx answer with no `access_token` is an error. Reason: RFC 6749 defines `expires_in`, and one of the two services that were read sends `expires_at`. Reading both costs one branch.

4.4 PKCE is on by default, also with a client secret. The verifier is 32 random bytes in unpadded base64url (43 characters), and the challenge method is S256 (RFC 7636). `NoPKCE` turns it off for one provider. Reason for the default: the challenge binds the code to the browser flow that started it, and it costs nothing. Reason for the switch: one service that was read treats a flow with a challenge as the flow of a public client, with other rules for the refresh token (5.9). Whether the other service accepts a challenge from a web server client is not verified. The real-vendor smoke of the app proves it, and the switch is the fix when it fails.

4.5 `ClientAuth` has no default. Reason: RFC 6749 section 2.3.1 names HTTP Basic as the form that each server supports, and both services that were read show the credentials in the body. A default would be wrong for one side, and a wrong form fails with an error that is hard to read.

4.6 A provider that needs another revoke call, or another identity call, embeds `*Generic` in a type of the app and replaces that one method. A provider that differs more implements `Provider` itself. Reason: the revoke call is the part where services differ most, and one method is a small thing to write and to test against a fake.

4.7 The identity. `IdentityID` is required, and the value of that field must not be empty. Reason: the unique key of a connection needs a stable ID (2.4). A flow whose identity call fails makes no connection.

### 5. The service

```go
// Service holds the connections of each tenant.
type Service struct { /* no exported field */ }

// New checks the providers and returns the service. It fails for two providers with one name,
// for a name outside the pattern, and for two generic providers of one revocation scope that read
// the identity in different ways (9.3). keys can be nil: then each function that needs a key fails closed (5.2).
func New(pool *pgxpool.Pool, keys *crypt.Keyring, providers []Provider, opts ...Option) (*Service, error)

type Option func(*Service)

// WithPublicOrigin sets the origin of the browser app (PUBLIC_ORIGIN). The redirect URL needs it.
func WithPublicOrigin(origin string) Option
// WithRoles sets the roles of the app. The admin role guards each route.
func WithRoles(r auth.Roles) Option
// WithReturnPath sets the page that the callback returns to. The default is "/settings/connections".
func WithReturnPath(path string) Option
// WithEarlyRefresh sets how long before its end a token is refreshed. The default is 60 seconds.
func WithEarlyRefresh(d time.Duration) Option
// WithAudit makes the service write the audit events of section 10. The app needs the audit module.
func WithAudit() Option
func WithLogger(l *slog.Logger) Option
// WithClock sets the clock. Tests use it.
func WithClock(now func() time.Time) Option

// SessionPrefix starts the path of each route. Pass it to apikeys.WithSessionOnly.
const SessionPrefix = "/api/connect/"

// Connection is one connection with no token.
type Connection struct {
	ID           int64     `json:"id"`
	TenantID     int64     `json:"-"`
	Provider     string    `json:"provider"`
	AccountID    string    `json:"account_id"`
	AccountLabel string    `json:"account_label"`
	Scopes       []string  `json:"scopes"`
	Status       string    `json:"status"`
	Reason       string    `json:"reason"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

// List returns the connections of a tenant, in the order of their ID.
func (s *Service) List(ctx context.Context, tenantID int64) ([]Connection, error)
// Get returns one connection of a tenant. It returns ErrNotFound for an ID of another tenant.
func (s *Service) Get(ctx context.Context, tenantID, id int64) (Connection, error)
// Token returns an access token of the connection that is valid now (section 7).
func (s *Service) Token(ctx context.Context, tenantID, id int64) (string, error)
// Header returns "Authorization: Bearer <token>" for one httpc.Request (section 8).
func (s *Service) Header(ctx context.Context, tenantID, id int64) (http.Header, error)
// Renew returns a new access token after the outside service refused rejected with a 401 (7.7).
func (s *Service) Renew(ctx context.Context, tenantID, id int64, rejected string) (string, error)
// Remove removes one connection (section 9).
func (s *Service) Remove(ctx context.Context, tenantID, id int64) (RemoveResult, error)
// RemoveTenant removes each connection of a tenant (9.6). It returns the number of connections.
func (s *Service) RemoveTenant(ctx context.Context, tenantID int64) (int, error)
// Routes returns the routes of section 6.
func (s *Service) Routes(a *auth.Auth) func(*http.ServeMux)
// Rotator returns the rotator of the two token columns for the command crypt (ADR 0048 section 8).
func (s *Service) Rotator() crypt.Rotator
```

5.1 Each function takes the tenant ID as a parameter, and each query has the tenant predicate. A connection ID of another tenant is `ErrNotFound`. Reason: the rule of ADR 0043. The tenant never comes from the connection ID alone. The one query with no tenant predicate is the share check of 9.3, with the limits that 9.3 states.

5.2 With a nil keyring the service is not configured. Each route answers 503 with a `Try:` line that names `DATA_KEYS`, and `Token`, `Header`, and `Renew` return an error that wraps `ErrNotConfigured`. `List` and `Get` still work. No token is stored as plaintext. Reason: ADR 0048 section 6.2.

5.3 The package keeps no token in memory between two calls. `Token` reads the row and opens the value each time. Reason: one indexed read and one AES call are cheap, and a cache would keep plaintext tokens of each tenant in the process and would need a rule for a removal in another process.

5.4 `List`, `Get`, and each route never return a token, sealed or open.

5.5 The redirect URL is `<PUBLIC_ORIGIN>/api/connect/<provider>/callback`. It uses the origin of the browser app, not `WEBHOOK_ORIGIN`. Reason: the callback is a navigation of the browser of the admin, and it needs the session cookie of that origin. The owner registers this URL at the provider. The docs page states it, and it states that the dev URL has the port of the web dev server.

5.6 The rotator is `crypt.Columns` with the table `connect_connections`, the columns `access_token` and `refresh_token`, the tenant column `tenant_id`, and the row expression `provider || ':' || account_id`. The table `connect_states` has no rotator. Reason: a state lives for ten minutes. A state under a key that is gone fails, and the admin starts the flow again.

5.7 The package has no app command of its own. Reason: the settings page covers what an admin does, and an operator reads the rows with SQL. The command `crypt` of ADR 0048 is mounted by the pack (11.2).

5.8 Core holds no preset for a named service. The report of the first app calls this proposal X1, and this ADR answers it with no. `GenericOptions` is the preset type: the app declares each provider in its own scaffold file with the endpoints and the scopes, and the docs page shows a complete declaration with neutral addresses. Reasons:

- The endpoints, the scopes, and the consent rules of a service change, and a kit release would then be needed for a change of a vendor.
- ADR 0046 demands a fake with a provenance list for each named vendor in the kit. A preset with no fake breaks that rule, and two more vendor fakes are not the smallest design.
- The scopes belong to the function of the app, not to the vendor (3.1).
- The two services that were read differ in the parts that a preset would hide: the body form, the field of the end time, the revoke call, and the rule for PKCE (5.9). The app owner must know these facts to pass the review of the vendor in any case.

The owner can change this choice. A preset is then a function in a new package that returns `GenericOptions`, and no type of this ADR changes.

5.9 What the design takes from the two services that were read. Each fact is from a public page of the vendor, read on 2026-12-10. The column "Page" names the page of the fact. A fact that no page states has the words "not verified".

| Page | Address |
|---|---|
| P1 | `https://developers.google.com/identity/protocols/oauth2/web-server` |
| P2 | `https://developers.google.com/identity/protocols/oauth2` |
| P3 | `https://developer.squareup.com/reference/square/o-auth-api/obtain-token` |
| P4 | `https://developer.squareup.com/reference/square/o-auth-api/revoke-token` |

Service A is the service of P1 and P2. Service B is the service of P3 and P4.

| Fact | Page | Where the design covers it |
|---|---|---|
| Service A takes a form body and answers with `expires_in` and `scope`. The example of service B sends a JSON body, and its answer holds `expires_at` and an ID of the business account. | P1, P3 | `TokenBody` (4.1), the two end fields (4.3), `IdentityID` with no `IdentityURL` (4.1) |
| Service A gives a refresh token only for an offline request. When the account already has one, a new one comes only with a request for the consent page. | P1 | `AuthParams` (4.1), and the refusal of 6.6 for a grant with no refresh token |
| Service A lets the user grant a part of the scopes. The app must check the granted scopes. | P1 | The scope check of 6.6 |
| Service A answers a refresh token that ended with `invalid_grant`. | P1 | `IsInvalidGrant` (4.1) |
| Service B describes its flow with a code challenge with no client secret, and with a refresh token for one use that ends after 90 days. Its flow with a client secret gives a refresh token for many uses with no end. | P3 | `NoPKCE` (4.4) |
| The revoke call of service B takes the client secret in a header of its own form. By default it ends each access token of the account for the app, whichever token the call names. | P4 | The embedded type of 4.6, and the share rule of 9.3 |
| The revoke call of service A removes each scope that the user granted to the project of the app, and it ends the tokens of each client of that project. | P1 | The share rule of 9.3, with a revocation scope that is wider than one client |
| Service A gives an app in its test mode a refresh token that ends after seven days. It ends a refresh token that was not used for six months. It limits the refresh tokens of one account for one client, and it ends the oldest one with no notice. | P2 | Each case shows as `needs_reconnect` (7.4). The docs page states them as causes. |

Not verified, because no page above states it: whether service A accepts a code challenge from a web server client (P1 does not name the challenge), the error code of service B for a refresh token that ended, whether service B refuses a client secret in a flow with a challenge, and what the revoke call of service B does with the refresh token. The rules of 4.4, 6.6, and 9.3 are safe for each answer, and the real-vendor smoke of the app proves the first one.

### 6. The routes and the flow

6.1 The routes mount inside the session middleware with `app.WithRoutes(connectSvc.Routes(authn))`. Each answer has `Cache-Control: no-store`. Each error is a problem document with a detail that ends with a `Try:` line.

| Route | Guard | Answer |
|---|---|---|
| `GET /api/connect/connections` | the admin role | 200 with the body of 6.2 |
| `POST /api/connect/{provider}/start` | the admin role | 200 with `{"url": "<the authorize URL>"}`. 404 for an unknown provider. 503 with no data key. |
| `GET /api/connect/{provider}/callback` | 6.5 | 303 to the return path (6.7) |
| `DELETE /api/connect/connections/{id}` | the admin role | 200 with the body of 9.5. 404 for an ID that the tenant does not have. |

6.2 The list.

```json
{
  "providers": ["calendar"],
  "connections": [
    {"id": 4, "provider": "calendar", "account_id": "1093", "account_label": "a@example.com",
     "scopes": ["read"], "status": "active", "reason": "",
     "created_at": "2026-12-10T10:00:00Z", "updated_at": "2026-12-10T10:00:00Z"}
  ]
}
```

`providers` holds the name of each provider of the service, sorted. A provider that is not configured is not in the service (12.3), so it is not in the list.

6.3 Who can connect. The guard is `a.RequireRole(roles.Admin)`: the admin role of the membership in the active tenant (ADR 0043 section 4.8). The operator mark alone does not pass. A request with an API key gets 403: the pack passes `connect.SessionPrefix` to `apikeys.WithSessionOnly`. Reason: a connection gives the app access to an outside account of the tenant. That is a decision of an admin of that tenant in a browser, not of a key and not of the staff of the app.

6.4 The start. The handler does these steps.

1. It makes a state of 32 random bytes and, with PKCE, a verifier.
2. It deletes each state row that is past its end, and each state row of the same user, tenant, and provider.
3. It inserts one row: the SHA-256 digest of the state, the tenant, the user, the provider, the verifier as a value of `crypt.Seal`, and an end 10 minutes from now. The place of the verifier is the table `connect_states`, the column `verifier`, the tenant, and the hex text of the digest as the row.
4. It answers with the authorize URL. The state in the URL is unpadded base64url.

Reason for the digest: a person who reads the table gets no state that works. Reason for step 2: the table stays small with no job, and one user has at most one open flow for one provider in one tenant.

6.5 The callback is a navigation of a browser, so it never answers with JSON. It does these steps in this order. Each failure is a redirect with an error code (6.7).

| Step | Action | Code when it fails |
|---|---|---|
| 1 | The request has a session user with the admin role in the active tenant. | `session` |
| 2 | Delete the state row whose digest matches the parameter `state`, and return it. The delete commits before the next step. | `state` |
| 3 | The row is not past its end, and its user, tenant, and provider are the user and the active tenant of the session and the provider of the path. | `state` |
| 4 | The request has no parameter `error`, and it has a parameter `code`. | `denied` |
| 5 | `Exchange`, with the verifier of the row. | `exchange` |
| 6 | The scope check of 6.6. | `scope` |
| 7 | `Identity`. | `identity` |
| 8 | In one transaction: take the account lock of 9.2, and lock the row of the account when it exists. Do the refresh token check of 6.6. Then insert or update the connection by the key of 2.4, with the sealed tokens, the granted scopes, the status `active`, an empty reason, and the audit event. | `no_refresh`, `store` |

6.6 The checks of a new grant. The scope check: when the token answer states its scopes, each scope of `Provider.Scopes` must be in it. When the answer states none, the granted scopes are the scopes of the provider (RFC 6749 section 5.1).

The refresh token check runs in the transaction of step 8, after `Identity` gave the account. A token with an end and with no refresh token in the answer is refused with the code `no_refresh`, unless the row of that account is `active` and holds a refresh token. In that case the grant passes, and the row keeps its refresh token (6.9). Reason for the check: a grant with no refresh token stops at the end of its first token, and a failure in the flow is a better time for the admin than a failure one hour later. Reason for the place: the check needs the account, and only `Identity` gives it. A check before step 7 would refuse each reconnect at a service that sends a refresh token only one time.

A grant that fails step 6, step 7, or step 8 is not stored, and the kit drops its tokens. The kit does not revoke it at the provider. Reason: a revoke call at each of the two services that were read ends more than the one token (5.9), so it can end a grant that a connection of this tenant or of another tenant uses. A grant with no holder of its tokens gives no access to anyone. The page tells the admin, for these codes, to try again or to remove the access in the account settings of the provider.

6.7 The redirect of the callback goes to `<PUBLIC_ORIGIN><return path>` with one query parameter: `connected=<provider>` on success, or `connect_error=<code>` with one of the codes of 6.5. The page maps each code to a fixed text with a `Try:` line. The redirect never carries a text of the provider. Reason: `error_description` is free text from another site, and a query parameter ends in the browser history and in access logs.

6.8 The state is bound to the session and the tenant by step 1 and step 3: the callback needs a session of the user who started the flow, with the same active tenant. It is single use by step 2: the row is gone before the code is used, also when a later step fails. It ends after 10 minutes. Reason: an attacker who sends a victim a callback URL with the attacker's own code and state fails at step 3, because the session of the victim has another user. An attacker who sends a victim an authorize URL of the attacker's flow fails in the same way when the browser of the victim comes back.

6.9 A second flow for an account that has a row sets the row to `active` with the new tokens, from each status, and it adds 1 to `generation` (2.12). When the answer holds no refresh token, a refresh token that the row holds stays. The store waits for the account lock of 9.2, so a removal of the same account that runs at that time ends first. Reason: one of the services that were read sends a refresh token only with the first consent.

### 7. The token and the refresh

7.1 `Token` reads the row with the tenant predicate. It decides in this order.

| Case | Result |
|---|---|
| No row | `ErrNotFound` |
| The status is `needs_reconnect` or `revoked` | `ErrNeedsReconnect`. No call to the provider. |
| The token has no end, or the end is later than now plus the early time | The open access token |
| Each other case | The refresh of 7.2 |

7.2 The refresh runs in one transaction with a row lock.

1. `SELECT ... FOR UPDATE` of the row, with `lock_timeout` set to 10 seconds for the transaction.
2. Read the row again under the lock. When another caller already refreshed it, return the new token. When the status is no longer `active`, return `ErrNeedsReconnect`.
3. When `retry_at` is in the future, do not call the provider (7.6).
4. `Provider.Refresh`, one call, inside the transaction.
5. Store the sealed access token, the new end, `refreshed_at`, and the refresh token of the answer when it holds one. Commit.

Reason: the API process and the worker process can both find an old token at the same time. The row lock is the one mechanism that both processes share, so the second caller waits and then finds the new token at step 2. The provider gets one call. The call is inside the transaction because the lock must hold until the new token is stored.

7.3 A provider that rotates the refresh token gives a new one with each refresh. Step 5 stores it in the same statement as the access token. Reason: RFC 6749 section 6 says that the client must drop the old one. When the commit of step 5 fails after the provider answered, the new refresh token is lost, and the next refresh ends with `invalid_grant`. The connection then needs a new flow. This limit is stated on the docs page. It has no fix without a second store.

7.4 `invalid_grant`. When `Refresh` returns an error that wraps `ErrInvalidGrant`, the transaction sets the status to `needs_reconnect`, the reason to `invalid_grant`, both token columns to `NULL`, and writes the audit event. It commits, and `Token` returns `ErrNeedsReconnect`. The package never calls the provider again for that row until a new flow (7.1). Reason: the provider said that the grant is over. A second try gives the same answer, and a loop of tries can lock the client of the app at the provider.

7.5 A token with an end, no refresh token in the row, and an end that has passed, gets the status `needs_reconnect` with the reason `no_refresh_token`, by the same steps.

7.6 Each other failure of the refresh (the network, a 5xx status, `invalid_client`, a value under a key that is gone) changes no token and no status. The transaction stores `retry_at` as now plus 30 seconds and commits. When the old access token is still valid, `Token` returns it. Else it returns an error that wraps `ErrRefreshFailed`. Until `retry_at` passes, a caller gets the same result with no call to the provider. Reason: these failures can pass, so the grant must stay. With no wait, each request of the tenant during an outage of the provider would hold the lock for the full time limit of a call.

7.7 `Renew` is for the adapter that got a 401 from the outside service with a token that the kit held as valid. Under the lock of 7.2 it compares the stored access token with `rejected`. When they differ, another caller already refreshed, and it returns the stored token. When they are the same, it refreshes by 7.2 from step 3. The adapter calls `Renew` one time for one request and then sends the request again one time. A second 401 is an error of the adapter. Reason: a provider can end an access token before its stated end. The compare keeps two callers from two refreshes.

7.8 The refresh is lazy. No job refreshes a token ahead of time. Reason: a refresh costs one call when a token is needed, and a job would keep the grants of tenants that no longer use the function alive. A refresh token that ends when it is not used for a long time is a rule of some services. The docs page states it, and an app that needs a keep-alive adds a tenant job (ADR 0047) that calls `Token`.

### 8. The token source for the outbound client

8.1 An adapter of the app holds one `httpc.Client` for the outside service with no credential in `Options.Header`. For each call it gets the header from the service and puts it on the request:

```go
h, err := conns.Header(ctx, tenantID, connectionID)
if err != nil {
	return err
}
resp, err := client.Do(ctx, httpc.Request{Method: "GET", Path: "/v1/items", Header: h})
```

Reason: a client is shared by each tenant, and the token is of one tenant and one request. `httpc.Request.Header` is the place for a value of one request (ADR 0045 section 2).

8.2 This ADR adds no type to the package `httpc`. Reason: the client of ADR 0045 sends one request one time, and a token source inside the client would have to send a second request after a 401. That decision belongs to the adapter (ADR 0045 section 1.2). The docs page shows the pattern of 7.7 in ten lines.

8.3 The token goes in a header and never in a path or a query. Reason: ADR 0045 section 3.2.

### 9. The removal

9.1 `Remove` does these steps.

| Step | Action |
|---|---|
| 1 | In one transaction with a row lock: open the tokens into memory, read `generation`, set the status to `revoked`, set both token columns to `NULL`, write the audit event. Commit. |
| 2 | Start a second transaction. Take the account lock of 9.2, and lock the row. When the row is gone, or its status is not `revoked`, or its `generation` is not the value of step 1, stop here: a newer flow or another removal owns the row. |
| 3 | Decide by the share rule of 9.3 if the grant is revoked at the provider. When it is, call `Provider.Revoke` one time, inside the transaction, with a time limit of 15 seconds. |
| 4 | Delete the row. Commit. |

9.2 The order is fixed: the tokens leave the database before the call to the provider, and the row is deleted after it. Reason: when the process stops after step 1, the app holds no token and cannot use the grant. That is the safe half. The grant can then stay open at the provider, and the admin ends it in the account settings of the provider. A second `Remove` of the row does steps 2 to 4.

The account lock makes a removal and a reconnect serial. It is a transaction advisory lock. Its key comes from the revocation scope of the provider (9.3) and the account ID, with no tenant, through a stable hash. Step 8 of the callback takes it before it stores a grant (6.5), and steps 2 to 4 of the removal hold it. Both set `lock_timeout` to 20 seconds, which is longer than the time limit of the revoke call. Reason: with no lock, a callback can make the row `active` between step 1 and the delete, and the removal then revokes or deletes the new grant. With the lock, the store of a grant and the revoke and delete of a removal never run at the same time for one account in one scope, in each tenant. With the check of step 2, a removal ends only the generation that it marked.

One case stays. A callback that got its tokens before the revoke call, and that stores them after it, can hold a grant that the provider ended. The row is then `active`, its first refresh or its first use gets the answer of an ended grant, and the row goes to `needs_reconnect` (7.4 and 7.7). Reason: the account is known only after the exchange, so no lock of the account can cover the exchange. The result is visible to the admin, and no access stays open.

9.3 The share rule. The revocation scope of a provider is the text of `RevokeScope`. The providers of the service with the same text are in one scope. For `Generic` the default is `TokenURL` of the options, so each provider with one token endpoint is in one scope, and `GenericOptions.RevokeScope` sets another text. Reason: one revoke call can end more than one grant. At one of the services that were read it ends each access token of the account for the app. At the other one it ends the tokens of each client of the project of the app (5.9). The provider name is the wrong scope: two providers with one client, for example `calendar` and `reviews` (3.1), have two names and one grant at the vendor. The default is wide on purpose. A scope that is too wide makes the kit skip a revoke call and tell the admin (9.5). A scope that is too narrow ends a grant that another connection uses.

The grant is not revoked at the provider when another row is `active`, in any tenant, with the same `account_id` and with a provider of the same scope. A row whose provider is not in the service counts as a row of each scope. `Remove` of such a row makes no revoke call (9.5), and its lock key uses the provider name as the scope. The check reads each such row at step 3, under the account lock, directly before the revoke call. `New` fails when two `Generic` providers of one scope differ in `IdentityURL` or in `IdentityID`. Reason: the check compares `account_id`, so each provider of one scope must give the same ID for the same account. A provider of another type must follow the same rule, and the docs page states it.

The query of the check has no tenant predicate. ADR 0043 lets only an operator run a query across tenants, so this query is an exception, with these limits. It runs inside `Remove` and not in a handler. It returns one truth value. That value decides the revoke call, and it goes to one log line of the server. It is in no answer of a route, in no audit event, and in no error text. The answer of the delete route is the same for a grant that another tenant shares and for a revoke call that failed (9.5). Reason: a removal in tenant A must not break the connection of tenant B to the same outside account, and an admin of tenant A must not learn from the app that tenant B holds that account.

9.4 A failed `Revoke` does not stop the removal. Step 4 still runs. When a row of the app still references the connection, the delete fails with a foreign key error, and the row stays with the status `revoked` and no token. The app decides this with the rule of its own foreign key. The docs page shows the two usual forms: `ON DELETE CASCADE` for rows that have no use without the connection, and no action for rows that must stay. A new flow for the same account makes a `revoked` row `active` again (6.9). A later `Remove`, after the rows of the app are gone, deletes it.

9.5 The answer of the delete route and the result of `Remove`.

```go
// RemoveResult says what Remove did.
type RemoveResult struct {
	// Deleted is false when a row of the app still references the connection (9.4),
	// and when a newer flow owns the row (step 2 of 9.1).
	Deleted bool `json:"deleted"`
	// Revoke is "done" when the provider confirmed the revoke call, and "not_confirmed" in each other case.
	Revoke string `json:"revoke"`
}
```

`not_confirmed` covers each case with no confirmed revoke: the call failed, the provider has no revoke call, the row held no token, the share rule of 9.3 stopped the call, or step 2 of 9.1 stopped the removal. The result does not say which case it is. One log line of the server holds the case as a code (`failed`, `no_call`, `no_token`, `shared`, `superseded`) with the connection ID. It holds no account ID and no label. The page tells the admin, for `not_confirmed`, that the app holds no token of the connection, and that the account settings of the provider show the access and can remove it. Reason: the app cannot prove that the grant is closed, so it must say so. One value for each case keeps the result of the share check out of the answer (9.3).

9.6 Tenant removal. The foreign key of `tenant_id` deletes the rows of a tenant with the tenant. That delete revokes nothing at the provider. `RemoveTenant` is the hook for the later ADR of tenant removal: it runs `Remove` for each connection of the tenant, and that ADR calls it before it deletes the tenant. Reason: a grant that stays open after its tenant is gone is access that no one can see or remove in the app.

9.7 The removal of the user who made a connection changes nothing but `connected_by`. Reason: the connection belongs to the tenant.

### 10. The audit events

10.1 With `WithAudit`, the service writes one event with `audit.Record` in the transaction of each change.

| Action | When |
|---|---|
| `connect.connected` | The callback made a row. |
| `connect.reconnected` | The callback set a row to `active` again. |
| `connect.needs_reconnect` | 7.4 and 7.5 |
| `connect.removed` | Step 1 of 9.1 |

Each event has the table `connect_connections`, the connection ID as the record ID, the tenant, and the changes `provider`, `status`, and `reason`. It holds no token, no sealed value, no account ID, and no account label. Reason: an audit event outlives the row, and the label can be an email address of a person outside the app.

10.2 A refresh writes no event. Reason: it is no decision of a person, and it happens each hour for each connection.

10.3 Without `WithAudit` the service writes no event. The pack sets the option when the app has the audit module.

### 11. The pack, the wiring, and the pages

11.1 The pack new: `internal/templates/packs/connect/` holds: `pack.toml` (`requires = ["auth"]`), the kit migration (`seed`), the file `api/internal/connect/connect.go` (`scaffold`), the embed files of the page `/settings/connections`, and the fragment `fragments/agents-rows.md.tmpl`. It needs no generator. Reason: no file of the module comes from `spinup.toml`.

11.2 The scaffold file has the function `func Providers(cfg config.Base) ([]kitconnect.Provider, error)`. It returns an empty list, and a comment shows one `GenericOptions` declaration with neutral addresses and the handling of `ErrNotConfigured`. The template `internal/templates/packs/api/files/api/cmd/api/main.go.tmpl` gets a branch for the module. The branch:

- loads `crypt.Env` and calls `crypt.Load`. For `crypt.ErrNoKeys` it logs the warning of ADR 0048 section 6.2 and goes on with a nil keyring. Each other error stops the start.
- calls `appconnect.Providers(cfg)` and `kitconnect.New` with `WithPublicOrigin`, `WithRoles`, `WithLogger`, and, with the audit module, `WithAudit`.
- adds `app.WithRoutes(connectSvc.Routes(authn))` and `app.WithCommand("crypt", crypt.Command(keys, connectSvc.Rotator()))`.
- with the module `apikeys`, adds `connect.SessionPrefix` to the call of `apikeys.WithSessionOnly`.

The worker template gets no branch. An app whose job needs a token builds the service in its own worker code from the same `Providers` function. The docs page shows it.

11.3 The page `/settings/connections` follows the embed layout of ADR 0039 and the page `/settings/api-keys`. The load uses `requireRole` with the admin role. The page shows one card for each provider with a connect button, and a table of the connections: the provider, the account label, the status, and a remove button that asks before it sends. A row with the status `needs_reconnect` shows the reason as a fixed text and a connect button. The connect button posts to the start route and then sets `location.href` to the URL of the answer. After the return, the page reads `connected` or `connect_error` from the query, shows the fixed text, and removes the parameter from the URL. The page shows no scope list by default and never a token. It writes no raw HTML.

11.4 The layout template `internal/templates/packs/web/embed/layout.svelte.tmpl` gets one link to the page. Only a user with the admin role sees it.

11.5 The install path into an app that exists is the path of ADR 0044 section 11.4, with `connect` as the module name, kit migration 00020, and the check `connect-wired`. Only the API `main.go` gets wiring. The text of the next steps is in new: `internal/modules/connect.go`. It starts with the review rule of ADR 0044 section 11.5: check `api/cmd/api/main.go` after the merge, and add only what is missing. It then names `DATA_KEYS`, the scaffold file, `spinup db migrate`, `spinup doctor`, and the docs page.

11.6 The pack change needs no codemod. Each template change is inside a branch of the module. The digest note is `none`.

### 12. The environment variables and dev

12.1 `LoadEnv` reads the variables of one provider. `<NAME>` is the provider name in upper case.

```go
// ProviderEnv holds the variables of one provider.
type ProviderEnv struct {
	ClientID     string
	ClientSecret string
	APIBase      string
	DevFakes     string
}

// LoadEnv reads CONNECT_<NAME>_CLIENT_ID, CONNECT_<NAME>_CLIENT_SECRET, CONNECT_<NAME>_API_BASE, and SPINUP_DEV_FAKES.
func LoadEnv(name string) (ProviderEnv, error)

// DevClientID and DevClientSecret are the credentials that the generic provider and the fake use in dev.
const (
	DevClientID     = "dev-fake-client"
	DevClientSecret = "dev-fake-secret"
)
```

| Name | Secret | Default | Meaning |
|---|---|---|---|
| `CONNECT_<NAME>_CLIENT_ID` | no | none | The client ID of the app at the provider. |
| `CONNECT_<NAME>_CLIENT_SECRET` | yes | none | The client secret. |
| `CONNECT_<NAME>_API_BASE` | no | empty | A base URL of a fake. Empty means the real endpoints. A value in production fails the start. |
| `DATA_KEYS` | yes | ADR 0048 | The data keys. |
| `PUBLIC_ORIGIN` (exists) | no | as today | The origin of the redirect URL (5.5). |
| `SPINUP_DEV_FAKES` (ADR 0046) | no | none | The address of the dev server for fakes. Read only in dev. |

The secret goes through `spinup secrets` on a VM and through `.env` in dev. Until a later ADR gives the deploy a way to pass a plain variable, a production value of the client ID goes into a file of the secrets directory.

12.2 The endpoints and the credentials of a generic provider, in this order.

| Case | Endpoints | Credentials |
|---|---|---|
| `CONNECT_<NAME>_API_BASE` is set | `<base>/authorize`, `<base>/token`, and `<base>/revoke`, by `httpc.APIBase` (ADR 0045 section 4), and the identity of 12.5. In production this fails the start. | The two variables, or the dev values when both are empty |
| The client ID and the client secret are set | The URLs of the options | The two variables |
| Each variable is empty, `cfg.Env` is `dev`, and `SPINUP_DEV_FAKES` is set | The same paths under `<SPINUP_DEV_FAKES>/oauth`, and the identity of 12.5 | The dev values |
| Each other case | none: `ErrNotConfigured` | none |

A client ID with no client secret, and a secret with no ID, is an error with a `Try:` line. Outside dev the provider does not read `SPINUP_DEV_FAKES`. Reason: a fake must never serve a real tenant.

12.2.1 `LoadEnv` reads each `CONNECT_<NAME>_` value through `kit/config`, so `NAME_FILE` and `SECRETS_DIR/NAME` also work. Reason: the production deploy mounts secrets as files (ADR 0009), and an app found that a mounted client secret was not read (2026-12-11).

12.3 A provider that is not configured is left out. The scaffold function logs one warning with a `Try:` line for `ErrNotConfigured` and does not add the provider. The app starts. Reason: the rule of ADR 0046 section 3.3.

12.4 With a base URL, the browser of the developer opens `<base>/authorize` on the loopback address. The fake answers with its consent page (13.3). The redirect URL in dev is the address of the web dev server, which passes `/api/` on to the API.

12.5 The identity with a base URL. A base URL of the first row or of the third row of 12.2 means that the fake of section 13 answers. `Generic` then keeps the identity mode of the options, and it reads the field names of the fake.

| The options | The identity with a base URL |
|---|---|
| `IdentityURL` is set | `GET <base>/userinfo`. The ID is the field `sub`, and the label is the field `email`. |
| `IdentityURL` is empty | No request. The ID is the field `account_id` of the token answer, and the label is the field `account_label`. |

With a base URL, `Generic` does not read `IdentityID` and `IdentityLabel` of the options. `NewGeneric` still demands `IdentityID`. Reason: the fake is one generic server, and it cannot know the field names of each service. With one fixed pair of names, a valid declaration with another `IdentityID` would fail in dev. The mode (one call, or no call) changes the flow, so dev runs the mode of production. The field names are data of one service, and the real-vendor smoke of the app proves them. A test that passes `Transport` with the URLs of the options has no base URL, so it reads the fields of the options. The revocation scope does not change with a base URL: its default is `TokenURL` of the options (9.3).

### 13. The fake OAuth server

13.1 The fake is one generic authorization server. It is not the fake of a vendor.

```go
package oauthfake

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

func New(o Options) *Fake
// Handler serves the four endpoints and the consent page of 13.3.
func (f *Fake) Handler() http.Handler
// Transport returns a transport that serves each request from the fake with no socket.
func (f *Fake) Transport() http.RoundTripper
// Requests returns each request that the fake got: method, path, and body. The bodies hold secrets of the test.
func (f *Fake) Requests() []Request
// Calls returns the number of requests on path, for example "/token".
func (f *Fake) Calls(path string) int
// FailNext makes the next request on path answer with status and, when code is not empty, the error code.
func (f *Fake) FailNext(path string, status int, code string)
// AddAccount makes an account that a consent can pick. A new fake has the account "fake-account-1".
func (f *Fake) AddAccount(id, label string)
// Approve plays the consent page with no browser: it returns the redirect URL with the code and the state.
// With no scope it grants each requested scope.
func (f *Fake) Approve(authURL, accountID string, scopes ...string) (redirectURL string, err error)
// Deny returns the redirect URL with error=access_denied and the state.
func (f *Fake) Deny(authURL string) (redirectURL string, err error)
// EndGrant ends each grant of the account, as when the user removes the access at the provider.
func (f *Fake) EndGrant(accountID string)
// ExpireAccess ends each access token of the account now. The refresh tokens stay.
func (f *Fake) ExpireAccess(accountID string)
// Lookup returns the account and the scopes of an access token. A fake of an API of the app uses it.
func (f *Fake) Lookup(accessToken string) (accountID string, scopes []string, ok bool)
// Revoked returns the account ID of each grant that a revoke call ended.
func (f *Fake) Revoked() []string

// Provenance lists each behavior of the fake.
var Provenance []devfakes.Fact
```

13.2 The provenance type moves to a shared place, so that each later fake uses one type and one check. The package new: `kit/x/devfakes/` of ADR 0046 gets two names.

```go
package devfakes

// Fact is one behavior of a fake and its source. The fields and the status names are those of ADR 0046 section 6.4.
type Fact struct {
	ID, Behavior, URL, Reason, Date, Status string
}

// CheckFacts returns an error for each entry that breaks a rule of ADR 0046 section 6.4,
// and for each route of routes that no entry names.
func CheckFacts(facts []Fact, routes []string) error
```

`retellfake.Fact` and its test stay as ADR 0046 states them. Reason: ADR 0046 is not changed here, and a second and a third copy of the check would drift.

13.3 The consent page. `GET /authorize` in a browser answers with a small HTML page that lists the accounts of the fake, one button for each, and a deny button. A button sends the browser to the redirect URL. Reason: a developer with no vendor account must see the whole flow in dev, a second account included.

13.4 Each account, token, and code of the fake is synthetic. A label is an address under `example.com`.

13.5 The entries of `Provenance`. Each page is under `https://www.rfc-editor.org/rfc/`, read on 2026-12-10. That day is also the date of each entry with no page.

| ID | Behavior of the fake | Page | Status |
|---|---|---|---|
| O1 | `GET /authorize` needs `response_type=code` and `client_id`. It accepts `redirect_uri`, `scope`, and `state`. | `rfc6749.txt` section 4.1.1 | verified |
| O2 | An approved request redirects to the redirect URL with `code` and the exact `state`. A denied one redirects with `error=access_denied` and the state. | `rfc6749.txt` sections 4.1.2 and 4.1.2.1 | verified |
| O3 | `POST /token` with `grant_type=authorization_code` needs `code` and the same `redirect_uri`. A code works one time and ends after 10 minutes. A second use answers `invalid_grant` and ends the tokens of the code. | `rfc6749.txt` sections 4.1.2 and 4.1.3 | verified. The standard says that the server should end the tokens. The fake always does. |
| O4 | The token answer is 200 with JSON: `access_token`, `token_type` (`Bearer`), `expires_in`, `refresh_token`, and `scope`. It has `Cache-Control: no-store`. | `rfc6749.txt` section 5.1 | verified |
| O5 | The fake accepts the client credentials with HTTP Basic and in the body. | `rfc6749.txt` section 2.3.1 | verified |
| O6 | An error of the token endpoint is 400 with JSON and the field `error`. Wrong client credentials answer 401 with `invalid_client`. | `rfc6749.txt` section 5.2 | verified |
| O7 | `grant_type=refresh_token` needs `refresh_token`. A refresh token of an ended grant answers `invalid_grant`. With `RotateRefresh` the answer holds a new refresh token, and the old one ends. | `rfc6749.txt` sections 5.2 and 6 | verified |
| O8 | With `code_challenge` and `code_challenge_method=S256` in the authorize request, the token request needs a `code_verifier` whose SHA-256 digest in unpadded base64url is the challenge. A wrong one answers `invalid_grant`. | `rfc7636.txt` sections 4.2, 4.3, 4.5, and 4.6 | verified |
| O9 | A request with no `code_challenge` needs no verifier. | `rfc7636.txt` section 4.3 | partly: the standard lets a server demand a challenge, and the fake does not |
| O10 | `POST /revoke` takes a form body with `token` and the client credentials. It answers 200, also for an unknown token. A revoke of a refresh token or of an access token ends the whole grant. | `rfc7009.txt` sections 2.1 and 2.2 | partly: the standard leaves the effect on the other tokens to the server, and the fake ends each one |
| O11 | `GET /userinfo` with a Bearer token answers with a JSON object: `sub` (the account ID) and `email` (the label). A token that is not valid answers 401. | none | assumed. Reason: an identity call differs for each service. The fake has one fixed form, and `Generic` reads it by the first row of 12.5. |
| O12 | The token answer also holds `account_id`, the account ID, and `account_label`, the label. | none | assumed. Reason: a service with the identity in the token answer exists (5.9), and `Generic` reads these two fields by the second row of 12.5. |
| O13 | A scope that the consent did not grant is not in `scope` of the answer. With `OmitScope` the field is absent. | `rfc6749.txt` section 5.1 | verified: the field is required when the grant differs from the request |
| O14 | `GET /authorize` from a browser shows the consent page of 13.3. | none | control. Reason: a developer needs a consent step in dev. At a real service the page is the page of the vendor. |

13.6 Not in the fake, because each one is a rule of one service and not of the standards (5.9): a provider that limits the number of refresh tokens of one account, a grant that ends by its age in a test mode, a consent page that returns no refresh token the second time, and each rule of a real service for a client that sends a challenge and a secret. A test of the app makes these cases with `EndGrant`, `FailNext`, and `ExpireAccess`.

13.7 The dev program `api/cmd/fakes/main.go` of ADR 0046 section 5.2 gets one line from the docs page: `devfakes.Fake{Name: "oauth", Handler: oauthfake.New(oauthfake.Options{}).Handler()}`. The fake of an API of the app gets the same `*Fake` and calls `Lookup`, so that a token of the dev flow works at the API fake.

### 14. The doctor check

14.1 The check `connect-wired` is in new: `internal/doctor/connectwired/`. It runs only when the lock holds the pack `connect`. It registers itself in `init()`. The main loop adds the blank import to `cmd/spinup/wire_gen.go`.

14.2 It fails, with a `Try:` line that names the docs page, in each of these cases.

- No Go file under `api/cmd/api/` or `api/internal/` passes the method `Routes` of the kit service to `app.WithRoutes`.
- A Go file mounts a path under `/api/connect/` with `app.WithPublicRoute`. That mount has no session, and each route would answer with an error.
- No Go file under those directories calls `crypt.Load`.
- The lock holds the pack `apikeys`, and no Go file under those directories passes `SessionPrefix` of the kit package to `apikeys.WithSessionOnly`.
- The file `api/internal/connect/connect.go` or the file `api/db/kit/00020_connect.sql` is missing.

14.3 It warns when `Providers` returns an empty list in the source text, and when no Go file mounts the command `crypt`. Reason: a new app has no provider yet, and an app can run the rotation from its own command.

14.4 The check reads each Go file under the named directories (ADR 0044 section 13.4). It reads no variable and no secret.

### 15. Tests and docs

15.1 The tests of `Generic` use `Fake.Transport` and bind no socket. They cover each row of 4.2 in both body forms and both credential forms, the answer rules of 4.3, PKCE on and off, the error rule of 3.3 with a marker in `error_description` and in the token, the table of 12.2, and both rows of 12.5 with an `IdentityID` that the fake does not send.

15.2 The tests of the service need PostgreSQL. The tests that guard a rule of this ADR are these: the tokens in the row are values of `crypt.Seal` and no column holds the plaintext. Two calls of `Token` at once, from two pools, give one call at `/token`. `invalid_grant` gives `needs_reconnect` with no token in the row, and a second `Token` makes no call. A second account connects and the first row stays. The flow of tenant A cannot finish in a session of tenant B. A state works one time. A row that is moved to another tenant with SQL does not open. A marker in a token is in no log line, no error text, no route answer, and no audit event. A marker in the state is in the authorize URL of the start answer and in no other place.

Five tests guard the rules of the removal and of a reconnect. A reconnect whose token answer holds no refresh token passes for an account with an `active` row and a refresh token, and the row keeps that token (6.6). A callback that commits between step 1 and step 2 of a removal keeps its row and its tokens, and the removal makes no revoke call and deletes nothing (9.1). A removal deletes no row whose `generation` differs from the value that it marked (9.1). With two provider names of one revocation scope, the removal of one connection makes no revoke call while a connection of the other name is `active` for the same account, in the same tenant and in a second tenant (9.3). The answer of the delete route for a shared grant is byte for byte the answer for a failed revoke call, and no audit event names the share check (9.5).

15.3 The page new: `docs/build/connected-accounts.md` covers: the difference to sign-in, one provider declaration with neutral addresses, the redirect URL to register, the variables, the settings page, the adapter pattern of section 8 with `Renew`, the foreign key of an app table (2.2 and 9.4), the states, the removal with its limits and its two results, the revocation scope with the rule that each provider of one scope gives the same account ID (9.3), the dev flow with the fake, a test with `oauthfake`, the limits of 7.3 and 7.8, and the install path as numbered steps.

### Part 2: Addition to ADR 0046, the tool call of a voice agent

The sections of this part have the numbers T1 to T5. They add to ADR 0046 and change no rule of it. Where ADR 0046 section 1.2 and its list "Not done" say that the interface covers no function of the agent, this part replaces that statement.

### T1. The neutral types

```go
package voice

// ToolSpec describes one function that the agent can call during a call.
type ToolSpec struct {
	// Name matches ^[a-z][a-z0-9_]{0,63}$. It is unique in one agent.
	Name string
	// Description tells the agent when to call the tool. Required.
	Description string
	// Parameters is a JSON Schema object for the arguments. Empty means a tool with no argument.
	Parameters json.RawMessage
	// URL is the address that the vendor calls. Required. Build it with ToolURL.
	URL string
	// Timeout is how long the vendor waits for the answer. Zero means 10 seconds. The range is 1 to 120 seconds.
	Timeout time.Duration
}

// ToolCall is one verified call of a tool.
type ToolCall struct {
	// Name is ToolSpec.Name.
	Name string
	// Args is the JSON object of the arguments. The speech model wrote it. Treat each value as input of a caller.
	Args json.RawMessage
	// Call holds what the vendor says about the call. ID and AgentID are always present.
	Call Call
}

// ToolCaller is the tool part of a vendor. An adapter implements it beside Provider.
type ToolCaller interface {
	// VerifyTool checks the signature of one tool request. It returns webhooks.ErrSignature when the check fails.
	// It makes no database call and no network call.
	VerifyTool(req webhooks.Request) error
	// ParseTool reads a verified body.
	ParseTool(body []byte) (ToolCall, error)
	// EncodeToolResult returns the body of the answer for result. It fails for a result that the vendor cannot take.
	EncodeToolResult(result map[string]any) ([]byte, error)
}

// Tool works one tool call of a tenant. The result goes to the agent.
type Tool func(ctx context.Context, tenantID int64, call ToolCall) (map[string]any, error)

// ToolPattern is the pattern of the public tool route.
const ToolPattern = "POST /api/voice/tools/{name}"

// ToolMaxBody is the body limit of the tool route: 1 MiB.
const ToolMaxBody = 1 << 20

// ToolURL returns <origin>/api/voice/tools/<name>. origin is the external origin of ADR 0044 section 8.
func ToolURL(origin, name string) (string, error)

// ToolHandler returns the handler of the tool route. It fails for a tool name outside the pattern.
func ToolHandler(p ToolCaller, pool *pgxpool.Pool, resolve ResolveAgent, tools map[string]Tool, opts ...ToolOption) (http.Handler, error)

type ToolOption func(*toolHandler)

// WithToolTimeout sets the time limit of one tool. The default is 10 seconds.
func WithToolTimeout(d time.Duration) ToolOption
func WithToolLogger(l *slog.Logger) ToolOption
// WithToolClock sets the clock of the signature check.
func WithToolClock(now func() time.Time) ToolOption
```

`AgentSpec` of ADR 0046 section 2 gets one field: `Tools []ToolSpec`. An empty list means an agent with no tool. `PutAgent` sends the list with each call, so a tool that leaves the spec leaves the agent.

T1.1 `ToolCaller` is a second interface, and `Provider` does not change. Reason: an adapter of a vendor with no tools still implements `Provider`, and a test double of `Provider` that exists does not break.

T1.2 The result is a map that becomes one JSON object. Reason: the vendor page says that only a JSON object fills the variables of the agent. A tool that fails in a way that the caller should hear returns a result with a field for it, for example a text that the agent speaks. That text is a choice of the app.

### T2. The route

T2.1 The app mounts the route with `app.WithPublicRoute(voice.ToolPattern, handler, app.PublicMaxBody(voice.ToolMaxBody))`. Reason: the vendor calls it with a signature and no session (ADR 0044 section 2). The handler uses no session guard.

T2.2 The handler does these steps in this order.

| Step | Action | Answer when it fails |
|---|---|---|
| 1 | Read the body with `webhooks.ReadBody`. | 413 over the limit, 400 for a read error |
| 2 | `VerifyTool`, before any database call. | 400. The log line holds the request ID. It holds no header value and no body. |
| 3 | `ParseTool`. The name of the body must be the `{name}` of the path, and a tool with that name must exist. | 400 for a body that does not parse or a name that differs, 404 for an unknown tool |
| 4 | In a read transaction: `resolve(ctx, tx, call.Call.AgentID)`. | 404 for `webhooks.ErrUnresolved`, 500 for each other error |
| 5 | Run the tool with the tenant of step 4, under the time limit. | 500 for an error, a panic, or a passed time limit |
| 6 | `EncodeToolResult`. It runs in the worker of step 5, under the same time limit and recover. | 500 |
| 7 | Answer 200 with `Content-Type: application/json` and the body of step 6. | |

T2.3 The tenant comes from the agent ID of the signed body, through the resolver of the app. It never comes from `Args`, and no tool reads a tenant from `Args`. Reason: the speech model writes the arguments from what a caller says. A caller must not be able to name another tenant. The agent ID is set by the vendor, and the app stored it for one tenant (ADR 0046 section 2.6).

T2.4 The route is synchronous, and the request is not stored in `webhook_events`. Reason: a person waits on the phone for the answer, and the answer is the result of the tool. The event store answers before the work runs, so it cannot carry a result.

T2.5 The kit gives a tool call no deduplication. Reason: the vendor page states no ID of one tool call. A tool that writes must be safe for a second copy by a key of its own, for example the call ID with the values that name the thing, under a unique constraint. A tool that writes a consent to texts passes one reference for one act of the person, for example the ID of the call. The ledger then adds no row for a second copy, and a copy that runs after a `stop` of the person does not open the number again (ADR 0050 section 6.2). The docs page states this rule with an example.

T2.6 A problem answer and a log line of the handler never hold the text of an error of a tool, a panic value, or a part of the body. The log line holds a code (`tool_error`, `panic`, `timeout`, `resolver_error`, `result_error`), the tool name, the request ID, and the Go type of the cause. Reason: the rule of ADR 0044 section 5.5. The arguments of a tool can hold what a caller said.

T2.7 A query of the resolver carries the annotation `-- spinup:tenant-scope resolver: <reason>` (ADR 0044 section 4.4). Each query of a tool has the tenant predicate with the tenant of step 4.

### T3. The Retell adapter

T3.1 `*retell.Provider` implements `voice.ToolCaller`.

T3.2 `PutAgent` sends the tools as `general_tools` with each `create-retell-llm` call and each `update-retell-llm` call. With no tool it sends an empty list. Each entry holds:

| Field of the vendor | Value |
|---|---|
| `type` | `custom` |
| `name`, `description`, `url` | The fields of the spec |
| `parameters` | The schema of the spec. With no schema: an object schema with no property. |
| `method` | `POST` |
| `timeout_ms` | The time limit of the spec in milliseconds |
| `max_retry` | `0` |
| `args_at_root` | `false` |

T3.3 The adapter always sends `max_retry` and `args_at_root`. Reason: the rule of ADR 0046 section 3.5. With `args_at_root` the vendor puts the arguments at the top level of the body, and the body then has no field `call` and no agent ID. A retry of the vendor repeats the request, and the kit has no deduplication for it (T2.5).

T3.4 `VerifyTool` reads the header `X-Retell-Signature` and checks it with the function that checks an event (ADR 0046 section 3.10): the form `v=<milliseconds>,d=<hex>`, HMAC-SHA256 with the API key over the raw body followed by the timestamp text, a constant-time compare, and a window of 5 minutes around `Request.Now`.

What the vendor page states for a tool call, read on 2026-12-10: the header name, "an HMAC-SHA256 signature of the request body", the API key as the secret, the raw body as the input, and the same `verify` function of the vendor library as for an event. Not verified: that the header value of a tool call has the same form as that of an event, and that it has a timestamp and a window. The design takes the same form because the page names the same library function. The check is one unexported function. When the real-vendor smoke of the app shows another form, that function changes and no type of this ADR changes. Until the smoke passes, the docs page marks tools as not proven against the real vendor.

T3.5 `ParseTool` uses `webhooks.DecodeJSON`. It reads `name`, `args`, and the object `call` with the field map of ADR 0046 section 3.12. A body with no `name`, no `call.call_id`, or no `call.agent_id` is an error. A body with no `args` gives the empty object.

T3.6 `EncodeToolResult` marshals the map to a JSON object. It fails for a body over 15000 bytes. Reason: the vendor page states a limit of 15000 characters for a result, and a limit in bytes is the stricter one.

T3.7 Any 2xx status is a success for the vendor, and each other status is a failed call. What the agent says after a failed call is not verified. An app that wants a fixed sentence returns it in a result (T1.2).

### T4. The fake

T4.1 `retellfake` gets these names.

```go
// ToolCallInput describes one synthetic tool call.
type ToolCallInput struct {
	AgentID string
	Name    string
	Args    map[string]any
	// CallID is the call ID. Empty means a new ID.
	CallID string
}

// ToolCall signs one tool request and posts it to the URL of the tool of the agent. It returns the status and the body of the answer.
func (f *Fake) ToolCall(ctx context.Context, in ToolCallInput) (status int, body []byte, err error)
// ToolPayload returns the body of one tool request. A test posts it straight to a handler.
func ToolPayload(in ToolCallInput) []byte
```

`Fake.Agent` also returns the tools of the agent. A create or an update call of the model object with a tool that has no `type`, no `name`, or no `url` answers 400. The control route `POST /_fake/tool-calls` takes the fields of `ToolCallInput`, calls `ToolCall`, and answers with the status and the body.

T4.2 The new entries of `retellfake.Provenance`. Each page is under `https://docs.retellai.com/`, read on 2026-12-10.

| ID | Behavior of the fake | Page | Status |
|---|---|---|---|
| F22 | `create-retell-llm` and `update-retell-llm` accept `general_tools`. A custom tool needs `type`, `name`, and `url`. It accepts `description`, `parameters`, `method`, `timeout_ms`, `max_retry`, and `args_at_root`. | `api-references/create-retell-llm` | verified |
| F23 | A create or an update call with a custom tool that has a required field missing answers 400. | `api-references/create-retell-llm` | partly: the page states the required fields, and the status is a guess |
| F24 | A tool request is a `POST` with a JSON body that has `name`, `call`, and `args`. | `build/conversation-flow/custom-function` | verified |
| F25 | The tool request has the header `X-Retell-Signature`, an HMAC-SHA256 of the body with the API key. | `build/conversation-flow/custom-function` | partly: the page states the header, the hash, and the key. The form `v=<milliseconds>,d=<hex>` of the value is taken from the event signature (F15) and is a guess for a tool call. |
| F26 | The fake treats a 2xx answer as a success and returns the body. It sends the request one time. | `build/conversation-flow/custom-function` | verified for the 2xx rule and for the retry default of 0 |
| F27 | The `call` object of a tool request has `call_id`, `agent_id`, `direction`, `from_number`, and `to_number`. | `build/conversation-flow/custom-function` | partly: the page says that the body holds the call object, and the field list is that of F13 |
| F28 | `POST /_fake/tool-calls` runs one synthetic tool call. | none | control. Reason: a developer with no vendor account needs a tool call in dev. At the vendor a caller makes it by speaking. |

T4.3 The entry "the signature of a function call during a call" of ADR 0046 section 6.6 is replaced by F25. Still not verified, and so not in the fake: the transcript inside the `call` object of a tool request, the behavior of the agent after a failed tool call, and a time limit of the vendor that differs from `timeout_ms`.

### T5. Tests and docs

T5.1 The tests of the adapter part use `Fake.Transport` and bind no socket. The flow test needs PostgreSQL for the resolver: `PutAgent` with two tools, `Fake.Agent` shows both with `max_retry` 0 and `args_at_root` false, and a `PutAgent` with one tool removes the other. A signed `ToolPayload` posted to the handler runs the tool with the tenant of the agent. A body with a tenant ID in `args` does not change the tenant. A wrong signature, an old timestamp, an unknown agent, an unknown tool, and a name that differs from the path get the answers of T2.2, and the tool does not run. A tool that returns an error with a marker, and a tool that panics with it, give 500 with no marker in the answer and in the log. A result over the limit gives 500. One test mounts the handler in an `app.New` with `app.WithPublicRoute` and with the session and API key middleware, and a signed request with a `Bearer` header gets 200.

T5.2 The page new: `docs/build/voice.md` of ADR 0046 gets a section on tools: a spec, the mount, a tool with a tenant query, the rule of T2.3, the rule of T2.5 with an example, the answer rules, the control route, and the open point of T3.4.

## Not done, with the reason

- No preset for a named service in core (5.8).
- No public client and no flow with no client secret. Reason: the app is a server, and a server keeps a secret.
- No job that refreshes ahead of time (7.8).
- No hook that tells the app about a change of a connection. Reason: an adapter learns of `needs_reconnect` from `Token`, and the page shows it to the admin. A notice by mail is a choice of the app.
- No operator page and no app command for connections (5.7). Reason: the admin views are a later step.
- No connection of a user. A connection belongs to a tenant. Reason: no user needs one, and a personal tenant covers the case of one person.
- No incremental grant: a flow that adds a scope to a connection. Reason: a change of the scopes of a provider is a new flow for the same account, and the row is updated (6.9).
- No type in the package `httpc` (8.2).
- No tenant removal beyond the hook of 9.6. A later ADR owns it.
- No equal answer time of the delete route for each case of `not_confirmed`. The answer body is the same (9.5), and a shared grant answers with no call to the provider, so it can answer faster than a failed call. Reason: a fixed delay would slow each removal for a fact of low value, which a person can learn only about an outside account that the person controls.
- No move of the OIDC sign-in onto this package, and no shared code with it. Reason: sign-in works, and the two have different promises.
- For tools: no deduplication (T2.5), no tool result as a stream, and no tool that the kit ships. Reason: the first tools are functions of the app.

## Consequences

- An app declares a provider in one file and gets the flow, the store, the refresh, the removal, and a settings page.
- A token is ciphertext in one table. No log line, no error, no route, and no audit event holds one.
- Two processes that need a new token at the same time call the provider one time.
- A grant that the provider ended shows as `needs_reconnect`, and the app stops calling.
- The removal says what it could not prove. A grant can stay open at the provider after a crash or a failed revoke, and the admin is told. The answer never says that another tenant holds the same outside account.
- A removal and a reconnect of one account run one after the other. A removal ends only the grant that it marked.
- The owner of an app must read the OAuth pages of the service to write the declaration. Core does not hide those facts.
- A voice agent can call the app during a call. The tenant of a tool comes from the signed agent ID. The signature form of a tool call is partly a guess until a real-vendor smoke proves it.

## Notes on acceptance

- The tool signature scheme still needs a live check (section T3.4).
- Section 12.2.1 adds credential loading from secret files.
- ADR 0055 section 7 blocks sensitive actions during operator entry.
- ADR 0056 section 2.5 adds a tenant-state check before storage of a grant.

## Appendix A: Verification of the claims

| Claim | Evidence |
|---|---|
| The OIDC code keeps no token, and its fake is test code | `kit/auth/oidc.go`, `kit/auth/oidc_test.go` |
| The session cookie is `SameSite=Lax` | `kit/auth/auth.go` (the cookie of `New`) |
| A path prefix can be closed for API keys | `kit/x/apikeys/store.go` (`WithSessionOnly`), `kit/x/billing/billing.go` (`SessionPrefix`) |
| An explicit audit event | `kit/audit/store.go` (`Record`) |
| The admin role guard | `kit/auth/required.go` (`RequireRole`), `docs/adr/0043-tenancy.md` section 4.8 |
| The config loader reads a prefix | `kit/config/config.go` (`LoadFromPrefix`) |
| The pack form with an embed settings page | `internal/templates/packs/apikeys/pack.toml`, `internal/templates/packs/apikeys/pack.d/embed.toml` |
| The web guard `requireRole` | `internal/templates/packs/web/embed/lib/auth.ts` |
| The kit migrations of the packs for a kit test | `kit/internal/packsql` |
| The standards | `https://www.rfc-editor.org/rfc/rfc6749.txt`, `rfc7636.txt`, `rfc7009.txt`, read on 2026-12-10 |
| The facts of the two services | section 5.9: each fact names its page, and each open fact has the words "not verified" |
| Only an operator runs a query across tenants | `docs/adr/0043-tenancy.md`, the list of the fixed decisions |
| The tool call of the vendor | section T4.2 |

## Appendix B: Units

- M3c-1: the package of ADR 0048.
- M3c-2: the packages `connect` and `oauthfake`, kit migration 00020, and the two names of `devfakes`. After M3c-1.
- M3c-3: the pack `connect`, the wiring, the page, the doctor check, and the docs. After M3c-2.
- M3c-4: Part 2, in the voice packages of ADR 0046. It needs no other unit of this step.
