package tenantschema

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stopyellingatme/spinup/internal/doctor"
	"github.com/stopyellingatme/spinup/internal/manifest"
)

func put(t *testing.T, root, path, data string) {
	t.Helper()
	path = filepath.Join(root, path)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}

const valid = `CREATE TABLE notes (
 id bigint PRIMARY KEY,
 tenant_id bigint NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
 user_id bigint NOT NULL REFERENCES users(id),
 title text NOT NULL
);
CREATE UNIQUE INDEX notes_tenant_id_id_idx ON notes (tenant_id, id);`

func app(t *testing.T, migration, scope string) string {
	t.Helper()
	root := t.TempDir()
	put(t, root, "spinup.toml", "modules = [\"auth\"]\n")
	lock := manifest.New()
	lock.Packs = []string{"auth"}
	lock.Files["api/db/kit/00012_tenants.sql"] = manifest.FileEntry{Class: manifest.Managed, Template: "api/db/kit/00012_tenants.sql", Mode: "0644", Hash: "sha256:" + strings.Repeat("0", 64)}
	if err := lock.Save(filepath.Join(root, "spinup.lock")); err != nil {
		t.Fatal(err)
	}
	put(t, root, "api/db/migrations/00013_notes.sql", "-- +goose Up\n"+migration+"\n-- +goose Down\nDROP TABLE notes;")
	if scope != "" {
		put(t, root, "spinup.resources.toml", "schema = 1\n[[tables]]\nname = \"notes\"\nscope = \""+scope+"\"\nreason = \"review by the owner\"\n")
	}
	return root
}

func TestSchema(t *testing.T) {
	for _, tc := range []struct {
		name, sql, scope string
		status           doctor.Status
		want             string
	}{
		{"valid", valid, "tenant", doctor.OK, ""},
		{"no entry", valid, "", doctor.Fail, "spinup.resources.toml"},
		{"no column", "CREATE TABLE notes (id bigint);", "tenant", doctor.Fail, "tenant_id"},
		{"nullable", strings.Replace(valid, "bigint NOT NULL REFERENCES tenants", "bigint REFERENCES tenants", 1), "tenant", doctor.Fail, "tenant_id"},
		{"wrong type", strings.Replace(valid, "tenant_id bigint", "tenant_id integer", 1), "tenant", doctor.Fail, "tenant_id"},
		{"wrong target", strings.Replace(valid, "REFERENCES tenants(id)", "REFERENCES users(id)", 1), "tenant", doctor.Fail, "tenant_id"},
		{"no key", strings.Split(valid, "CREATE UNIQUE INDEX")[0], "tenant", doctor.Fail, "unique"},
		{"wrong key", strings.Replace(valid, "(tenant_id, id)", "(user_id, id)", 1), "tenant", doctor.Fail, "unique"},
		{"shared column", valid, "shared", doctor.Fail, "tenant_id"},
		{"shared", "CREATE TABLE notes (id bigint PRIMARY KEY);", "shared", doctor.OK, ""},
		{"manual", valid, "manual", doctor.Warn, "notes"},
		{"dropped", valid + "DROP TABLE notes;", "", doctor.OK, ""},
		{"empty", "", "", doctor.OK, ""},
		{"unknown constraint", valid + "\nALTER TABLE notes ALTER CONSTRAINT notes_fkey DEFERRABLE;", "tenant", doctor.Warn, "api/db/migrations/00013_notes.sql:"},
		{"inline unique", strings.Replace(strings.Split(valid, "CREATE UNIQUE INDEX")[0], "title text NOT NULL", "title text NOT NULL, UNIQUE (tenant_id, id)", 1), "tenant", doctor.OK, ""},
		{"alter unique", strings.Split(valid, "CREATE UNIQUE INDEX")[0] + "ALTER TABLE notes ADD CONSTRAINT notes_key UNIQUE (tenant_id, id);", "tenant", doctor.OK, ""},
		{"drop index", valid + "DROP INDEX notes_tenant_id_id_idx;", "tenant", doctor.Fail, "unique"},
		{"drop constraint", strings.Split(valid, "CREATE UNIQUE INDEX")[0] + "ALTER TABLE notes ADD CONSTRAINT notes_key UNIQUE (tenant_id, id); ALTER TABLE notes DROP CONSTRAINT notes_key;", "tenant", doctor.Fail, "unique"},
		{"replace check", valid + "ALTER TABLE notes DROP CONSTRAINT notes_title_check, ADD CONSTRAINT notes_title_check CHECK (title IN ('a', 'b'));", "tenant", doctor.OK, ""},
		{"drop if exists", valid + "ALTER TABLE notes DROP CONSTRAINT IF EXISTS notes_old_fkey;", "tenant", doctor.OK, ""},
		{"check not valid", valid + "ALTER TABLE notes ADD CONSTRAINT notes_title_check CHECK (title <> '') NOT VALID;", "tenant", doctor.OK, ""},
		{"validate check", valid + "ALTER TABLE notes VALIDATE CONSTRAINT notes_title_check;", "tenant", doctor.OK, ""},
		{"foreign key not valid", valid + "ALTER TABLE notes ADD CONSTRAINT notes_parent_fkey FOREIGN KEY (id) REFERENCES notes(id) NOT VALID;", "tenant", doctor.Fail, "without the composite tenant key"},
		{"drop composite foreign key", valid + "ALTER TABLE notes ADD CONSTRAINT notes_parent_fkey FOREIGN KEY (id, tenant_id) REFERENCES notes(id, tenant_id); ALTER TABLE notes DROP CONSTRAINT notes_parent_fkey, ADD CONSTRAINT notes_parent_fkey FOREIGN KEY (id) REFERENCES notes(id);", "tenant", doctor.Fail, "without the composite tenant key"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := app(t, tc.sql, tc.scope)
			got := runCheck(context.Background(), &doctor.Context{Root: root})
			if got.Status != tc.status || !strings.Contains(got.Message+got.Try, tc.want) {
				t.Fatalf("result = %+v", got)
			}
			if got.Status == doctor.Fail && got.Try == "" {
				t.Fatal("no Try line")
			}
			if tc.status == doctor.Fail && tc.name != "unknown constraint" && strings.Contains(got.Message, "cannot read the constraint change") {
				t.Fatalf("unexpected warning: %+v", got)
			}
			if tc.name == "no entry" && !strings.Contains(got.Try, "spinup g tenancy") {
				t.Fatalf("result = %+v", got)
			}
		})
	}
}

