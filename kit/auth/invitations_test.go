package auth

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/stopyellingatme/spinup/kit/internal/packsql"
	"github.com/stopyellingatme/spinup/kit/mail"
)

// requestIDField matches the request ID in a problem body.
var requestIDField = regexp.MustCompile(`"request_id":"[^"]*"`)

// expiredAnswer returns the answer of the accept route to an expired token.
func (f *fixture) expiredAnswer(t *testing.T, tenant, inviter int64) *httptest.ResponseRecorder {
	t.Helper()
	token, id := f.insertInvitation(t, tenant, inviter, "expired@example.com", f.auth.roles.Default)
	exec(t, f.pool, `UPDATE invitations SET expires_at = created_at - interval '1 second' WHERE id = $1`, id)
	return f.accept(t, "", token, goodPassword)
}

// wantExpiredAnswer fails when rec is not the answer to an expired token: the
// same status, the same content type, and the same problem body except the
// request ID.
func wantExpiredAnswer(t *testing.T, what string, rec, expired *httptest.ResponseRecorder) {
	t.Helper()
	if expired.Code != http.StatusNotFound {
		t.Fatalf("the answer to an expired token: %d %s", expired.Code, expired.Body)
	}
	got := requestIDField.ReplaceAllString(rec.Body.String(), `"request_id":""`)
	want := requestIDField.ReplaceAllString(expired.Body.String(), `"request_id":""`)
	if rec.Code != expired.Code || rec.Header().Get("Content-Type") != expired.Header().Get("Content-Type") || got != want {
		t.Fatalf("%s: %d %s %s, want the answer to an expired token: %d %s %s", what,
			rec.Code, rec.Header().Get("Content-Type"), got, expired.Code, expired.Header().Get("Content-Type"), want)
	}
}

// TestAcceptRefusesTenantWithNoAdmin checks ADR 0043 section 4.12 for the
// accept path: the only admin of a tenant that is not personal sends an
// invitation with another role, then leaves as the last member. The accept
// then fails as for an expired token and makes no membership. An invitation
// with the admin role still works.
func TestAcceptRefusesTenantWithNoAdmin(t *testing.T) {
	t.Parallel()
	for _, leave := range []string{"go api", "route"} {
		t.Run(leave, func(t *testing.T) {
			t.Parallel()
			c := &mail.Capture{}
			f := teamFixture(t, c)
			roles := f.auth.roles
			w := newWorld(t, f)
			if _, err := f.auth.CreateUser(t.Context(), "fay@example.com", goodPassword, roles.Admin); err != nil {
				t.Fatal(err)
			}
			// cy is the only member and the only admin of tenant B.
			dee := f.invite(t, c, w.cy, map[string]string{"email": "dee@example.com"})
			fay := f.invite(t, c, w.cy, map[string]string{"email": "fay@example.com", "role": roles.Default})
			eve := f.invite(t, c, w.cy, map[string]string{"email": "eve@example.com", "role": roles.Admin})
			switch leave {
			case "go api":
				if err := f.auth.RemoveMember(t.Context(), w.b, "cy@example.com"); err != nil {
					t.Fatalf("the last admin leaves: %v", err)
				}
			default:
				if res := f.do(t, request{method: http.MethodDelete, path: memberPath(w.cyID), cookie: w.cy}); res.Code != http.StatusNoContent {
					t.Fatalf("the last admin leaves: %d %s", res.Code, res.Body)
				}
			}
			members := func() int64 {
				return queryInt(t, f.pool, `SELECT count(*) FROM memberships WHERE tenant_id = $1`, w.b)
			}
			if n := members(); n != 0 {
				t.Fatalf("members of tenant B after the leave = %d, want 0", n)
			}
			expired := f.expiredAnswer(t, w.a, w.anaID)

			// No session and no account: no account, no membership, no mark.
			wantExpiredAnswer(t, "accept with a new account", f.accept(t, "", dee, goodPassword), expired)
			if n := queryInt(t, f.pool, `SELECT count(*) FROM users WHERE email = 'dee@example.com'`); n != 0 {
				t.Fatal("a refused accept made an account")
			}
			// A session of the email of the invitation.
			_, cookie := f.login(t, "fay@example.com")
			wantExpiredAnswer(t, "accept with a session", f.accept(t, cookie, fay, ""), expired)
			if n := members(); n != 0 {
				t.Fatalf("members of tenant B after the refused accepts = %d, want 0", n)
			}
			if n := queryInt(t, f.pool, `SELECT count(*) FROM invitations WHERE tenant_id = $1 AND accepted_at IS NOT NULL`, w.b); n != 0 {
				t.Fatalf("accepted invitations of tenant B = %d, want 0", n)
			}

			// An invitation with the admin role still works, and then the others work.
			if res := f.accept(t, "", eve, goodPassword); res.Code != http.StatusCreated {
				t.Fatalf("accept with the admin role: %d %s", res.Code, res.Body)
			}
			if got := f.storedRole(t, w.b, "eve@example.com"); got != roles.Admin {
				t.Fatalf("role of eve in tenant B = %q, want %q", got, roles.Admin)
			}
			if res := f.accept(t, "", dee, goodPassword); res.Code != http.StatusCreated {
				t.Fatalf("accept after the admin joined: %d %s", res.Code, res.Body)
			}
			if n := members(); n != 2 {
				t.Fatalf("members of tenant B = %d, want 2", n)
			}
		})
	}
}

