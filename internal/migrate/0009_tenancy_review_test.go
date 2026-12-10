package migrate_test

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stopyellingatme/spinup/internal/db/lint"
	"github.com/stopyellingatme/spinup/internal/manifest"
	"github.com/stopyellingatme/spinup/internal/migrate"
	"github.com/stopyellingatme/spinup/internal/tenancy"
)

// importsIndexed is a handwritten tenant table. The test cases add more statements after it.
const importsIndexed = `-- +goose Up
CREATE TABLE imports (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    user_id bigint NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    source text NOT NULL
);
CREATE UNIQUE INDEX imports_user_id_id_idx ON imports (user_id, id);
%s
-- +goose Down
DROP TABLE imports;
`

// handwrittenApp writes an app with the auth module, the given app migrations, and a
// confirmed resource list with the given tables. It returns the root.
func handwrittenApp(t *testing.T, migrations map[string]string, tables ...tenancy.Table) string {
	t.Helper()
	root := t.TempDir()
	copyTenancyDir(t, tenancyBase, root, nil)
	list := tenancy.List{Schema: 1, Confirmed: true}
	for _, table := range tables {
		list.Put(table)
	}
	files := map[string]string{tenancy.ListPath: string(list.Marshal())}
	for name, data := range migrations {
		files["api/db/migrations/"+name] = data
	}
	writeTenancyFiles(t, root, files)
	return root
}

// applyTenancyApp runs Plan and Apply on root. It returns the migration that Apply wrote.
func applyTenancyApp(t *testing.T, root string) string {
	t.Helper()
	if _, err := tenancyPlan(t, root, tenancyLock(t)); err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if err := tenancyMigration(t).Apply(&migrate.Ctx{Root: root, Answers: map[string]any{}, Lock: tenancyLock(t)}); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	matches, err := filepath.Glob(filepath.Join(root, "api/db/migrations/*_tenancy.sql"))
	if err != nil || len(matches) != 1 {
		t.Fatalf("tenancy migrations = %v, %v, want one", matches, err)
	}
	return readTenancyFile(t, matches[0])
}