func TestSchemaDroppedTenantKey(t *testing.T) {
	for _, restore := range []bool{false, true} {
		t.Run(fmt.Sprint(restore), func(t *testing.T) {
			root := app(t, strings.Split(valid, "CREATE UNIQUE INDEX")[0]+"ALTER TABLE notes ADD CONSTRAINT notes_key UNIQUE (tenant_id, id);", "tenant")
			put(t, root, "api/db/migrations/00020_drop.sql", "ALTER TABLE notes DROP CONSTRAINT IF EXISTS notes_key;")
			want := doctor.Fail
			if restore {
				put(t, root, "api/db/migrations/00021_restore.sql", "ALTER TABLE notes ADD CONSTRAINT notes_key UNIQUE (tenant_id, id);")
				want = doctor.OK
			}
			got := runCheck(context.Background(), &doctor.Context{Root: root})
			if got.Status != want || strings.Contains(got.Message, "cannot read the constraint change") {
				t.Fatalf("result = %+v", got)
			}
			if !restore && !strings.Contains(got.Message, "needs a unique key on exactly (tenant_id, id)") {
				t.Fatalf("result = %+v", got)
			}
		})
	}
}

func TestUpgradeAndReferences(t *testing.T) {
	for _, tc := range []struct {
		name, ref string
		status    doctor.Status
	}{
		{"composite", "CONSTRAINT notes_parent_fkey FOREIGN KEY (parent_id, tenant_id) REFERENCES notes (id, tenant_id)", doctor.OK},
		{"plain", "FOREIGN KEY (parent_id) REFERENCES notes (id)", doctor.Fail},
		{"inline plain", "other_id bigint REFERENCES notes(id)", doctor.Fail},
		{"kit reference", "other_id bigint REFERENCES users(id)", doctor.OK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sql := "CREATE TABLE notes (id bigint PRIMARY KEY, user_id bigint NOT NULL REFERENCES users(id), parent_id bigint, " + tc.ref + "); CREATE UNIQUE INDEX notes_user_id_id_idx ON notes (user_id, id);"
			root := app(t, sql, "tenant")
			put(t, root, "api/db/migrations/00019_tenancy.sql", `-- +goose Up
ALTER TABLE notes DISABLE TRIGGER USER;
ALTER TABLE notes ADD COLUMN tenant_id bigint REFERENCES tenants(id) ON DELETE CASCADE;
UPDATE notes AS r SET tenant_id = t.id FROM tenants AS t WHERE t.personal_user_id = r.user_id;
ALTER TABLE notes ALTER COLUMN tenant_id SET NOT NULL;
CREATE UNIQUE INDEX notes_tenant_id_id_idx ON notes (tenant_id, id);
CREATE INDEX notes_user_id_idx ON notes (user_id);
ALTER TABLE notes ENABLE TRIGGER USER;
DROP INDEX notes_user_id_id_idx;
-- +goose Down
ALTER TABLE notes DROP COLUMN tenant_id;`)
			got := runCheck(context.Background(), &doctor.Context{Root: root})
			if got.Status != tc.status {
				t.Fatalf("result = %+v", got)
			}
		})
	}
}

