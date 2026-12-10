package auth

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
)

func TestUserRoleValidation(t *testing.T) {
	t.Parallel()
	a := &Auth{roles: Roles{Names: []string{"owner", "cook"}, Admin: "owner", Default: "cook"}}
	for _, action := range []string{"create", "set-role"} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			var err error
			if action == "create" {
				_, err = a.CreateUser(t.Context(), "a@example.com", goodPassword, "unknown")
			} else {
				err = a.SetRole(t.Context(), "a@example.com", "unknown")
			}
			if !errors.Is(err, ErrUnknownRole) || !strings.Contains(err.Error(), `role "unknown" is not declared. Declared roles: owner, cook.`) || !strings.Contains(err.Error(), "\nTry:") {
				t.Fatalf("error = %v", err)
			}
		})
	}
}

func TestUserStoreRoles(t *testing.T) {
	t.Parallel()
	for _, roles := range []Roles{DefaultRoles(), {Names: []string{"owner", "cook"}, Admin: "owner", Default: "cook"}} {
		t.Run(roles.Admin, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t, WithRoles(roles))
			ctx := t.Context()
			admin, err := f.auth.CreateUser(ctx, "  ADMIN@Example.com ", goodPassword, roles.Admin)
			if err != nil || admin.Email != "admin@example.com" || admin.Role != roles.Admin || admin.TenantID == 0 {
				t.Fatalf("CreateUser = %+v, %v", admin, err)
			}
			for _, tc := range []struct {
				email, role string
				want        error
			}{
				{"admin@example.com", "missing", ErrUnknownRole},
				{"missing@example.com", roles.Default, ErrUserNotFound},
				// The account is the one member of its personal tenant.
				{"admin@example.com", roles.Default, ErrLastAdmin},
			} {
				if err := f.auth.SetRole(ctx, tc.email, tc.role); !errors.Is(err, tc.want) || !strings.Contains(err.Error(), "\nTry:") {
					t.Fatalf("SetRole(%q, %q) = %v, want %v", tc.email, tc.role, err, tc.want)
				}
			}
			cookie := f.register(t, "cook@example.com")
			exec(t, f.pool, `UPDATE memberships AS m SET role = $1 FROM users AS u WHERE u.id = m.user_id AND u.email = 'cook@example.com'`, roles.Default)
			if user, _ := f.sessionUser(t, cookie); user.Role != roles.Default {
				t.Fatalf("session = %+v", user)
			}
			if err := f.auth.SetRole(ctx, " COOK@Example.com ", roles.Admin); err != nil {
				t.Fatal(err)
			}
			if user, _ := f.sessionUser(t, cookie); user.Role != roles.Admin {
				t.Fatalf("session = %+v", user)
			}
			users, err := f.auth.ListUsers(ctx)
			if err != nil || len(users) != 2 || users[0].Email != admin.Email || users[0].Role != roles.Admin || users[0].TenantID != admin.TenantID ||
				users[1].Role != roles.Admin || users[1].TenantID == 0 || users[1].TenantID == admin.TenantID {
				t.Fatalf("ListUsers = %+v, %v", users, err)
			}
		})
	}
}

// An account with no membership gets its personal tenant again from SetRole.
func TestSetRoleWithoutMembership(t *testing.T) {
	t.Parallel()
	roles := Roles{Names: []string{"owner", "cook"}, Admin: "owner", Default: "cook"}
	f := newFixture(t, WithRoles(roles))
	for _, stored := range []string{"", "retired", "cook"} {
		email := fmt.Sprintf("account%d@example.com", len(stored))
		if _, err := f.pool.Exec(t.Context(), `INSERT INTO users(email, password_hash, role) VALUES ($1, 'unused', $2)`, email, stored); err != nil {
			t.Fatal(err)
		}
		if err := f.auth.SetRole(t.Context(), email, "cook"); err != nil {
			t.Fatalf("stored=%q: %v", stored, err)
		}
		if _, role := f.personalTenant(t, f.userID(t, email)); role != "cook" {
			t.Fatalf("stored=%q: membership role %q, want cook", stored, role)
		}
	}
}

// teamOf makes accounts that are members of one tenant only, with the given roles.
func teamOf(t *testing.T, f *fixture, members map[string]string) int64 {
	t.Helper()
	team := queryInt(t, f.pool, `INSERT INTO tenants (name) VALUES ('team') RETURNING id`)
	for email, role := range members {
		user, err := f.auth.CreateUser(t.Context(), email, goodPassword, f.auth.roles.Admin)
		if err != nil {
			t.Fatal(err)
		}
		exec(t, f.pool, `DELETE FROM memberships WHERE user_id = $1`, user.ID)
		exec(t, f.pool, `INSERT INTO memberships (tenant_id, user_id, role) VALUES ($1, $2, $3)`, team, user.ID, role)
	}
	return team
}

func TestParallelAdminDemotions(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	admin := f.auth.roles.Admin
	team := teamOf(t, f, map[string]string{"a@example.com": admin, "b@example.com": admin})
	results := make(chan error, 2)
	var wg sync.WaitGroup
	for _, email := range []string{"a@example.com", "b@example.com"} {
		wg.Go(func() { results <- f.auth.SetRole(t.Context(), email, f.auth.roles.Default) })
	}
	wg.Wait()
	close(results)
	var succeeded, refused int
	for err := range results {
		switch {
		case err == nil:
			succeeded++
		case errors.Is(err, ErrLastAdmin):
			refused++
		default:
			t.Fatal(err)
		}
	}
	if succeeded != 1 || refused != 1 {
		t.Fatalf("succeeded=%d refused=%d", succeeded, refused)
	}
	if count := queryInt(t, f.pool, `SELECT count(*) FROM memberships WHERE tenant_id = $1 AND role = $2`, team, admin); count != 1 {
		t.Fatalf("admins=%d", count)
	}
}

