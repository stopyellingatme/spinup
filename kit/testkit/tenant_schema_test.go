package testkit_test

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"strings"
	"sync"
	"testing"
	"testing/fstest"

	"github.com/stopyellingatme/spinup/kit/testkit"
)

// recorder is a testing.TB that records each failure and does not stop.
type recorder struct {
	testing.TB
	mu     sync.Mutex
	errors []string
}

func (r *recorder) Helper() {}

func (r *recorder) Errorf(format string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.errors = append(r.errors, fmt.Sprintf(format, args...))
}

func (r *recorder) Fatalf(format string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.errors = append(r.errors, "fatal: "+fmt.Sprintf(format, args...))
}

func (r *recorder) Error(args ...any) { r.Errorf("%s", fmt.Sprint(args...)) }

func (r *recorder) Fatal(args ...any) { r.Fatalf("%s", fmt.Sprint(args...)) }

func (r *recorder) Fail() { r.Errorf("Fail") }

func (r *recorder) FailNow() { r.Fatalf("FailNow") }

// kitTables is the part of the kit schema that the assertion reads.
const kitTables = `
CREATE TABLE users (id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY, email text NOT NULL);
CREATE TABLE tenants (id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY, name text NOT NULL);
CREATE TABLE memberships (
    tenant_id bigint NOT NULL REFERENCES tenants(id),
    user_id bigint NOT NULL REFERENCES users(id),
    PRIMARY KEY (tenant_id, user_id)
);
CREATE TABLE goose_db_version (id serial PRIMARY KEY, version_id bigint NOT NULL);
CREATE TABLE spinup_kit_version (id serial PRIMARY KEY, version_id bigint NOT NULL);
CREATE TABLE river_job (id bigserial PRIMARY KEY, kind text NOT NULL);
`

// kitFS is a kit migration directory that creates the kit tables.
func kitFS() fstest.MapFS {
	return fstest.MapFS{
		"00002_create_auth.sql": {Data: []byte("-- +goose Up\nCREATE TABLE users (id bigint);\nCREATE TABLE IF NOT EXISTS sessions (token text);\n\n-- +goose Down\nDROP TABLE users;\n")},
		"00012_tenants.sql":     {Data: []byte("-- +goose Up\ncreate table public.tenants (id bigint);\nCREATE TABLE \"memberships\" (tenant_id bigint);\n")},
		"README.md":             {Data: []byte("CREATE TABLE notes (id bigint);")},
	}
}

// projects is a correct tenant table.
const projects = `
CREATE TABLE projects (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    tenant_id bigint NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    user_id bigint NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    title text NOT NULL
);
CREATE UNIQUE INDEX projects_tenant_id_id_idx ON projects (tenant_id, id);
`

func assertSchema(t *testing.T, schema string, opts ...testkit.TenantSchemaOption) []string {
	t.Helper()
	pool := testkit.DB(t)
	if _, err := pool.Exec(context.Background(), kitTables+schema); err != nil {
		t.Fatalf("create the schema: %v", err)
	}
	rec := &recorder{TB: t}
	testkit.AssertTenantSchema(rec, pool, append([]testkit.TenantSchemaOption{testkit.SkipTablesOf(kitFS())}, opts...)...)
	return rec.errors
}

