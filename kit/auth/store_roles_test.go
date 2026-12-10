package auth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stopyellingatme/spinup/kit/testkit"
)

func TestEffectiveRole(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, stored, admin, fallback, want string
	}{
		{"empty", "", "owner", "cook", "cook"},
		{"explicit", "owner", "owner", "cook", "owner"},
		{"undeclared", "retired", "owner", "cook", "retired"},
		{"empty with administrator default", "", "owner", "owner", ""},
		{"explicit administrator default", "owner", "owner", "owner", "owner"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			a := &Auth{roles: Roles{Names: []string{"owner", "cook"}, Admin: tc.admin, Default: tc.fallback}}
			if got := a.effectiveRole(tc.stored); got != tc.want {
				t.Errorf("effectiveRole(%q) = %q, want %q", tc.stored, got, tc.want)
			}
		})
	}
}

func TestSessionIncludesRole(t *testing.T) {
	t.Parallel()
	a := &Auth{}
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/session", nil)
	// A bearer request with no tenant reads no row, so the test needs no pool.
	ctx := context.WithValue(req.Context(), bearerContextKey, true)
	req = req.WithContext(context.WithValue(ctx, userContextKey, User{ID: 7, Email: "cook@example.com", Role: "cook"}))
	rec := httptest.NewRecorder()
	a.session(rec, req)
	if got := testkit.DecodeJSON[userResponse](t, rec); got.User.Role != "cook" || !strings.Contains(rec.Body.String(), `"role":"cook"`) {
		t.Fatalf("session = %s", rec.Body.String())
	}
}

func TestRoleStoreReads(t *testing.T) {
	t.Parallel()
	roles := Roles{Names: []string{"owner", "cook"}, Admin: "owner", Default: "cook"}
	f := newFixture(t, WithRoles(roles))
	// credentialsByEmail does not read users.role. The session takes the role
	// of the membership (ADR 0043 section 4.14).
	for _, stored := range []string{"", "cook", "owner", "retired"} {
		email := "user" + stored + "@example.com"
		var id int64
		if err := f.pool.QueryRow(t.Context(), `INSERT INTO users(email, password_hash, role, operator) VALUES ($1, 'test hash', $2, $3) RETURNING id`, email, stored, stored == "owner").Scan(&id); err != nil {
			t.Fatal(err)
		}
		credential, _, hash, found, err := f.auth.credentialsByEmail(t.Context(), email)
		want := User{ID: id, Email: email, Operator: stored == "owner"}
		if err != nil || !found || credential != want || hash != "test hash" {
			t.Fatalf("credentialsByEmail: user=%+v hash=%q found=%v error=%v", credential, hash, found, err)
		}
	}
}

func TestOIDCCustomRoles(t *testing.T) {
	t.Parallel()
	for _, roles := range []Roles{DefaultRoles(), {Names: []string{"owner", "cook"}, Admin: "owner", Default: "cook"}} {
		t.Run(roles.Admin, func(t *testing.T) {
			t.Parallel()
			f := oidcDBFixture(t, WithRoles(roles))
			user, _, err := f.auth.oidcUser(t.Context(), "test", "subject", "person@example.com", true)
			// A new account is the administrator of its personal tenant (ADR 0043 section 4.6).
			if err != nil || user.Role != roles.Admin {
				t.Fatalf("create=%+v, %v", user, err)
			}
			var stored, member string
			if err := f.pool.QueryRow(t.Context(), `SELECT u.role, m.role FROM users u JOIN memberships m ON m.user_id = u.id WHERE u.id=$1`, user.ID).Scan(&stored, &member); err != nil || stored != "" || member != roles.Admin {
				t.Fatalf("stored role=%q, membership role=%q, %v", stored, member, err)
			}
			// The identity and users tables both have email columns.
			joined, _, err := f.auth.oidcUser(t.Context(), "test", "subject", "changed@example.com", true)
			if err != nil || joined.ID != user.ID || joined.Email != user.Email || joined.Role != roles.Admin {
				t.Fatalf("join=%+v, %v", joined, err)
			}
		})
	}
}
