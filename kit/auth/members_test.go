package auth

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stopyellingatme/spinup/kit/testkit"
)

const notMemberDetail = "You are not a member of this tenant. Try: ask an admin of the tenant for an invitation."

// newTeam inserts a tenant that is not a personal tenant.
func (f *fixture) newTeam(t *testing.T, name string) int64 {
	t.Helper()
	return queryInt(t, f.pool, `INSERT INTO tenants (name) VALUES ($1) RETURNING id`, name)
}

// storedRole returns the stored role of the membership, or "-" when it does not exist.
func (f *fixture) storedRole(t *testing.T, tenantID int64, email string) string {
	t.Helper()
	var role string
	err := f.pool.QueryRow(t.Context(), `SELECT m.role FROM memberships AS m JOIN users AS u ON u.id = m.user_id WHERE m.tenant_id = $1 AND u.email = $2`, tenantID, email).Scan(&role)
	if err != nil {
		return "-"
	}
	return role
}

func (f *fixture) switchTenant(t *testing.T, cookie string, body any) *httptest.ResponseRecorder {
	t.Helper()
	return f.do(t, request{method: http.MethodPost, path: "/api/session/tenant", body: body, cookie: cookie})
}

// wantErr fails when err is not target or has no Try line.
func wantErr(t *testing.T, what string, err, target error) {
	t.Helper()
	if !errors.Is(err, target) || !strings.Contains(err.Error(), "\nTry:") {
		t.Fatalf("%s = %v, want %v with a Try line", what, err, target)
	}
}

func TestSwitchTenant(t *testing.T) {
	t.Parallel()
	rec := &recorder{}
	f := newFixture(t, WithEvents(rec.sink))
	roles := f.auth.roles
	cookie := f.register(t, "ana@example.com")
	f.register(t, "bob@example.com")
	ana := f.userID(t, "ana@example.com")
	personal, _ := f.personalTenant(t, ana)
	bobs, _ := f.personalTenant(t, f.userID(t, "bob@example.com"))
	team := f.newTeam(t, "team")
	exec(t, f.pool, `INSERT INTO memberships (tenant_id, user_id, role) VALUES ($1, $2, $3)`, team, ana, roles.Default)
	rec.take()

	res := f.switchTenant(t, cookie, map[string]any{"tenant_id": team})
	if res.Code != http.StatusOK {
		t.Fatalf("switch: %d %s", res.Code, res.Body)
	}
	want := User{ID: ana, Email: "ana@example.com", Role: roles.Default, TenantID: team}
	if got := testkit.DecodeJSON[userResponse](t, res).User; got != want {
		t.Fatalf("switch user = %+v, want %+v", got, want)
	}
	next := sessionCookie(res)
	if next == nil || next.Value == "" || next.Value == cookie {
		t.Fatalf("switch cookie = %+v, want a new token", next)
	}
	if _, ok := f.sessionUser(t, cookie); ok {
		t.Fatal("the old token still works after the switch")
	}
	if got, ok := f.sessionUser(t, next.Value); !ok || got != want {
		t.Fatalf("session user after the switch = %+v, want %+v", got, want)
	}
	if n := queryInt(t, f.pool, `SELECT count(*) FROM sessions WHERE user_id = $1 AND tenant_id = $2`, ana, team); n != 1 {
		t.Fatalf("sessions in the new tenant = %d, want 1", n)
	}
	calls := rec.take()
	if names(calls) != EventTenantSwitch || calls[0].User != want || !calls[0].onPool {
		t.Fatalf("events = %+v, want one %s with %+v on the pool", calls, EventTenantSwitch, want)
	}

	// The switch back gives the role of the personal tenant.
	res = f.switchTenant(t, next.Value, map[string]any{"tenant_id": personal})
	if got := testkit.DecodeJSON[userResponse](t, res).User; res.Code != http.StatusOK || got.TenantID != personal || got.Role != roles.Admin {
		t.Fatalf("switch back: %d %+v", res.Code, got)
	}
	current := sessionCookie(res).Value

	for _, tc := range []struct {
		name   string
		cookie string
		body   any
		status int
		detail string
	}{
		{"no session", "", map[string]any{"tenant_id": team}, http.StatusUnauthorized, "No user is signed in."},
		{"not a member", current, map[string]any{"tenant_id": bobs}, http.StatusNotFound, notMemberDetail},
		{"no tenant", current, map[string]any{"tenant_id": team + 1000}, http.StatusNotFound, notMemberDetail},
		{"no field", current, `{}`, http.StatusUnprocessableEntity, ""},
		{"null field", current, `{"tenant_id":null}`, http.StatusUnprocessableEntity, ""},
		{"unknown field", current, `{"tenant_id":1,"name":"x"}`, http.StatusUnprocessableEntity, ""},
		{"wrong type", current, `{"tenant_id":"1"}`, http.StatusUnprocessableEntity, ""},
		{"fraction", current, `{"tenant_id":1.5}`, http.StatusUnprocessableEntity, ""},
		{"zero", current, `{"tenant_id":0}`, http.StatusUnprocessableEntity, ""},
		{"not JSON", current, `tenant`, http.StatusUnprocessableEntity, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := f.switchTenant(t, tc.cookie, tc.body)
			if res.Code != tc.status {
				t.Fatalf("status = %d, want %d: %s", res.Code, tc.status, res.Body)
			}
			p := problemOf(t, res)
			if tc.detail != "" && p.Detail != tc.detail {
				t.Fatalf("detail = %q, want %q", p.Detail, tc.detail)
			}
			if tc.status == http.StatusUnprocessableEntity && fieldNames(p) != "tenant_id" {
				t.Fatalf("field errors = %q, want tenant_id", fieldNames(p))
			}
			if sessionCookie(res) != nil && sessionCookie(res).Value != current && sessionCookie(res).MaxAge >= 0 {
				t.Fatal("a refused switch renewed the token")
			}
		})
	}
	// A refused switch keeps the session and its tenant.
	if got, ok := f.sessionUser(t, current); !ok || got.TenantID != personal {
		t.Fatalf("session after the refusals = %+v, %v", got, ok)
	}
	if calls := rec.take(); len(calls) != 1 {
		t.Fatalf("events = %s, want only the switch back", names(calls))
	}
}

