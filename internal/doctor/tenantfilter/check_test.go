package tenantfilter

import (
	"context"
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

func app(t *testing.T, scope, migration string) string {
	t.Helper()
	root := t.TempDir()
	put(t, root, "spinup.toml", "modules = [\"auth\"]\n")
	lock := manifest.New()
	lock.Packs = []string{"auth"}
	lock.Files["api/db/kit/00012_tenants.sql"] = manifest.FileEntry{Class: manifest.Managed, Template: "api/db/kit/00012_tenants.sql", Mode: "0644", Hash: "sha256:" + strings.Repeat("0", 64)}
	if err := lock.Save(filepath.Join(root, "spinup.lock")); err != nil {
		t.Fatal(err)
	}
	put(t, root, "api/db/migrations/00013_notes.sql", migration)
	if scope != "" {
		put(t, root, "spinup.resources.toml", "schema = 1\n[[tables]]\nname = \"notes\"\nscope = \""+scope+"\"\nreason = \"review by the owner\"\n[[tables]]\nname = \"projects\"\nscope = \"tenant\"\n")
	}
	return root
}

func TestConstraintChanges(t *testing.T) {
	for _, tc := range []struct {
		name, change string
		status       doctor.Status
	}{
		{"replace check", "DROP CONSTRAINT notes_title_check, ADD CONSTRAINT notes_title_check CHECK (title IN ('a', 'b'))", doctor.OK},
		{"drop if exists", "DROP CONSTRAINT IF EXISTS notes_old_fkey", doctor.OK},
		{"check not valid", "ADD CONSTRAINT notes_title_check CHECK (title <> '') NOT VALID", doctor.OK},
		{"validate", "VALIDATE CONSTRAINT notes_title_check", doctor.OK},
		{"unreadable", "ALTER CONSTRAINT notes_title_check DEFERRABLE", doctor.Warn},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := app(t, "tenant", "CREATE TABLE notes (id bigint, tenant_id bigint, title text);\nALTER TABLE notes "+tc.change+";")
			put(t, root, "api/db/queries/notes.sql", "-- name: ListNotes :many\nSELECT * FROM notes WHERE tenant_id = $1;")
			got := runCheck(context.Background(), &doctor.Context{Root: root})
			if got.Status != tc.status {
				t.Fatalf("result = %+v", got)
			}
			if tc.status == doctor.Warn && !strings.Contains(got.Message, "api/db/migrations/00013_notes.sql:2: cannot read the constraint change") {
				t.Fatalf("result = %+v", got)
			}
		})
	}
}

func TestStatements(t *testing.T) {
	for _, tc := range []struct {
		name, sql string
		status    doctor.Status
	}{
		{"bound", "SELECT * FROM notes WHERE tenant_id = $1", doctor.OK},
		{"arg", "SELECT * FROM notes WHERE tenant_id = sqlc.arg(tenant_id)", doctor.OK},
		{"narg", "SELECT * FROM notes WHERE tenant_id = sqlc.narg(tenant_id)", doctor.OK},
		{"at", "SELECT * FROM notes WHERE tenant_id = @tenant_id", doctor.OK},
		{"reverse", "SELECT * FROM notes WHERE $1 = tenant_id", doctor.OK},
		{"join equality", "SELECT * FROM notes n JOIN projects p ON n.tenant_id = p.tenant_id WHERE p.tenant_id = $1", doctor.OK},
		{"join bound", "SELECT * FROM notes n JOIN projects p ON p.tenant_id = $1 WHERE n.tenant_id = $2", doctor.OK},
		{"insert", "INSERT INTO notes (title, tenant_id) VALUES ($1, $2)", doctor.OK},
		{"select", "SELECT * FROM notes", doctor.Fail},
		{"update", "UPDATE notes SET title = $1 WHERE id = $2", doctor.Fail},
		{"delete", "DELETE FROM notes WHERE id = $1", doctor.Fail},
		{"projection", "SELECT tenant_id, title FROM notes", doctor.Fail},
		{"returning", "DELETE FROM notes WHERE id = $1 RETURNING tenant_id", doctor.Fail},
		{"literal", "SELECT * FROM notes WHERE tenant_id = 5", doctor.Fail},
		{"null", "SELECT * FROM notes WHERE tenant_id IS NOT NULL", doctor.Fail},
		{"set tenant", "UPDATE notes SET tenant_id = $2 WHERE tenant_id = $1 AND id = $3", doctor.Fail},
		{"insert missing", "INSERT INTO notes (title) VALUES ($1)", doctor.Fail},
		{"join names", "SELECT * FROM notes JOIN projects ON notes.project_id = projects.id WHERE notes.tenant_id = $1", doctor.Fail},
		{"join aliases", "SELECT * FROM notes n JOIN projects p ON n.project_id = p.id WHERE n.tenant_id = $1", doctor.Fail},
		{"comment", "SELECT * FROM notes -- WHERE tenant_id = $1", doctor.Fail},
		{"block comment", "SELECT * FROM notes /* WHERE tenant_id = $1 */", doctor.Fail},
		{"string", "SELECT * FROM notes WHERE title = 'tenant_id = $1'", doctor.Fail},
		{"set only", "UPDATE notes SET title = tenant_id = $1", doctor.Fail},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := app(t, "tenant", "")
			put(t, root, "api/db/queries/notes.sql", "-- name: CheckNotes :many\n"+tc.sql+";\n")
			got := runCheck(context.Background(), &doctor.Context{Root: root})
			if got.Status != tc.status {
				t.Fatalf("result = %+v", got)
			}
			if got.Status == doctor.Fail {
				for _, want := range []string{"api/db/queries/notes.sql", "CheckNotes", "notes"} {
					if !strings.Contains(got.Message, want) {
						t.Errorf("missing %s: %+v", want, got)
					}
				}
				if !strings.Contains(got.Try, "tenant_id") || !strings.Contains(got.Try, "spinup:tenant-scope") {
					t.Errorf("missing fixes: %+v", got)
				}
			}
		})
	}
}

