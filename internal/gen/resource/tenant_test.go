package resource

import (
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/stopyellingatme/spinup/internal/gen"
	"github.com/stopyellingatme/spinup/internal/tenancy"
	"github.com/stopyellingatme/spinup/internal/vfs"
)

// tenantApp returns an app with the auth module and a tenant projects
// resource, written to disk.
func tenantApp(t *testing.T) string {
	t.Helper()
	root := authApp(t)
	out, err := run(t.Context(), gen.Input{Root: root, Args: []string{"project", "name:string"}, Flags: flagSet(t, "--api-only")})
	if err != nil {
		t.Fatal(err)
	}
	apply(t, root, out.Plan)
	return root
}

// planFile returns the planned file whose path ends with suffix.
func planFile(t *testing.T, plan vfs.Plan, suffix string) string {
	t.Helper()
	for _, f := range plan.Files {
		if strings.HasSuffix(f.Path, suffix) {
			return string(f.Data)
		}
	}
	t.Fatalf("the plan has no file that ends with %s: %v", suffix, plan.Paths())
	return ""
}

// The text of ADR 0043 section 5.2.
const adrNotesTable = `CREATE TABLE notes (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    tenant_id bigint NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    user_id bigint NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    title text NOT NULL,
    project_id bigint NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT notes_project_id_fkey FOREIGN KEY (project_id, tenant_id) REFERENCES projects (id, tenant_id)
);
CREATE UNIQUE INDEX notes_tenant_id_id_idx ON notes (tenant_id, id);
CREATE INDEX notes_user_id_idx ON notes (user_id);
CREATE INDEX notes_project_id_idx ON notes (project_id);
`

// The text of ADR 0043 section 5.5.
const adrNotesQueries = `-- name: ListNotes :many
SELECT sqlc.embed(notes), (SELECT count(*) FROM notes AS counted WHERE counted.tenant_id = sqlc.arg(tenant_id))::bigint AS total
FROM notes
WHERE tenant_id = sqlc.arg(tenant_id)
ORDER BY id
LIMIT sqlc.arg(row_limit) OFFSET sqlc.arg(row_offset);

-- name: CountNotes :one
SELECT count(*) FROM notes WHERE tenant_id = $1;

-- name: GetNote :one
SELECT id, tenant_id, user_id, title, project_id, created_at, updated_at FROM notes
WHERE id = $1 AND tenant_id = $2;

-- name: CreateNote :one
INSERT INTO notes (title, project_id, tenant_id, user_id) VALUES ($1, $2, $3, $4)
RETURNING id, tenant_id, user_id, title, project_id, created_at, updated_at;

-- name: UpdateNote :one
UPDATE notes SET title = $2, project_id = $3, updated_at = now()
WHERE id = $1 AND tenant_id = $4
RETURNING id, tenant_id, user_id, title, project_id, created_at, updated_at;

-- name: DeleteNote :execrows
DELETE FROM notes WHERE id = $1 AND tenant_id = $2;
`