// TestTenancyExistingIndex checks the index names of the migration against the indexes of
// the earlier app migrations. The Up part makes no index that exists, and the Down part
// drops only what the Up part made. A name that an object of another shape uses stops the
// codemod.
func TestTenancyExistingIndex(t *testing.T) {
	t.Parallel()
	const create = "CREATE INDEX imports_user_id_idx ON imports (user_id);"
	const drop = "DROP INDEX imports_user_id_idx;"
	for _, tc := range []struct {
		name, extra string
		// later is a second, later migration.
		later      string
		makesIndex bool
		err        string
	}{
		{name: "no index", makesIndex: true},
		{name: "same name and columns", extra: "CREATE INDEX imports_user_id_idx ON imports (user_id);"},
		{name: "same name in a later migration", later: "-- +goose Up\nCREATE INDEX IF NOT EXISTS imports_user_id_idx ON imports USING btree (user_id);\n"},
		{name: "unique index with the same name", extra: "CREATE UNIQUE INDEX imports_user_id_idx ON imports (user_id);"},
		{name: "index with no name", extra: "CREATE INDEX ON imports (user_id);"},
		{name: "other name, same columns", extra: "CREATE INDEX imports_by_maker ON imports (user_id);"},
		{name: "unique constraint on the column", extra: "ALTER TABLE imports ADD CONSTRAINT imports_one_each UNIQUE (user_id);"},
		{name: "index dropped again", extra: "CREATE INDEX imports_user_id_idx ON imports (user_id);\nDROP INDEX imports_user_id_idx;", makesIndex: true},
		{name: "index renamed", extra: "CREATE INDEX imports_user_id_idx ON imports (user_id);\nALTER INDEX imports_user_id_idx RENAME TO imports_maker_idx;"},
		{name: "partial index, other name", extra: "CREATE INDEX imports_recent ON imports (user_id) WHERE source <> '';", makesIndex: true},
		{name: "index with more columns, other name", extra: "CREATE INDEX imports_maker_source ON imports (user_id, source);", makesIndex: true},
		{name: "Down part is not read", later: "-- +goose Up\nSELECT 1;\n-- +goose Down\nCREATE INDEX imports_user_id_idx ON imports (user_id);\n", makesIndex: true},
		{name: "same name, other columns", extra: "CREATE INDEX imports_user_id_idx ON imports (source);", err: "the index imports_user_id_idx on imports (source)"},
		{name: "same name, partial", extra: "CREATE INDEX imports_user_id_idx ON imports (user_id) WHERE source <> '';", err: "the index imports_user_id_idx on imports"},
		{name: "same name on another table", extra: "CREATE TABLE logs (id bigint PRIMARY KEY, user_id bigint NOT NULL);\nCREATE INDEX imports_user_id_idx ON logs (user_id);", err: "the index imports_user_id_idx on logs (user_id)"},
		{name: "tenant key name in use", extra: "CREATE INDEX imports_tenant_id_id_idx ON imports (source);", err: "the index imports_tenant_id_id_idx on imports (source)"},
		{name: "constraint with the name", extra: "ALTER TABLE imports ADD CONSTRAINT imports_tenant_id_id_idx UNIQUE (source);", err: "the constraint imports_tenant_id_id_idx on imports (source)"},
		{name: "table with the name", extra: "CREATE TABLE imports_user_id_idx (id bigint PRIMARY KEY);", err: "the table imports_user_id_idx"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			migrations := map[string]string{"00015_create_imports.sql": fmt.Sprintf(importsIndexed, tc.extra)}
			if tc.later != "" {
				migrations["00016_later.sql"] = tc.later
			}
			tables := []tenancy.Table{{Name: "imports", Scope: tenancy.ScopeTenant}}
			for _, other := range []string{"logs", "imports_user_id_idx"} {
				if strings.Contains(tc.extra, "CREATE TABLE "+other+" ") {
					tables = append(tables, tenancy.Table{Name: other, Scope: tenancy.ScopeShared, Reason: "a test table"})
				}
			}
			root := handwrittenApp(t, migrations, tables...)
			if tc.err != "" {
				_, err := tenancyPlan(t, root, tenancyLock(t))
				if err == nil || !strings.Contains(err.Error(), tc.err) || !strings.Contains(err.Error(), "\nTry: ") {
					t.Fatalf("Plan error = %v, want one that names %q with a Try: line", err, tc.err)
				}
				before := snapshot(t, root)
				if err := tenancyMigration(t).Apply(&migrate.Ctx{Root: root, Answers: map[string]any{}, Lock: tenancyLock(t)}); err == nil {
					t.Fatal("Apply passed, want the error of Plan")
				}
				if !mapsEqual(before, snapshot(t, root)) {
					t.Fatal("a failed Apply changed the app")
				}
				return
			}
			sql := applyTenancyApp(t, root)
			up, down, _ := strings.Cut(sql, "-- +goose Down\n")
			if got := strings.Contains(up, create); got != tc.makesIndex {
				t.Fatalf("the Up part makes imports_user_id_idx: %v, want %v\n%s", got, tc.makesIndex, up)
			}
			if got := strings.Contains(down, drop); got != tc.makesIndex {
				t.Fatalf("the Down part drops imports_user_id_idx: %v, want %v\n%s", got, tc.makesIndex, down)
			}
			for _, line := range []string{"CREATE UNIQUE INDEX imports_tenant_id_id_idx ON imports (tenant_id, id);", "DROP INDEX imports_user_id_id_idx;"} {
				if !strings.Contains(up, line) {
					t.Fatalf("the Up part has no line %q", line)
				}
			}
			// Each allow-destructive note stands before a statement.
			if strings.Contains(sql, "move\n\n") || strings.Contains(sql, "move\nALTER TABLE imports ENABLE") {
				t.Fatalf("an allow-destructive note has no statement:\n%s", sql)
			}
			runTenancySQL(t, root)
		})
	}
}

// quotedTables holds tables whose names need quotes in SQL: upper-case letters, a space,
// and a reserved word. A named and an unnamed composite reference use quoted columns.
const quotedTables = `-- +goose Up
CREATE TABLE "Projects" (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    user_id bigint NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    name text NOT NULL
);
CREATE UNIQUE INDEX "Projects_user_id_id_idx" ON "Projects" (user_id, id);
CREATE TABLE "order" (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    user_id bigint NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    "ProjectId" bigint NOT NULL,
    CONSTRAINT "Order_Project" FOREIGN KEY ("ProjectId", user_id) REFERENCES "Projects" (id, user_id)
);
CREATE UNIQUE INDEX order_user_id_id_idx ON "order" (user_id, id);
CREATE TABLE "Line Items" (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    user_id bigint NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    "ProjectId" bigint NOT NULL,
    FOREIGN KEY ("ProjectId", user_id) REFERENCES "Projects" (id, user_id)
);
CREATE INDEX "Line Items_user_id_idx" ON "Line Items" (user_id);

-- +goose Down
DROP TABLE "Line Items";
DROP TABLE "order";
DROP TABLE "Projects";
`