func TestAnnotationsAndScopes(t *testing.T) {
	for _, tc := range []struct {
		name, scope, annotation, sql string
		status                       doctor.Status
	}{
		{"resolver", "tenant", "-- spinup:tenant-scope resolver: resolve the share token\n", "SELECT * FROM notes", doctor.OK},
		{"operator", "tenant", "-- spinup:tenant-scope operator: count across all tenants\n", "SELECT * FROM notes WHERE tenant_id = 5", doctor.OK},
		{"set annotated", "tenant", "-- spinup:tenant-scope operator: move across the tenants\n", "UPDATE notes SET tenant_id = $1", doctor.OK},
		{"unknown", "tenant", "-- spinup:tenant-scope other: count across all tenants\n", "SELECT * FROM notes", doctor.Fail},
		{"empty", "tenant", "-- spinup:tenant-scope resolver:\n", "SELECT * FROM notes", doctor.Fail},
		{"short", "tenant", "-- spinup:tenant-scope resolver: short\n", "SELECT * FROM notes", doctor.Fail},
		{"not adjacent", "tenant", "\n-- spinup:tenant-scope resolver: resolve the share token\n", "SELECT * FROM notes", doctor.Fail},
		{"shared read", "shared", "", "SELECT * FROM notes", doctor.OK},
		{"shared write", "shared", "", "DELETE FROM notes", doctor.Fail},
		{"shared operator", "shared", "-- spinup:tenant-scope operator: shared table, written by operators only\n", "DELETE FROM notes", doctor.OK},
		{"shared resolver", "shared", "-- spinup:tenant-scope resolver: resolve the share token\n", "DELETE FROM notes", doctor.Fail},
		{"manual", "manual", "", "SELECT * FROM notes", doctor.Warn},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := app(t, tc.scope, "")
			put(t, root, "api/db/queries/notes.sql", "-- name: CheckNotes :many\n"+tc.annotation+tc.sql+";\n")
			got := runCheck(context.Background(), &doctor.Context{Root: root})
			if got.Status != tc.status {
				t.Fatalf("result = %+v", got)
			}
			if tc.status == doctor.OK && tc.annotation != "" && !strings.Contains(got.Message, "1 annotated") {
				t.Errorf("no annotation count: %+v", got)
			}
		})
	}
}

func TestMigrationSources(t *testing.T) {
	for _, migration := range []string{"CREATE TABLE notes (id bigint, tenant_id bigint);", "CREATE TABLE notes (id bigint); ALTER TABLE notes ADD COLUMN tenant_id bigint;"} {
		root := app(t, "", migration)
		put(t, root, "api/db/queries/notes.sql", "-- name: CheckNotes :many\nSELECT * FROM notes;")
		if got := runCheck(context.Background(), &doctor.Context{Root: root}); got.Status != doctor.Fail {
			t.Fatalf("result = %+v", got)
		}
	}
}

