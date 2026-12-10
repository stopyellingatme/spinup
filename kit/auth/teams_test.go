package auth

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/stopyellingatme/spinup/kit/db"
	"github.com/stopyellingatme/spinup/kit/httpx"
	"github.com/stopyellingatme/spinup/kit/internal/packsql"
	"github.com/stopyellingatme/spinup/kit/mail"
	"github.com/stopyellingatme/spinup/kit/testkit"
)

// inviteTemplates are the invitation templates of the auth pack.
var inviteTemplates = os.DirFS("../../internal/templates/packs/auth/files/api/internal/mail/templates")

const inviteURL = "https://app.example/invite"

func inviteOptions(m mail.Mailer) []TeamOption {
	return []TeamOption{WithTeamMailer(m), WithTeamFrom("app@example.com"), WithInviteURL(inviteURL), WithInviteTemplates(inviteTemplates)}
}

// teamFixture is a fixture with the team routes. A nil mailer gives TeamRoutes no option.
func teamFixture(t *testing.T, m mail.Mailer, opts ...Option) *fixture {
	t.Helper()
	return teamFixtureKit(t, coreKit(t), m, opts...)
}

// teamFixtureKit is teamFixture on a database with the kit migrations kit.
func teamFixtureKit(t *testing.T, kit fstest.MapFS, m mail.Mailer, opts ...Option) *fixture {
	t.Helper()
	f := newFixtureKit(t, kit, opts...)
	mux := http.NewServeMux()
	f.auth.Routes(mux)
	var team []TeamOption
	if m != nil {
		team = inviteOptions(m)
	}
	if err := f.auth.TeamRoutes(mux, team...); err != nil {
		t.Fatal(err)
	}
	f.handler = httpx.Chain(mux, httpx.RequestID(), f.auth.Middleware())
	return f
}

// world holds tenant A with the admin ana and the member bo, and tenant B with
// the admin cy. Each cookie is a session in the team tenant of its user.
type world struct {
	a, b              int64
	anaID, boID, cyID int64
	ana, bo, cy       string
}

// newWorld makes the accounts with CreateUser, so it works in each registration mode.
func newWorld(t *testing.T, f *fixture) world {
	t.Helper()
	roles := f.auth.roles
	w := world{a: f.newTeam(t, "Team A"), b: f.newTeam(t, "Team B")}
	for _, u := range []struct {
		email  string
		tenant int64
		role   string
		id     *int64
		cookie *string
	}{
		{"ana@example.com", w.a, roles.Admin, &w.anaID, &w.ana},
		{"bo@example.com", w.a, roles.Default, &w.boID, &w.bo},
		{"cy@example.com", w.b, roles.Admin, &w.cyID, &w.cy},
	} {
		user, err := f.auth.CreateUser(t.Context(), u.email, goodPassword, roles.Admin)
		if err != nil {
			t.Fatal(err)
		}
		*u.id = user.ID
		exec(t, f.pool, `INSERT INTO memberships (tenant_id, user_id, role) VALUES ($1, $2, $3)`, u.tenant, user.ID, u.role)
		_, cookie := f.login(t, u.email)
		*u.cookie = f.enter(t, cookie, u.tenant)
	}
	return w
}

// enter switches the session to tenant and returns the new session cookie.
func (f *fixture) enter(t *testing.T, cookie string, tenant int64) string {
	t.Helper()
	res := f.switchTenant(t, cookie, map[string]any{"tenant_id": tenant})
	if res.Code != http.StatusOK || sessionCookie(res) == nil {
		t.Fatalf("switch to %d: %d %s", tenant, res.Code, res.Body)
	}
	return sessionCookie(res).Value
}

func memberPath(id int64) string { return fmt.Sprintf("/api/tenant/members/%d", id) }

// wantProblem fails when rec is not a problem with status and, when detail is
// not empty, that detail.
func wantProblem(t *testing.T, what string, rec *httptest.ResponseRecorder, status int, detail string) {
	t.Helper()
	if rec.Code != status {
		t.Fatalf("%s: status %d, want %d: %s", what, rec.Code, status, rec.Body)
	}
	if p := problemOf(t, rec); detail != "" && p.Detail != detail {
		t.Fatalf("%s: detail %q, want %q", what, p.Detail, detail)
	}
}

type membersBody struct {
	Members []struct {
		UserID int64  `json:"user_id"`
		Email  string `json:"email"`
		Role   string `json:"role"`
	} `json:"members"`
	Roles     []string `json:"roles"`
	CanManage bool     `json:"can_manage"`
	CanInvite bool     `json:"can_invite"`
}

type invitationsBody struct {
	Invitations []struct {
		ID        int64     `json:"id"`
		Email     string    `json:"email"`
		Role      string    `json:"role"`
		ExpiresAt time.Time `json:"expires_at"`
	} `json:"invitations"`
}

type sessionBodyJSON struct {
	User    User         `json:"user"`
	Tenant  *Tenant      `json:"tenant"`
	Tenants []Membership `json:"tenants"`
}

var tokenInLink = regexp.MustCompile(regexp.QuoteMeta(inviteURL) + `#([A-Za-z0-9_-]{43})`)

// lastToken returns the token of the last invitation mail to email.
func lastToken(t *testing.T, c *mail.Capture, email string) string {
	t.Helper()
	msgs := c.Messages()
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].To != email {
			continue
		}
		m := tokenInLink.FindStringSubmatch(msgs[i].Text)
		if m == nil || !strings.Contains(msgs[i].HTML, m[1]) {
			t.Fatalf("mail to %s has no invitation link: %+v", email, msgs[i])
		}
		return m[1]
	}
	t.Fatalf("no invitation mail to %s", email)
	return ""
}