// TestTenancyQuotedNames checks that the migration quotes each name that PostgreSQL needs
// quotes for, and keeps its case. A plain lower-case name has no quotes.
func TestTenancyQuotedNames(t *testing.T) {
	t.Parallel()
	root := handwrittenApp(t, map[string]string{"00015_create_quoted.sql": quotedTables},
		tenancy.Table{Name: "Projects", Scope: tenancy.ScopeTenant},
		tenancy.Table{Name: "order", Scope: tenancy.ScopeTenant},
		tenancy.Table{Name: "Line Items", Scope: tenancy.ScopeTenant})
	sql := applyTenancyApp(t, root)
	up, down, _ := strings.Cut(sql, "-- +goose Down\n")
	for _, line := range []string{
		`ALTER TABLE "Projects" ADD COLUMN tenant_id bigint REFERENCES tenants(id) ON DELETE CASCADE;`,
		`UPDATE "Projects" AS r SET tenant_id = t.id FROM tenants AS t WHERE t.personal_user_id = r.user_id;`,
		`CREATE UNIQUE INDEX "Projects_tenant_id_id_idx" ON "Projects" (tenant_id, id);`,
		`CREATE INDEX "Projects_user_id_idx" ON "Projects" (user_id);`,
		`ALTER TABLE "order" DISABLE TRIGGER USER;`,
		`CREATE UNIQUE INDEX order_tenant_id_id_idx ON "order" (tenant_id, id);`,
		`CREATE INDEX order_user_id_idx ON "order" (user_id);`,
		`ALTER TABLE "order" DROP CONSTRAINT "Order_Project";`,
		`ALTER TABLE "order" ADD CONSTRAINT "Order_Project" FOREIGN KEY ("ProjectId", tenant_id) REFERENCES "Projects" (id, tenant_id);`,
		`ALTER TABLE "Line Items" DROP CONSTRAINT "Line Items_ProjectId_user_id_fkey";`,
		`ALTER TABLE "Line Items" ADD CONSTRAINT "Line Items_ProjectId_user_id_fkey" FOREIGN KEY ("ProjectId", tenant_id) REFERENCES "Projects" (id, tenant_id);`,
		`DROP INDEX "Projects_user_id_id_idx";`,
		`DROP INDEX order_user_id_id_idx;`,
	} {
		if !strings.Contains(up, line+"\n") {
			t.Errorf("the Up part has no line %s", line)
		}
	}
	// "Line Items" already has the index on (user_id).
	if strings.Contains(up, `CREATE INDEX "Line Items_user_id_idx"`) || strings.Contains(down, `DROP INDEX "Line Items_user_id_idx"`) {
		t.Errorf("the migration makes or drops the index that exists:\n%s", sql)
	}
	for _, line := range []string{
		`IF EXISTS (SELECT 1 FROM "Line Items" AS r LEFT JOIN tenants AS t ON t.personal_user_id = r.user_id WHERE t.id IS DISTINCT FROM r.tenant_id) THEN`,
		`RAISE EXCEPTION 'cannot move Line Items back: a row belongs to a tenant that is not the personal tenant of its maker. Try: restore the backup from before the upgrade (docs/upgrade/tenancy.md).';`,
		`CREATE UNIQUE INDEX "Projects_user_id_id_idx" ON "Projects" (user_id, id);`,
		`ALTER TABLE "order" ADD CONSTRAINT "Order_Project" FOREIGN KEY ("ProjectId", user_id) REFERENCES "Projects" (id, user_id);`,
		`DROP INDEX "Projects_user_id_idx";`,
		`ALTER TABLE "Projects" DROP COLUMN tenant_id;`,
	} {
		if !strings.Contains(down, line+"\n") {
			t.Errorf("the Down part has no line %s", line)
		}
	}
	findings, err := lint.LintDirs(filepath.Join(root, "api/db/kit"), filepath.Join(root, "api/db/migrations"))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range findings {
		if strings.HasSuffix(f.File, "_tenancy.sql") {
			t.Errorf("lint: %s:%d: %s: %s", f.File, f.Line, f.Rule, f.Message)
		}
	}
	runTenancySQL(t, root)
}