func TestAssertTenantSchema(t *testing.T) {
	t.Parallel()
	if os.Getenv("DATABASE_URL") == "" {
		t.Skip("set DATABASE_URL to run the tenant schema tests")
	}
	for _, tt := range []struct {
		name   string
		schema string
		opts   []testkit.TenantSchemaOption
		want   []string // each part must be in one failure. None means a pass.
	}{
		{name: "tenant table", schema: projects},
		{name: "composite reference", schema: projects + `
CREATE TABLE notes (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    tenant_id bigint NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    project_id bigint,
    parent_id bigint,
    CONSTRAINT notes_project_id_fkey FOREIGN KEY (project_id, tenant_id) REFERENCES projects (id, tenant_id),
    CONSTRAINT notes_unique UNIQUE (tenant_id, id),
    CONSTRAINT notes_parent_id_fkey FOREIGN KEY (parent_id, tenant_id) REFERENCES notes (id, tenant_id)
);`},
		{name: "shared table", schema: projects + `
CREATE TABLE countries (id bigint PRIMARY KEY, name text NOT NULL);
CREATE TABLE labels (id bigint PRIMARY KEY, country_id bigint REFERENCES countries(id));
CREATE TABLE tags (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    tenant_id bigint NOT NULL REFERENCES tenants(id),
    country_id bigint REFERENCES countries(id)
);
CREATE UNIQUE INDEX tags_tenant_id_id_idx ON tags (tenant_id, id);
CREATE VIEW country_names AS SELECT name FROM countries;`,
			opts: []testkit.TenantSchemaOption{testkit.SharedTables("countries"), testkit.SharedTables("labels", "absent")}},
		{name: "skipped tables", schema: `CREATE TABLE river_queue (name text PRIMARY KEY); CREATE UNLOGGED TABLE cache (k text);`,
			opts: []testkit.TenantSchemaOption{testkit.SkipTablesOf(fstest.MapFS{"x/00001_more.sql": {Data: []byte("-- +goose Up\nCREATE UNLOGGED TABLE IF NOT EXISTS cache (k text);\n")}})}},
		{name: "no tenant_id", schema: `CREATE TABLE notes (id bigint PRIMARY KEY, title text);`,
			want: []string{"table notes", "has no column tenant_id", "Try:", "SharedTables"}},
		{name: "nullable tenant_id", schema: `
CREATE TABLE notes (id bigint PRIMARY KEY, tenant_id bigint REFERENCES tenants(id));
CREATE UNIQUE INDEX notes_tenant_id_id_idx ON notes (tenant_id, id);`,
			want: []string{"table notes", "tenant_id can be null", "Try:", "SET NOT NULL"}},
		{name: "integer tenant_id", schema: `
CREATE TABLE notes (id bigint PRIMARY KEY, tenant_id integer NOT NULL);
CREATE UNIQUE INDEX notes_tenant_id_id_idx ON notes (tenant_id, id);`,
			want: []string{"table notes", "tenant_id has the type integer, not bigint", "no foreign key to tenants(id)"}},
		{name: "no foreign key", schema: `
CREATE TABLE notes (id bigint PRIMARY KEY, tenant_id bigint NOT NULL);
CREATE UNIQUE INDEX notes_tenant_id_id_idx ON notes (tenant_id, id);`,
			want: []string{"table notes", "no foreign key to tenants(id)", "Try:", "REFERENCES tenants(id)"}},
		{name: "foreign key to another table", schema: `
CREATE TABLE notes (id bigint PRIMARY KEY, tenant_id bigint NOT NULL REFERENCES users(id));
CREATE UNIQUE INDEX notes_tenant_id_id_idx ON notes (tenant_id, id);`,
			want: []string{"table notes", "no foreign key to tenants(id)"}},
		{name: "no tenant key", schema: `CREATE TABLE notes (id bigint PRIMARY KEY, tenant_id bigint NOT NULL REFERENCES tenants(id));`,
			want: []string{"table notes", "no unique index or constraint on exactly (tenant_id, id)", "Try:", "CREATE UNIQUE INDEX notes_tenant_id_id_idx ON notes (tenant_id, id)"}},
		{name: "wrong tenant keys", schema: `
CREATE TABLE notes (id bigint PRIMARY KEY, tenant_id bigint NOT NULL REFERENCES tenants(id), title text);
CREATE UNIQUE INDEX notes_three_idx ON notes (tenant_id, id, title);
CREATE UNIQUE INDEX notes_partial_idx ON notes (tenant_id, id) WHERE title IS NOT NULL;
CREATE UNIQUE INDEX notes_order_idx ON notes (id, tenant_id);
CREATE INDEX notes_plain_idx ON notes (tenant_id, id);`,
			want: []string{"table notes", "no unique index or constraint on exactly (tenant_id, id)"}},
		{name: "plain reference", schema: projects + `
CREATE TABLE notes (
    id bigint PRIMARY KEY,
    tenant_id bigint NOT NULL REFERENCES tenants(id),
    project_id bigint NOT NULL REFERENCES projects(id)
);
CREATE UNIQUE INDEX notes_tenant_id_id_idx ON notes (tenant_id, id);`,
			want: []string{"table notes", "foreign key notes_project_id_fkey", "tenant table projects", "Try:", "FOREIGN KEY (project_id, tenant_id) REFERENCES projects (id, tenant_id)"}},
		{name: "shared table with tenant_id", schema: `CREATE TABLE countries (id bigint PRIMARY KEY, tenant_id bigint);`,
			opts: []testkit.TenantSchemaOption{testkit.SharedTables("countries")},
			want: []string{"table countries", "SharedTables names it", "has a column tenant_id", "Try:"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			errs := assertSchema(t, tt.schema, tt.opts...)
			if len(tt.want) == 0 {
				if len(errs) != 0 {
					t.Fatalf("AssertTenantSchema failed a correct schema:\n%s", strings.Join(errs, "\n"))
				}
				return
			}
			all := strings.Join(errs, "\n")
			for _, want := range tt.want {
				if !strings.Contains(all, want) {
					t.Errorf("failures do not contain %q:\n%s", want, all)
				}
			}
			for _, e := range errs {
				if !strings.Contains(e, "\nTry: ") {
					t.Errorf("failure %q has no Try: line", e)
				}
				if strings.HasPrefix(e, "fatal: ") {
					t.Errorf("a rule failure stopped the test: %s", e)
				}
			}
		})
	}
}