func TestReadiness(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status doctor.Status
	}{{"no auth", doctor.Skip}, {"no migrations", doctor.Skip}, {"old", doctor.Warn}, {"invalid list", doctor.Fail}, {"current", doctor.OK}} {
		t.Run(tc.name, func(t *testing.T) {
			root := app(t, valid, "tenant")
			switch tc.name {
			case "no auth":
				put(t, root, "spinup.toml", "modules = []\n")
			case "no migrations":
				if err := os.RemoveAll(filepath.Join(root, "api/db/migrations")); err != nil {
					t.Fatal(err)
				}
			case "old":
				lock := manifest.New()
				lock.Packs = []string{"auth"}
				if err := lock.Save(filepath.Join(root, "spinup.lock")); err != nil {
					t.Fatal(err)
				}
				put(t, root, "spinup.resources.toml", "bad = [")
			case "invalid list":
				put(t, root, "spinup.resources.toml", "bad = [")
			}
			got := runCheck(context.Background(), &doctor.Context{Root: root})
			if got.Status != tc.status {
				t.Fatalf("result = %+v", got)
			}
			if tc.name == "old" && got.Message+". Try: "+got.Try != "this app is from before the tenancy move. Try: spinup upgrade" {
				t.Fatalf("result = %+v", got)
			}
		})
	}
	for _, check := range doctor.Checks(doctor.Local, false) {
		if check.ID == "tenant-schema" {
			if check.Quick {
				t.Fatal("check is Quick")
			}
			return
		}
	}
	t.Fatal("check is not registered as Local")
}

func TestGeneratedMigrations(t *testing.T) {
	for _, pack := range []string{"auth", "shared", "role", "audit", "owned-ref"} {
		t.Run(pack, func(t *testing.T) {
			root := app(t, "", "")
			paths, err := filepath.Glob("../../../testdata/golden/gen-resource-" + pack + "/api/db/migrations/*.sql")
			if err != nil {
				t.Fatal(err)
			}
			if len(paths) == 0 {
				t.Fatal("golden migration fixture is missing")
			}
			for _, path := range paths {
				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				put(t, root, "api/db/migrations/"+filepath.Base(path), string(data))
			}
			list, err := os.ReadFile("../../../testdata/golden/gen-resource-" + pack + "/spinup.resources.toml")
			if err != nil {
				t.Fatal(err)
			}
			put(t, root, "spinup.resources.toml", string(list))
			got := runCheck(context.Background(), &doctor.Context{Root: root})
			if got.Status != doctor.OK {
				t.Fatalf("result = %+v", got)
			}
		})
	}
}

func TestCompositeChanges(t *testing.T) {
	for _, tc := range []struct {
		name, changes string
		status        doctor.Status
	}{
		{"replace", "ALTER TABLE notes DROP CONSTRAINT notes_parent_fkey; ALTER TABLE notes ADD CONSTRAINT notes_parent_fkey FOREIGN KEY (parent_id, tenant_id) REFERENCES notes (id, tenant_id);", doctor.OK},
		{"wrong order", "ALTER TABLE notes DROP CONSTRAINT notes_parent_fkey; ALTER TABLE notes ADD CONSTRAINT notes_parent_fkey FOREIGN KEY (tenant_id, parent_id) REFERENCES notes (tenant_id, id);", doctor.Fail},
		{"unknown add", "ALTER TABLE notes ADD CONSTRAINT notes_key2 UNIQUE USING INDEX notes_tenant_id_id_idx;", doctor.Warn},
		{"exclusion add", "ALTER TABLE notes ADD CONSTRAINT notes_excl EXCLUDE USING gist (id WITH =);", doctor.OK},
		{"drop nullable", "ALTER TABLE notes ALTER COLUMN tenant_id DROP NOT NULL;", doctor.Fail},
		{"partial key", "DROP INDEX notes_tenant_id_id_idx; CREATE UNIQUE INDEX notes_key ON notes (tenant_id, id) WHERE id > 0;", doctor.Fail},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sql := strings.Replace(valid, "title text NOT NULL", "title text NOT NULL, parent_id bigint, CONSTRAINT notes_parent_fkey FOREIGN KEY (parent_id) REFERENCES notes (id)", 1)
			if tc.name != "replace" && tc.name != "wrong order" {
				sql = valid
			}
			root := app(t, sql, "tenant")
			put(t, root, "api/db/migrations/00019_change.sql", "-- +goose Up\n"+tc.changes)
			got := runCheck(context.Background(), &doctor.Context{Root: root})
			if got.Status != tc.status {
				t.Fatalf("result = %+v", got)
			}
		})
	}
}

