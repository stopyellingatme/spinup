package connect

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/stopyellingatme/spinup/kit/auth"
	"github.com/stopyellingatme/spinup/kit/crypt"
)

// SessionPrefix starts the path of each route. Pass it to apikeys.WithSessionOnly.
const SessionPrefix = "/api/connect/"

// table is the table of the connections.
const table = "connect_connections"

// Service holds the connections of each tenant. It is safe for use by many goroutines.
type Service struct {
	pool       *pgxpool.Pool
	keys       *crypt.Keyring
	providers  map[string]Provider
	names      []string
	origin     string
	roles      auth.Roles
	returnPath string
	early      time.Duration
	audit      bool
	logger     *slog.Logger
	now        func() time.Time
	random     io.Reader
	// The hooks are set only by tests (export_test.go). afterMark runs between step 1 and
	// step 2 of Remove. whileLocked runs in Remove after step 2 took the account lock.
	afterMark   func()
	whileLocked func()
}

// Option configures the service.
type Option func(*Service)

// WithPublicOrigin sets the origin of the browser app (PUBLIC_ORIGIN). The redirect URL needs it.
func WithPublicOrigin(origin string) Option {
	return func(s *Service) { s.origin = trimSlash(origin) }
}

// WithRoles sets the roles of the app. The admin role guards each route.
func WithRoles(r auth.Roles) Option { return func(s *Service) { s.roles = r } }

// WithReturnPath sets the page that the callback returns to. The default is "/settings/connections".
func WithReturnPath(path string) Option { return func(s *Service) { s.returnPath = path } }

// WithEarlyRefresh sets how long before its end a token is refreshed. The default is 60 seconds.
func WithEarlyRefresh(d time.Duration) Option { return func(s *Service) { s.early = d } }

// WithAudit makes the service write the audit events of ADR 0049 section 10. The app needs the audit module.
func WithAudit() Option { return func(s *Service) { s.audit = true } }

// WithLogger sets the logger. The default is slog.Default.
func WithLogger(l *slog.Logger) Option {
	return func(s *Service) {
		if l != nil {
			s.logger = l
		}
	}
}

// WithClock sets the clock. Tests use it.
func WithClock(now func() time.Time) Option {
	return func(s *Service) {
		if now != nil {
			s.now = now
		}
	}
}

func trimSlash(s string) string {
	for len(s) > 0 && s[len(s)-1] == '/' {
		s = s[:len(s)-1]
	}
	return s
}

// identityRuler is a provider that states how it reads the identity, as *Generic does.
type identityRuler interface {
	identityRule() (identityURL, identityID string)
}

// New checks the providers and returns the service. It fails for two providers with one name,
// for a name outside the pattern, and for two generic providers of one revocation scope that read
// the identity in different ways (9.3). keys can be nil: then each function that needs a key fails closed (5.2).
func New(pool *pgxpool.Pool, keys *crypt.Keyring, providers []Provider, opts ...Option) (*Service, error) {
	if pool == nil {
		return nil, errors.New("connect: New needs a database pool, but it got nil\nTry: pass the pool from db.Open")
	}
	s := &Service{
		pool: pool, keys: keys, providers: map[string]Provider{}, returnPath: "/settings/connections",
		early: 60 * time.Second, logger: slog.Default(), now: time.Now, random: rand.Reader,
	}
	for _, opt := range opts {
		opt(s)
	}
	if s.early < 0 {
		return nil, errors.New("connect: the early refresh time is negative\nTry: pass a positive duration to WithEarlyRefresh")
	}
	if len(s.returnPath) == 0 || s.returnPath[0] != '/' || (len(s.returnPath) > 1 && (s.returnPath[1] == '/' || s.returnPath[1] == '\\')) {
		return nil, fmt.Errorf("connect: the return path %q is not a path of the app\nTry: pass a path that starts with one /, for example /settings/connections", s.returnPath)
	}
	type rule struct{ provider, url, id string }
	rules := map[string]rule{}
	for i, p := range providers {
		if p == nil {
			return nil, fmt.Errorf("connect: provider %d is nil\nTry: leave a provider that is not configured out of the list", i+1)
		}
		name := p.Name()
		if !namePattern.MatchString(name) {
			return nil, fmt.Errorf("connect: the provider name %q is not valid, because a name is one path segment\nTry: use a name that matches %s, for example calendar", name, namePattern)
		}
		if _, dup := s.providers[name]; dup {
			return nil, fmt.Errorf("connect: the provider %s is listed twice, so its routes are not unique\nTry: list each provider once, or give the second one another name", name)
		}
		s.providers[name] = p
		s.names = append(s.names, name)
		if r, ok := p.(identityRuler); ok {
			idURL, idField := r.identityRule()
			scope := p.RevokeScope()
			if prev, ok := rules[scope]; ok && (prev.url != idURL || prev.id != idField) {
				return nil, fmt.Errorf("connect: the providers %s and %s have one revocation scope and read the identity in different ways, "+
					"so the share check cannot compare their account IDs\nTry: give both the same IdentityURL and IdentityID, or give one of them another RevokeScope", prev.provider, name)
			}
			rules[scope] = rule{name, idURL, idField}
		}
	}
	slices.Sort(s.names)
	return s, nil
}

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