func TestReadiness(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status doctor.Status
	}{{"no auth", doctor.Skip}, {"no migrations", doctor.Skip}, {"old", doctor.Warn}, {"invalid list", doctor.Fail}, {"current", doctor.OK}} {
		t.Run(tc.name, func(t *testing.T) {
			root := app(t, "tenant", "")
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
		if check.ID == "tenant-filter" {
			if check.Quick {
				t.Fatal("check is Quick")
			}
			return
		}
	}
	t.Fatal("check is not registered as Local")
}

func TestGeneratedQueries(t *testing.T) {
	for _, pack := range []string{"", "auth", "shared", "role", "audit", "owned-ref"} {
		t.Run(pack, func(t *testing.T) {
			root := app(t, "", "")
			fixture := "../../../testdata/golden/" + strings.TrimSuffix("gen-resource-"+pack, "-")
			paths, err := filepath.Glob(fixture + "/api/db/queries/*.sql")
			if err != nil {
				t.Fatal(err)
			}
			if len(paths) == 0 {
				t.Fatal("golden query fixture is missing")
			}
			for _, path := range paths {
				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}

				put(t, root, "api/db/queries/"+filepath.Base(path), string(data))
			}
			list, err := os.ReadFile(fixture + "/spinup.resources.toml")
			if err != nil && (pack != "" || !os.IsNotExist(err)) {
				t.Fatal(err)
			}
			if err == nil {
				put(t, root, "spinup.resources.toml", string(list))
			}
			got := runCheck(context.Background(), &doctor.Context{Root: root})
			if got.Status != doctor.OK {
				t.Fatalf("result = %+v", got)
			}
		})
	}
}

func TestPredicateLocations(t *testing.T) {
	for _, tc := range []struct {
		name, sql string
		status    doctor.Status
	}{
		{"locking read", "SELECT * FROM notes WHERE tenant_id = $1 FOR UPDATE", doctor.OK},
		{"annotation string", "SELECT * FROM notes WHERE tenant_id = $1 AND title = 'spinup:tenant-scope'", doctor.OK},
		{"grouped", "SELECT * FROM notes WHERE (tenant_id = $1)", doctor.OK},
		{"grouped join", "SELECT * FROM notes n JOIN projects p ON (n.tenant_id = p.tenant_id) WHERE (p.tenant_id = $1)", doctor.OK},
		{"qualified suffix", "SELECT * FROM notes JOIN projects p ON notes.project_id = p.id WHERE p.tenant_id = $1", doctor.Fail},
		{"subquery only", "SELECT * FROM notes WHERE id IN (SELECT id FROM notes n WHERE n.tenant_id = $1)", doctor.Fail},
		{"subquery alias", "SELECT * FROM notes WHERE tenant_id = $1 AND id IN (SELECT id FROM notes n)", doctor.Fail},
		{"repeated alias", "SELECT * FROM notes n JOIN notes p ON n.id = p.id WHERE n.tenant_id = $1", doctor.Fail},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := app(t, "tenant", "")
			put(t, root, "api/db/queries/notes.sql", "-- name: CheckNotes :many\n"+tc.sql+";")
			got := runCheck(context.Background(), &doctor.Context{Root: root})
			if got.Status != tc.status {
				t.Fatalf("result = %+v", got)
			}
		})
	}
}

func TestScopeRulesWithTenantColumn(t *testing.T) {
	root := app(t, "shared", "CREATE TABLE notes (id bigint, tenant_id bigint);")
	put(t, root, "api/db/queries/notes.sql", "-- name: CreateNote :exec\nINSERT INTO notes (tenant_id) VALUES ($1);")
	got := runCheck(context.Background(), &doctor.Context{Root: root})
	if got.Status != doctor.Fail || !strings.Contains(got.Message, "operator") {
		t.Fatalf("result = %+v", got)
	}
}