// errFS fails each Open.
type errFS struct{}

func (errFS) Open(string) (fs.File, error) { return nil, fs.ErrPermission }

func TestSkipTablesOfBadFS(t *testing.T) {
	t.Parallel()
	if os.Getenv("DATABASE_URL") == "" {
		t.Skip("set DATABASE_URL to run the tenant schema tests")
	}
	pool := testkit.DB(t)
	rec := &recorder{TB: t}
	testkit.AssertTenantSchema(rec, pool, testkit.SkipTablesOf(errFS{}))
	if len(rec.errors) != 1 || !strings.Contains(rec.errors[0], "SkipTablesOf") || !strings.Contains(rec.errors[0], "\nTry: ") {
		t.Fatalf("errors = %q, want one SkipTablesOf failure", rec.errors)
	}
}

// A required foreign key that is NOT VALID does not check the rows that exist,
// so the assertion refuses it until VALIDATE CONSTRAINT runs (ADR 0043 sections 1.2 and 8.6).
func TestAssertTenantSchemaNotValid(t *testing.T) {
	t.Parallel()
	if os.Getenv("DATABASE_URL") == "" {
		t.Skip("set DATABASE_URL to run the tenant schema tests")
	}
	ctx := context.Background()
	pool := testkit.DB(t)
	exec := func(sql string) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	assert := func() string {
		t.Helper()
		rec := &recorder{TB: t}
		testkit.AssertTenantSchema(rec, pool, testkit.SkipTablesOf(kitFS()))
		return strings.Join(rec.errors, "\n")
	}
	exec(kitTables + projects + `
CREATE TABLE notes (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    tenant_id bigint NOT NULL,
    project_id bigint NOT NULL
);
CREATE UNIQUE INDEX notes_tenant_id_id_idx ON notes (tenant_id, id);
INSERT INTO users (email) VALUES ('a@example.com');
INSERT INTO tenants (name) VALUES ('one'), ('two');
INSERT INTO projects (tenant_id, user_id, title) VALUES (1, 1, 'p');
INSERT INTO notes (tenant_id, project_id) VALUES (2, 1);
ALTER TABLE notes ADD CONSTRAINT notes_tenant_id_fkey FOREIGN KEY (tenant_id) REFERENCES tenants(id) NOT VALID;
ALTER TABLE notes ADD CONSTRAINT notes_project_id_fkey FOREIGN KEY (project_id, tenant_id) REFERENCES projects (id, tenant_id) NOT VALID;`)

	all := assert()
	for _, want := range []string{
		"table notes", "notes_project_id_fkey", "notes_tenant_id_fkey", "NOT VALID",
		"Try: ALTER TABLE notes VALIDATE CONSTRAINT notes_project_id_fkey",
		"Try: ALTER TABLE notes VALIDATE CONSTRAINT notes_tenant_id_fkey",
	} {
		if !strings.Contains(all, want) {
			t.Errorf("failures do not contain %q:\n%s", want, all)
		}
	}

	// After a fix of the row and VALIDATE CONSTRAINT, the schema passes.
	exec(`UPDATE notes SET tenant_id = 1;
ALTER TABLE notes VALIDATE CONSTRAINT notes_tenant_id_fkey;
ALTER TABLE notes VALIDATE CONSTRAINT notes_project_id_fkey;`)
	if all := assert(); all != "" {
		t.Fatalf("AssertTenantSchema failed after VALIDATE CONSTRAINT:\n%s", all)
	}
}
