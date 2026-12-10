package auth

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/stopyellingatme/spinup/kit/db"
)

var (
	// ErrUnknownRole indicates that the requested role is not declared.
	ErrUnknownRole error = &userError{message: "the role is not declared.\nTry: use a declared role, or update [auth] and run spinup g roles."}
	// ErrUserNotFound indicates that no account has the requested email.
	ErrUserNotFound error = &userError{message: "no account has this email.\nTry: run \"user list\" to see the accounts."}
	// ErrLastAdmin indicates that a change would leave a tenant with members and
	// no member with the administrator role.
	ErrLastAdmin error = &userError{message: "the change would remove the last administrator of a tenant.\nTry: give the administrator role to another member of the tenant first."}
)

// userError preserves sentinel identity while allowing configured role names.
type userError struct {
	cause   error
	message string
}

func (e *userError) Error() string { return e.message }
func (e *userError) Unwrap() error { return e.cause }

func (a *Auth) checkRole(role string) error {
	if a.roles.Valid(role) {
		return nil
	}
	return &userError{cause: ErrUnknownRole, message: fmt.Sprintf("role %q is not declared. Declared roles: %s.\nTry: use one of the declared roles, or add the role to [auth] in spinup.toml and run spinup g roles.", role, strings.Join(a.roles.Names, ", "))}
}

