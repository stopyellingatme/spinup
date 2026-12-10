package auth

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// sessionVersionKey is the session key that holds the auth version (int64) of
// the user at login. A session without it has version 1.
const sessionVersionKey = "auth.version"

// sessionStore is the scs store of kit auth. It uses the pgxstore schema plus the
// columns sessions.user_id (auth migration 00007) and sessions.tenant_id (auth
// migration 00012). FindCtx reads the session, its user, and the membership of
// the user in the active tenant in one query, so a request with a session needs
// one round trip. scs hashes the tokens before it calls the store (HashTokenInStore).
//
// DeleteCtx keeps a dead row for the token: empty data, no user, and no tenant.
// FindCtx skips a dead row, and CommitCtx never updates one, so a request that
// loaded the session before a token renewal cannot bring the old token back
// with its commit (ADR 0043 section 4.10). The cleanup of deleteExpired removes
// the dead row after its expiry.
type sessionStore struct {
	a *Auth
}

// sessionLookup is the result of FindCtx for one request. Middleware puts an
// empty lookup into the request context, FindCtx fills it, and loadUser reads it.
type sessionLookup struct {
	done     bool  // FindCtx found a session row
	userID   int64 // sessions.user_id, or 0 when the column is NULL
	found    bool  // the users row of userID exists
	member   bool  // the membership of the user in sessions.tenant_id exists
	user     User  // ID, Email, TenantID, and Operator; Role is the stored membership role
	personal bool  // the active tenant is the personal tenant of the user
	version  int64 // users.auth_version
}

// lookupFrom returns the lookup that Middleware put into ctx, or nil.
func lookupFrom(ctx context.Context) *sessionLookup {
	l, _ := ctx.Value(installedContextKey).(*sessionLookup)
	return l
}

// findSessionSQL reads the session, its user, and the membership of the user in
// the active tenant (ADR 0043 section 4.3). It skips a dead row of DeleteCtx.
const findSessionSQL = `SELECT s.data, s.user_id, s.tenant_id, u.email, u.auth_version, u.operator, m.role, coalesce(t.personal_user_id = m.user_id, false)
FROM sessions AS s
LEFT JOIN users AS u ON u.id = s.user_id
LEFT JOIN memberships AS m ON m.tenant_id = s.tenant_id AND m.user_id = s.user_id
LEFT JOIN tenants AS t ON t.id = m.tenant_id
WHERE s.token = $1 AND current_timestamp < s.expiry AND octet_length(s.data) > 0`

// FindCtx returns the data of the session with token. It also records the
// session user and its membership in the lookup of ctx.
func (s sessionStore) FindCtx(ctx context.Context, token string) ([]byte, bool, error) {
	var data []byte
	var userID, tenantID, version *int64
	var email, role *string
	var operator *bool
	var personal bool
	err := s.a.pool.QueryRow(ctx, findSessionSQL, token).
		Scan(&data, &userID, &tenantID, &email, &version, &operator, &role, &personal)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, schemaHint(err)
	}
	if l := lookupFrom(ctx); l != nil {
		*l = sessionLookup{done: true}
		if userID != nil {
			l.userID = *userID
			l.found = email != nil
		}
		if l.found {
			l.user = User{ID: *userID, Email: *email, Operator: *operator}
			l.version = *version
		}
		if l.found && role != nil && tenantID != nil {
			l.member = true
			l.user.TenantID = *tenantID
			l.user.Role = *role
			l.personal = personal
		}
	}
	return data, true, nil
}

// CommitCtx inserts or updates the session with token. It decodes data with
// the codec of the session manager to write the user ID into sessions.user_id
// and the active tenant into sessions.tenant_id. When the values hold no
// tenant (a session from before auth migration 00012), it keeps the column.
// It updates only a live row: a row that is expired, or a dead row of
// DeleteCtx, stays as it is.
func (s sessionStore) CommitCtx(ctx context.Context, token string, data []byte, expiry time.Time) error {
	_, values, err := s.a.sessions.Codec.Decode(data)
	if err != nil {
		return err
	}
	var userID, tenantID *int64
	if id, ok := values[sessionUserKey].(int64); ok {
		userID = &id
	}
	id, hasTenant := values[sessionTenantKey].(int64)
	if hasTenant {
		tenantID = &id
	}
	_, err = s.a.pool.Exec(ctx, `INSERT INTO sessions (token, data, expiry, user_id, tenant_id) VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (token) DO UPDATE SET data = EXCLUDED.data, expiry = EXCLUDED.expiry, user_id = EXCLUDED.user_id,
    tenant_id = CASE WHEN $6::boolean THEN EXCLUDED.tenant_id ELSE sessions.tenant_id END
WHERE current_timestamp < sessions.expiry AND octet_length(sessions.data) > 0`, token, data, expiry, userID, tenantID, hasTenant)
	return schemaHint(err)
}

// deleteSessionSQL replaces the session with a dead row: empty data, no user,
// and no tenant. The dead row lives as long as the session could have lived, and
// at least one hour, so it outlives each request that loaded the session.
const deleteSessionSQL = `INSERT INTO sessions (token, data, expiry) VALUES ($1, '\x'::bytea, current_timestamp + interval '1 hour')
ON CONFLICT (token) DO UPDATE SET data = EXCLUDED.data, user_id = NULL, tenant_id = NULL,
    expiry = greatest(sessions.expiry, EXCLUDED.expiry)`

// DeleteCtx ends the session with token. It keeps a dead row for the token, so a
// later CommitCtx of the same token makes no session that FindCtx returns.
func (s sessionStore) DeleteCtx(ctx context.Context, token string) error {
	_, err := s.a.pool.Exec(ctx, deleteSessionSQL, token)
	return schemaHint(err)
}

// Find is FindCtx without a request context. scs uses the context methods.
func (s sessionStore) Find(token string) ([]byte, bool, error) {
	return s.FindCtx(context.Background(), token)
}

// Commit is CommitCtx without a request context. scs uses the context methods.
func (s sessionStore) Commit(token string, data []byte, expiry time.Time) error {
	return s.CommitCtx(context.Background(), token, data, expiry)
}

// Delete is DeleteCtx without a request context. scs uses the context methods.
func (s sessionStore) Delete(token string) error {
	return s.DeleteCtx(context.Background(), token)
}

// schemaHint adds a Try line to the error of a query that needs a column of
// auth migration 00007 or a table or a column of auth migration 00012 on a
// database without it.
func schemaHint(err error) error {
	if code := pgCode(err); code == "42703" || code == "42P01" { // undefined_column, undefined_table
		return fmt.Errorf("auth: the database lacks a column of the auth migration 00007_users_auth_version.sql or a table or a column of 00012_tenants.sql: %w\nTry: run spinup db migrate up, then start the API again", err)
	}
	return err
}

// pgCode returns the SQLSTATE code of a PostgreSQL error, or "".
func pgCode(err error) string {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return pgErr.Code
	}
	return ""
}