// TestAcceptInTenantWithAdmin checks that the admin check of the accept lets
// an invitation with another role into a tenant that has an admin.
func TestAcceptInTenantWithAdmin(t *testing.T) {
	t.Parallel()
	c := &mail.Capture{}
	f := teamFixture(t, c)
	roles := f.auth.roles
	w := newWorld(t, f)
	token := f.invite(t, c, w.ana, map[string]string{"email": "gil@example.com"})
	if res := f.accept(t, "", token, goodPassword); res.Code != http.StatusCreated {
		t.Fatalf("accept: %d %s", res.Code, res.Body)
	}
	if got := f.storedRole(t, w.a, "gil@example.com"); got != roles.Default {
		t.Fatalf("role of gil in tenant A = %q, want %q", got, roles.Default)
	}
	if _, err := f.auth.CreateUser(t.Context(), "hal@example.com", goodPassword, roles.Admin); err != nil {
		t.Fatal(err)
	}
	token = f.invite(t, c, w.ana, map[string]string{"email": "hal@example.com"})
	_, cookie := f.login(t, "hal@example.com")
	if res := f.accept(t, cookie, token, ""); res.Code != http.StatusOK {
		t.Fatalf("accept with a session: %d %s", res.Code, res.Body)
	}
	if got := f.storedRole(t, w.a, "hal@example.com"); got != roles.Default {
		t.Fatalf("role of hal in tenant A = %q, want %q", got, roles.Default)
	}
}

// TestInvitationWritesBindActor checks ADR 0043 section 3.4 and ADR 0025
// section 4 for the invitation routes: the trigger of invitations names the
// session user as the actor of a creation, a replacement, and a cancellation.
func TestInvitationWritesBindActor(t *testing.T) {
	t.Parallel()
	kit := packsql.Kit(t, "auth", "audit")
	delete(kit, "00003_password_resets.sql")
	delete(kit, "00004_oidc_identities.sql")
	c := &mail.Capture{}
	f := teamFixtureKit(t, kit, c)
	roles := f.auth.roles
	w := newWorld(t, f)
	// bo is a second admin of tenant A.
	exec(t, f.pool, `UPDATE memberships SET role = $3 WHERE tenant_id = $1 AND user_id = $2`, w.a, w.boID, roles.Admin)
	start := queryInt(t, f.pool, `SELECT coalesce(max(id), 0) FROM audit_events`)

	f.invite(t, c, w.ana, map[string]string{"email": "x@example.com"})
	f.invite(t, c, w.ana, map[string]string{"email": "x@example.com", "role": roles.Admin})
	id := queryInt(t, f.pool, `SELECT id FROM invitations WHERE email = 'x@example.com' AND accepted_at IS NULL`)
	if res := f.do(t, request{method: http.MethodDelete, path: fmt.Sprintf("/api/tenant/invitations/%d", id), cookie: w.bo}); res.Code != http.StatusNoContent {
		t.Fatalf("cancel: %d %s", res.Code, res.Body)
	}

	rows, err := f.pool.Query(t.Context(), `SELECT action, actor_kind, coalesce(actor_id, 0), coalesce(actor_email, ''), coalesce(source, ''),
    coalesce(request_id, '') <> '', coalesce(tenant_id, 0)
FROM audit_events WHERE table_name = 'invitations' AND id > $1 ORDER BY id`, start)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var action, kind, email, source string
		var actor, tenant int64
		var requestID bool
		if err := rows.Scan(&action, &kind, &actor, &email, &source, &requestID, &tenant); err != nil {
			t.Fatal(err)
		}
		got = append(got, fmt.Sprintf("%s %s %d %s %s %t %d", action, kind, actor, email, source, requestID, tenant))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	ana := fmt.Sprintf("user %d ana@example.com api true %d", w.anaID, w.a)
	bo := fmt.Sprintf("user %d bo@example.com api true %d", w.boID, w.a)
	want := []string{"create " + ana, "delete " + ana, "create " + ana, "delete " + bo}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("audit events of invitations:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}