func TestAppSpaceAndListEntries(t *testing.T) {
	for _, tc := range []struct {
		name, list, extra string
		status            doctor.Status
	}{
		{"missing entry", "schema = 1\n", "", doctor.Fail},
		{"missing second entry", "schema = 1\n[[tables]]\nname = \"notes\"\nscope = \"tenant\"\n", "CREATE TABLE projects (id bigint);", doctor.Fail},
		{"kit tables excluded", "schema = 1\n[[tables]]\nname = \"notes\"\nscope = \"tenant\"\n", "", doctor.OK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := app(t, valid, "")
			put(t, root, "spinup.resources.toml", tc.list)
			put(t, root, "api/db/kit/00012_tenants.sql", "CREATE TABLE tenants (id bigint PRIMARY KEY); CREATE TABLE users (id bigint PRIMARY KEY);")
			put(t, root, "api/db/migrations/00019_more.sql", tc.extra)
			got := runCheck(context.Background(), &doctor.Context{Root: root})
			if got.Status != tc.status {
				t.Fatalf("result = %+v", got)
			}
		})
	}
}

func TestReviewTableDeclarations(t *testing.T) {
	for _, form := range []string{"CREATE UNLOGGED TABLE notes", "CREATE TABLE IF NOT EXISTS notes", "CREATE TABLE public.notes"} {
		t.Run(form, func(t *testing.T) {
			root := app(t, form+" (id bigint PRIMARY KEY);", "")
			got := runCheck(context.Background(), &doctor.Context{Root: root})
			if got.Status != doctor.Fail || !strings.Contains(got.Message, "notes has no entry") || !strings.Contains(got.Try, "spinup g tenancy") {
				t.Fatalf("result = %+v", got)
			}
			put(t, root, "api/db/migrations/00013_notes.sql", strings.Replace(valid, "CREATE TABLE notes", form, 1))
			put(t, root, "spinup.resources.toml", "schema = 1\n[[tables]]\nname = \"notes\"\nscope = \"tenant\"\n")
			if got := runCheck(context.Background(), &doctor.Context{Root: root}); got.Status != doctor.OK {
				t.Fatalf("valid schema: %+v", got)
			}
		})
	}
}

func TestUnreadTableDeclarations(t *testing.T) {
	for _, sql := range []string{"CREATE UNLOGGED TABLE notes AS SELECT 1 AS id;", "CREATE TABLE notes (LIKE projects INCLUDING ALL);", "CREATE GLOBAL TABLE notes (id bigint);", "CREATE TABLE notes PARTITION OF projects FOR VALUES IN (1);"} {
		root := app(t, sql, "manual")
		schema, err := Read(root)
		if err != nil {
			t.Fatal(err)
		}
		if len(schema.Warnings) != 1 || !strings.Contains(schema.Warnings[0], "api/db/migrations/00013_notes.sql:2:") || !strings.Contains(schema.Warnings[0], "cannot read") {
			t.Fatalf("schema = %+v", schema)
		}
		if got := runCheck(context.Background(), &doctor.Context{Root: root}); got.Status != doctor.Warn || got.Try == "" {
			t.Fatalf("result = %+v", got)
		}
	}
}

func TestTemporaryTables(t *testing.T) {
	for _, prefix := range []string{"CREATE TEMP TABLE", "CREATE TEMPORARY TABLE", "CREATE GLOBAL TEMP TABLE", "CREATE LOCAL TEMPORARY TABLE"} {
		root := app(t, prefix+" notes (id bigint);", "")
		schema, err := Read(root)
		if err != nil || len(schema.Tables) != 0 || len(schema.Warnings) != 0 {
			t.Fatalf("schema = %+v, error = %v", schema, err)
		}
	}
}
