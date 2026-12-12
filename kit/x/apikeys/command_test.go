package apikeys

import (
	"bytes"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"
)

func TestCommandArgumentErrors(t *testing.T) {
	s := &Store{}
	for _, args := range [][]string{
		nil, {"unknown"}, {"create"}, {"create", "x"}, {"create", "x", "--tenant", "1", "--name"},
		{"create", "x", "--tenant", "0", "--name", "x"}, {"create", "x", "--tenant", "bad", "--name", "x"},
		{"create", "x", "--tenant", "1", "--name", "x", "--scope", "bad"}, {"create", "x", "--tenant", "1", "--name", "x", "--expires-days", "366"},
		{"create", "x", "--tenant", "1", "--name", "x", "extra"}, {"create", "x", "--tenant", "1", "--scope", "read"},
		{"revoke"}, {"revoke", "bad"}, {"revoke", "0"}, {"revoke", "-3"},
		{"plan"}, {"plan", "x"}, {"plan", "x", "--tenant", "-1"}, {"usage"}, {"usage", "--tenant", "1", "--days", "0"}, {"usage", "--tenant", "1", "--bad"},
		{"usage", "x", "--tenant", "1"}, {"list", "--tenant", "0"}, {"list", "--email", "x"},
		{"prune"}, {"prune", "--days", "3"}, {"prune", "--yes"}, {"prune", "--days", "0", "--yes"}, {"prune", "--days", "3", "--yes", "extra"},
		{"list", "extra"}, {"list", "--bad"},
	} {
		var out bytes.Buffer
		err := s.runCommand(t.Context(), args, &out)
		if err == nil || !strings.Contains(err.Error(), "\nTry: ") || !strings.Contains(err.Error(), "apikeys") || out.Len() != 0 {
			t.Errorf("%v: output=%q error=%v", args, out.String(), err)
		}
	}
	if err := s.Command()(t.Context(), []string{"nope"}); err == nil || !strings.Contains(err.Error(), "unknown action") {
		t.Fatalf("Command: %v", err)
	}
}