// runTenancySQL runs the Up parts of the app migrations under root, then the Down part of
// the tenancy migration, on PostgreSQL in a new schema. Tables users and tenants stand in
// for the kit. It skips without DATABASE_URL or psql.
func runTenancySQL(t *testing.T, root string) {
	t.Helper()
	url := os.Getenv("DATABASE_URL")
	if url == "" {
		return
	}
	psql, err := exec.LookPath("psql")
	if err != nil {
		t.Skip("psql is missing")
	}
	schema := fmt.Sprintf("tenancy_%d", os.Getpid())
	schema += "_" + strings.ToLower(strings.NewReplacer("/", "_", " ", "_", ",", "_", "-", "_", "'", "_").Replace(t.Name()))
	if len(schema) > 60 {
		schema = schema[:60]
	}
	run := func(sql string) (string, error) {
		cmd := exec.CommandContext(t.Context(), psql, url, "-X", "-q", "-v", "ON_ERROR_STOP=1", "-1", "-f", "-")
		cmd.Stdin = strings.NewReader("SET search_path TO \"" + schema + "\";\n" + sql)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	if out, err := exec.CommandContext(t.Context(), psql, url, "-X", "-q", "-v", "ON_ERROR_STOP=1", "-c", `CREATE SCHEMA "`+schema+`"`).CombinedOutput(); err != nil {
		t.Fatalf("create schema: %v\n%s", err, out)
	}
	t.Cleanup(func() {
		// t.Context ends before the cleanup runs.
		_ = exec.CommandContext(context.Background(), psql, url, "-X", "-q", "-c", `DROP SCHEMA "`+schema+`" CASCADE`).Run()
	})
	var up strings.Builder
	up.WriteString("CREATE TABLE users (id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY);\n")
	up.WriteString("CREATE TABLE tenants (id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY, personal_user_id bigint UNIQUE REFERENCES users(id));\n")
	up.WriteString("INSERT INTO users DEFAULT VALUES;\nINSERT INTO tenants (personal_user_id) SELECT id FROM users;\n")
	files, err := filepath.Glob(filepath.Join(root, "api/db/migrations/*.sql"))
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(files)
	var down string
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		part, rest, _ := strings.Cut(string(data), "-- +goose Down\n")
		up.WriteString(part + "\n")
		if strings.HasSuffix(file, "_tenancy.sql") {
			down = rest
		}
	}
	if out, err := run(up.String()); err != nil {
		t.Fatalf("the Up parts fail on PostgreSQL: %v\n%s", err, out)
	}
	if out, err := run(down); err != nil {
		t.Fatalf("the Down part fails on PostgreSQL: %v\n%s", err, out)
	}
}

