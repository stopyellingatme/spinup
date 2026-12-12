package tenantschema

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestReadConstraintChanges(t *testing.T) {
	for _, tc := range []struct {
		name, change string
		warning      bool
	}{
		{"replace check", "DROP CONSTRAINT notes_title_check, ADD CONSTRAINT notes_title_check CHECK (title IN ('a', 'b'))", false},
		{"drop if exists", "DROP CONSTRAINT IF EXISTS notes_old_fkey", false},
		{"drop foreign key", "DROP CONSTRAINT notes_parent_fkey", false},
		{"check not valid", "ADD CONSTRAINT notes_title_check CHECK (title IS NULL OR title <> '') NOT VALID", false},
		{"validate", "VALIDATE CONSTRAINT notes_title_check", false},
		{"unreadable", "ALTER CONSTRAINT notes_parent_fkey DEFERRABLE", true},
		{"missing drop name", "DROP CONSTRAINT", true},
		{"invalid drop guard", "DROP CONSTRAINT IF notes_parent_fkey", true},
		{"missing validate name", "VALIDATE CONSTRAINT", true},
		{"invalid validate", "VALIDATE CONSTRAINT notes_title_check EXTRA", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			put(t, root, "api/db/migrations/1_notes.sql", `CREATE TABLE notes (
 id bigint, tenant_id bigint, parent_id bigint, title text,
 CONSTRAINT notes_key UNIQUE (tenant_id, id),
 CONSTRAINT notes_parent_fkey FOREIGN KEY (parent_id, tenant_id) REFERENCES notes (id, tenant_id),
 CONSTRAINT notes_title_check CHECK (title <> '')
);`)
			put(t, root, "api/db/migrations/2_change.sql", "ALTER TABLE notes "+tc.change+";")
			schema, err := Read(root)
			if err != nil {
				t.Fatal(err)
			}
			if tc.warning {
				if len(schema.Warnings) != 1 || schema.Warnings[0] != "api/db/migrations/2_change.sql:1: cannot read the constraint change" {
					t.Fatalf("warnings = %v", schema.Warnings)
				}
			} else if len(schema.Warnings) != 0 {
				t.Fatalf("warnings = %v", schema.Warnings)
			}
			notes := schema.Tables["notes"]
			_, hasParent := notes.Constraints["notes_parent_fkey"]
			if !notes.tenantKey() || hasParent == (tc.name == "drop foreign key") || len(notes.Columns) != 4 {
				t.Fatalf("table = %+v", notes)
			}
		})
	}
}

func TestReadForeignKeyNotValid(t *testing.T) {
	root := t.TempDir()
	put(t, root, "api/db/migrations/1_notes.sql", "CREATE TABLE notes (id bigint, tenant_id bigint, parent_id bigint);")
	put(t, root, "api/db/migrations/2_change.sql", "ALTER TABLE notes ADD CONSTRAINT notes_parent_fkey FOREIGN KEY (parent_id, tenant_id) REFERENCES notes (id, tenant_id) NOT VALID;")
	before, err := Read(root)
	if err != nil {
		t.Fatal(err)
	}
	put(t, root, "api/db/migrations/3_validate.sql", "ALTER TABLE notes VALIDATE CONSTRAINT notes_parent_fkey;")
	after, err := Read(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, schema := range []Schema{before, after} {
		key := schema.Tables["notes"].Constraints["notes_parent_fkey"]
		if len(schema.Warnings) != 0 || key.Target != "notes" || strings.Join(key.Columns, ",") != "parent_id,tenant_id" || strings.Join(key.References, ",") != "id,tenant_id" {
			t.Fatalf("schema = %+v, key = %+v", schema, key)
		}
	}
}

func TestReadMigrationOrder(t *testing.T) {
	for _, numbered := range []bool{true, false} {
		name := "unnumbered"
		create, alter, drop := "!a_create.sql", "!b_alter.sql", "!c_drop.sql"
		if numbered {
			name = "numbered"
			create, alter, drop = "2_notes.sql", "00019_tenancy.sql", "20_drop.sql"
		}
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			dir := "api/db/migrations/"
			put(t, root, dir+create, "CREATE TABLE notes (id bigint); CREATE TABLE removed (id bigint);")
			put(t, root, dir+alter, "ALTER TABLE notes ADD COLUMN tenant_id bigint; CREATE UNIQUE INDEX notes_key ON notes (tenant_id, id);")
			put(t, root, dir+drop, "DROP TABLE removed;")
			if !numbered {
				put(t, root, dir+"2_first.sql", "CREATE TABLE first (id bigint);")
				put(t, root, dir+"!z_last.sql", "DROP TABLE first;")
			}
			schema, err := Read(root)
			if err != nil {
				t.Fatal(err)
			}
			notes := schema.Tables["notes"]
			if len(schema.Warnings) != 0 || len(schema.Tables) != 1 || notes == nil || !notes.tenantKey() {
				t.Fatalf("schema = %+v", schema)
			}
			if _, ok := notes.Columns["tenant_id"]; !ok {
				t.Fatalf("columns = %+v", notes.Columns)
			}
		})
	}
}

