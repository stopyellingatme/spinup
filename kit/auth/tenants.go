package auth

import (
	"context"
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/stopyellingatme/spinup/kit/httpx"
)

// sessionTenantKey is the session key that holds the active tenant (int64).
// CommitCtx writes it into sessions.tenant_id (ADR 0043 section 4.4).
const sessionTenantKey = "auth.tenant_id"

// ErrManyMemberships indicates that SetRole cannot pick one membership,
// because the account is a member of more than one tenant.
var ErrManyMemberships error = &userError{message: "the account is a member of more than one tenant.\nTry: change the role in one tenant with \"user set-role --tenant <id>\"."}

// TenantFrom returns the active tenant of the request user. The second result
// is false when no user is present or the user has no active tenant.
func TenantFrom(ctx context.Context) (int64, bool) {
	user, ok := UserFrom(ctx)
	if !ok || user.TenantID == 0 {
		return 0, false
	}
	return user.TenantID, true
}

// memberRole resolves a stored membership role (ADR 0043 section 2.3). An empty
// role is the admin role in the personal tenant of the user, and the default
// role in each other tenant.
func (a *Auth) memberRole(role string, personal bool) string {
	switch {
	case role != "":
		return role
	case personal:
		return a.roles.Admin
	default:
		return a.roles.Default
	}
}

// createPersonalTenant inserts the personal tenant of the new user and its
// membership with role, in the transaction of the user insert (ADR 0043
// section 4.6). It returns the ID of the tenant.
func createPersonalTenant(ctx context.Context, tx pgx.Tx, userID int64, email, role string) (int64, error) {
	var tenantID int64
	if err := tx.QueryRow(ctx, `INSERT INTO tenants (name, personal_user_id) VALUES (left($2, 254), $1) RETURNING id`, userID, email).Scan(&tenantID); err != nil {
		return 0, schemaHint(err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO memberships (tenant_id, user_id, role) VALUES ($1, $2, $3)`, tenantID, userID, role); err != nil {
		return 0, schemaHint(err)
	}
	return tenantID, nil
}

// restorePersonalTenant gives a user with no membership a membership with role
// in the personal tenant. It makes the personal tenant when the row does not
// exist. A concurrent call of the same user is safe.
func restorePersonalTenant(ctx context.Context, tx pgx.Tx, userID int64, email, role string) error {
	var tenantID int64
	err := tx.QueryRow(ctx, `INSERT INTO tenants (name, personal_user_id) VALUES (left($2, 254), $1) ON CONFLICT (personal_user_id) DO NOTHING RETURNING id`, userID, email).Scan(&tenantID)
	if errors.Is(err, pgx.ErrNoRows) {
		// The row exists, or a concurrent call committed it. A new statement sees it.
		err = tx.QueryRow(ctx, `SELECT id FROM tenants WHERE personal_user_id = $1 AND state <> 'removing'`, userID).Scan(&tenantID)
	}
	if err != nil {
		return schemaHint(err)
	}
	_, err = tx.Exec(ctx, `INSERT INTO memberships (tenant_id, user_id, role) VALUES ($1, $2, $3) ON CONFLICT (tenant_id, user_id) DO NOTHING`, tenantID, userID, role)
	return schemaHint(err)
}

// firstMembership returns user with the tenant and the resolved role of the
// first membership in the order of ADR 0043 section 4.5. A user with no
// membership keeps an empty tenant and an empty role. An event of an account
// change uses it, because users.role is no longer the role (section 4.14).
func (a *Auth) firstMembership(ctx context.Context, tx pgx.Tx, user User) (User, error) {
	var role string
	var personal bool
	err := tx.QueryRow(ctx, pickTenantSQL, user.ID).Scan(&user.TenantID, &role, &personal)
	if errors.Is(err, pgx.ErrNoRows) {
		return user, nil
	}
	if err != nil {
		return User{}, schemaHint(err)
	}
	user.Role = a.memberRole(role, personal)
	return user, nil
}

// pickTenantSQL selects the tenant of a new session (ADR 0043 section 4.5): the
// personal tenant when the user is a member of it, then the oldest membership.
const pickTenantSQL = `SELECT m.tenant_id, m.role, coalesce(t.personal_user_id = m.user_id, false)
FROM memberships AS m JOIN tenants AS t ON t.id = m.tenant_id
WHERE m.user_id = $1 AND t.state <> 'removing'
ORDER BY coalesce(t.personal_user_id = m.user_id, false) DESC, m.created_at, m.tenant_id
LIMIT 1`

// sessionTenant returns user with the tenant and the role of a new session.
// A user with no membership gets the personal tenant again, with the admin role.
func (a *Auth) sessionTenant(ctx context.Context, user User) (User, error) {
	var role string
	var personal bool
	err := a.pool.QueryRow(ctx, pickTenantSQL, user.ID).Scan(&user.TenantID, &role, &personal)
	if errors.Is(err, pgx.ErrNoRows) {
		err = a.inTx(ctx, func(tx pgx.Tx) error {
			if err := restorePersonalTenant(ctx, tx, user.ID, user.Email, a.roles.Admin); err != nil {
				return err
			}
			return tx.QueryRow(ctx, pickTenantSQL, user.ID).Scan(&user.TenantID, &role, &personal)
		})
	}
	if err != nil {
		return User{}, schemaHint(err)
	}
	user.Role = a.memberRole(role, personal)
	return user, nil
}

// inTx runs f in a read-committed transaction on the pool of a.
func (a *Auth) inTx(ctx context.Context, f func(pgx.Tx) error) error {
	tx, err := a.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if err := f(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// RequireOperator answers 401 when no user is signed in, and 403 when the user
// has no operator mark or the request has an API key. Otherwise it calls next
// (ADR 0043 section 4.8).
func (a *Auth) RequireOperator(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, ok := UserFrom(r.Context())
		if !ok {
			unauthorized(w, r)
			return
		}
		if viaBearer(r.Context()) {
			noStore(w)
			httpx.WriteProblem(w, r, httpx.Problem{Status: http.StatusForbidden, Detail: "An API key cannot use an operator route. Try: sign in with an operator account."})
			return
		}
		if _, ok := EntryFrom(r.Context()); ok {
			entryProblem(w, r, http.StatusForbidden, "This route works outside a tenant. Try: exit the tenant first.")
			return
		}
		if !user.Operator {
			noStore(w)
			httpx.WriteProblem(w, r, httpx.Problem{Status: http.StatusForbidden, Detail: "This route needs an operator account. Try: ask an operator of this app."})
			return
		}
		next.ServeHTTP(w, r)
	})
}

// viaBearer reports whether a Bearer token authenticated the request.
func viaBearer(ctx context.Context) bool {
	v, _ := ctx.Value(bearerContextKey).(bool)
	return v
}