func TestSwitchTenantWithKey(t *testing.T) {
	t.Parallel()
	f := newBearerFixture(t, WithBearer(fakeBearer(func(ctx context.Context, _ string) (context.Context, User, error) {
		return ctx, User{ID: 5, Role: "staff", TenantID: 7}, nil
	})))
	res := f.do(t, request{method: http.MethodPost, path: "/api/session/tenant", body: map[string]any{"tenant_id": 8}, headers: map[string]string{"Authorization": "Bearer key"}})
	if res.Code != http.StatusForbidden || !strings.Contains(problemOf(t, res).Detail, "Try:") {
		t.Fatalf("switch with a key: %d %s", res.Code, res.Body)
	}
}

func TestAddMember(t *testing.T) {
	t.Parallel()
	rec := &recorder{}
	f := newFixture(t, WithEvents(rec.sink))
	roles := f.auth.roles
	ctx := t.Context()
	team := f.newTeam(t, "team")
	if _, err := f.auth.CreateUser(ctx, "boss@example.com", goodPassword, roles.Admin); err != nil {
		t.Fatal(err)
	}
	if err := f.auth.AddMember(ctx, team, "boss@example.com", roles.Admin); err != nil {
		t.Fatal(err)
	}
	wantErr(t, "AddMember of an email with no account", f.auth.AddMember(ctx, team, "crew@example.com", roles.Default), ErrUserNotFound)
	crew, err := f.auth.CreateUser(ctx, "crew@example.com", goodPassword, roles.Admin)
	if err != nil {
		t.Fatal(err)
	}
	wantErr(t, "AddMember with an undeclared role", f.auth.AddMember(ctx, team, "crew@example.com", "pilot"), ErrUnknownRole)
	rec.take()
	if err := f.auth.AddMember(ctx, team, "Crew@Example.com", roles.Default); err != nil {
		t.Fatal(err)
	}
	if got := f.storedRole(t, team, "crew@example.com"); got != roles.Default {
		t.Fatalf("membership role = %q, want %q", got, roles.Default)
	}
	calls := rec.take()
	if want := (User{ID: crew.ID, Email: "crew@example.com", Role: roles.Default, TenantID: team}); names(calls) != EventMemberAdd || calls[0].User != want || !calls[0].inTx {
		t.Fatalf("events = %+v, want one %s with %+v in the transaction", calls, EventMemberAdd, want)
	}
	wantErr(t, "a second AddMember", f.auth.AddMember(ctx, team, "crew@example.com", roles.Admin), ErrAlreadyMember)
	if got := f.storedRole(t, team, "crew@example.com"); got != roles.Default {
		t.Fatalf("membership role after the second add = %q, want %q", got, roles.Default)
	}
	if err := f.auth.AddMember(ctx, team+1000, "crew@example.com", roles.Default); err == nil || !strings.Contains(err.Error(), "\nTry:") {
		t.Fatalf("AddMember to a tenant that does not exist = %v, want an error with a Try line", err)
	}
	// A tenant with no admin gets the admin role first.
	empty := f.newTeam(t, "empty")
	wantErr(t, "AddMember of a non-admin to a tenant with no admin", f.auth.AddMember(ctx, empty, "crew@example.com", roles.Default), ErrLastAdmin)
	if err := f.auth.AddMember(ctx, empty, "crew@example.com", roles.Admin); err != nil {
		t.Fatal(err)
	}
	// A membership of a team does not write users.role.
	if n := queryInt(t, f.pool, `SELECT count(*) FROM users WHERE email = 'crew@example.com' AND role = $1`, roles.Admin); n != 1 {
		t.Fatal("AddMember wrote users.role for a team")
	}
}