// TestTenancyIsolationRender checks a tenant resource whose isolation test spinup cannot
// render after the migration: the handler of projects has no Get function that the
// renderer reads. Plan names the isolation test, and each other planned file of projects,
// as a manual step with the reason. Apply writes none of these files.
func TestTenancyIsolationRender(t *testing.T) {
	t.Parallel()
	const handler = "api/internal/handlers/projects.go"
	text := readTenancyFile(t, tenancyCorpus+"/"+handler)
	if strings.Count(text, ") GetProject(") != 1 {
		t.Fatal("the projects handler has no GetProject")
	}
	edited := strings.Replace(text, ") GetProject(", ") GetProjectByID(", 1)
	root := t.TempDir()
	tenancyApp(t, root, map[string]string{tenancy.ListPath: tenancyList(true), handler: edited})
	changes, err := tenancyPlan(t, root, tenancyLock(t))
	if err != nil {
		t.Fatal(err)
	}
	const isolation = "api/internal/handlers/projects_tenant_test.go"
	manual := map[string]string{}
	for _, c := range changes {
		if strings.HasPrefix(c.Desc, "Manual step: ") {
			manual[c.Path] = c.Desc
		} else if strings.Contains(c.Path, "projects") && c.Path != "api/db/migrations/00019_tenancy.sql" {
			t.Errorf("Plan replaces %s: %s", c.Path, c.Desc)
		}
	}
	desc, ok := manual[isolation]
	if !ok {
		t.Fatalf("Plan = %v, want a manual step for %s", changes, isolation)
	}
	for _, want := range []string{"cannot read the Get guard for projects", `"isolation tests"`, "docs/upgrade/tenancy.md"} {
		if !strings.Contains(desc, want) {
			t.Fatalf("the manual step %q has no %q", desc, want)
		}
	}
	for _, p := range []string{handler, "api/db/queries/projects.sql", "api/openapi/schemas/project.yaml"} {
		if _, ok := manual[p]; !ok {
			t.Fatalf("Plan = %v, want a manual step for %s", changes, p)
		}
	}
	before := snapshot(t, root)
	if err := tenancyMigration(t).Apply(&migrate.Ctx{Root: root, Answers: map[string]any{}, Lock: tenancyLock(t)}); err != nil {
		t.Fatal(err)
	}
	after := snapshot(t, root)
	if _, ok := after[filepath.Join(root, isolation)]; ok {
		t.Fatalf("Apply wrote %s", isolation)
	}
	for p := range manual {
		full := filepath.Join(root, filepath.FromSlash(p))
		if before[full] != after[full] {
			t.Errorf("Apply changed %s, which Plan names as a manual step", p)
		}
	}
	// The notes files still move, with the isolation test of notes.
	if _, ok := after[filepath.Join(root, "api/internal/handlers/notes_tenant_test.go")]; !ok {
		t.Fatal("Apply did not write the isolation test of notes")
	}

	// The report names the isolation test after the merge, with the reason.
	var lines []string
	for _, line := range tenancyReportLines(t, root, tenancyLock(t)) {
		if strings.Contains(line, isolation) {
			lines = append(lines, line)
		}
	}
	if len(lines) != 1 || !strings.Contains(lines[0], "cannot read the Get guard for projects") || !strings.Contains(lines[0], `(see docs/upgrade/tenancy.md, "isolation tests")`) {
		t.Fatalf("report lines for %s = %q, want one with the reason and the guide section", isolation, lines)
	}
}

// TestTenancyReportSharedFiles checks api/openapi/schemas/audit_event.yaml and
// api/internal/handlers/tenant_schema_test.go in the report: a file with edits gets a manual
// step, and a file in the form of 0009_tenancy gets none. The lines are in path order. An app
// with no audit module gets no line for the audit schema.
func TestTenancyReportSharedFiles(t *testing.T) {
	t.Parallel()
	const schemaTest = "api/internal/handlers/tenant_schema_test.go"
	audit := readTenancyFile(t, tenancyAfter+"/"+tenancyAuditSchema)
	schema := readTenancyFile(t, tenancyAfter+"/"+schemaTest)
	editedAudit := strings.Replace(audit, "    action:\n", "    # The owner changed this file.\n    action:\n", 1)
	editedSchema := strings.Replace(schema, "func TestTenantSchema(", "// The owner changed this file.\nfunc TestTenantSchema(", 1)
	noAudit := tenancyLock(t)
	noAudit.Packs = slices.DeleteFunc(slices.Clone(noAudit.Packs), func(p string) bool { return p == "audit" })
	for _, tc := range []struct {
		name  string
		files map[string]string
		lock  *manifest.Lock
		want  []string
	}{
		{"pristine", nil, tenancyLock(t), nil},
		{"edited", map[string]string{tenancyAuditSchema: editedAudit, schemaTest: editedSchema}, tenancyLock(t), []string{schemaTest, tenancyAuditSchema}},
		{"edited, no audit module", map[string]string{tenancyAuditSchema: editedAudit, schemaTest: editedSchema}, noAudit, []string{schemaTest}},
		{"no audit schema", map[string]string{tenancyAuditSchema: "-"}, tenancyLock(t), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, after := tenancyCase(t, map[string]string{tenancy.ListPath: tenancyList(true)}, "confirmed", tc.files)
			var got []string
			for _, line := range tenancyReportLines(t, after, tc.lock) {
				for _, p := range []string{tenancyAuditSchema, schemaTest} {
					if strings.Contains(line, p) {
						got = append(got, p)
						if !strings.Contains(line, `(see docs/upgrade/tenancy.md, "edited files")`) {
							t.Errorf("the line %q names no section of the guide", line)
						}
					}
				}
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("report names %v, want %v", got, tc.want)
			}
		})
	}
}