func planNotes(t *testing.T, root string, flags ...string) *gen.Output {
	t.Helper()
	out, err := run(t.Context(), gen.Input{Root: root, Args: []string{"note", "title:string", "project:ref:project"}, Flags: flagSet(t, append([]string{"--api-only"}, flags...)...)})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestTenantTable(t *testing.T) {
	t.Parallel()
	out := planNotes(t, tenantApp(t))
	want := "-- +goose Up\n" + adrNotesTable + "\n-- +goose Down\nDROP TABLE notes;\n"
	if got := planFile(t, out.Plan, "_create_notes.sql"); got != want {
		t.Fatalf("migration:\n%s\nwant:\n%s", got, want)
	}
}

func TestTenantQueries(t *testing.T) {
	t.Parallel()
	out := planNotes(t, tenantApp(t))
	got := planFile(t, out.Plan, "api/db/queries/notes.sql")
	header := "-- Queries for the notes table. sqlc turns them into Go code in api/internal/store.\n-- Run `spinup db sqlc` after you change this file or a migration.\n\n"
	if got != header+adrNotesQueries {
		t.Fatalf("queries:\n%s\nwant:\n%s%s", got, header, adrNotesQueries)
	}
	for _, statement := range strings.Split(got, "-- name: ")[1:] {
		if regexp.MustCompile(`(?i)\b(WHERE|AND)\s+(\w+\.)?user_id\s*=`).MatchString(statement) {
			t.Errorf("a statement filters on user_id:\n%s", statement)
		}
		if strings.HasPrefix(statement, "Update") && regexp.MustCompile(`(?i)\buser_id\s*=`).MatchString(statement) {
			t.Errorf("the update changes user_id:\n%s", statement)
		}
	}
}

func TestTenantHandler(t *testing.T) {
	t.Parallel()
	out := planNotes(t, tenantApp(t))
	handler := planFile(t, out.Plan, "api/internal/handlers/notes.go")
	if got := strings.Count(handler, "if !ok || user.TenantID == 0 {"); got != 5 {
		t.Errorf("tenant guards = %d, want one for each of the five operations:\n%s", got, handler)
	}
	for _, want := range []string{
		"store.ListNotesParams{TenantID: user.TenantID, RowLimit: limit, RowOffset: offset}",
		"s.Queries.CountNotes(ctx, user.TenantID)",
		"params.TenantID = user.TenantID",
		"params.UserID = user.ID",
		"store.GetNoteParams{ID: req.Id, TenantID: user.TenantID}",
		"TenantID: user.TenantID,",
		"store.DeleteNoteParams{ID: req.Id, TenantID: user.TenantID}",
		"TenantId:  &row.TenantID,",
	} {
		if !strings.Contains(handler, want) {
			t.Errorf("handler lacks %q", want)
		}
	}
	if got := strings.Count(handler, "user.ID"); got != 1 {
		t.Errorf("user.ID occurs %d times, want only the maker of the insert:\n%s", got, handler)
	}
	if strings.Contains(handler, "UserID: user.ID") {
		t.Error("a query other than the insert gets user.ID")
	}
}

func TestTenantRefs(t *testing.T) {
	t.Parallel()
	const bulletins = "-- +goose Up\nCREATE TABLE bulletins (\n    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,\n    title text NOT NULL\n);\n-- +goose Down\nDROP TABLE bulletins;\n"
	const oldProjects = "-- +goose Up\nCREATE TABLE boards (\n    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,\n    user_id bigint NOT NULL REFERENCES users(id) ON DELETE CASCADE,\n    name text NOT NULL\n);\nCREATE UNIQUE INDEX boards_user_id_id_idx ON boards (user_id, id);\n\n-- +goose Down\nDROP TABLE boards;\n"
	const indexKey = "-- +goose Up\nCREATE TABLE folders (\n    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,\n    tenant_id bigint NOT NULL REFERENCES tenants(id),\n    name text NOT NULL\n);\nCREATE UNIQUE INDEX IF NOT EXISTS folders_key ON public.folders (tenant_id, id);\n-- +goose Down\nDROP TABLE folders;\n"
	const inlineKey = "-- +goose Up\nCREATE TABLE labels (\n    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,\n    tenant_id bigint NOT NULL REFERENCES tenants(id),\n    name text NOT NULL,\n    UNIQUE (tenant_id, id)\n);\n-- +goose Down\nDROP TABLE labels;\n"
	// The old owner form of boards, then one moved form: the column and a
	// unique index, or the column and a table constraint (section 5.4).
	const movedIndex = "-- +goose Up\nALTER TABLE boards ADD COLUMN tenant_id bigint REFERENCES tenants(id) ON DELETE CASCADE;\nCREATE UNIQUE INDEX boards_tenant_id_id_idx ON boards (tenant_id, id);\n-- +goose Down\nDROP INDEX boards_tenant_id_id_idx;\nALTER TABLE boards DROP COLUMN tenant_id;\n"
	const movedConstraint = "-- +goose Up\nALTER TABLE boards ADD COLUMN IF NOT EXISTS tenant_id bigint;\nALTER TABLE ONLY public.boards ADD CONSTRAINT boards_tenant_key UNIQUE (tenant_id, id);\n-- +goose Down\nALTER TABLE boards DROP COLUMN tenant_id;\n"
	const droppedKey = "-- +goose Up\nDROP INDEX IF EXISTS boards_tenant_id_id_idx;\n-- +goose Down\nCREATE UNIQUE INDEX boards_tenant_id_id_idx ON boards (tenant_id, id);\n"
	withFiles := func(files map[string]string) func(t *testing.T) string {
		return func(t *testing.T) string {
			root := tenantApp(t)
			write(t, root, files)
			return root
		}
	}
	tests := []struct {
		name    string
		setup   func(t *testing.T) string
		flags   []string
		args    []string
		want    []string
		reject  []string
		wantErr []string
	}{
		{
			name:  "nullable reference and self reference",
			setup: tenantApp,
			args:  []string{"note", "title:string", "project:ref:project?", "parent:ref:note?"},
			want: []string{
				"    project_id bigint,\n",
				"    parent_id bigint,\n",
				"    CONSTRAINT notes_project_id_fkey FOREIGN KEY (project_id, tenant_id) REFERENCES projects (id, tenant_id)\n);\n",
				"CREATE UNIQUE INDEX notes_tenant_id_id_idx ON notes (tenant_id, id);\n",
				"ALTER TABLE notes ADD CONSTRAINT notes_parent_id_fkey FOREIGN KEY (parent_id, tenant_id) REFERENCES notes (id, tenant_id);\n",
			},
			reject: []string{"REFERENCES projects (id)\n", "(user_id, id)", "id, user_id)"},
		},
		{
			name:   "shared parent and the users table",
			setup:  withFiles(map[string]string{"api/db/migrations/00090_create_bulletins.sql": bulletins}),
			args:   []string{"note", "title:string", "bulletin:ref:bulletin", "reviewer:ref:user"},
			want:   []string{"    bulletin_id bigint NOT NULL REFERENCES bulletins (id),\n", "    reviewer_id bigint NOT NULL REFERENCES users (id),\n"},
			reject: []string{"FOREIGN KEY"},
		},
		{
			name:   "shared resource with a reference to the users table",
			setup:  tenantApp,
			flags:  []string{"--shared"},
			args:   []string{"note", "title:string", "user:ref:user"},
			want:   []string{"    user_id bigint NOT NULL REFERENCES users (id),\n"},
			reject: []string{"FOREIGN KEY", "tenant_id"},
		},
		{
			name:  "tenant key in a unique index",
			setup: withFiles(map[string]string{"api/db/migrations/00090_create_folders.sql": indexKey}),
			args:  []string{"note", "title:string", "folder:ref:folder"},
			want:  []string{"CONSTRAINT notes_folder_id_fkey FOREIGN KEY (folder_id, tenant_id) REFERENCES folders (id, tenant_id)"},
		},
		{
			name:  "tenant key in the table",
			setup: withFiles(map[string]string{"api/db/migrations/00090_create_labels.sql": inlineKey}),
			args:  []string{"note", "title:string", "label:ref:label"},
			want:  []string{"CONSTRAINT notes_label_id_fkey FOREIGN KEY (label_id, tenant_id) REFERENCES labels (id, tenant_id)"},
		},
		{
			name:    "parent with only the owner key",
			setup:   withFiles(map[string]string{"api/db/migrations/00090_create_boards.sql": oldProjects}),
			args:    []string{"note", "title:string", "board:ref:board"},
			wantErr: []string{"cannot reference boards: the table has no tenant key (tenant_id, id).", "\nTry: run spinup upgrade, or add the column and the unique index in a migration"},
		},
		{
			name:  "moved parent with a unique index",
			setup: withFiles(map[string]string{"api/db/migrations/00090_create_boards.sql": oldProjects, "api/db/migrations/00091_boards_tenant.sql": movedIndex}),
			args:  []string{"note", "title:string", "board:ref:board"},
			want:  []string{"CONSTRAINT notes_board_id_fkey FOREIGN KEY (board_id, tenant_id) REFERENCES boards (id, tenant_id)"},
		},
		{
			name:  "moved parent with a unique constraint",
			setup: withFiles(map[string]string{"api/db/migrations/00090_create_boards.sql": oldProjects, "api/db/migrations/00091_boards_tenant.sql": movedConstraint}),
			args:  []string{"note", "title:string", "board:ref:board"},
			want:  []string{"CONSTRAINT notes_board_id_fkey FOREIGN KEY (board_id, tenant_id) REFERENCES boards (id, tenant_id)"},
		},
		{
			name: "moved parent with a dropped tenant key",
			setup: withFiles(map[string]string{
				"api/db/migrations/00090_create_boards.sql": oldProjects,
				"api/db/migrations/00091_boards_tenant.sql": movedIndex,
				"api/db/migrations/00092_boards_drop.sql":   droppedKey,
			}),
			args:    []string{"note", "title:string", "board:ref:board"},
			wantErr: []string{"cannot reference boards: the table has no tenant key (tenant_id, id).\nTry: run spinup upgrade, or add the column and the unique index in a migration"},
		},
		{
			name:    "shared resource with a reference to a tenant table",
			setup:   tenantApp,
			flags:   []string{"--shared"},
			args:    []string{"note", "title:string", "project:ref:project"},
			wantErr: []string{"projects is a tenant table", "\nTry: "},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := tc.setup(t)
			out, err := run(t.Context(), gen.Input{Root: root, Args: tc.args, Flags: flagSet(t, append([]string{"--api-only"}, tc.flags...)...)})
			if len(tc.wantErr) > 0 {
				if err == nil {
					t.Fatal("the generator accepted the reference")
				}
				for _, want := range tc.wantErr {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("error %q lacks %q", err, want)
					}
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			migration := planFile(t, out.Plan, "_create_notes.sql")
			for _, want := range tc.want {
				if !strings.Contains(migration, want) {
					t.Errorf("migration lacks %q:\n%s", want, migration)
				}
			}
			for _, reject := range tc.reject {
				if strings.Contains(migration, reject) {
					t.Errorf("migration has %q:\n%s", reject, migration)
				}
			}
		})
	}
}

func TestTenantSchemaYAML(t *testing.T) {
	t.Parallel()
	schema := planFile(t, planNotes(t, tenantApp(t)).Plan, "api/openapi/schemas/note.yaml")
	if !strings.Contains(schema, "  properties:\n    id:\n      type: integer\n      format: int64\n    tenant_id:\n      type: integer\n      format: int64\n      readOnly: true\n    title:\n") {
		t.Errorf("the schema has no read-only tenant_id directly after id:\n%s", schema)
	}
	if strings.Contains(schema, "user_id") {
		t.Errorf("the schema has user_id:\n%s", schema)
	}
	// The input schema is the input schema of a resource with no tenant.
	input := func(s string) string {
		start := strings.Index(s, "NoteInput:")
		end := strings.Index(s, "NoteList:")
		if start < 0 || end < start {
			t.Fatalf("no input schema:\n%s", s)
		}
		return s[start:end]
	}
	spec, err := ParseSpec(tenantApp(t), []string{"note", "title:string", "project:ref:project"}, "resource")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := input(schema), input(string(schemasYAML(spec))); got != want {
		t.Errorf("input schema:\n%s\nwant:\n%s", got, want)
	}
}

func TestNoAuthPlanHasNoTenant(t *testing.T) {
	t.Parallel()
	out, err := run(t.Context(), gen.Input{Root: freshApp(t), Args: []string{"todo", "title:string"}, Flags: flagSet(t)})
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range out.Plan.Files {
		if strings.Contains(string(f.Data), "tenant") || strings.Contains(f.Path, "tenant") || f.Path == tenancy.ListPath {
			t.Errorf("the plan of an app with no auth module has a tenant in %s", f.Path)
		}
	}
	if slices.Contains(out.Edits, tenancy.ListPath) {
		t.Error("the edits of an app with no auth module name the resource list")
	}
}

func TestTenantTests(t *testing.T) {
	t.Parallel()
	root := tenantApp(t)
	out := planNotes(t, root)
	crud := planFile(t, out.Plan, "api/internal/handlers/notes_test.go")
	for _, want := range []string{
		"fixture := authtest.TwoTenants(t, pool, roles.Set)",
		"authtest.AsUser(handler, userA)",
		"authtest.AsUser(handler, userB)",
	} {
		if !strings.Contains(crud, want) {
			t.Errorf("the CRUD test lacks %q", want)
		}
	}
	if strings.Contains(crud, "INSERT INTO users") {
		t.Error("the CRUD test inserts its own users")
	}
	isolation := planFile(t, out.Plan, "api/internal/handlers/notes_tenant_test.go")
	for _, want := range []string{
		"func TestNoteTenantIsolation(t *testing.T) {",
		"fixture := authtest.TwoTenants(t, pool, roles.Set)",
		"memberA := authtest.AsUser(handler, fixture.MemberA)",
		"adminB := authtest.AsUser(handler, fixture.AdminB)",
		"INSERT INTO projects (tenant_id, user_id, name) VALUES ($1, $2, 'sample') RETURNING id",
		"INSERT INTO notes (tenant_id, user_id, title, project_id) VALUES ($1, $2, 'sample', $3) RETURNING id",
		"authtest.As(handler, fixture.AdminA.ID)",
		"http.StatusNotFound",
		"http.StatusUnauthorized",
	} {
		if !strings.Contains(isolation, want) {
			t.Errorf("the isolation test lacks %q:\n%s", want, isolation)
		}
	}
	schema := planFile(t, out.Plan, "api/internal/handlers/tenant_schema_test.go")
	if !strings.Contains(schema, "testkit.AssertTenantSchema(t, pool, testkit.SkipTablesOf(kitmigrations.FS))\n") {
		t.Errorf("the schema test does not call AssertTenantSchema:\n%s", schema)
	}
	// A shared resource adds its table to SharedTables, and the schema test is written again.
	apply(t, root, out.Plan)
	shared, err := run(t.Context(), gen.Input{Root: root, Args: []string{"bulletin", "title:string"}, Flags: flagSet(t, "--api-only", "--shared")})
	if err != nil {
		t.Fatal(err)
	}
	schema = planFile(t, shared.Plan, "api/internal/handlers/tenant_schema_test.go")
	if !strings.Contains(schema, `testkit.AssertTenantSchema(t, pool, testkit.SkipTablesOf(kitmigrations.FS), testkit.SharedTables("bulletins"))`) {
		t.Errorf("the schema test lacks the shared table:\n%s", schema)
	}
	if _, ok := shared.Plan.Get("api/internal/handlers/bulletins_tenant_test.go"); ok {
		t.Error("a shared resource has an isolation test")
	}
}

func TestTenantRoleTests(t *testing.T) {
	t.Parallel()
	out := planNotes(t, tenantApp(t), "--role", "manager")
	isolation := planFile(t, out.Plan, "api/internal/handlers/notes_tenant_test.go")
	for _, want := range []string{
		`memberA := authtest.AsMember(handler, fixture.MemberA.ID, fixture.TenantA, "manager")`,
		`adminB := authtest.AsMember(handler, fixture.AdminB.ID, fixture.TenantB, "manager")`,
	} {
		if !strings.Contains(isolation, want) {
			t.Errorf("the isolation test lacks %q", want)
		}
	}
	crud := planFile(t, out.Plan, "api/internal/handlers/notes_test.go")
	if !strings.Contains(crud, "func TestNotesRejectsForbiddenRoles(t *testing.T) {") || !strings.Contains(crud, `handler = authtest.AsMember(handler, 1, 1, "staff")`) {
		t.Errorf("the CRUD test does not call each operation as a member with a forbidden role:\n%s", crud)
	}
}

func TestTenantTestFile(t *testing.T) {
	t.Parallel()
	for _, flags := range [][]string{nil, {"--role", "manager"}} {
		root := tenantApp(t)
		out := planNotes(t, root, flags...)
		apply(t, root, out.Plan)
		path, data, err := TenantTestFile(root, "notes")
		if err != nil {
			t.Fatal(err)
		}
		want, ok := out.Plan.Get(path)
		if path != "api/internal/handlers/notes_tenant_test.go" || !ok || string(data) != string(want.Data) {
			t.Fatalf("TenantTestFile(%v) = %s:\n%s\nwant the file of the generator:\n%s", flags, path, data, want.Data)
		}
	}
	root := tenantApp(t)
	shared, err := run(t.Context(), gen.Input{Root: root, Args: []string{"bulletin", "title:string"}, Flags: flagSet(t, "--api-only", "--shared")})
	if err != nil {
		t.Fatal(err)
	}
	apply(t, root, shared.Plan)
	for _, table := range []string{"missing", "bulletins"} {
		_, _, err := TenantTestFile(root, table)
		if err == nil || !strings.Contains(err.Error(), table) || !strings.Contains(err.Error(), "\nTry: ") {
			t.Errorf("TenantTestFile(%s) = %v, want an error with a Try: line", table, err)
		}
	}
}

func TestTenantSchemaTestFile(t *testing.T) {
	t.Parallel()
	root := tenantApp(t)
	if _, _, err := TenantSchemaTestFile(root); err != nil {
		t.Fatalf("TenantSchemaTestFile before a resource: %v", err)
	}
	for _, args := range [][]string{{"--api-only"}, {"--api-only", "--shared"}} {
		name := "note"
		if len(args) > 1 {
			name = "bulletin"
		}
		out, err := run(t.Context(), gen.Input{Root: root, Args: []string{name, "title:string"}, Flags: flagSet(t, args...)})
		if err != nil {
			t.Fatal(err)
		}
		apply(t, root, out.Plan)
		path, data, err := TenantSchemaTestFile(root)
		if err != nil {
			t.Fatal(err)
		}
		want, ok := out.Plan.Get(path)
		if path != "api/internal/handlers/tenant_schema_test.go" || !ok || string(data) != string(want.Data) {
			t.Fatalf("TenantSchemaTestFile(%v) = %s:\n%s\nwant the file of the generator:\n%s", args, path, data, want.Data)
		}
	}
	_, data, err := TenantSchemaTestFile(root)
	if err != nil || !strings.Contains(string(data), `testkit.SharedTables("bulletins")`) {
		t.Fatalf("TenantSchemaTestFile = %v:\n%s\nwant the shared table bulletins", err, data)
	}
	if _, _, err := TenantSchemaTestFile(t.TempDir()); err == nil || !strings.Contains(err.Error(), "\nTry: ") {
		t.Fatalf("TenantSchemaTestFile(empty dir) = %v, want an error with a Try: line", err)
	}
}

func TestResourceList(t *testing.T) {
	t.Parallel()
	root := tenantApp(t)
	first, _, err := tenancy.Read(root)
	if err != nil {
		t.Fatal(err)
	}
	if first.Schema != 1 || !first.Confirmed {
		t.Fatalf("the first list = %+v, want schema 1 and confirmed", first)
	}
	if got, ok := first.Find("projects"); !ok || got != (tenancy.Table{Name: "projects", Scope: tenancy.ScopeTenant, Generated: true}) {
		t.Fatalf("the entry of projects = %+v, %v", got, ok)
	}
	// A hand edit stays: confirmed and an entry that g resource does not own.
	first.Confirmed = false
	first.Put(tenancy.Table{Name: "imports", Scope: tenancy.ScopeManual, Reason: "the owner moves this table by hand"})
	write(t, root, map[string]string{tenancy.ListPath: string(first.Marshal())})
	out, err := run(t.Context(), gen.Input{Root: root, Args: []string{"bulletin", "title:string"}, Flags: flagSet(t, "--api-only", "--shared")})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(out.Edits, tenancy.ListPath) {
		t.Errorf("edits = %v, want %s", out.Edits, tenancy.ListPath)
	}
	apply(t, root, out.Plan)
	list, found, err := tenancy.Read(root)
	if err != nil || !found {
		t.Fatal(found, err)
	}
	want := tenancy.List{Schema: 1, Tables: []tenancy.Table{
		{Name: "bulletins", Scope: tenancy.ScopeShared, Reason: "generated with --shared", Generated: true},
		{Name: "imports", Scope: tenancy.ScopeManual, Reason: "the owner moves this table by hand"},
		{Name: "projects", Scope: tenancy.ScopeTenant, Generated: true},
	}}
	if string(list.Marshal()) != string(want.Marshal()) {
		t.Fatalf("list:\n%s\nwant:\n%s", list.Marshal(), want.Marshal())
	}
}