func TestSetMemberRole(t *testing.T) {
	t.Parallel()
	rec := &recorder{}
	f := newFixture(t, WithEvents(rec.sink))
	roles := f.auth.roles
	ctx := t.Context()
	team := f.newTeam(t, "team")
	for _, m := range []struct{ email, role string }{{"boss@example.com", roles.Admin}, {"crew@example.com", roles.Default}} {
		if _, err := f.auth.CreateUser(ctx, m.email, goodPassword, roles.Admin); err != nil {
			t.Fatal(err)
		}
		if err := f.auth.AddMember(ctx, team, m.email, m.role); err != nil {
			t.Fatal(err)
		}
	}
	crew := f.userID(t, "crew@example.com")
	crewPersonal, _ := f.personalTenant(t, crew)
	rec.take()

	if err := f.auth.SetMemberRole(ctx, team, "crew@example.com", roles.Admin); err != nil {
		t.Fatal(err)
	}
	if got := f.storedRole(t, team, "crew@example.com"); got != roles.Admin {
		t.Fatalf("team role = %q, want %q", got, roles.Admin)
	}
	calls := rec.take()
	if want := (User{ID: crew, Email: "crew@example.com", Role: roles.Default, TenantID: team}); names(calls) != EventMemberRoleChange || calls[0].User != want || !calls[0].inTx {
		t.Fatalf("events = %+v, want one %s with %+v (the role before the change) in the transaction", calls, EventMemberRoleChange, want)
	}
	// The change in a team leaves users.role and the personal membership alone.
	if _, role := f.personalTenant(t, crew); role != roles.Admin {
		t.Fatalf("personal role = %q", role)
	}
	wantErr(t, "SetMemberRole of a non-member", f.auth.SetMemberRole(ctx, crewPersonal, "boss@example.com", roles.Default), ErrNotMember)
	wantErr(t, "SetMemberRole of an email with no account", f.auth.SetMemberRole(ctx, team, "nobody@example.com", roles.Default), ErrUserNotFound)
	wantErr(t, "SetMemberRole with an undeclared role", f.auth.SetMemberRole(ctx, team, "crew@example.com", "pilot"), ErrUnknownRole)
	if err := f.auth.SetMemberRole(ctx, team, "boss@example.com", roles.Default); err != nil {
		t.Fatalf("demote one of two admins: %v", err)
	}
	wantErr(t, "demote the last admin of the team", f.auth.SetMemberRole(ctx, team, "crew@example.com", roles.Default), ErrLastAdmin)
	if got := f.storedRole(t, team, "crew@example.com"); got != roles.Admin {
		t.Fatalf("team role after the refusal = %q", got)
	}
}

