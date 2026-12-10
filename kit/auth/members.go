package auth

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// Tenant is a tenant as the session body and the membership list show it
// (ADR 0043 section 4.11).
type Tenant struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
	// Personal is true when the tenant is the personal tenant of the user.
	Personal bool `json:"personal"`
}

// Membership is one membership of a user: the tenant and the role of the user
// in it. Its JSON form puts the fields of the tenant and the role in one object.
type Membership struct {
	Tenant
	Role string `json:"role"`
}

var (
	// ErrAlreadyMember indicates that the account is already a member of the tenant.
	ErrAlreadyMember error = &userError{message: "the account is already a member of the tenant.\nTry: change the role of the membership with \"user set-role --tenant <id>\"."}
	// ErrNotMember indicates that the account is not a member of the tenant.
	ErrNotMember error = &userError{message: "the account is not a member of the tenant.\nTry: run \"user list\" to see the memberships of each account."}
	// ErrPersonalMember indicates that the account cannot leave its personal tenant.
	ErrPersonalMember error = &userError{message: "the account cannot leave its personal tenant.\nTry: remove the account from another tenant, or keep this membership."}
)

// memberTx runs f in a transaction for the account with email. The
// transaction holds the lock of lockUsers and a row lock on the account. f
// gets the account with ID, Email, and Operator set. action names the change
// in the errors.
func (a *Auth) memberTx(ctx context.Context, action, email string, f func(tx pgx.Tx, user User) error) error {
	email, valid := normalizeEmail(email)
	if !valid {
		return fmt.Errorf("%s: the email address is invalid.\nTry: supply a valid email address", action)
	}
	return a.accountTx(ctx, action, `email = $1`, email, f)
}

// accountTx is memberTx for the account that matches where with the one
// argument arg, such as `id = $1`. It returns ErrUserNotFound when no account
// matches.
func (a *Auth) accountTx(ctx context.Context, action, where string, arg any, f func(tx pgx.Tx, user User) error) error {
	tx, err := a.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return fmt.Errorf("%s: cannot start the transaction: %w\nTry: check the database connection", action, err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if err := lockUsers(ctx, tx); err != nil {
		return fmt.Errorf("%s: cannot lock the accounts: %w\nTry: check the database connection and retry", action, err)
	}
	var user User
	err = tx.QueryRow(ctx, `SELECT id, email, operator FROM users WHERE `+where+` FOR UPDATE`, arg).Scan(&user.ID, &user.Email, &user.Operator)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrUserNotFound
	}
	if err != nil {
		return fmt.Errorf("%s: cannot read the account: %w\nTry: check the database schema and connection", action, schemaHint(err))
	}
	if err := f(tx, user); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("%s: cannot commit the transaction: %w\nTry: check the database connection and retry", action, err)
	}
	return nil
}

// dbError wraps a database error of a member function.
func dbError(action, what string, err error) error {
	return fmt.Errorf("%s: cannot %s: %w\nTry: check the database schema and connection", action, what, schemaHint(err))
}