// lockUsers serializes account creation and administrator changes across instances.
func lockUsers(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('spinup.auth.users'))`)
	return err
}

// CreateUser creates an account for trusted code with an explicit declared role.
// The account gets a personal tenant, and role is its role in that tenant. The
// returned user holds the tenant. It bypasses the registration policy. It never
// reveals a duplicate email.
func (a *Auth) CreateUser(ctx context.Context, email, password, role string) (User, error) {
	if err := a.checkRole(role); err != nil {
		return User{}, err
	}
	email, valid := normalizeEmail(email)
	if !valid {
		return User{}, errors.New("create user: the email address is invalid.\nTry: supply a valid email address")
	}
	if n := passwordLength(password); n < MinPasswordLength || n > MaxPasswordLength {
		return User{}, fmt.Errorf("create user: the password must have %d to %d characters.\nTry: supply a password within these limits", MinPasswordLength, MaxPasswordLength)
	}
	hash, err := a.hash(ctx, password)
	if err != nil {
		return User{}, fmt.Errorf("create user: cannot hash the password: %w\nTry: retry when a password hash slot is available", err)
	}
	tx, err := a.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return User{}, fmt.Errorf("create user: cannot start the transaction: %w\nTry: check the database connection", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if a.registration == RegistrationFirstUser {
		// Trusted code supplies its role and can create accounts after the first.
		if _, err := firstUser(ctx, tx); err != nil {
			return User{}, fmt.Errorf("create user: cannot lock and count the accounts: %w\nTry: check the database connection and retry", err)
		}
	}
	if err := a.rowEvent(ctx, tx, withOperatorOf(ctx, Event{Name: EventUserCreate, User: User{Email: email, Role: role}})); err != nil {
		return User{}, fmt.Errorf("create user: %w", err)
	}
	var user User
	// users.role mirrors the role of the personal membership (ADR 0043 section 4.14).
	err = tx.QueryRow(ctx, `INSERT INTO users (email, password_hash, role) VALUES ($1, $2, $3) ON CONFLICT (email) DO NOTHING RETURNING id, email, role`, email, hash, role).Scan(&user.ID, &user.Email, &user.Role)
	if err == nil {
		user.TenantID, err = createPersonalTenant(ctx, tx, user.ID, user.Email, role)
	}
	if err != nil {
		// Neither the unique key nor a raw database error may reveal an email match.
		return User{}, errors.New("create user: the account could not be created.\nTry: check the account details and database availability, then retry")
	}
	if err := tx.Commit(ctx); err != nil {
		return User{}, errors.New("create user: the transaction could not be committed.\nTry: check the database connection and account details before retrying")
	}
	return user, nil
}

// SetRole changes the role of the one membership of the account with email. For
// the personal tenant of the account it also writes users.role (ADR 0043 section
// 4.14). It fails with ErrManyMemberships when the account is a member of more
// than one tenant, and with ErrLastAdmin when the change leaves the tenant with
// no member with the administrator role. An account with no membership gets its
// personal tenant again, with role.
func (a *Auth) SetRole(ctx context.Context, email, role string) error {
	if err := a.checkRole(role); err != nil {
		return err
	}
	email, valid := normalizeEmail(email)
	if !valid {
		return errors.New("set role: the email address is invalid.\nTry: supply a valid email address")
	}
	tx, err := a.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return fmt.Errorf("set role: cannot start the transaction: %w\nTry: check the database connection", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if err := lockUsers(ctx, tx); err != nil {
		return fmt.Errorf("set role: cannot lock the accounts: %w\nTry: check the database connection and retry", err)
	}
	var user User
	err = tx.QueryRow(ctx, `SELECT id, email, role FROM users WHERE email = $1 FOR UPDATE`, email).Scan(&user.ID, &user.Email, &user.Role)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrUserNotFound
	}
	if err != nil {
		return fmt.Errorf("set role: cannot read the account: %w\nTry: check the database schema and connection", err)
	}
	members, err := memberRows(ctx, tx, `m.user_id = $1`, user.ID)
	if err != nil {
		return fmt.Errorf("set role: cannot read the memberships: %w\nTry: check the database schema and connection", schemaHint(err))
	}
	if len(members) > 1 {
		return ErrManyMemberships
	}
	personal := true
	if len(members) == 1 {
		m := members[0]
		// The event holds the resolved role of the membership before the change,
		// as the events of SetMemberRole and RemoveMember do (ADR 0043 section 4.17).
		user.TenantID, user.Role, personal = m.tenantID, a.memberRole(m.role, m.personal), m.personal
		if user.Role == a.roles.Admin && role != a.roles.Admin {
			if err := a.checkLastAdmin(ctx, tx, user, false); err != nil {
				return err
			}
		}
	}
	if err := a.rowEvent(ctx, tx, withOperatorOf(ctx, Event{Name: EventRoleChange, User: user})); err != nil {
		return fmt.Errorf("set role: %w", err)
	}
	if len(members) == 0 {
		err = restorePersonalTenant(ctx, tx, user.ID, user.Email, role)
	} else {
		_, err = tx.Exec(ctx, `UPDATE memberships SET role = $3, updated_at = now() WHERE tenant_id = $1 AND user_id = $2`, user.TenantID, user.ID, role)
	}
	if err == nil && personal {
		_, err = tx.Exec(ctx, `UPDATE users SET role = $2, updated_at = now() WHERE id = $1`, user.ID, role)
	}
	if err != nil {
		return fmt.Errorf("set role: cannot update the account: %w\nTry: check the database schema and connection", schemaHint(err))
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("set role: cannot commit the transaction: %w\nTry: check the database connection and retry", err)
	}
	return nil
}

// memberRow is one membership with the personal mark of its tenant.
type memberRow struct {
	tenantID, userID int64
	role             string
	personal         bool
}

// memberRows reads the memberships that match where, in the order of ADR 0043
// section 4.5, and locks them.
func memberRows(ctx context.Context, tx pgx.Tx, where string, args ...any) ([]memberRow, error) {
	rows, err := tx.Query(ctx, `SELECT m.tenant_id, m.user_id, m.role, coalesce(t.personal_user_id = m.user_id, false)
