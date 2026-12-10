package auth

import (
	"bytes"
	"strings"
	"testing"
)

func TestUserCommandUsage(t *testing.T) {
	t.Parallel()
	a := &Auth{roles: Roles{Names: []string{"owner", "cook"}, Admin: "owner", Default: "cook"}}
	for _, tt := range []struct {
		name string
		args []string
		want []string
	}{
		{"no action", nil, []string{"no action", "Try:"}},
		{"unknown action", []string{"remove"}, []string{`unknown action "remove"`, "create, set-role, set-operator, add-member, remove-member, list, backfill", "Try:"}},
		{"create email", []string{"create", "--role", "cook", "--password-stdin"}, []string{"--email is required", "Try:"}},
		{"create role", []string{"create", "--email", "a@example.com", "--password-stdin"}, []string{"--role is required", "Declared roles: owner, cook.", "Try:"}},
		{"create password input", []string{"create", "--email", "a@example.com", "--role", "cook"}, []string{"--password-stdin is required", "Try:"}},
		{"create unknown role", []string{"create", "--email", "a@example.com", "--role", "pilot", "--password-stdin"}, []string{`role "pilot" is not declared`, "Declared roles: owner, cook.", "Try:"}},
		{"set role email", []string{"set-role", "--role", "cook"}, []string{"--email is required", "Try:"}},
		{"set role role", []string{"set-role", "--email", "a@example.com"}, []string{"--role is required", "Declared roles: owner, cook.", "Try:"}},
		{"set role tenant", []string{"set-role", "--email", "a@example.com", "--role", "cook", "--tenant", "x"}, []string{"invalid flags", "Try:"}},
		{"set role tenant zero", []string{"set-role", "--email", "a@example.com", "--role", "cook", "--tenant", "0"}, []string{"--tenant must be a positive tenant ID", "Try:"}},
		{"set operator email", []string{"set-operator"}, []string{"--email is required", "Try:"}},
		{"set operator arguments", []string{"set-operator", "--email", "a@example.com", "on"}, []string{"unexpected arguments", "Try:"}},
		{"add member email", []string{"add-member", "--tenant", "3", "--role", "cook"}, []string{"--email is required", "Try:"}},
		{"add member tenant", []string{"add-member", "--email", "a@example.com", "--role", "cook"}, []string{"--tenant is required", "Try:"}},
		{"add member tenant zero", []string{"add-member", "--email", "a@example.com", "--tenant", "-2", "--role", "cook"}, []string{"--tenant must be a positive tenant ID", "Try:"}},
		{"add member role", []string{"add-member", "--email", "a@example.com", "--tenant", "3"}, []string{"--role is required", "Declared roles: owner, cook.", "Try:"}},
		{"add member unknown role", []string{"add-member", "--email", "a@example.com", "--tenant", "3", "--role", "pilot"}, []string{`role "pilot" is not declared`, "Try:"}},
		{"remove member email", []string{"remove-member", "--tenant", "3"}, []string{"--email is required", "Try:"}},
		{"remove member tenant", []string{"remove-member", "--email", "a@example.com"}, []string{"--tenant is required", "Try:"}},
		{"list arguments", []string{"list", "extra"}, []string{"unexpected arguments", "Try:"}},
		{"backfill arguments", []string{"backfill", "extra"}, []string{"unexpected arguments", "Try:"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var out bytes.Buffer
			err := runUserCommand(t.Context(), a, tt.args, strings.NewReader("correct horse battery\n"), &out)
			if err == nil {
				t.Fatal("runUserCommand returned nil")
			}
			for _, want := range tt.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error = %q, does not contain %q", err, want)
				}
			}
		})
	}
}