func TestReviewRegressions(t *testing.T) {
	for _, tc := range []struct {
		name, bad, good string
	}{
		{"ValuesSubquery", "SELECT * FROM notes n WHERE EXISTS (VALUES (n.tenant_id=$1))", "SELECT * FROM notes n WHERE n.tenant_id=$1 AND EXISTS (VALUES (true))"},
		{"ValuesScalar", "SELECT * FROM notes n WHERE (VALUES (n.tenant_id=$1))", "SELECT * FROM notes n WHERE n.tenant_id=$1 AND (VALUES (true))"},
		{"QualifiedTable", "SELECT * FROM appdb.public.notes n", "SELECT * FROM appdb.public.notes n WHERE n.tenant_id=$1"},
		{"QuotedQualifiedTable", `SELECT * FROM "appdb"."public"."notes" n`, `SELECT * FROM "appdb"."public"."notes" n WHERE n.tenant_id=$1`},
		{"QualifiedUpdate", "UPDATE appdb.public.notes SET title=$1", "UPDATE appdb.public.notes SET title=$1 WHERE tenant_id=$2"},
		{"QualifiedDelete", "DELETE FROM appdb.public.notes", "DELETE FROM appdb.public.notes WHERE tenant_id=$1"},
		{"QualifiedInsert", "INSERT INTO appdb.public.notes (title) VALUES ($1)", "INSERT INTO appdb.public.notes (tenant_id, title) VALUES ($1, $2)"},
		{"SchemaQualifiedTable", "SELECT * FROM public.notes n", "SELECT * FROM public.notes n WHERE n.tenant_id=$1"},
		{"ModifyingCTE", "WITH c AS (UPDATE notes n SET title=$1 RETURNING *) SELECT * FROM c n WHERE n.tenant_id=$2", "WITH c AS (UPDATE notes n SET title=$1 WHERE n.tenant_id=$2 RETURNING *) SELECT * FROM c n"},
		{"InsertCTE", "WITH c AS (INSERT INTO notes (title) VALUES ($1) RETURNING *) SELECT * FROM c", "WITH c AS (INSERT INTO notes (tenant_id, title) VALUES ($1, $2) RETURNING *) SELECT * FROM c"},
		{"DeleteCTE", "WITH c AS (DELETE FROM notes n RETURNING *) SELECT * FROM c n WHERE n.tenant_id=$2", "WITH c AS (DELETE FROM notes n WHERE n.tenant_id=$2 RETURNING *) SELECT * FROM c n"},
		{"ConflictAssignment", "INSERT INTO notes (id, tenant_id, title) VALUES ($1, $2, $3) ON CONFLICT (tenant_id, id) DO UPDATE SET tenant_id=$4 WHERE notes.tenant_id=$2", "INSERT INTO notes (id, tenant_id, title) VALUES ($1, $2, $3) ON CONFLICT (tenant_id, id) DO UPDATE SET title=excluded.title WHERE notes.tenant_id=$2"},
		{"ConflictTarget", "INSERT INTO notes (id, tenant_id, title) VALUES ($1, $2, $3) ON CONFLICT (id) DO UPDATE SET title=excluded.title WHERE notes.tenant_id=$2", "INSERT INTO notes (id, tenant_id, title) VALUES ($1, $2, $3) ON CONFLICT (tenant_id, id) DO UPDATE SET title=excluded.title WHERE notes.tenant_id=$2"},
		{"ConflictPredicate", "INSERT INTO notes (tenant_id, title) VALUES ($1, $2) ON CONFLICT (tenant_id, id) DO UPDATE SET title=excluded.title", "INSERT INTO notes (tenant_id, title) VALUES ($1, $2) ON CONFLICT (tenant_id, id) DO UPDATE SET title=excluded.title WHERE notes.tenant_id=$1"},
		{"ConflictInferenceScope", "INSERT INTO projects (tenant_id, title) SELECT tenant_id, title FROM notes ON CONFLICT (tenant_id, id) WHERE tenant_id=$1 DO NOTHING", "INSERT INTO projects (tenant_id, title) SELECT tenant_id, title FROM notes WHERE tenant_id=$1 ON CONFLICT (tenant_id, id) DO NOTHING"},
		{"ConflictSourceScope", "INSERT INTO notes (tenant_id, title) SELECT n.tenant_id, n.title FROM notes n WHERE n.tenant_id=$1 ON CONFLICT (tenant_id, id) DO UPDATE SET title=excluded.title", "INSERT INTO notes (tenant_id, title) SELECT n.tenant_id, n.title FROM notes n WHERE n.tenant_id=$1 ON CONFLICT (tenant_id, id) DO UPDATE SET title=excluded.title WHERE notes.tenant_id=$1"},
		{"Only", "SELECT * FROM ONLY notes", "SELECT * FROM ONLY notes WHERE tenant_id=$1"},
		{"CommaAfterExpression", "SELECT n.* FROM plans p JOIN projects r ON EXTRACT(YEAR FROM r.created_at)=2026, notes n WHERE r.tenant_id=$1", "SELECT n.* FROM plans p JOIN projects r ON EXTRACT(YEAR FROM r.created_at)=2026, notes n WHERE r.tenant_id=$1 AND n.tenant_id=$1"},
		{"CommaAfterJoin", "SELECT n.* FROM plans p JOIN projects r ON p.id=r.id, notes n WHERE r.tenant_id=$1", "SELECT n.* FROM plans p JOIN projects r ON p.id=r.id, notes n WHERE r.tenant_id=$1 AND n.tenant_id=$1"},
		{"CommaJoin", "SELECT n.* FROM plans p, notes n", "SELECT n.* FROM plans p, notes n WHERE n.tenant_id=$1"},
		{"DeleteUsing", "DELETE FROM notes n USING projects p WHERE n.tenant_id=$1", "DELETE FROM notes n USING projects p WHERE n.tenant_id=$1 AND p.tenant_id=$1"},
		{"UpdateFrom", "UPDATE notes n SET title=$1 FROM projects p WHERE n.tenant_id=$2", "UPDATE notes n SET title=$1 FROM projects p WHERE n.tenant_id=$2 AND p.tenant_id=$2"},
		{"TupleAfterSubquery", "UPDATE notes SET title=(SELECT p.title FROM projects p WHERE p.tenant_id=$1), (tenant_id, id)=($2, $3) WHERE tenant_id=$1", "UPDATE notes SET title=(SELECT p.title FROM projects p WHERE p.tenant_id=$1), id=$3 WHERE tenant_id=$1"},
		{"TupleAssignment", "UPDATE notes SET (tenant_id, title) = ($2, $3) WHERE tenant_id = $1", "UPDATE notes SET (title, id) = ($2, $3) WHERE tenant_id = $1"},
		{"EscapeString", `SELECT * FROM notes WHERE title=E'foo\' WHERE tenant_id=$1 --';`, `SELECT * FROM notes WHERE title=E'foo\' WHERE tenant_id=$1 --' AND tenant_id=$2;`},
		{"DollarString", `SELECT * FROM notes WHERE title=$$WHERE tenant_id=$1$$`, `SELECT * FROM notes WHERE title=$$WHERE tenant_id=$1$$ AND tenant_id=$2`},
		{"TaggedString", `SELECT * FROM notes WHERE title=$tag$WHERE tenant_id=$1$tag$`, `SELECT * FROM notes WHERE title=$tag$WHERE tenant_id=$1$tag$ AND tenant_id=$2`},
		{"QuotedArgument", `SELECT * FROM notes WHERE tenant_id="$1"`, `SELECT * FROM notes WHERE "tenant_id"=$1`},
		{"QuotedNamedArgument", `SELECT * FROM notes WHERE tenant_id="@tenant_id"`, `SELECT * FROM notes WHERE "tenant_id"=@tenant_id`},
		{"QuotedKeyword", `SELECT "where", tenant_id=$1 FROM notes`, `SELECT "where" FROM notes WHERE "tenant_id"=$1`},
		{"DoubledQuote", `SELECT * FROM notes WHERE title='foo'' WHERE tenant_id=$1'`, `SELECT * FROM notes WHERE title='foo'' WHERE tenant_id=$1' AND tenant_id=$2`},
		{"BlockMarkers", "/*\n-- name: Fake :many\n-- spinup:tenant-scope operator: count across all tenants\n*/\nSELECT * FROM notes", "/*\n-- name: Fake :many\n-- spinup:tenant-scope operator: count across all tenants\n*/\nSELECT * FROM notes WHERE tenant_id=$1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, form := range []struct {
				name, sql string
				status    doctor.Status
			}{{"unsafe", tc.bad, doctor.Fail}, {"safe", tc.good, doctor.OK}} {
				t.Run(form.name, func(t *testing.T) {
					root := app(t, "tenant", "")
					put(t, root, "api/db/queries/notes.sql", "-- name: CheckNotes :many\n"+form.sql)
					got := runCheck(context.Background(), &doctor.Context{Root: root})
					if got.Status != form.status {
						t.Fatalf("SQL: %s\nresult = %+v", form.sql, got)
					}
					if got.Status == doctor.Fail && (got.Try == "" || !strings.Contains(got.Message, "CheckNotes")) {
						t.Fatalf("missing statement or fix: %+v", got)
					}
				})
			}
		})
	}
}