func TestReadQualifiedTable(t *testing.T) {
	for _, table := range []string{"public.notes", "appdb.public.notes", `"appdb"."public"."notes"`} {
		t.Run(table, func(t *testing.T) {
			root := t.TempDir()
			put(t, root, filepath.Join("api/db/migrations", "2_notes.sql"), "CREATE TABLE "+table+" (id bigint); ALTER TABLE "+table+" ADD COLUMN tenant_id bigint; CREATE UNIQUE INDEX notes_key ON "+table+" (tenant_id, id);")
			schema, err := Read(root)
			if err != nil {
				t.Fatal(err)
			}
			notes := schema.Tables["notes"]
			if len(schema.Warnings) != 0 || len(schema.Tables) != 1 || notes == nil || !notes.tenantKey() {
				t.Fatalf("schema = %+v", schema)
			}
			if _, ok := notes.Columns["tenant_id"]; !ok {
				t.Fatalf("columns = %+v", notes.Columns)
			}
		})
	}
}

func TestReadExclusionConstraint(t *testing.T) {
	for _, exclude := range []string{
		"CONSTRAINT notes_no_overlap EXCLUDE USING gist (tenant_id WITH =, span WITH &&)",
		"EXCLUDE USING gist (tenant_id WITH =, span WITH &&)",
	} {
		t.Run(exclude, func(t *testing.T) {
			root := t.TempDir()
			put(t, root, filepath.Join("api/db/migrations", "2_notes.sql"), "CREATE TABLE notes (id bigint, tenant_id bigint NOT NULL, span tstzrange, UNIQUE (tenant_id, id), "+exclude+");")
			schema, err := Read(root)
			if err != nil {
				t.Fatal(err)
			}
			notes := schema.Tables["notes"]
			if len(schema.Warnings) != 0 || notes == nil || !notes.tenantKey() {
				t.Fatalf("schema = %+v", schema)
			}
			if _, ok := notes.Columns["exclude"]; ok || len(notes.Columns) != 3 {
				t.Fatalf("columns = %+v", notes.Columns)
			}
		})
	}
}

func TestReadColumnDefaults(t *testing.T) {
	for _, change := range []string{
		"ALTER TABLE notes ALTER COLUMN title SET DEFAULT 'a';",
		"ALTER TABLE notes ALTER title SET DEFAULT now()::text;",
		"ALTER TABLE notes ALTER COLUMN title DROP DEFAULT;",
	} {
		t.Run(change, func(t *testing.T) {
			root := t.TempDir()
			put(t, root, filepath.Join("api/db/migrations", "2_notes.sql"), "CREATE TABLE notes (id bigint, tenant_id bigint NOT NULL, title text, UNIQUE (tenant_id, id));\n"+change)
			schema, err := Read(root)
			if err != nil {
				t.Fatal(err)
			}
			if len(schema.Warnings) != 0 || !schema.Tables["notes"].tenantKey() {
				t.Fatalf("schema = %+v", schema)
			}
		})
	}
}