// SetMemberRole in the personal tenant of the member writes users.role. In
// another tenant it does not (ADR 0043 section 4.14).
func TestSetMemberRoleMirror(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	roles := f.auth.roles
	ctx := t.Context()
	usersRole := func() string {
		t.Helper()
		var role string
		if err := f.pool.QueryRow(ctx, `SELECT role FROM users WHERE email = 'crew@example.com'`).Scan(&role); err != nil {
			t.Fatal(err)
		}
		return role
	}
	crew, err := f.auth.CreateUser(ctx, "crew@example.com", goodPassword, roles.Admin)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.auth.CreateUser(ctx, "boss@example.com", goodPassword, roles.Admin); err != nil {
		t.Fatal(err)
	}
	// boss is a second admin of the personal tenant of crew.
	if err := f.auth.AddMember(ctx, crew.TenantID, "boss@example.com", roles.Admin); err != nil {
		t.Fatal(err)
	}
	if err := f.auth.SetMemberRole(ctx, crew.TenantID, "crew@example.com", roles.Default); err != nil {
		t.Fatal(err)
	}
	if got := usersRole(); got != roles.Default {
		t.Fatalf("users.role after a change in the personal tenant = %q, want %q", got, roles.Default)
	}
	team := f.newTeam(t, "team")
	if err := f.auth.AddMember(ctx, team, "crew@example.com", roles.Admin); err != nil {
		t.Fatal(err)
	}
	if err := f.auth.AddMember(ctx, team, "boss@example.com", roles.Admin); err != nil {
		t.Fatal(err)
	}
	if err := f.auth.SetMemberRole(ctx, team, "crew@example.com", roles.Default); err != nil {
		t.Fatal(err)
	}
	if err := f.auth.SetMemberRole(ctx, team, "crew@example.com", roles.Admin); err != nil {
		t.Fatal(err)
	}
	if got := usersRole(); got != roles.Default {
		t.Fatalf("users.role after a change in a team = %q, want %q", got, roles.Default)
	}
}

func TestRemoveMember(t *testing.T) {
	t.Parallel()
	rec := &recorder{}
	f := newFixture(t, WithEvents(rec.sink))
	roles := f.auth.roles
	ctx := t.Context()
	team := f.newTeam(t, "team")
	f.register(t, "boss@example.com")
	f.register(t, "crew@example.com")
	for _, m := range []struct{ email, role string }{{"boss@example.com", roles.Admin}, {"crew@example.com", roles.Default}} {
		if err := f.auth.AddMember(ctx, team, m.email, m.role); err != nil {
			t.Fatal(err)
		}
	}
	crew := f.userID(t, "crew@example.com")
	crewPersonal, _ := f.personalTenant(t, crew)
	// crew has one session in the team and one in the personal tenant.
	_, first := f.login(t, "crew@example.com")
	res := f.switchTenant(t, first, map[string]any{"tenant_id": team})
	if res.Code != http.StatusOK {
		t.Fatalf("switch: %d %s", res.Code, res.Body)
	}
	inTeam := sessionCookie(res).Value
	_, inPersonal := f.login(t, "crew@example.com")
	rec.take()

	if err := f.auth.RemoveMember(ctx, team, "CREW@example.com"); err != nil {
		t.Fatal(err)
	}
	if got := f.storedRole(t, team, "crew@example.com"); got != "-" {
		t.Fatalf("membership after RemoveMember = %q", got)
	}
	calls := rec.take()
	if want := (User{ID: crew, Email: "crew@example.com", Role: roles.Default, TenantID: team}); names(calls) != EventMemberRemove || calls[0].User != want || !calls[0].inTx {
		t.Fatalf("events = %+v, want one %s with %+v in the transaction", calls, EventMemberRemove, want)
	}
	if _, ok := f.sessionUser(t, inTeam); ok {
		t.Fatal("the session in the team still works after RemoveMember")
	}
	if got, ok := f.sessionUser(t, inPersonal); !ok || got.TenantID != crewPersonal {
		t.Fatalf("the session in the personal tenant = %+v, %v; want it to keep working", got, ok)
	}
	wantErr(t, "a second RemoveMember", f.auth.RemoveMember(ctx, team, "crew@example.com"), ErrNotMember)
	wantErr(t, "RemoveMember of an email with no account", f.auth.RemoveMember(ctx, team, "nobody@example.com"), ErrUserNotFound)
	wantErr(t, "RemoveMember from the personal tenant", f.auth.RemoveMember(ctx, crewPersonal, "crew@example.com"), ErrPersonalMember)
	// The last admin of a tenant with other members stays.
	if err := f.auth.AddMember(ctx, team, "crew@example.com", roles.Default); err != nil {
		t.Fatal(err)
	}
	wantErr(t, "RemoveMember of the last admin", f.auth.RemoveMember(ctx, team, "boss@example.com"), ErrLastAdmin)
	if err := f.auth.RemoveMember(ctx, team, "crew@example.com"); err != nil {
		t.Fatal(err)
	}
	// The last member can leave: the tenant has no members, so it needs no admin.
	if err := f.auth.RemoveMember(ctx, team, "boss@example.com"); err != nil {
		t.Fatalf("RemoveMember of the last member: %v", err)
	}
}