// AddMember adds the account with email to the tenant with role. The account
// must exist. A second add fails with ErrAlreadyMember. A role other than the
// admin role fails with ErrLastAdmin when the tenant has no member with the
// admin role.
func (a *Auth) AddMember(ctx context.Context, tenantID int64, email, role string) error {
	const action = "add member"
	if err := a.checkRole(role); err != nil {
		return err
	}
	return a.memberTx(ctx, action, email, func(tx pgx.Tx, user User) error {
		var found int
		err := tx.QueryRow(ctx, `SELECT 1 FROM tenants WHERE id = $1 FOR SHARE`, tenantID).Scan(&found)
		if errors.Is(err, pgx.ErrNoRows) {
			return &userError{message: fmt.Sprintf("%s: tenant %d does not exist.\nTry: run \"user list\" to see the tenant IDs.", action, tenantID)}
		}
		if err != nil {
			return dbError(action, "read the tenant", err)
		}
		members, err := memberRows(ctx, tx, `m.tenant_id = $1`, tenantID)
		if err != nil {
			return dbError(action, "read the members", err)
		}
		admin := false
		for _, m := range members {
			if m.userID == user.ID {
				return ErrAlreadyMember
			}
			admin = admin || a.memberRole(m.role, m.personal) == a.roles.Admin
		}
		if !admin && role != a.roles.Admin {
			return &userError{cause: ErrLastAdmin, message: fmt.Sprintf("tenant %d has no member with role %q.\nTry: add the first member of the tenant with the role %q.", tenantID, a.roles.Admin, a.roles.Admin)}
		}
		user.TenantID, user.Role = tenantID, role
		if err := a.rowEvent(ctx, tx, withOperatorOf(ctx, Event{Name: EventMemberAdd, User: user})); err != nil {
			return fmt.Errorf("%s: %w", action, err)
		}
		if _, err := tx.Exec(ctx, `INSERT INTO memberships (tenant_id, user_id, role) VALUES ($1, $2, $3)`, tenantID, user.ID, role); err != nil {
			return dbError(action, "insert the membership", err)
		}
		return nil
	})
}

// SetMemberRole changes the role of the membership of the account with email
// in the tenant. It fails with ErrNotMember when the membership does not exist,
// and with ErrLastAdmin when the change leaves the tenant with no member with
// the admin role.
func (a *Auth) SetMemberRole(ctx context.Context, tenantID int64, email, role string) error {
	const action = "set member role"
	if err := a.checkRole(role); err != nil {
		return err
	}
	return a.memberTx(ctx, action, email, func(tx pgx.Tx, user User) error {
		return a.setMemberRoleTx(ctx, tx, action, tenantID, user, role)
	})
}

// RemoveMember ends the membership of the account with email in the tenant.
// The open sessions of the account in that tenant end at their next request. It
// fails with ErrNotMember when the membership does not exist, with
// ErrPersonalMember for the personal tenant of the account, and with
// ErrLastAdmin when the change leaves the tenant with members and no member
// with the admin role.
func (a *Auth) RemoveMember(ctx context.Context, tenantID int64, email string) error {
	const action = "remove member"
	return a.memberTx(ctx, action, email, func(tx pgx.Tx, user User) error {
		return a.removeMemberTx(ctx, tx, action, tenantID, user)
	})
}

// setMemberRoleTx changes the role of the membership of user in the tenant,
// in the transaction of accountTx.
func (a *Auth) setMemberRoleTx(ctx context.Context, tx pgx.Tx, action string, tenantID int64, user User, role string) error {
	m, err := a.membership(ctx, tx, action, tenantID, user.ID)
	if err != nil {
		return err
	}
	user.TenantID, user.Role = tenantID, a.memberRole(m.role, m.personal)
	if user.Role == a.roles.Admin && role != a.roles.Admin {
		if err := a.checkLastAdmin(ctx, tx, user, false); err != nil {
			return err
		}
	}
	if err := a.rowEvent(ctx, tx, withOperatorOf(ctx, Event{Name: EventMemberRoleChange, User: user})); err != nil {
		return fmt.Errorf("%s: %w", action, err)
	}
	if _, err := tx.Exec(ctx, `UPDATE memberships SET role = $3, updated_at = now() WHERE tenant_id = $1 AND user_id = $2`, tenantID, user.ID, role); err != nil {
		return dbError(action, "update the membership", err)
	}
	return nil
}