// invite sends an invitation as the user of cookie and returns the token of its mail.
func (f *fixture) invite(t *testing.T, c *mail.Capture, cookie string, body map[string]string) string {
	t.Helper()
	rec := f.do(t, request{method: http.MethodPost, path: "/api/tenant/invitations", body: body, cookie: cookie})
	if rec.Code != http.StatusCreated {
		t.Fatalf("invite %v: %d %s", body, rec.Code, rec.Body)
	}
	email, _ := normalizeEmail(body["email"])
	return lastToken(t, c, email)
}

func (f *fixture) lookup(t *testing.T, token string) *httptest.ResponseRecorder {
	t.Helper()
	return f.do(t, request{method: http.MethodPost, path: pathInviteLookup, body: map[string]string{"token": token}})
}

func (f *fixture) accept(t *testing.T, cookie, token, password string) *httptest.ResponseRecorder {
	t.Helper()
	body := map[string]string{"token": token}
	if password != "" {
		body["password"] = password
	}
	return f.do(t, request{method: http.MethodPost, path: pathInviteAccept, body: body, cookie: cookie})
}

// insertInvitation stores an invitation of tenant and returns its token and ID.
func (f *fixture) insertInvitation(t *testing.T, tenant, inviter int64, email, role string) (string, int64) {
	t.Helper()
	token, digest := newInviteToken()
	now := f.clock.Now()
	id := queryInt(t, f.pool, `INSERT INTO invitations (tenant_id, email, role, token_hash, invited_by, created_at, expires_at)
VALUES ($1, $2, $3, $4, $5, $6, $7) RETURNING id`, tenant, email, role, digest, inviter, now, now.Add(InvitationLifetime))
	return token, id
}

func TestTeamRoutesStartChecks(t *testing.T) {
	t.Parallel()
	c := &mail.Capture{}
	broken := fstest.MapFS{"invitation.subject.tmpl": {Data: []byte("Join")}, "invitation.txt.tmpl": {Data: []byte("{{.Missing}}")}, "invitation.html.tmpl": {Data: []byte("<p>x</p>")}}
	for _, tc := range []struct {
		name string
		opts []TeamOption
		want string
	}{
		{"no URL", []TeamOption{WithTeamMailer(c), WithTeamFrom("app@example.com"), WithInviteTemplates(inviteTemplates)}, "invite URL"},
		{"URL with a fragment", []TeamOption{WithTeamMailer(c), WithTeamFrom("app@example.com"), WithInviteURL(inviteURL + "#x"), WithInviteTemplates(inviteTemplates)}, "invite URL"},
		{"URL with a query", []TeamOption{WithTeamMailer(c), WithTeamFrom("app@example.com"), WithInviteURL(inviteURL + "?x=1"), WithInviteTemplates(inviteTemplates)}, "invite URL"},
		{"no sender", []TeamOption{WithTeamMailer(c), WithInviteURL(inviteURL), WithInviteTemplates(inviteTemplates)}, "sender"},
		{"no templates", []TeamOption{WithTeamMailer(c), WithTeamFrom("app@example.com"), WithInviteURL(inviteURL)}, "templates"},
		{"broken templates", []TeamOption{WithTeamMailer(c), WithTeamFrom("app@example.com"), WithInviteURL(inviteURL), WithInviteTemplates(broken)}, "invitation.txt.tmpl"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := (&Auth{}).TeamRoutes(http.NewServeMux(), tc.opts...)
			if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "\nTry:") {
				t.Fatalf("TeamRoutes = %v, want an error about %s with a Try line", err, tc.want)
			}
		})
	}
	for name, opts := range map[string][]TeamOption{"no mailer": nil, "mailer": inviteOptions(c)} {
		mux := http.NewServeMux()
		if err := (&Auth{}).TeamRoutes(mux, opts...); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		for _, route := range []string{"PUT /api/tenant", "GET /api/tenant/members", "PUT /api/tenant/members/1", "DELETE /api/tenant/members/1",
			"GET /api/tenant/invitations", "POST /api/tenant/invitations", "DELETE /api/tenant/invitations/1", "POST " + pathInviteLookup, "POST " + pathInviteAccept} {
			method, path, _ := strings.Cut(route, " ")
			if _, pattern := mux.Handler(httptest.NewRequestWithContext(t.Context(), method, path, nil)); pattern == "" {
				t.Errorf("%s: no handler for %s", name, route)
			}
		}
	}
}

func TestInvitationLifetime(t *testing.T) {
	t.Parallel()
	if InvitationLifetime != 7*24*time.Hour {
		t.Fatalf("InvitationLifetime = %s, want 7 days", InvitationLifetime)
	}
	token, digest := newInviteToken()
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if sum := sha256.Sum256(raw); err != nil || len(raw) != 32 || string(sum[:]) != string(digest) {
		t.Fatalf("token %q has %d bytes (%v), or the digest is not its SHA-256 hash", token, len(raw), err)
	}
	if again, ok := inviteDigest(token); !ok || string(again) != string(digest) {
		t.Fatal("inviteDigest does not match newInviteToken")
	}
	for _, bad := range []string{"", "abc", token + "A", strings.Repeat("=", 43)} {
		if _, ok := inviteDigest(bad); ok {
			t.Errorf("inviteDigest(%q) is valid", bad)
		}
	}
}

