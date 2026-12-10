package connect

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"
)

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
	// RevokeScope names the set of grants that one revoke call can end (ADR 0049 section 9.3). Two providers
	// return the same text when a revoke call for one of them can end a grant of the other. It is never stored.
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

// Token is one answer of the token endpoint. Each print form of a Token shows
// connect.Token(redacted) and no field.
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

const redacted = "connect.Token(redacted)"

// String returns connect.Token(redacted).
func (Token) String() string { return redacted }

// GoString returns connect.Token(redacted).
func (Token) GoString() string { return redacted }

// LogValue returns connect.Token(redacted).
func (Token) LogValue() slog.Value { return slog.StringValue(redacted) }

// Format prints connect.Token(redacted) for each verb, so no verb prints a field.
func (Token) Format(f fmt.State, _ rune) { _, _ = f.Write([]byte(redacted)) }

// MarshalJSON writes connect.Token(redacted) as a JSON text, so a JSON log holds no token.
func (Token) MarshalJSON() ([]byte, error) { return []byte(`"` + redacted + `"`), nil }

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