func TestMemberships(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	roles := f.auth.roles
	ctx := t.Context()
	user, err := f.auth.CreateUser(ctx, "ana@example.com", goodPassword, roles.Default)
	if err != nil {
		t.Fatal(err)
	}
	newer := f.newTeam(t, "newer")
	older := f.newTeam(t, "older")
	exec(t, f.pool, `INSERT INTO memberships (tenant_id, user_id, role, created_at) VALUES ($1, $2, '', now() + interval '1 day')`, newer, user.ID)
	exec(t, f.pool, `INSERT INTO memberships (tenant_id, user_id, role, created_at) VALUES ($1, $2, $3, now() - interval '1 day')`, older, user.ID, roles.Admin)
	got, err := f.auth.Memberships(ctx, user.ID)
	if err != nil {
		t.Fatal(err)
	}
	want := []Membership{
		{Tenant: Tenant{ID: user.TenantID, Name: "ana@example.com", Personal: true}, Role: roles.Default},
		{Tenant: Tenant{ID: older, Name: "older"}, Role: roles.Admin},
		{Tenant: Tenant{ID: newer, Name: "newer"}, Role: roles.Default}, // the empty role resolves
	}
	if len(got) != len(want) {
		t.Fatalf("Memberships = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("Memberships[%d] = %+v, want %+v", i, got[i], want[i])
		}
	}
	// An empty role in the personal tenant resolves to the admin role.
	exec(t, f.pool, `UPDATE memberships SET role = '' WHERE tenant_id = $1`, user.TenantID)
	if got, err := f.auth.Memberships(ctx, user.ID); err != nil || got[0].Role != roles.Admin {
		t.Fatalf("Memberships with an empty personal role = %+v, %v", got, err)
	}
	if got, err := f.auth.Memberships(ctx, user.ID+1000); err != nil || len(got) != 0 {
		t.Fatalf("Memberships of an unknown user = %+v, %v", got, err)
	}
}

func TestTenantJSON(t *testing.T) {
	t.Parallel()
	data, err := json.Marshal(Membership{Tenant: Tenant{ID: 3, Name: "a@example.com", Personal: true}, Role: "manager"})
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if len(got) != 4 || got["id"] != float64(3) || got["name"] != "a@example.com" || got["role"] != "manager" || got["personal"] != true {
		t.Fatalf("Membership JSON = %s", data)
	}
	data, err = json.Marshal(Tenant{ID: 12, Name: "Acme"})
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != `{"id":12,"name":"Acme","personal":false}` {
		t.Fatalf("Tenant JSON = %s", data)
	}
}