func TestTeamRoutesWithoutMailer(t *testing.T) {
	t.Parallel()
	f := teamFixture(t, nil)
	w := newWorld(t, f)
	rec := f.do(t, request{method: http.MethodPost, path: "/api/tenant/invitations", body: map[string]string{"email": "dee@example.com"}, cookie: w.ana})
	wantProblem(t, "invite with no mailer", rec, http.StatusNotImplemented, noMailerDetail)
	if n := queryInt(t, f.pool, `SELECT count(*) FROM invitations`); n != 0 {
		t.Fatalf("invitations after a 501 = %d, want 0", n)
	}
	members := f.do(t, request{method: http.MethodGet, path: "/api/tenant/members", cookie: w.ana})
	if body := testkit.DecodeJSON[membersBody](t, members); !body.CanManage || body.CanInvite {
		t.Fatalf("members with no mailer = %s, want can_manage and no can_invite", members.Body)
	}
	// A row from before the mailer was removed still works.
	token, _ := f.insertInvitation(t, w.a, w.anaID, "dee@example.com", f.auth.roles.Default)
	list := f.do(t, request{method: http.MethodGet, path: "/api/tenant/invitations", cookie: w.ana})
	if body := testkit.DecodeJSON[invitationsBody](t, list); list.Code != http.StatusOK || len(body.Invitations) != 1 || body.Invitations[0].Email != "dee@example.com" {
		t.Fatalf("list: %d %s", list.Code, list.Body)
	}
	if rec := f.lookup(t, token); rec.Code != http.StatusOK {
		t.Fatalf("lookup: %d %s", rec.Code, rec.Body)
	}
	if rec := f.accept(t, "", token, goodPassword); rec.Code != http.StatusCreated {
		t.Fatalf("accept: %d %s", rec.Code, rec.Body)
	}
	_, id := f.insertInvitation(t, w.a, w.anaID, "eli@example.com", f.auth.roles.Default)
	if rec := f.do(t, request{method: http.MethodDelete, path: fmt.Sprintf("/api/tenant/invitations/%d", id), cookie: w.ana}); rec.Code != http.StatusNoContent {
		t.Fatalf("delete: %d %s", rec.Code, rec.Body)
	}
}

