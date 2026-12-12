package resource

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stopyellingatme/spinup/internal/gen"
	"github.com/stopyellingatme/spinup/internal/manifest"
)

// The query file of the moved notes table of testdata/moved.
const movedQueries = "api/db/queries/notes.sql"

// The column lists of the notes resource of tenantRefArgs: the fixed order of a new table,
// and the order of the table after the tenancy migration (ADR 0043 section 15.5).
const (
	newNoteColumns   = "id, tenant_id, user_id, title, project_id, parent_id, created_at, updated_at"
	movedNoteColumns = "id, user_id, title, project_id, parent_id, created_at, updated_at, tenant_id"
)

// movedColumnOrder returns the query file of a new table with the column lists of the moved
// table.
func movedColumnOrder(t *testing.T, queries string) string {
	t.Helper()
	if strings.Count(queries, newNoteColumns) != 3 {
		t.Fatalf("the query file has %d column lists %q, want 3:\n%s", strings.Count(queries, newNoteColumns), newNoteColumns, queries)
	}
	return strings.ReplaceAll(queries, newNoteColumns, movedNoteColumns)
}

func TestColumnNamesFollowTheMigrations(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		moved bool
		want  string
	}{
		{false, "id, user_id, title, project_id, parent_id, created_at, updated_at"},
		{true, movedNoteColumns},
	} {
		def, ok, err := findTable(movedApp(t, tc.moved), "notes")
		if err != nil || !ok {
			t.Fatalf("findTable = %v, %v", ok, err)
		}
		if got := strings.Join(def.columnNames(), ", "); got != tc.want {
			t.Errorf("moved %v: columnNames = %s, want %s", tc.moved, got, tc.want)
		}
	}
}

func TestSchemaOrder(t *testing.T) {
	t.Parallel()
	columns := []string{"id", "tenant_id", "user_id", "title", "created_at", "updated_at"}
	for _, tc := range []struct {
		order []string
		want  []string
	}{
		{nil, columns},
		{[]string{"id", "user_id", "title", "created_at", "updated_at", "tenant_id"}, []string{"id", "user_id", "title", "created_at", "updated_at", "tenant_id"}},
		// A table with another column set keeps the fixed order.
		{[]string{"id", "user_id", "title", "created_at", "updated_at"}, columns},
		{[]string{"id", "user_id", "name", "created_at", "updated_at", "tenant_id"}, columns},
	} {
		if got := schemaOrder(columns, tc.order); !slices.Equal(got, tc.want) {
			t.Errorf("schemaOrder(%v) = %v, want %v", tc.order, got, tc.want)
		}
	}
}

// TestQueriesOfANewTableKeepTheFixedOrder: a new table has no migration yet, so the query
// file keeps the order that the create migration writes.
func TestQueriesOfANewTableKeepTheFixedOrder(t *testing.T) {
	t.Parallel()
	out, err := run(t.Context(), gen.Input{Root: tenantApp(t), Args: tenantRefArgs, Flags: flagSet(t, "--api-only")})
	if err != nil {
		t.Fatal(err)
	}
	if queries := planFile(t, out.Plan, "queries/notes.sql"); strings.Count(queries, newNoteColumns) != 3 {
		t.Fatalf("queries:\n%s", queries)
	}
}

// TestRegeneratedMovedTableKeepsTheSchemaOrder: spinup g resource --force on the app after
// the tenancy migration writes the query file in the order of the moved table, as
// ExistingFiles does.
func TestRegeneratedMovedTableKeepsTheSchemaOrder(t *testing.T) {
	t.Parallel()
	root := movedApp(t, true)
	// The create migration of the old generator has no generated name, so --force writes no
	// migration and keeps the table of the tenancy migration.
	from, to := filepath.Join(root, "api/db/migrations/00009_create_notes.sql"), filepath.Join(root, "api/db/migrations/00009_notes.sql")
	if err := os.Rename(from, to); err != nil {
		t.Fatal(err)
	}
	args := append(slices.Clone(tenantRefArgs), "--api-only", "--force")
	var names, flags []string
	for _, arg := range args {
		if strings.HasPrefix(arg, "--") {
			flags = append(flags, arg)
		} else {
			names = append(names, arg)
		}
	}
	out, err := run(t.Context(), gen.Input{Root: root, Lock: &manifest.Lock{Packs: []string{"base", "api", "web", "auth"}}, Args: names, Flags: flagSet(t, flags...)})
	if err != nil {
		t.Fatal(err)
	}
	queries := planFile(t, out.Plan, "queries/notes.sql")
	if strings.Count(queries, movedNoteColumns) != 3 || strings.Contains(queries, newNoteColumns) {
		t.Fatalf("queries:\n%s", queries)
	}
	if _, ok := out.Plan.Get("api/db/migrations/00009_notes.sql"); ok {
		t.Fatal("--force rewrote the migration of the moved table")
	}
}