func TestCommandDatabase(t *testing.T) {
	pool := keyDB(t, true)
	cfg := testConfig()
	cfg.Plans["pro"] = Plan{PerMinute: 100, PerDay: 5000}
	s := dbStore(t, pool, cfg)
	id := keyUser(t, pool, "command@example.com")
	tenant := personalTenant(t, pool, id)
	tenantArg := strconv.FormatInt(tenant, 10)
	keyUser(t, pool, "other@example.com")
	run := func(args ...string) (string, error) {
		var out bytes.Buffer
		err := s.runCommand(t.Context(), args, &out)
		return out.String(), err
	}

	// create prints the token once, and the token authenticates.
	out, err := run("create", "Command@Example.com", "--tenant", tenantArg, "--name", "cli", "--scope", "write", "--expires-days", "30")
	if err != nil {
		t.Fatal(err)
	}
	token, rest, _ := strings.Cut(out, "\n")
	if !strings.HasPrefix(token, "key_") || !strings.Contains(rest, "cannot be shown again") {
		t.Fatalf("create output: %q", out)
	}
	if _, user, err := s.AuthenticateBearer(t.Context(), token); err != nil || user.ID != id || user.TenantID != tenant {
		t.Fatalf("the created token does not authenticate: %v %v", user, err)
	}
	// With no --tenant, the key is in the personal tenant of the user.
	if out, err = run("create", "command@example.com", "--name", "personal"); err != nil {
		t.Fatal(err)
	}
	personal, _, _ := strings.Cut(out, "\n")
	if _, user, err := s.AuthenticateBearer(t.Context(), personal); err != nil || user.TenantID != tenant {
		t.Fatalf("the key with no --tenant: %v %v", user, err)
	}
	if _, err = run("revoke", "2"); err != nil {
		t.Fatal(err)
	}
	if _, err = run("create", "missing@example.com", "--tenant", tenantArg, "--name", "cli"); !errors.Is(err, ErrUserNotFound) || !strings.Contains(err.Error(), "Try:") {
		t.Fatalf("create for an unknown user: %v", err)
	}
	if _, err = run("create", "other@example.com", "--tenant", tenantArg, "--name", "cli"); !errors.Is(err, ErrNotMember) || !strings.Contains(err.Error(), "Try:") {
		t.Fatalf("create for a user that is not a member: %v", err)
	}
	if _, err = run("create", "command@example.com", "--tenant", "999999", "--name", "cli"); !errors.Is(err, ErrTenantNotFound) {
		t.Fatalf("create for an unknown tenant: %v", err)
	}
	if _, err = run("create", "command@example.com", "--tenant", tenantArg, "--name", "cli", "--role", "owner"); !errors.Is(err, ErrUnknownRole) {
		t.Fatalf("create with an unknown role: %v", err)
	}

	// list and list --json
	out, err = run("list")
	if err != nil || !strings.Contains(out, tenantArg+"\tcommand@example.com\tfree\t1\t0") || !strings.Contains(out, "other@example.com\tfree\t0\t0") {
		t.Fatalf("list: %q %v", out, err)
	}
	out, err = run("list", "--tenant", tenantArg, "--json")
	if err != nil {
		t.Fatal(err)
	}
	var accounts []Account
	if err = json.Unmarshal([]byte(out), &accounts); err != nil || len(accounts) != 1 || accounts[0].TenantID != tenant || accounts[0].Name != "command@example.com" || len(accounts[0].Keys) != 1 || accounts[0].Keys[0].Name != "cli" || accounts[0].Keys[0].MakerEmail != "command@example.com" {
		t.Fatalf("list --json: %q %v", out, err)
	}
	if _, err = run("list", "--tenant", "999999", "--json"); !errors.Is(err, ErrTenantNotFound) {
		t.Fatalf("list for an unknown tenant: %v", err)
	}

	// plan
	if out, err = run("plan", "pro", "--tenant", tenantArg); err != nil || !strings.Contains(out, "updated tenant "+tenantArg) {
		t.Fatalf("plan: %q %v", out, err)
	}
	if name, _, err := s.PlanOf(t.Context(), id); err != nil || name != "pro" {
		t.Fatalf("plan after the command: %q %v", name, err)
	}
	if _, err = run("plan", "gold", "--tenant", tenantArg); !errors.Is(err, ErrUnknownPlan) || !strings.Contains(err.Error(), "Try:") || !strings.Contains(err.Error(), "free, pro") {
		t.Fatalf("plan with an unknown plan: %v", err)
	}
	if _, err = run("plan", "pro", "--tenant", "999999"); !errors.Is(err, ErrTenantNotFound) {
		t.Fatalf("plan for an unknown tenant: %v", err)
	}

	// usage --json
	if _, err = pool.Exec(t.Context(), `INSERT INTO api_key_usage(key_id, day, count) SELECT id, current_date, 7 FROM api_keys WHERE user_id=$1 AND revoked_at IS NULL`, id); err != nil {
		t.Fatal(err)
	}
	out, err = run("usage", "--tenant", tenantArg, "--days", "30", "--json")
	if err != nil {
		t.Fatal(err)
	}
	var usage []UsageDay
	if err = json.Unmarshal([]byte(out), &usage); err != nil || len(usage) != 1 || usage[0].Count != 7 {
		t.Fatalf("usage --json: %q %v", out, err)
	}
	if out, err = run("usage", "--tenant", tenantArg); err != nil || !strings.Contains(out, "\t7\n") {
		t.Fatalf("usage: %q %v", out, err)
	}
	if _, err = run("usage", "--tenant", "999999"); !errors.Is(err, ErrTenantNotFound) {
		t.Fatalf("usage for an unknown tenant: %v", err)
	}

	// revoke
	keyID := strconv.FormatInt(accounts[0].Keys[0].ID, 10)
	if _, err = run("revoke", "999999"); !errors.Is(err, ErrKeyNotFound) {
		t.Fatalf("revoke of an unknown key: %v", err)
	}
	if out, err = run("revoke", keyID); err != nil || !strings.Contains(out, "revoked "+keyID) {
		t.Fatalf("revoke: %q %v", out, err)
	}
	if _, _, err = s.AuthenticateBearer(t.Context(), token); err == nil {
		t.Fatal("a revoked key still authenticates")
	}
	if _, err = run("revoke", keyID); !errors.Is(err, ErrKeyNotFound) {
		t.Fatalf("second revoke: %v", err)
	}

	// prune refuses without --yes, and deletes with it.
	if _, err = run("prune", "--days", "1"); err == nil || !strings.Contains(err.Error(), "--yes") || !strings.Contains(err.Error(), "Try:") {
		t.Fatalf("prune without --yes: %v", err)
	}
	if _, err = pool.Exec(t.Context(), `UPDATE api_key_usage SET day = current_date - 400`); err != nil {
		t.Fatal(err)
	}
	if out, err = run("prune", "--days", "30", "--yes"); err != nil || !strings.HasPrefix(out, "pruned ") || strings.HasPrefix(out, "pruned 0 ") {
		t.Fatalf("prune: %q %v", out, err)
	}
	var left int
	if err = pool.QueryRow(t.Context(), `SELECT count(*) FROM api_key_usage`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("usage rows left: %d %v", left, err)
	}

	// The commands that change rows record the operator.
	var operators int
	if err = pool.QueryRow(t.Context(), `SELECT count(*) FROM audit_events WHERE actor_kind='operator' AND table_name IN ('api_keys','api_key_plans','api_key_usage')`).Scan(&operators); err != nil || operators < 3 {
		t.Fatalf("operator audit events: %d %v", operators, err)
	}
	if err = s.Command()(t.Context(), []string{"list"}); err != nil {
		t.Fatal(err)
	}
}