func TestBackfillRoles(t *testing.T) {
	t.Parallel()
	for _, adminDefault := range []bool{false, true} {
		t.Run(fmt.Sprint(adminDefault), func(t *testing.T) {
			t.Parallel()
			roles := Roles{Names: []string{"owner", "cook"}, Admin: "owner", Default: "cook"}
			if adminDefault {
				roles.Default = roles.Admin
			}
			f := newFixture(t, WithRoles(roles))
			for _, email := range []string{"old@example.com", "retired@example.com"} {
				if _, err := f.auth.CreateUser(t.Context(), email, goodPassword, roles.Admin); err != nil {
					t.Fatal(err)
				}
			}
			exec(t, f.pool, `UPDATE memberships AS m SET role = CASE u.email WHEN 'old@example.com' THEN '' ELSE 'retired' END FROM users AS u WHERE u.id = m.user_id`)
			exec(t, f.pool, `UPDATE users SET role = CASE email WHEN 'old@example.com' THEN '' ELSE 'retired' END`)
			n, err := f.auth.BackfillRoles(t.Context())
			if err != nil || n != 1 {
				t.Fatalf("BackfillRoles=%d, %v", n, err)
			}
			users, err := f.auth.ListUsers(t.Context())
			if err != nil || len(users) != 2 {
				t.Fatalf("ListUsers=%+v, %v", users, err)
			}
			for _, user := range users {
				if user.Email == "old@example.com" && user.Role != roles.Admin {
					t.Fatalf("backfilled user=%+v", user)
				}
				if user.Email == "retired@example.com" && (user.Role != "retired" || user.HasRole(roles.Names...)) {
					t.Fatalf("undeclared user=%+v", user)
				}
			}
			var mirror string
			if err := f.pool.QueryRow(t.Context(), `SELECT role FROM users WHERE email = 'old@example.com'`).Scan(&mirror); err != nil || mirror != roles.Admin {
				t.Fatalf("users.role = %q, %v", mirror, err)
			}
			if n, err := f.auth.BackfillRoles(t.Context()); err != nil || n != 0 {
				t.Fatalf("second backfill=%d, %v", n, err)
			}
		})
	}
}

func TestCreateUserInputValidation(t *testing.T) {
	t.Parallel()
	a := &Auth{roles: DefaultRoles()}
	for _, tc := range []struct{ name, email, password, want string }{
		{"email", "invalid", goodPassword, "email address is invalid"},
		{"short password", "user@example.com", "short", "password must have"},
		{"long password", "user@example.com", strings.Repeat("x", MaxPasswordLength+1), "password must have"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := a.CreateUser(t.Context(), tc.email, tc.password, a.roles.Default)
			if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "\nTry:") || strings.Contains(err.Error(), tc.password) {
				t.Fatalf("error=%v", err)
			}
		})
	}
}

func TestCreateUserDuplicateIsPrivate(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	const email = "existing@example.com"
	if _, err := f.auth.CreateUser(t.Context(), email, goodPassword, f.auth.roles.Default); err != nil {
		t.Fatal(err)
	}
	_, err := f.auth.CreateUser(t.Context(), email, goodPassword, f.auth.roles.Default)
	if err == nil || strings.Contains(err.Error(), email) || strings.Contains(err.Error(), "already") || strings.Contains(err.Error(), "duplicate") || !strings.Contains(err.Error(), "\nTry:") {
		t.Fatalf("error=%v", err)
	}
	users, err := f.auth.ListUsers(t.Context())
	if err != nil || len(users) != 1 {
		t.Fatalf("ListUsers=%+v, %v", users, err)
	}
}

// An empty role in a tenant that is not personal is the default role. It does
// not count as an administrator (ADR 0043 section 2.3).
func TestEmptyRolesNeverCountAsAdministrators(t *testing.T) {
	t.Parallel()
	roles := Roles{Names: []string{"owner", "cook"}, Admin: "owner", Default: "cook"}
	f := newFixture(t, WithRoles(roles))
	teamOf(t, f, map[string]string{"legacy@example.com": "", "admin@example.com": roles.Admin})
	if err := f.auth.SetRole(t.Context(), "admin@example.com", "cook"); !errors.Is(err, ErrLastAdmin) {
		t.Fatalf("demotion with empty legacy role = %v", err)
	}
	if err := f.auth.SetRole(t.Context(), "legacy@example.com", "cook"); err != nil {
		t.Fatalf("assigning an empty legacy role = %v", err)
	}
}

// The event of SetRole holds the resolved role of the membership before the
// change, not users.role (ADR 0043 sections 2.3, 4.1, and 4.17).
func TestSetRoleEventHasMembershipRole(t *testing.T) {
	t.Parallel()
	rec := &recorder{}
	f := newFixture(t, WithEvents(rec.sink))
	roles := f.auth.roles
	// users.role of each account is the admin role. The stored membership roles differ.
	team := teamOf(t, f, map[string]string{"boss@example.com": roles.Admin, "hand@example.com": roles.Default, "crew@example.com": ""})
	rec.take()
	for _, email := range []string{"hand@example.com", "crew@example.com"} {
		if err := f.auth.SetRole(t.Context(), email, roles.Admin); err != nil {
			t.Fatalf("SetRole %s: %v", email, err)
		}
		calls := rec.take()
		want := User{ID: f.userID(t, email), Email: email, Role: roles.Default, TenantID: team}
		if names(calls) != EventRoleChange || calls[0].User != want {
			t.Fatalf("events of SetRole %s = %+v, want one %s with %+v", email, calls, EventRoleChange, want)
		}
	}
}