func TestUserCommandDoesNotExposeArgumentValues(t *testing.T) {
	t.Parallel()
	a := &Auth{roles: Roles{Names: []string{"owner", "cook"}, Admin: "owner", Default: "cook"}}
	for _, tt := range []struct {
		name string
		args []string
	}{
		{
			name: "unexpected argument",
			args: []string{"create", "--email", "a@example.com", "--role", "cook", "--password-stdin", "secret-password"},
		},
		{
			name: "flag parser error",
			args: []string{"create", "--email", "a@example.com", "--role", "cook", "--password-stdin=secret-password"},
		},
		{
			name: "set role argument",
			args: []string{"set-role", "--email", "a@example.com", "--role", "cook", "secret-password"},
		},
		{
			name: "set operator argument",
			args: []string{"set-operator", "--email", "a@example.com", "secret-password"},
		},
		{
			name: "add member argument",
			args: []string{"add-member", "--email", "a@example.com", "--tenant", "3", "--role", "cook", "secret-password"},
		},
		{
			name: "remove member flag",
			args: []string{"remove-member", "--email", "a@example.com", "--tenant=secret-password"},
		},
		{
			name: "list argument",
			args: []string{"list", "secret-password"},
		},
		{
			name: "backfill argument",
			args: []string{"backfill", "secret-password"},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var out bytes.Buffer
			err := runUserCommand(t.Context(), a, tt.args, strings.NewReader(""), &out)
			if err == nil {
				t.Fatal("runUserCommand returned nil")
			}
			if strings.Contains(err.Error(), "secret-password") {
				t.Fatalf("error exposes an argument value: %q", err)
			}
		})
	}
}

func TestUserCommandStore(t *testing.T) {
	t.Parallel()
	roles := Roles{Names: []string{"owner", "cook"}, Admin: "owner", Default: "cook"}
	f := newFixture(t, WithRoles(roles))
	run := func(args ...string) string {
		t.Helper()
		var out bytes.Buffer
		if err := runUserCommand(t.Context(), f.auth, args, strings.NewReader("correct horse battery\n"), &out); err != nil {
			t.Fatalf("user %s: %v", strings.Join(args, " "), err)
		}
		return out.String()
	}

	run("create", "--email", "OWNER@Example.com", "--role", "owner", "--password-stdin")
	run("create", "--email", "cook@example.com", "--role", "cook", "--password-stdin")
	if err := f.auth.SetRole(t.Context(), "cook@example.com", "owner"); err != nil {
		t.Fatal(err)
	}
	run("create", "--email", "empty@example.com", "--role", "owner", "--password-stdin")
	run("create", "--email", "retired@example.com", "--role", "owner", "--password-stdin")
	if _, err := f.pool.Exec(t.Context(), `UPDATE memberships AS m SET role = CASE u.email WHEN 'empty@example.com' THEN '' ELSE 'retired' END FROM users AS u WHERE u.id = m.user_id AND u.email IN ('empty@example.com', 'retired@example.com')`); err != nil {
		t.Fatal(err)
	}

	line := func(email, role string) string {
		t.Helper()
		tenant := queryInt(t, f.pool, `SELECT t.id FROM tenants AS t JOIN users AS u ON u.id = t.personal_user_id WHERE u.email = $1`, email)
		return email + "\t-\t" + itoa(tenant) + "\t" + email + "\t" + role + "\n"
	}
	// An empty role resolves by the rule of ADR 0043 section 2.3: the admin role in a personal tenant.
	if got, want := run("list"), line("cook@example.com", "owner")+line("empty@example.com", "owner (default)")+line("owner@example.com", "owner")+line("retired@example.com", "retired (undeclared)"); got != want {
		t.Errorf("user list output = %q, want %q", got, want)
	}
	if got, want := run("backfill"), "backfilled 1 accounts\n"; got != want {
		t.Errorf("user backfill output = %q, want %q", got, want)
	}
	// The backfill resolves the empty role of a personal tenant to the admin role (ADR 0043 section 2.3).
	if got, want := run("list"), line("cook@example.com", "owner")+line("empty@example.com", "owner")+line("owner@example.com", "owner")+line("retired@example.com", "retired (undeclared)"); got != want {
		t.Errorf("user list after backfill = %q, want %q", got, want)
	}
}

func TestUserCommandListNoneRole(t *testing.T) {
	t.Parallel()
	roles := Roles{Names: []string{"owner", "cook"}, Admin: "owner", Default: "owner"}
	f := newFixture(t, WithRoles(roles))
	if _, err := f.pool.Exec(t.Context(), `INSERT INTO users(email, password_hash, role) VALUES ('empty@example.com', 'unused', '')`); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := runUserCommand(t.Context(), f.auth, []string{"list"}, strings.NewReader(""), &out); err != nil {
		t.Fatal(err)
	}
	// An account with no membership shows no tenant.
	if got, want := out.String(), "empty@example.com\t-\t-\t-\t(none)\n"; got != want {
		t.Errorf("user list output = %q, want %q", got, want)
	}
}

