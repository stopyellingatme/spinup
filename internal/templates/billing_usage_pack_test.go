package templates_test

import (
	"io/fs"
	"strings"
	"testing"

	"github.com/stopyellingatme/spinup/internal/templates"
)

// TestBillingPackUsageMigration checks that the billing pack ships the kit
// migration of ADR 0052 section 10.1 with the class seed (section 17.1).
func TestBillingPackUsageMigration(t *testing.T) {
	t.Parallel()
	pack, err := templates.Load(templates.Embedded(), "billing")
	if err != nil {
		t.Fatal(err)
	}
	const path = "api/db/kit/00023_billing_usage.sql"
	found := false
	for _, file := range pack.Files {
		if file.Path == path {
			found = true
			if file.Class != "seed" {
				t.Errorf("%s has the class %q, want seed", path, file.Class)
			}
		}
	}
	if !found {
		t.Fatalf("the billing pack has no %s", path)
	}
	data, err := fs.ReadFile(pack.FS, "files/"+path)
	if err != nil {
		t.Fatal(err)
	}
	sql := string(data)
	for _, want := range []string{"-- spinup:safe", `SELECT set_config('spinup.audit', '{"kind":"system","source":"migrate"}', true);`,
		"CREATE TABLE billing_usage_keys", "CREATE TABLE billing_usage_totals", "CREATE TABLE billing_hook_events", "CREATE TABLE billing_checkout_sessions", "-- +goose Down"} {
		if !strings.Contains(sql, want) {
			t.Errorf("%s lacks %q", path, want)
		}
	}
	if strings.Contains(strings.ToUpper(sql), "CREATE TRIGGER") {
		t.Errorf("%s creates a trigger, and ADR 0052 section 10.1 gives the tables none", path)
	}
}