func TestMemberRoutes(t *testing.T) {
	t.Parallel()
	f := teamFixture(t, &mail.Capture{})
	roles := f.auth.roles
	w := newWorld(t, f)
	put := func(cookie, path string, body any) *httptest.ResponseRecorder {
		t.Helper()
		return f.do(t, request{method: http.MethodPut, path: path, body: body, cookie: cookie})
	}
	del := func(cookie, path string) *httptest.ResponseRecorder {
		t.Helper()
		return f.do(t, request{method: http.MethodDelete, path: path, cookie: cookie})
	}
	list := func(cookie string) membersBody {
		t.Helper()
		rec := f.do(t, request{method: http.MethodGet, path: "/api/tenant/members", cookie: cookie})
		if rec.Code != http.StatusOK {
			t.Fatalf("members: %d %s", rec.Code, rec.Body)
		}
		return testkit.DecodeJSON[membersBody](t, rec)
	}

	t.Run("rename", func(t *testing.T) {
		rec := put(w.ana, "/api/tenant", map[string]string{"name": "  Renamed  "})
		got := testkit.DecodeJSON[struct {
			Tenant Tenant `json:"tenant"`
		}](t, rec)
		if rec.Code != http.StatusOK || got.Tenant != (Tenant{ID: w.a, Name: "Renamed"}) {
			t.Fatalf("rename: %d %s", rec.Code, rec.Body)
		}
		wantProblem(t, "rename by the default role", put(w.bo, "/api/tenant", map[string]string{"name": "Mine"}), http.StatusForbidden, "")
		for _, name := range []string{"", "   ", "a\nb", strings.Repeat("x", maxEmailLength+1)} {
			if rec := put(w.ana, "/api/tenant", map[string]string{"name": name}); rec.Code != http.StatusUnprocessableEntity || fieldNames(problemOf(t, rec)) != "name" {
				t.Fatalf("rename to %q: %d %s", name, rec.Code, rec.Body)
			}
		}
		if rec := put("", "/api/tenant", map[string]string{"name": "x"}); rec.Code != http.StatusUnauthorized {
			t.Fatalf("rename with no session: %d", rec.Code)
		}
	})

	t.Run("list", func(t *testing.T) {
		got := list(w.bo)
		var emails []string
		for _, m := range got.Members {
			emails = append(emails, m.Email+":"+m.Role)
		}
		if strings.Join(emails, ",") != "ana@example.com:"+roles.Admin+",bo@example.com:"+roles.Default ||
			!slices.Equal(got.Roles, roles.Names) || got.CanManage || got.CanInvite {
			t.Fatalf("members for bo = %+v", got)
		}
		if got := list(w.ana); !got.CanManage || !got.CanInvite {
			t.Fatalf("members for ana = %+v, want can_manage and can_invite", got)
		}
		// AdminB sees only tenant B.
		if got := list(w.cy); len(got.Members) != 1 || got.Members[0].Email != "cy@example.com" {
			t.Fatalf("members for cy = %+v", got)
		}
	})

	t.Run("role", func(t *testing.T) {
		rec := put(w.ana, memberPath(w.boID), map[string]string{"role": roles.Admin})
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"role":"`+roles.Admin+`"`) || f.storedRole(t, w.a, "bo@example.com") != roles.Admin {
			t.Fatalf("promote: %d %s", rec.Code, rec.Body)
		}
		if rec := put(w.ana, memberPath(w.boID), map[string]string{"role": roles.Default}); rec.Code != http.StatusOK {
			t.Fatalf("demote: %d %s", rec.Code, rec.Body)
		}
		if rec := put(w.ana, memberPath(w.boID), map[string]string{"role": "boss"}); rec.Code != http.StatusUnprocessableEntity || fieldNames(problemOf(t, rec)) != "role" {
			t.Fatalf("undeclared role: %d %s", rec.Code, rec.Body)
		}
		wantProblem(t, "demote the last admin", put(w.ana, memberPath(w.anaID), map[string]string{"role": roles.Default}), http.StatusConflict, "")
		wantProblem(t, "role by the default role", put(w.bo, memberPath(w.boID), map[string]string{"role": roles.Admin}), http.StatusForbidden, "")
		wantProblem(t, "role of a user of another tenant", put(w.ana, memberPath(w.cyID), map[string]string{"role": roles.Default}), http.StatusNotFound, noMemberDetail)
		wantProblem(t, "role of an unknown user", put(w.ana, memberPath(999999), map[string]string{"role": roles.Default}), http.StatusNotFound, noMemberDetail)
		wantProblem(t, "role with a bad ID", put(w.ana, "/api/tenant/members/x", map[string]string{"role": roles.Default}), http.StatusNotFound, noMemberDetail)
		// AdminB cannot change a member of tenant A.
		wantProblem(t, "AdminB changes a member of A", put(w.cy, memberPath(w.boID), map[string]string{"role": roles.Admin}), http.StatusNotFound, noMemberDetail)
		if f.storedRole(t, w.a, "bo@example.com") != roles.Default {
			t.Fatal("AdminB changed a member of tenant A")
		}
	})

	t.Run("remove", func(t *testing.T) {
		wantProblem(t, "AdminB removes a member of A", del(w.cy, memberPath(w.boID)), http.StatusNotFound, noMemberDetail)
		wantProblem(t, "remove the last admin", del(w.ana, memberPath(w.anaID)), http.StatusConflict, "")
		wantProblem(t, "the default role removes another member", del(w.bo, memberPath(w.anaID)), http.StatusForbidden, "")
		if rec := del(w.bo, memberPath(w.boID)); rec.Code != http.StatusNoContent {
			t.Fatalf("leave: %d %s", rec.Code, rec.Body)
		}
		exec(t, f.pool, `INSERT INTO memberships (tenant_id, user_id, role) VALUES ($1, $2, $3)`, w.a, w.boID, roles.Default)
		if rec := del(w.ana, memberPath(w.boID)); rec.Code != http.StatusNoContent || f.storedRole(t, w.a, "bo@example.com") != "-" {
			t.Fatalf("remove: %d %s", rec.Code, rec.Body)
		}
		// A second admin in the personal tenant of ana: ana cannot leave it.
		personal, _ := f.personalTenant(t, w.anaID)
		exec(t, f.pool, `INSERT INTO memberships (tenant_id, user_id, role) VALUES ($1, $2, $3)`, personal, w.cyID, roles.Admin)
		_, cookie := f.login(t, "ana@example.com")
		wantProblem(t, "leave the personal tenant", del(cookie, memberPath(w.anaID)), http.StatusConflict,
			"A member cannot leave the own personal tenant. Try: keep this membership.")
	})
}

// A request with an API key gets 403 on each route under /api/tenant, and the
// session body that belongs to the key.
func TestTeamRoutesWithKey(t *testing.T) {
	t.Parallel()
	var key User
	f := teamFixture(t, &mail.Capture{}, WithBearer(fakeBearer(func(ctx context.Context, _ string) (context.Context, User, error) {
		return ctx, key, nil
	})))
	w := newWorld(t, f)
	exec(t, f.pool, `INSERT INTO memberships (tenant_id, user_id, role) VALUES ($1, $2, $3)`, w.b, w.anaID, f.auth.roles.Admin)
	// The fake key is a key of tenant A with the role staff. Its maker ana is also an admin of tenant B.
	key = User{ID: w.anaID, Role: "staff", TenantID: w.a}
	bearer := map[string]string{"Authorization": "Bearer key"}
	for _, route := range []struct{ method, path string }{
		{http.MethodPut, "/api/tenant"}, {http.MethodGet, "/api/tenant/members"}, {http.MethodPut, memberPath(w.boID)},
		{http.MethodDelete, memberPath(w.boID)}, {http.MethodGet, "/api/tenant/invitations"}, {http.MethodPost, "/api/tenant/invitations"},
		{http.MethodDelete, "/api/tenant/invitations/1"},
	} {
		rec := f.do(t, request{method: route.method, path: route.path, body: map[string]string{}, headers: bearer})
		wantProblem(t, route.method+" "+route.path+" with a key", rec, http.StatusForbidden, "")
	}
	tracer := f.traced(t)
	rec := f.do(t, request{method: http.MethodGet, path: "/api/session", headers: bearer})
	if rec.Code != http.StatusOK {
		t.Fatalf("session with a key: %d %s", rec.Code, rec.Body)
	}
	got := testkit.DecodeJSON[sessionBodyJSON](t, rec)
	want := []Membership{{Tenant: Tenant{ID: w.a, Name: "Team A"}, Role: "staff"}}
	if got.User.Email != "" || got.Tenant == nil || *got.Tenant != want[0].Tenant || !slices.Equal(got.Tenants, want) {
		t.Fatalf("session with a key = %s", rec.Body)
	}
	if strings.Contains(rec.Body.String(), "Team B") || strings.Contains(rec.Body.String(), "ana@example.com") {
		t.Fatalf("session with a key names another tenant or the maker: %s", rec.Body)
	}
	for _, sql := range tracer.take() {
		if strings.Contains(sql, "memberships") {
			t.Fatalf("the session of a key read a membership: %s", sql)
		}
	}
}

// GET /api/session and POST /api/session/tenant answer with the active tenant
// and the memberships in the order of ADR 0043 section 4.5.
func TestSessionTenants(t *testing.T) {
	t.Parallel()
	f := teamFixture(t, nil)
	roles := f.auth.roles
	w := newWorld(t, f)
	exec(t, f.pool, `INSERT INTO memberships (tenant_id, user_id, role, created_at) VALUES ($1, $2, $3, now() - interval '1 day')`, w.b, w.anaID, roles.Default)
	personal, _ := f.personalTenant(t, w.anaID)
	rec := f.do(t, request{method: http.MethodGet, path: "/api/session", cookie: w.ana})
	got := testkit.DecodeJSON[sessionBodyJSON](t, rec)
	wantList := []Membership{
		{Tenant: Tenant{ID: personal, Name: "ana@example.com", Personal: true}, Role: roles.Admin},
		{Tenant: Tenant{ID: w.b, Name: "Team B"}, Role: roles.Default},
		{Tenant: Tenant{ID: w.a, Name: "Team A"}, Role: roles.Admin},
	}
	if rec.Code != http.StatusOK || got.User.TenantID != w.a || got.Tenant == nil || *got.Tenant != (Tenant{ID: w.a, Name: "Team A"}) || !slices.Equal(got.Tenants, wantList) {
		t.Fatalf("session = %d %s", rec.Code, rec.Body)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil || raw["tenant"] == nil || raw["tenants"] == nil {
		t.Fatalf("session body = %s, want the keys tenant and tenants", rec.Body)
	}
	res := f.switchTenant(t, w.ana, map[string]any{"tenant_id": personal})
	switched := testkit.DecodeJSON[sessionBodyJSON](t, res)
	if res.Code != http.StatusOK || switched.Tenant == nil || switched.Tenant.ID != personal || !slices.Equal(switched.Tenants, wantList) {
		t.Fatalf("switch = %d %s", res.Code, res.Body)
	}
}

// The DO block of 00018 and the block of audit 00013 attach the triggers of
// invitations in both orders (ADR 0043 section 3.4).
func TestInvitationsMigrationTriggers(t *testing.T) {
	t.Parallel()
	requireDB(t)
	const want = "invitations_audit,invitations_audit_truncate,memberships_audit,memberships_audit_truncate"
	for _, order := range []string{"audit first", "invitations first"} {
		t.Run(order, func(t *testing.T) {
			t.Parallel()
			all := packsql.Kit(t, "auth", "audit")
			first := packsql.Kit(t, "auth", "audit")
			if order == "invitations first" {
				first = packsql.Kit(t, "auth")
			}
			pool := testkit.DBWithMigrations(t, fstest.MapFS{}, testkit.WithKitMigrations(first))
			if order == "invitations first" {
				if n := queryInt(t, pool, `SELECT count(*) FROM pg_trigger WHERE tgrelid = to_regclass('invitations') AND NOT tgisinternal`); n != 0 {
					t.Fatalf("triggers of invitations with no audit module = %d, want 0", n)
				}
				m, err := db.NewMigrator(testkit.URL(t, pool), fstest.MapFS{}, db.WithKitMigrations(all), db.WithOutput(io.Discard))
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = m.Close() })
				if err := m.KitUp(t.Context()); err != nil {
					t.Fatalf("audit after 00018: %v", err)
				}
			}
			var got string
			if err := pool.QueryRow(t.Context(), `SELECT string_agg(tgname, ',' ORDER BY tgname) FROM pg_trigger
WHERE tgrelid IN (to_regclass('invitations'), to_regclass('memberships')) AND NOT tgisinternal`).Scan(&got); err != nil || got != want {
				t.Fatalf("triggers = %q (%v), want %s", got, err, want)
			}
			var def string
			if err := pool.QueryRow(t.Context(), `SELECT pg_get_triggerdef(oid) FROM pg_trigger WHERE tgname = 'invitations_audit'`).Scan(&def); err != nil ||
				!strings.Contains(def, "AFTER INSERT OR DELETE OR UPDATE") || !strings.Contains(def, "audit_row_change('', 'id', 'token_hash')") {
				t.Fatalf("invitations_audit = %q (%v)", def, err)
			}
			// The DO block of 00018 runs again with no error on triggers that exist.
			if _, err := pool.Exec(t.Context(), doBlock(t, all["00018_invitations.sql"])); err != nil {
				t.Fatalf("the DO block of 00018 on existing triggers: %v", err)
			}
		})
	}
}

// doBlock returns the statement between the goose StatementBegin and StatementEnd lines of file.
func doBlock(t *testing.T, file *fstest.MapFile) string {
	t.Helper()
	_, rest, ok := strings.Cut(string(file.Data), "-- +goose StatementBegin\n")
	block, _, ok2 := strings.Cut(rest, "-- +goose StatementEnd")
	if !ok || !ok2 {
		t.Fatal("00018 has no DO block")
	}
	return block
}

func TestInvite(t *testing.T) {
	t.Parallel()
	c := &mail.Capture{}
	rec := &recorder{}
	f := teamFixture(t, c, WithEvents(rec.sink))
	roles := f.auth.roles
	w := newWorld(t, f)
	rec.take()
	post := func(cookie string, body any) *httptest.ResponseRecorder {
		t.Helper()
		return f.do(t, request{method: http.MethodPost, path: "/api/tenant/invitations", body: body, cookie: cookie})
	}

	res := post(w.ana, map[string]string{"email": "  Dee@Example.COM "})
	sent := testkit.DecodeJSON[struct {
		Invitation struct {
			ID        int64     `json:"id"`
			Email     string    `json:"email"`
			Role      string    `json:"role"`
			ExpiresAt time.Time `json:"expires_at"`
		} `json:"invitation"`
	}](t, res).Invitation
	now := f.clock.Now()
	if res.Code != http.StatusCreated || sent.Email != "dee@example.com" || sent.Role != roles.Default || !sent.ExpiresAt.Equal(now.Add(InvitationLifetime)) {
		t.Fatalf("invite: %d %s", res.Code, res.Body)
	}
	first := lastToken(t, c, "dee@example.com")
	msg := c.Messages()[len(c.Messages())-1]
	if msg.From != "app@example.com" || !strings.Contains(msg.Text, "ana@example.com") || !strings.Contains(msg.Text, "Team A") {
		t.Fatalf("mail = %+v", msg)
	}
	digest, _ := inviteDigest(first)
	var email, role string
	var hash []byte
	var expires time.Time
	if err := f.pool.QueryRow(t.Context(), `SELECT email, role, token_hash, expires_at FROM invitations WHERE id = $1`, sent.ID).Scan(&email, &role, &hash, &expires); err != nil ||
		email != "dee@example.com" || role != roles.Default || string(hash) != string(digest) || !expires.Equal(now.Add(InvitationLifetime)) {
		t.Fatalf("stored invitation = %q %q %x %s (%v)", email, role, hash, expires, err)
	}
	if strings.Contains(res.Body.String(), first) {
		t.Fatal("the answer holds the token")
	}
	calls := rec.take()
	if names(calls) != EventInvitationSend || calls[0].User.ID != w.anaID || calls[0].User.TenantID != w.a || !calls[0].onPool {
		t.Fatalf("events = %+v, want one %s of ana in tenant A", calls, EventInvitationSend)
	}

	// A second invitation for the same email replaces the first one.
	second := f.invite(t, c, w.ana, map[string]string{"email": "dee@example.com", "role": roles.Admin})
	if rec := f.lookup(t, first); rec.Code != http.StatusNotFound {
		t.Fatalf("lookup of the replaced token: %d", rec.Code)
	}
	if rec := f.lookup(t, second); rec.Code != http.StatusOK {
		t.Fatalf("lookup of the new token: %d %s", rec.Code, rec.Body)
	}
	if n := queryInt(t, f.pool, `SELECT count(*) FROM invitations WHERE email = 'dee@example.com'`); n != 1 {
		t.Fatalf("invitations of dee = %d, want 1", n)
	}

	if rec := post(w.ana, map[string]string{"email": "eli@example.com", "role": "boss"}); rec.Code != http.StatusUnprocessableEntity || fieldNames(problemOf(t, rec)) != "role" {
		t.Fatalf("undeclared role: %d %s", rec.Code, rec.Body)
	}
	if rec := post(w.ana, map[string]string{"email": "not an email"}); rec.Code != http.StatusUnprocessableEntity || fieldNames(problemOf(t, rec)) != "email" {
		t.Fatalf("bad email: %d %s", rec.Code, rec.Body)
	}
	wantProblem(t, "invite a member", post(w.ana, map[string]string{"email": "BO@example.com"}), http.StatusConflict, "")
	wantProblem(t, "invite by the default role", post(w.bo, map[string]string{"email": "eli@example.com"}), http.StatusForbidden, "")
	if n := queryInt(t, f.pool, `SELECT count(*) FROM invitations`); n != 1 {
		t.Fatalf("invitations after the refused calls = %d, want 1", n)
	}

	// A failed mail stores no row.
	failing := teamFixture(t, failMailer{})
	fw := newWorld(t, failing)
	if rec := failing.do(t, request{method: http.MethodPost, path: "/api/tenant/invitations", body: map[string]string{"email": "dee@example.com"}, cookie: fw.ana}); rec.Code != http.StatusInternalServerError {
		t.Fatalf("invite with a failing mailer: %d %s", rec.Code, rec.Body)
	}
	if n := queryInt(t, failing.pool, `SELECT count(*) FROM invitations`); n != 0 {
		t.Fatalf("invitations after a failed mail = %d, want 0", n)
	}

	// The list and the delete act on the active tenant only.
	list := func(cookie string) invitationsBody {
		t.Helper()
		rec := f.do(t, request{method: http.MethodGet, path: "/api/tenant/invitations", cookie: cookie})
		if rec.Code != http.StatusOK {
			t.Fatalf("list: %d %s", rec.Code, rec.Body)
		}
		return testkit.DecodeJSON[invitationsBody](t, rec)
	}
	got := list(w.ana)
	if len(got.Invitations) != 1 || got.Invitations[0].Email != "dee@example.com" || got.Invitations[0].Role != roles.Admin {
		t.Fatalf("list for ana = %+v", got)
	}
	if got := list(w.cy); len(got.Invitations) != 0 {
		t.Fatalf("list for AdminB = %+v, want none", got)
	}
	wantProblem(t, "list by the default role", f.do(t, request{method: http.MethodGet, path: "/api/tenant/invitations", cookie: w.bo}), http.StatusForbidden, "")
	path := fmt.Sprintf("/api/tenant/invitations/%d", got.Invitations[0].ID)
	wantProblem(t, "AdminB deletes an invitation of A", f.do(t, request{method: http.MethodDelete, path: path, cookie: w.cy}), http.StatusNotFound, "")
	if rec := f.do(t, request{method: http.MethodDelete, path: path, cookie: w.ana}); rec.Code != http.StatusNoContent {
		t.Fatalf("delete: %d %s", rec.Code, rec.Body)
	}
	if rec := f.lookup(t, second); rec.Code != http.StatusNotFound {
		t.Fatalf("lookup after the delete: %d", rec.Code)
	}
	wantProblem(t, "delete again", f.do(t, request{method: http.MethodDelete, path: path, cookie: w.ana}), http.StatusNotFound, "")
}

type failMailer struct{}

func (failMailer) Send(context.Context, mail.Message) error {
	return fmt.Errorf("smtp down\nTry: check the mail server")
}

func TestInvitationLookup(t *testing.T) {
	t.Parallel()
	c := &mail.Capture{}
	f := teamFixture(t, c)
	roles := f.auth.roles
	w := newWorld(t, f)
	if _, err := f.auth.CreateUser(t.Context(), "zed@example.com", goodPassword, roles.Admin); err != nil {
		t.Fatal(err)
	}
	for email, exists := range map[string]bool{"dee@example.com": false, "zed@example.com": true} {
		token := f.invite(t, c, w.ana, map[string]string{"email": email})
		rec := f.lookup(t, token)
		got := testkit.DecodeJSON[map[string]any](t, rec)
		want := map[string]any{"email": email, "tenant_name": "Team A", "role": roles.Default, "account_exists": exists}
		if rec.Code != http.StatusOK || fmt.Sprint(got) != fmt.Sprint(want) {
			t.Fatalf("lookup of %s = %d %s", email, rec.Code, rec.Body)
		}
	}
	unknown, _ := newInviteToken()
	for name, token := range map[string]string{"unknown": unknown, "malformed": "abc", "empty": ""} {
		wantProblem(t, "lookup of an "+name+" token", f.lookup(t, token), http.StatusNotFound, inviteInvalidDetail)
	}
	used := f.invite(t, c, w.ana, map[string]string{"email": "used@example.com"})
	if rec := f.accept(t, "", used, goodPassword); rec.Code != http.StatusCreated {
		t.Fatalf("accept: %d %s", rec.Code, rec.Body)
	}
	wantProblem(t, "lookup of a used token", f.lookup(t, used), http.StatusNotFound, inviteInvalidDetail)
	old := f.invite(t, c, w.ana, map[string]string{"email": "old@example.com"})
	f.clock.Add(InvitationLifetime + time.Second)
	wantProblem(t, "lookup of an expired token", f.lookup(t, old), http.StatusNotFound, inviteInvalidDetail)
	wantProblem(t, "accept of an expired token", f.accept(t, "", old, goodPassword), http.StatusNotFound, inviteInvalidDetail)
}

// The four accept cases of ADR 0043 section 13.6.
func TestInvitationAccept(t *testing.T) {
	t.Parallel()
	t.Run("session of the email", func(t *testing.T) {
		t.Parallel()
		c := &mail.Capture{}
		rec := &recorder{}
		f := teamFixture(t, c, WithEvents(rec.sink))
		roles := f.auth.roles
		w := newWorld(t, f)
		user, err := f.auth.CreateUser(t.Context(), "eve@example.com", goodPassword, roles.Admin)
		if err != nil {
			t.Fatal(err)
		}
		_, cookie := f.login(t, "eve@example.com")
		token := f.invite(t, c, w.ana, map[string]string{"email": "eve@example.com"})
		rec.take()
		res := f.accept(t, cookie, token, "")
		got := testkit.DecodeJSON[sessionBodyJSON](t, res)
		if res.Code != http.StatusOK || got.User.ID != user.ID || got.User.TenantID != w.a || got.User.Role != roles.Default || got.Tenant == nil || got.Tenant.ID != w.a {
			t.Fatalf("accept: %d %s", res.Code, res.Body)
		}
		next := sessionCookie(res)
		if next == nil || next.Value == cookie {
			t.Fatal("the accept kept the session token")
		}
		if _, ok := f.sessionUser(t, cookie); ok {
			t.Fatal("the old token still works after the accept")
		}
		if again, ok := f.sessionUser(t, next.Value); !ok || again.TenantID != w.a {
			t.Fatalf("session after the accept = %+v", again)
		}
		if f.storedRole(t, w.a, "eve@example.com") != roles.Default || queryInt(t, f.pool, `SELECT count(*) FROM invitations WHERE accepted_at IS NOT NULL`) != 1 {
			t.Fatal("the accept did not add the membership or mark the invitation")
		}
		calls := rec.take()
		if names(calls) != EventInvitationAccept || calls[0].User.TenantID != w.a || calls[0].User.ID != user.ID || !calls[0].inTx {
			t.Fatalf("events = %+v, want one %s in tenant A in the transaction", calls, EventInvitationAccept)
		}
		wantProblem(t, "accept a used token", f.accept(t, next.Value, token, ""), http.StatusNotFound, inviteInvalidDetail)
	})
	t.Run("session of another email", func(t *testing.T) {
		t.Parallel()
		c := &mail.Capture{}
		f := teamFixture(t, c)
		w := newWorld(t, f)
		token := f.invite(t, c, w.ana, map[string]string{"email": "gil@example.com"})
		wantProblem(t, "accept as another email", f.accept(t, w.cy, token, ""), http.StatusConflict, otherEmailDetail)
		if f.storedRole(t, w.a, "cy@example.com") != "-" || queryInt(t, f.pool, `SELECT count(*) FROM invitations WHERE accepted_at IS NULL`) != 1 {
			t.Fatal("a refused accept changed a row")
		}
	})
	t.Run("account and no session", func(t *testing.T) {
		t.Parallel()
		c := &mail.Capture{}
		f := teamFixture(t, c)
		w := newWorld(t, f)
		token := f.invite(t, c, w.cy, map[string]string{"email": "ana@example.com"})
		res := f.accept(t, "", token, goodPassword)
		wantProblem(t, "accept with an account and no session", res, http.StatusUnauthorized, signInDetail)
		if sessionCookie(res) != nil || f.storedRole(t, w.b, "ana@example.com") != "-" {
			t.Fatal("a refused accept started a session or added a membership")
		}
	})
	for _, mode := range []RegistrationMode{RegistrationOpen, RegistrationFirstUser, RegistrationClosed} {
		t.Run("new account "+string(mode), func(t *testing.T) {
			t.Parallel()
			c := &mail.Capture{}
			rec := &recorder{}
			f := teamFixture(t, c, WithRegistration(mode), WithEvents(rec.sink))
			roles := f.auth.roles
			w := newWorld(t, f)
			token := f.invite(t, c, w.ana, map[string]string{"email": "new@example.com", "role": roles.Admin})
			short := f.invite(t, c, w.ana, map[string]string{"email": "short@example.com"})
			rec.take()
			if res := f.accept(t, "", short, "short"); res.Code != http.StatusUnprocessableEntity || fieldNames(problemOf(t, res)) != "password" {
				t.Fatalf("accept with a short password: %d %s", res.Code, res.Body)
			}
			if n := queryInt(t, f.pool, `SELECT count(*) FROM users WHERE email = 'short@example.com'`); n != 0 {
				t.Fatal("a refused accept left a user row")
			}
			if res := f.lookup(t, short); res.Code != http.StatusOK {
				t.Fatalf("the refused accept used the token: %d", res.Code)
			}
			res := f.accept(t, "", token, goodPassword)
			got := testkit.DecodeJSON[sessionBodyJSON](t, res)
			if res.Code != http.StatusCreated || got.User.Email != "new@example.com" || got.User.TenantID != w.a || got.User.Role != roles.Admin ||
				got.Tenant == nil || got.Tenant.ID != w.a || len(got.Tenants) != 1 || sessionCookie(res) == nil {
				t.Fatalf("accept: %d %s", res.Code, res.Body)
			}
			id := f.userID(t, "new@example.com")
			if n := queryInt(t, f.pool, `SELECT count(*) FROM tenants WHERE personal_user_id = $1`, id); n != 0 {
				t.Fatal("the accept made a personal tenant")
			}
			if user, ok := f.sessionUser(t, sessionCookie(res).Value); !ok || user.ID != id || user.TenantID != w.a {
				t.Fatalf("session after the accept = %+v", user)
			}
			calls := rec.take()
			var accepted bool
			for _, call := range calls {
				if call.Name == EventInvitationAccept && call.User.TenantID == w.a && call.inTx {
					accepted = true
				}
			}
			if !accepted {
				t.Fatalf("events = %+v, want %s in tenant A", calls, EventInvitationAccept)
			}
			wantProblem(t, "accept the token again", f.accept(t, "", token, goodPassword), http.StatusNotFound, inviteInvalidDetail)

			// After the last membership ends, the next sign-in makes a personal tenant (ADR 0043 section 13.8).
			if res := f.do(t, request{method: http.MethodDelete, path: memberPath(id), cookie: w.ana}); res.Code != http.StatusNoContent {
				t.Fatalf("remove the new member: %d %s", res.Code, res.Body)
			}
			user, _ := f.login(t, "new@example.com")
			personal, role := f.personalTenant(t, id)
			if user.TenantID != personal || role != roles.Admin || user.Role != roles.Admin {
				t.Fatalf("sign-in after the last membership = %+v, personal tenant %d with %q", user, personal, role)
			}
		})
	}
}

// The two public invitation routes use the class of POST /api/auth/reset/confirm (ADR 0043 section 13.6).
func TestInvitationRateLimit(t *testing.T) {
	t.Parallel()
	for _, path := range []string{pathInviteLookup, pathInviteAccept} {
		class, ok := routeClass(httptest.NewRequestWithContext(t.Context(), http.MethodPost, "http://api.test"+path, nil))
		if !ok || class != classResetConfirm {
			t.Errorf("class of POST %s = %v, %v, want the reset confirm class", path, class, ok)
		}
		if _, ok := routeClass(httptest.NewRequestWithContext(t.Context(), http.MethodGet, "http://api.test"+path, nil)); ok {
			t.Errorf("GET %s is limited", path)
		}
	}
	_, h, _ := limitApp(t, WithRateLimits(RateLimits{ResetConfirm: Limit{Burst: 2, Every: time.Hour}}))
	const proxy = "172.18.0.4:5000"
	for i, path := range []string{pathInviteLookup, pathInviteAccept, pathInviteLookup} {
		rec := send(t, h, "POST", path, proxy, "198.51.100.8")
		if limited := rec.Code == http.StatusTooManyRequests; limited != (i == 2) {
			t.Fatalf("request %d to %s: status %d", i, path, rec.Code)
		}
	}
}

// No function of kit/auth reads or writes users.role (ADR 0043 section 4.14).
// The test reads the sources of the package, without the tests.
func TestNoUsersRole(t *testing.T) {
	t.Parallel()
	for _, bad := range []string{
		"SELECT id, email, role FROM users WHERE id = $1",
		"SELECT u.role FROM memberships AS m JOIN users AS u ON u.id = m.user_id",
		"INSERT INTO users (email, password_hash, role) VALUES ($1, $2, $3)",
		"UPDATE users SET role = $2 WHERE id = $1",
		"UPDATE users AS u SET role = f.role FROM filled AS f",
		"INSERT INTO users (email) VALUES ($1) RETURNING id, role",
		`const userColumns = "id, email, role, operator"`,
	} {
		if !usersRole(bad) {
			t.Errorf("the check misses %q", bad)
		}
	}
	for _, good := range []string{
		"SELECT m.role FROM memberships AS m JOIN users AS u ON u.id = m.user_id",
		"SELECT i.role, EXISTS (SELECT 1 FROM users AS u WHERE u.email = i.email) FROM invitations AS i",
		"INSERT INTO users (email, password_hash) VALUES ($1, $2) RETURNING id",
		"UPDATE memberships SET role = $3 WHERE tenant_id = $1",
	} {
		if usersRole(good) {
			t.Errorf("the check refuses %q", good)
		}
	}
	files, err := fs.Glob(os.DirFS("."), "*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		for _, stmt := range statements(string(data)) {
			if usersRole(stmt) {
				t.Errorf("%s reads or writes users.role: %s", name, stmt)
			}
		}
	}
}

var (
	literal      = regexp.MustCompile("`[^`]*`|\"(?:[^\"\\\\\n]|\\\\.)*\"")
	space        = regexp.MustCompile(`\s+`)
	bareRole     = regexp.MustCompile(`(?i)(^|[^.\w])role\b`)
	usersTable   = regexp.MustCompile(`(?i)\b(?:INSERT INTO|UPDATE) users\b`)
	selectUsers  = regexp.MustCompile(`(?i)\bSELECT\b([^()]*?)\bFROM users\b`)
	usersRoleCol = regexp.MustCompile(`(?i)\b(?:u|users)\.role\b`)
	columnsConst = regexp.MustCompile(`(?m)^\s*const userColumns\w* = (".*")`)
)

// statements returns the string literals of src, with the constants of the
// user columns as whole lines.
func statements(src string) []string {
	var out []string
	for _, m := range columnsConst.FindAllStringSubmatch(src, -1) {
		out = append(out, "const userColumns = "+m[1])
	}
	for _, lit := range literal.FindAllString(src, -1) {
		out = append(out, space.ReplaceAllString(lit[1:len(lit)-1], " "))
	}
	return out
}

// usersRole reports whether stmt reads or writes the column role of users.
func usersRole(stmt string) bool {
	if usersRoleCol.MatchString(stmt) {
		return true
	}
	if strings.HasPrefix(stmt, "const userColumns") {
		return bareRole.MatchString(stmt)
	}
	if usersTable.MatchString(stmt) && bareRole.MatchString(stmt) {
		return true
	}
	for _, m := range selectUsers.FindAllStringSubmatch(stmt, -1) {
		if bareRole.MatchString(m[1]) {
			return true
		}
	}
	return false
}