// removeMemberTx ends the membership of user in the tenant, in the
// transaction of accountTx.
func (a *Auth) removeMemberTx(ctx context.Context, tx pgx.Tx, action string, tenantID int64, user User) error {
	m, err := a.membership(ctx, tx, action, tenantID, user.ID)
	if err != nil {
		return err
	}
	if m.personal {
		return ErrPersonalMember
	}
	user.TenantID, user.Role = tenantID, a.memberRole(m.role, m.personal)
	if user.Role == a.roles.Admin {
		if err := a.checkLastAdmin(ctx, tx, user, true); err != nil {
			return err
		}
	}
	if err := a.rowEvent(ctx, tx, withOperatorOf(ctx, Event{Name: EventMemberRemove, User: user})); err != nil {
		return fmt.Errorf("%s: %w", action, err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM memberships WHERE tenant_id = $1 AND user_id = $2`, tenantID, user.ID); err != nil {
		return dbError(action, "delete the membership", err)
	}
	return nil
}

// membership reads and locks the membership of the user in the tenant. It
// returns ErrNotMember when the membership does not exist.
func (a *Auth) membership(ctx context.Context, tx pgx.Tx, action string, tenantID, userID int64) (memberRow, error) {
	rows, err := memberRows(ctx, tx, `m.tenant_id = $1 AND m.user_id = $2`, tenantID, userID)
	if err != nil {
		return memberRow{}, dbError(action, "read the membership", err)
	}
	if len(rows) == 0 {
		return memberRow{}, ErrNotMember
	}
	return rows[0], nil
}

// SetOperator gives the operator mark to the account with email, or takes it
// away. The session lookup reads the mark on each request, so the change is in
// effect at the next request. It keeps sessions of members and ends operator
// entries when on is false. It does not change users.auth_version.
func (a *Auth) SetOperator(ctx context.Context, email string, on bool) error {
	const action = "set operator"
	return a.memberTx(ctx, action, email, func(tx pgx.Tx, user User) error {
		// The tenant of the event is the first membership in the order of ADR 0043 section 4.5.
		var role string
		var personal bool
		err := tx.QueryRow(ctx, pickTenantSQL, user.ID).Scan(&user.TenantID, &role, &personal)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return dbError(action, "read the memberships", err)
		}
		if err == nil {
			user.Role = a.memberRole(role, personal)
		}
		if !on {
			if err := a.endEntries(ctx, tx, user, 0, "operator_cleared"); err != nil {
				return err
			}
		}
		name := EventOperatorClear
		if on {
			name = EventOperatorSet
		}
		if err := a.rowEvent(ctx, tx, withOperatorOf(ctx, Event{Name: name, User: user})); err != nil {
			return fmt.Errorf("%s: %w", action, err)
		}
		if _, err := tx.Exec(ctx, `UPDATE users SET operator = $2, updated_at = now() WHERE id = $1`, user.ID, on); err != nil {
			return dbError(action, "update the account", err)
		}
		return nil
	})
}

// Memberships returns the memberships of the user in the order of ADR 0043
// section 4.5: the personal tenant first, then the oldest membership. The role
// of each membership is resolved by the rule of section 2.3. A user with no
// membership gets an empty list.
func (a *Auth) Memberships(ctx context.Context, userID int64) ([]Membership, error) {
	list, err := a.memberships(ctx, userID)
	if err != nil {
		return nil, err
	}
	for i := range list {
		list[i].Role = a.memberRole(list[i].Role, list[i].Personal)
	}
	return list, nil
}

// memberships returns the memberships of the user with the stored roles.
func (a *Auth) memberships(ctx context.Context, userID int64) ([]Membership, error) {
	rows, err := a.pool.Query(ctx, `SELECT t.id, t.name, coalesce(t.personal_user_id = m.user_id, false) AS personal, m.role
FROM memberships AS m JOIN tenants AS t ON t.id = m.tenant_id
WHERE m.user_id = $1
ORDER BY personal DESC, m.created_at, m.tenant_id`, userID)
	if err != nil {
		return nil, dbError("memberships", "read the memberships", err)
	}
	list, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Membership, error) {
		var m Membership
		err := row.Scan(&m.ID, &m.Name, &m.Personal, &m.Role)
		return m, err
	})
	if err != nil {
		return nil, dbError("memberships", "read the membership fields", err)
	}
	if list == nil {
		list = []Membership{}
	}
	return list, nil
}