func TestSetOperator(t *testing.T) {
	t.Parallel()
	rec := &recorder{}
	f := newFixture(t, WithEvents(rec.sink))
	ctx := t.Context()
	cookie := f.register(t, "ana@example.com")
	ana := f.userID(t, "ana@example.com")
	personal, _ := f.personalTenant(t, ana)
	version := queryInt(t, f.pool, `SELECT auth_version FROM users WHERE id = $1`, ana)
	rec.take()

	if err := f.auth.SetOperator(ctx, "Ana@Example.com", true); err != nil {
		t.Fatal(err)
	}
	if got, ok := f.sessionUser(t, cookie); !ok || !got.Operator {
		t.Fatalf("session user after SetOperator on = %+v, %v; want the mark on the open session", got, ok)
	}
	if err := f.auth.SetOperator(ctx, "ana@example.com", false); err != nil {
		t.Fatal(err)
	}
	if got, ok := f.sessionUser(t, cookie); !ok || got.Operator {
		t.Fatalf("session user after SetOperator off = %+v, %v", got, ok)
	}
	if got := queryInt(t, f.pool, `SELECT auth_version FROM users WHERE id = $1`, ana); got != version {
		t.Fatalf("auth_version = %d, want %d: SetOperator must sign no user out", got, version)
	}
	calls := rec.take()
	if names(calls) != EventOperatorSet+","+EventOperatorClear {
		t.Fatalf("events = %s", names(calls))
	}
	for _, c := range calls {
		if c.User.ID != ana || c.User.Email != "ana@example.com" || c.User.TenantID != personal || !c.inTx {
			t.Fatalf("event = %+v, want the account with tenant %d in the transaction", c, personal)
		}
	}
	wantErr(t, "SetOperator of an email with no account", f.auth.SetOperator(ctx, "nobody@example.com", true), ErrUserNotFound)
	if err := f.auth.SetOperator(ctx, "not an email", true); err == nil || !strings.Contains(err.Error(), "\nTry:") {
		t.Fatalf("SetOperator with an invalid email = %v", err)
	}
}

// A sink error rolls back each change of the member functions.
func TestMemberEventsFailClosed(t *testing.T) {
	t.Parallel()
	rec := &recorder{}
	f := newFixture(t, WithEvents(rec.sink))
	roles := f.auth.roles
	ctx := t.Context()
	team := f.newTeam(t, "team")
	for _, m := range []struct{ email, role string }{{"boss@example.com", roles.Admin}, {"crew@example.com", roles.Default}} {
		if _, err := f.auth.CreateUser(ctx, m.email, goodPassword, roles.Admin); err != nil {
			t.Fatal(err)
		}
		if err := f.auth.AddMember(ctx, team, m.email, m.role); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.auth.CreateUser(ctx, "new@example.com", goodPassword, roles.Admin); err != nil {
		t.Fatal(err)
	}
	rec.take()
	rec.setFail(func(Event) error { return errors.New("sink down") })
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"AddMember", f.auth.AddMember(ctx, team, "new@example.com", roles.Default)},
		{"SetMemberRole", f.auth.SetMemberRole(ctx, team, "crew@example.com", roles.Admin)},
		{"RemoveMember", f.auth.RemoveMember(ctx, team, "crew@example.com")},
		{"SetOperator", f.auth.SetOperator(ctx, "crew@example.com", true)},
	} {
		if tc.err == nil || !strings.Contains(tc.err.Error(), "sink down") || !strings.Contains(tc.err.Error(), "\nTry:") {
			t.Errorf("%s with a failing sink = %v", tc.name, tc.err)
		}
	}
	if got := f.storedRole(t, team, "new@example.com"); got != "-" {
		t.Errorf("AddMember did not roll back: %q", got)
	}
	if got := f.storedRole(t, team, "crew@example.com"); got != roles.Default {
		t.Errorf("SetMemberRole or RemoveMember did not roll back: %q", got)
	}
	if n := queryInt(t, f.pool, `SELECT count(*) FROM users WHERE operator`); n != 0 {
		t.Errorf("SetOperator did not roll back: %d operators", n)
	}
	if calls := rec.take(); names(calls) != EventMemberAdd+","+EventMemberRoleChange+","+EventMemberRemove+","+EventOperatorSet {
		t.Errorf("events = %s", names(calls))
	}
}