func TestCannotCheck(t *testing.T) {
	for _, sql := range []string{
		"WITH c AS (TABLE notes) SELECT * FROM c",
		"SELECT * FROM notes_for($1)",
		"SELECT * FROM LATERAL notes_for($1)",
		"SELECT * FROM ONLY (notes)",
		"SELECT * FROM (notes n JOIN projects p ON n.id=p.id) WHERE n.tenant_id=$1",
		"MERGE INTO notes USING projects ON notes.id=projects.id WHEN MATCHED THEN DELETE",
		"INSERT INTO notes (tenant_id) VALUES ($1) ON CONFLICT ON CONSTRAINT notes_key DO UPDATE SET title=$2 WHERE tenant_id=$1",
		"SELECT * FROM notes WHERE tenant_id=$1 UNION SELECT * FROM notes",
		"SELECT * FROM notes WHERE tenant_id=$1; SELECT * FROM notes",
		"SELECT * FROM notes WHERE tenant_id=$1 AND title=$tag$unfinished",
	} {
		t.Run(sql, func(t *testing.T) {
			root := app(t, "tenant", "")
			put(t, root, "api/db/queries/notes.sql", "-- name: CheckNotes :many\n"+sql)
			got := runCheck(context.Background(), &doctor.Context{Root: root})
			if got.Status != doctor.Fail || !strings.Contains(got.Message, "cannot check this statement") || !strings.Contains(got.Try, "spinup:tenant-scope") {
				t.Fatalf("result = %+v", got)
			}
		})
	}
}

