package auth

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

// oidcUser resolves an identity before considering its email. A provider cannot
// move an identity to another account by changing the email claim. It also
// returns the auth version that the new session stores. The role of the user
// comes from its membership when the session starts, and the returned user has
// no tenant.
func (a *Auth) oidcUser(ctx context.Context, provider, subject, email string, verified bool) (User, int64, error) {
	if !verified {
		return User{}, 0, errors.New("auth: cannot link an unverified OIDC email\nTry: verify the email with the provider")
	}
	tx, err := a.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return User{}, 0, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	// Serialize callbacks of this identity, including callbacks with different emails.
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, provider+":"+subject); err != nil {
		return User{}, 0, err
	}
	var user User
	var version int64
	err = tx.QueryRow(ctx, `SELECT `+userColumnsU+`, u.auth_version FROM users u JOIN user_identities i ON i.user_id = u.id WHERE i.provider = $1 AND i.subject = $2`, provider, subject).Scan(&user.ID, &user.Email, &user.Operator, &version)
	if err == nil {
		// The role is the role of the first membership. The session start picks the tenant.
		member, err := a.firstMembership(ctx, tx, user)
		if err != nil {
			return User{}, 0, err
		}
		user.Role = member.Role
		return user, version, tx.Commit(ctx)
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return User{}, 0, schemaHint(err)
	}
	// The unique email key serializes different identities that share an email.
	// Lock an existing account before removing its password and sessions.
	err = tx.QueryRow(ctx, `SELECT `+userColumns+`, auth_version FROM users WHERE email = $1 FOR UPDATE`, email).Scan(&user.ID, &user.Email, &user.Operator, &version)
	existing := err == nil
	if errors.Is(err, pgx.ErrNoRows) {
		// Linking a verified email to an existing account remains available.
		// Only creation applies the registration mode and the first-user lock.
		role, roleErr := a.registrationRole(ctx, tx)
		if roleErr != nil {
			return User{}, 0, roleErr
		}
		if err := a.rowEvent(ctx, tx, Event{Name: EventRegister, User: User{Email: email, Role: role}, Method: "oidc"}); err != nil {
			return User{}, 0, err
		}
		// The role lives in the membership of the personal tenant (ADR 0043 section 4.14).
		err = tx.QueryRow(ctx, `INSERT INTO users (email, password_hash) VALUES ($1, NULL) ON CONFLICT (email) DO NOTHING RETURNING `+userColumns+`, auth_version`, email).Scan(&user.ID, &user.Email, &user.Operator, &version)
		existing = errors.Is(err, pgx.ErrNoRows)
		if existing {
			err = tx.QueryRow(ctx, `SELECT `+userColumns+`, auth_version FROM users WHERE email = $1 FOR UPDATE`, email).Scan(&user.ID, &user.Email, &user.Operator, &version)
		} else if err == nil {
			// The new account gets its personal tenant in this transaction (ADR 0043 section 4.6).
			user.Role = role
			_, err = createPersonalTenant(ctx, tx, user.ID, user.Email, role)
		}
	}
	if err != nil {
		return User{}, 0, schemaHint(err)
	}
	if existing {
		// The existing account links the identity. It acts on its own account.
		// The event holds the tenant and the role of the first membership.
		subject, err := a.firstMembership(ctx, tx, User{ID: user.ID, Email: user.Email})
		if err != nil {
			return User{}, 0, err
		}
		if err := a.rowEvent(ctx, tx, Event{Name: EventRegister, User: subject, Method: "oidc"}); err != nil {
			return User{}, 0, err
		}
		user.Role = subject.Role
		// The new auth version ends every earlier session of the account, also a
		// password login that commits its session after this transaction. No
		// other session row is read.
		if err := tx.QueryRow(ctx, `UPDATE users SET password_hash = NULL, auth_version = auth_version + 1 WHERE id = $1 RETURNING auth_version`, user.ID).Scan(&version); err != nil {
			return User{}, 0, err
		}
	}
	if _, err := tx.Exec(ctx, `INSERT INTO user_identities (provider,subject,user_id,email) VALUES ($1,$2,$3,$4)`, provider, subject, user.ID, email); err != nil {
		return User{}, 0, err
	}
	return user, version, tx.Commit(ctx)
}