func TestUserCommandMembers(t *testing.T) {
	t.Parallel()
	roles := Roles{Names: []string{"owner", "cook"}, Admin: "owner", Default: "cook"}
	f := newFixture(t, WithRoles(roles))
	run := func(args ...string) (string, error) {
		t.Helper()
		var out bytes.Buffer
		err := runUserCommand(t.Context(), f.auth, args, strings.NewReader("correct horse battery\n"), &out)
		return out.String(), err
	}
	must := func(args ...string) string {
		t.Helper()
		out, err := run(args...)
		if err != nil {
			t.Fatalf("user %s: %v", strings.Join(args, " "), err)
		}
		return out
	}
	fails := func(want string, args ...string) {
		t.Helper()
		_, err := run(args...)
		if err == nil || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), "\nTry:") {
			t.Fatalf("user %s = %v, want %q with a Try line", strings.Join(args, " "), err, want)
		}
	}
	must("create", "--email", "boss@example.com", "--role", "owner", "--password-stdin")
	must("create", "--email", "crew@example.com", "--role", "owner", "--password-stdin")
	boss, _ := f.personalTenant(t, f.userID(t, "boss@example.com"))
	crew, _ := f.personalTenant(t, f.userID(t, "crew@example.com"))
	team := f.newTeam(t, "Team\tone")
	id := itoa(team)

	if got := must("set-operator", "--email", "Boss@Example.com"); got != "operator on boss@example.com\n" {
		t.Errorf("set-operator output = %q", got)
	}
	fails("no account has this email", "set-operator", "--email", "nobody@example.com")
	if got := must("add-member", "--email", "boss@example.com", "--tenant", id, "--role", "owner"); got != "added boss@example.com to tenant "+id+"\towner\n" {
		t.Errorf("add-member output = %q", got)
	}
	must("add-member", "--email", "crew@example.com", "--tenant", id, "--role", "cook")
	fails("already a member", "add-member", "--email", "crew@example.com", "--tenant", id, "--role", "cook")
	fails("no account has this email", "add-member", "--email", "nobody@example.com", "--tenant", id, "--role", "cook")

	// list prints each membership: the personal tenant first. A control character of a name shows quoted.
	want := "boss@example.com\toperator\t" + itoa(boss) + "\tboss@example.com\towner\n" +
		"boss@example.com\toperator\t" + id + "\t\"Team\\tone\"\towner\n" +
		"crew@example.com\t-\t" + itoa(crew) + "\tcrew@example.com\towner\n" +
		"crew@example.com\t-\t" + id + "\t\"Team\\tone\"\tcook\n"
	if got := must("list"); got != want {
		t.Errorf("list output = %q, want %q", got, want)
	}

	// set-role with --tenant changes one membership, also for an account with many.
	if got := must("set-role", "--email", "crew@example.com", "--role", "owner", "--tenant", id); got != "updated crew@example.com\towner\n" {
		t.Errorf("set-role --tenant output = %q", got)
	}
	fails("more than one tenant", "set-role", "--email", "crew@example.com", "--role", "cook")
	must("set-role", "--email", "boss@example.com", "--role", "cook", "--tenant", id)
	fails("last account with role", "set-role", "--email", "crew@example.com", "--role", "cook", "--tenant", id)
	fails("not a member", "set-role", "--email", "boss@example.com", "--role", "cook", "--tenant", itoa(crew))

	fails("last account with role", "remove-member", "--email", "crew@example.com", "--tenant", id)
	fails("personal tenant", "remove-member", "--email", "crew@example.com", "--tenant", itoa(crew))
	if got := must("remove-member", "--email", "boss@example.com", "--tenant", id); got != "removed boss@example.com from tenant "+id+"\n" {
		t.Errorf("remove-member output = %q", got)
	}
	fails("not a member", "remove-member", "--email", "boss@example.com", "--tenant", id)
	if got := must("set-operator", "--email", "boss@example.com", "--off"); got != "operator off boss@example.com\n" {
		t.Errorf("set-operator --off output = %q", got)
	}
	if n := queryInt(t, f.pool, `SELECT count(*) FROM users WHERE operator`); n != 0 {
		t.Errorf("operators after --off = %d", n)
	}
}