func TestCommentMarkers(t *testing.T) {
	for _, text := range []string{
		"/*\n-- name: Fake :many\n-- spinup:tenant-scope operator: count across all tenants\n*/",
		"$tag$\n-- name: Fake :many\n-- spinup:tenant-scope operator: count across all tenants\n$tag$",
		"E'first\n-- name: Fake :many\n-- spinup:tenant-scope operator: count across all tenants\nlast'",
	} {
		root := app(t, "tenant", "")
		put(t, root, "api/db/queries/notes.sql", "-- name: CheckNotes :many\nSELECT "+text+" FROM notes WHERE tenant_id=$1")
		got := runCheck(context.Background(), &doctor.Context{Root: root})
		if got.Status != doctor.OK || !strings.Contains(got.Message, "0 annotated") {
			t.Fatalf("result = %+v", got)
		}
	}
}

func TestMissingRealName(t *testing.T) {
	root := app(t, "tenant", "")
	put(t, root, "api/db/queries/notes.sql", "/*\n-- name: Fake :many\n-- spinup:tenant-scope operator: count across all tenants\n*/\nSELECT * FROM notes")
	got := runCheck(context.Background(), &doctor.Context{Root: root})
	if got.Status != doctor.Fail || !strings.Contains(got.Message, "cannot check this statement") || got.Try == "" {
		t.Fatalf("result = %+v", got)
	}
}

func TestConflictForms(t *testing.T) {
	for _, sql := range []string{
		"INSERT INTO notes (tenant_id, title) VALUES ($1, $2) ON CONFLICT DO NOTHING",
		"INSERT INTO notes AS n (tenant_id, title) VALUES ($1, $2) ON CONFLICT (tenant_id, id) DO UPDATE SET title=excluded.title WHERE n.tenant_id=$1",
		"INSERT INTO notes (tenant_id, title) VALUES ($1, $2) ON CONFLICT (tenant_id, id) DO UPDATE SET title=(SELECT p.title FROM projects p WHERE p.tenant_id=$1) WHERE notes.tenant_id=$1",
	} {
		root := app(t, "tenant", "")
		put(t, root, "api/db/queries/notes.sql", "-- name: CheckNotes :many\n"+sql)
		if got := runCheck(context.Background(), &doctor.Context{Root: root}); got.Status != doctor.OK {
			t.Fatalf("SQL: %s\nresult = %+v", sql, got)
		}
	}
}