// RemoveResult says what Remove did.
type RemoveResult struct {
	// Deleted is false when a row of the app still references the connection (9.4),
	// and when a newer flow owns the row (step 2 of 9.1).
	Deleted bool `json:"deleted"`
	// Revoke is "done" when the provider confirmed the revoke call, and "not_confirmed" in each other case.
	Revoke string `json:"revoke"`
}

// The values of RemoveResult.Revoke.
const (
	revokeDone         = "done"
	revokeNotConfirmed = "not_confirmed"
)

const connectionColumns = `id, tenant_id, provider, account_id, account_label, scopes, status, reason, created_at, updated_at`

func scanConnection(row pgx.CollectableRow) (Connection, error) {
	var c Connection
	err := row.Scan(&c.ID, &c.TenantID, &c.Provider, &c.AccountID, &c.AccountLabel, &c.Scopes, &c.Status, &c.Reason, &c.CreatedAt, &c.UpdatedAt)
	if c.Scopes == nil {
		c.Scopes = []string{}
	}
	return c, err
}

func dbError(action string, err error) error {
	return fmt.Errorf("connect: cannot %s: %w\nTry: check DATABASE_URL and that kit migration 00020 ran, then retry", action, err)
}

// List returns the connections of a tenant, in the order of their ID.
func (s *Service) List(ctx context.Context, tenantID int64) ([]Connection, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+connectionColumns+` FROM connect_connections WHERE tenant_id = $1 ORDER BY id`, tenantID)
	if err != nil {
		return nil, dbError("list the connections", err)
	}
	out, err := pgx.CollectRows(rows, scanConnection)
	if err != nil {
		return nil, dbError("list the connections", err)
	}
	if out == nil {
		out = []Connection{}
	}
	return out, nil
}

// Get returns one connection of a tenant. It returns ErrNotFound for an ID of another tenant.
func (s *Service) Get(ctx context.Context, tenantID, id int64) (Connection, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+connectionColumns+` FROM connect_connections WHERE tenant_id = $1 AND id = $2`, tenantID, id)
	if err != nil {
		return Connection{}, dbError("read the connection", err)
	}
	c, err := pgx.CollectExactlyOneRow(rows, scanConnection)
	if errors.Is(err, pgx.ErrNoRows) {
		return Connection{}, notFound(id)
	}
	if err != nil {
		return Connection{}, dbError("read the connection", err)
	}
	return c, nil
}

func notFound(id int64) error {
	return fmt.Errorf("%w: connection %d\nTry: list the connections of the tenant, and use an ID from that list", ErrNotFound, id)
}

func notConfigured() error {
	return fmt.Errorf("%w: no data key is set, so the service cannot open a token\nTry: set DATA_KEYS (openssl rand -base64 32 prints a key), then start the app again", ErrNotConfigured)
}

// sealContext returns the place of a token column (ADR 0049 section 2.9).
func sealContext(column string, tenantID int64, provider, accountID string) crypt.Context {
	return crypt.Context{Table: table, Column: column, TenantID: tenantID, Row: provider + ":" + accountID}
}

// Rotator returns the rotator of the two token columns for the command crypt (ADR 0048 section 8).
func (s *Service) Rotator() crypt.Rotator {
	return crypt.Columns{Owner: "connect", Pool: s.pool, Table: table, Sealed: []string{"access_token", "refresh_token"},
		Tenant: "tenant_id", Row: "provider || ':' || account_id"}
}

// scopeOf returns the revocation scope of a provider name. A name that is not in the service
// is its own scope for the lock key, and it counts as each scope in the share check (9.3).
func (s *Service) scopeOf(provider string) string {
	if p, ok := s.providers[provider]; ok {
		return "scope:" + p.RevokeScope()
	}
	return "name:" + provider
}

// retryWait is the wait after a failed refresh (ADR 0049 section 7.6).
const retryWait = 30 * time.Second
