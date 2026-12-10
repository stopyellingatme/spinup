package tenantschema

import (
	"path/filepath"
	"testing"
)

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