FROM memberships AS m JOIN tenants AS t ON t.id = m.tenant_id
WHERE `+where+`
ORDER BY m.user_id, coalesce(t.personal_user_id = m.user_id, false) DESC, m.created_at, m.tenant_id
FOR UPDATE OF m`, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (memberRow, error) {
		var m memberRow
		err := row.Scan(&m.tenantID, &m.userID, &m.role, &m.personal)
		return m, err
	})
}

// checkLastAdmin returns ErrLastAdmin when no other member of the tenant of
// user holds the administrator role. With leaving set, the user leaves the
// tenant, so a tenant with no other member passes. The caller holds the lock
// of lockUsers.
func (a *Auth) checkLastAdmin(ctx context.Context, tx pgx.Tx, user User, leaving bool) error {
	others, err := memberRows(ctx, tx, `m.tenant_id = $1 AND m.user_id <> $2`, user.TenantID, user.ID)
	if err != nil {
		return fmt.Errorf("cannot count the administrators of tenant %d: %w\nTry: check the database schema and connection", user.TenantID, err)
	}
	if leaving && len(others) == 0 {
		return nil
	}
	for _, m := range others {
		if a.memberRole(m.role, m.personal) == a.roles.Admin {
			return nil
		}
	}
	return &userError{cause: ErrLastAdmin, message: fmt.Sprintf("the change would remove the last account with role %q from tenant %d.\nTry: give the role %q to another member of the tenant first.", a.roles.Admin, user.TenantID, a.roles.Admin)}
}

// ListUsers returns accounts ordered by email. TenantID and Role are those of
// the first membership in the order of ADR 0043 section 4.5, with the stored
// role. Empty roles remain empty so operators can identify accounts that need
// backfill. An account with no membership has TenantID 0 and an empty role.
func (a *Auth) ListUsers(ctx context.Context) ([]User, error) {
	rows, err := a.pool.Query(ctx, `SELECT u.id, u.email, coalesce(f.role, ''), coalesce(f.tenant_id, 0), u.operator
FROM users AS u
LEFT JOIN LATERAL (
    SELECT m.tenant_id, m.role FROM memberships AS m JOIN tenants AS t ON t.id = m.tenant_id
    WHERE m.user_id = u.id
    ORDER BY coalesce(t.personal_user_id = m.user_id, false) DESC, m.created_at, m.tenant_id
    LIMIT 1
) AS f ON true
ORDER BY u.email, u.id`)
	if err != nil {
		return nil, fmt.Errorf("list users: cannot read the accounts: %w\nTry: check the database schema and connection", schemaHint(err))
	}
	users, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (User, error) {
		var user User
		err := row.Scan(&user.ID, &user.Email, &user.Role, &user.TenantID, &user.Operator)
		return user, err
	})
	if err != nil {
		return nil, fmt.Errorf("list users: cannot read the account fields: %w\nTry: check the database schema and connection", err)
	}
	return users, nil
}

// BackfillRoles writes the resolved name into each empty membership role: the
// administrator role in the personal tenant of the member, and the default role
// in each other tenant (ADR 0043 section 2.3). For a personal tenant it also
// writes users.role. It returns the number of memberships that it changed.
func (a *Auth) BackfillRoles(ctx context.Context) (int64, error) {
	var count int64
	err := db.InTx(ctx, a.pool, func(tx pgx.Tx) error {
		// One role_change event binds the actor for every account of the backfill.
		if err := a.rowEvent(ctx, tx, withOperatorOf(ctx, Event{Name: EventRoleChange, Reason: "backfill"})); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `WITH filled AS (
    UPDATE memberships AS m
    SET role = CASE WHEN coalesce(t.personal_user_id = m.user_id, false) THEN $1 ELSE $2 END, updated_at = now()
    FROM tenants AS t
    WHERE t.id = m.tenant_id AND m.role = ''
    RETURNING m.user_id, m.role, coalesce(t.personal_user_id = m.user_id, false) AS personal
), mirrored AS (
    UPDATE users AS u SET role = f.role, updated_at = now()
    FROM filled AS f
    WHERE f.personal AND u.id = f.user_id AND u.role <> f.role
    RETURNING u.id
)
SELECT (SELECT count(*) FROM filled), (SELECT count(*) FROM mirrored)`, a.roles.Admin, a.roles.Default).Scan(&count, new(int64))
	})
	if err != nil {
		return 0, fmt.Errorf("backfill roles: cannot update the accounts: %w\nTry: check the database schema and connection", schemaHint(err))
	}
	return count, nil
}
