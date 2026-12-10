package handlers_test

import (
	"testing"

	kitmigrations "example.com/old/api/db/kit"
	"example.com/old/api/db/migrations"
	"github.com/stopyellingatme/spinup/kit/testkit"
)

// TestTenantSchema checks that each table of the app has a tenant, or is a
// shared table of spinup.resources.toml (ADR 0043 section 8.6). spinup g resource
// writes this file again on each run.
func TestTenantSchema(t *testing.T) {
	t.Parallel()
	pool := testkit.DBWithMigrations(t, migrations.FS, testkit.WithKitMigrations(kitmigrations.FS))
	testkit.AssertTenantSchema(t, pool, testkit.SkipTablesOf(kitmigrations.FS), testkit.SharedTables("announcements"))
}
