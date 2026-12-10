package resource

import (
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/stopyellingatme/spinup/internal/db/lint"
	"github.com/stopyellingatme/spinup/internal/gen"
	"github.com/stopyellingatme/spinup/internal/testutil"
	"github.com/stopyellingatme/spinup/internal/vfs"
)

// apply writes the files of plan to root.
func apply(t *testing.T, root string, plan vfs.Plan) {
	t.Helper()
	files := map[string]string{}
	for _, f := range plan.Files {
		files[f.Path] = string(f.Data)
	}
	write(t, root, files)
}

var tenantRefArgs = []string{"note", "title:string", "project:ref:project", "parent:ref:note?"}

// TestGoldenGenResourceOwnedRef covers a tenant resource that refers to
// another tenant resource and to itself, in an app that has server.go.
func TestGoldenGenResourceOwnedRef(t *testing.T) {
	t.Parallel()
	if !testutil.GoldenSelected(t, "gen-resource-owned-ref") {
		return
	}
	root := tenantApp(t)
	render := func() (fs.FS, error) {
		out, err := run(t.Context(), gen.Input{Root: root, Args: tenantRefArgs, Flags: flagSet(t, "--api-only")})
		if err != nil {
			return nil, err
		}
		got := fstest.MapFS{}
		for _, f := range out.Plan.Files {
			got[f.Path] = &fstest.MapFile{Data: f.Data, Mode: 0o644}
		}
		return got, nil
	}
	got, err := render()
	if err != nil {
		t.Fatal(err)
	}
	testutil.Golden(t, "gen-resource-owned-ref", got)
	testutil.Deterministic(t, render)
}

// TestTenantRefsLint proves that the migrations of tenant references pass
// spinup db lint.
func TestTenantRefsLint(t *testing.T) {
	t.Parallel()
	const members = "-- +goose Up\nCREATE TABLE members (\n    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY\n);\n-- +goose Down\nDROP TABLE members;\n"
	for _, tc := range []struct {
		name  string
		flags []string
		args  []string
	}{
		{"tenant parent and self reference", nil, tenantRefArgs},
		{"parent without a tenant", nil, []string{"note", "title:string", "member:ref:member"}},
		{"shared resource", []string{"--shared"}, []string{"note", "title:string", "member:ref:member?"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := tenantApp(t)
			write(t, root, map[string]string{"api/db/migrations/00090_create_members.sql": members})
			out, err := run(t.Context(), gen.Input{Root: root, Args: tc.args, Flags: flagSet(t, append([]string{"--api-only"}, tc.flags...)...)})
			if err != nil {
				t.Fatal(err)
			}
			apply(t, root, out.Plan)
			findings, err := lint.LintDir(filepath.Join(root, "api", "db", "migrations"))
			if err != nil {
				t.Fatal(err)
			}
			if len(findings) > 0 {
				t.Fatalf("db lint findings: %+v", findings)
			}
		})
	}
}

func TestTenantRefHandlers(t *testing.T) {
	t.Parallel()
	root := tenantApp(t)
	out, err := run(t.Context(), gen.Input{Root: root, Args: tenantRefArgs, Flags: flagSet(t, "--api-only")})
	if err != nil {
		t.Fatal(err)
	}
	handlers, _ := out.Plan.Get("api/internal/handlers/notes.go")
	for _, want := range []string{
		"return nil, noteRefError(err)",
		`case "notes_project_id_fkey":`,
		`return invalid([]httpx.FieldError{{Field: "project_id", Message: "must refer to an existing record"}})`,
		`case "notes_parent_id_fkey":`,
	} {
		if strings.Count(string(handlers.Data), want) == 0 {
			t.Errorf("handlers lack %q:\n%s", want, handlers.Data)
		}
	}
	if got := strings.Count(string(handlers.Data), "noteRefError(err)"); got != 2 {
		t.Errorf("noteRefError calls = %d, want 2 (create and update)", got)
	}
	test, _ := out.Plan.Get("api/internal/handlers/notes_test.go")
	for _, want := range []string{
		"INSERT INTO projects (tenant_id, user_id, name) VALUES ($1, $2, 'sample') RETURNING id`, userA.TenantID, userA.ID).Scan(&projectID)",
		"INSERT INTO projects (tenant_id, user_id, name) VALUES ($1, $2, 'sample') RETURNING id`, userB.TenantID, userB.ID).Scan(&otherProjectID)",
		`"create with project_id of tenant A", http.MethodPost, "/api/notes", fmt.Sprintf(` + "`" + `{"title": "title 1", "project_id": %d, "parent_id": null}` + "`" + `, projectID), "project_id"}`,
		`"create with parent_id of tenant A", http.MethodPost, "/api/notes", fmt.Sprintf(` + "`" + `{"title": "title 1", "project_id": %d, "parent_id": %d}` + "`" + `, otherProjectID, created.Id), "parent_id"}`,
		`"update with project_id of tenant A", http.MethodPut, otherPath,`,
		"int64(-1)",
		"DELETE FROM projects WHERE id = $1`, projectID)",
	} {
		if !strings.Contains(string(test.Data), want) {
			t.Errorf("handler test lacks %q:\n%s", want, test.Data)
		}
	}
	// server.go exists, so this resource does not test it.
	if strings.Contains(string(test.Data), "ResponseErrors") {
		t.Error("a later resource tests server.go")
	}
	if !strings.Contains(string(test.Data), `"offset too large"`) {
		t.Error("handler test lacks the offset bound")
	}
}

func TestOffsetTestFollowsServer(t *testing.T) {
	t.Parallel()
	root := freshApp(t)
	out, err := run(t.Context(), gen.Input{Root: root, Args: []string{"todo", "title:string"}, Flags: flagSet(t)})
	if err != nil {
		t.Fatal(err)
	}
	test, _ := out.Plan.Get("api/internal/handlers/todos_test.go")
	for _, want := range []string{`"offset too large"`, "func TestTodosResponseErrors(t *testing.T) {"} {
		if !strings.Contains(string(test.Data), want) {
			t.Errorf("first resource test lacks %q", want)
		}
	}
	server, _ := out.Plan.Get(serverPath)
	for _, want := range []string{"maxOffset    = 10000", "o > maxOffset", "logx.FromContext(ctx)", "context.Canceled", "http.StatusServiceUnavailable"} {
		if !strings.Contains(string(server.Data), want) {
			t.Errorf("server.go lacks %q", want)
		}
	}
	if strings.Contains(string(server.Data), "slog.ErrorContext") {
		t.Error("server.go logs through the default slog logger")
	}

	// An app that owns an older server.go keeps its tests passing.
	write(t, root, map[string]string{serverPath: "package handlers\n"})
	out, err = run(t.Context(), gen.Input{Root: root, Args: []string{"note", "title:string"}, Flags: flagSet(t)})
	if err != nil {
		t.Fatal(err)
	}
	test, _ = out.Plan.Get("api/internal/handlers/notes_test.go")
	for _, reject := range []string{`"offset too large"`, "ResponseErrors"} {
		if strings.Contains(string(test.Data), reject) {
			t.Errorf("test for an older server.go has %q", reject)
		}
	}
}

func TestListQueryTotal(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		owned bool
		want  string
	}{
		{"plain", false, "SELECT sqlc.embed(todos), (SELECT count(*) FROM todos AS counted)::bigint AS total\nFROM todos\nORDER BY id\n"},
		{"tenant", true, "SELECT sqlc.embed(todos), (SELECT count(*) FROM todos AS counted WHERE counted.tenant_id = sqlc.arg(tenant_id))::bigint AS total\nFROM todos\nWHERE tenant_id = sqlc.arg(tenant_id)\nORDER BY id\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			spec, err := ParseSpec(t.TempDir(), []string{"todo", "title:string"}, "resource")
			if err != nil {
				t.Fatal(err)
			}
			spec.Owned = tc.owned
			got := string(queriesSQL(spec))
			if !strings.Contains(got, tc.want) || !strings.Contains(got, "-- name: CountTodos :one\n") {
				t.Fatalf("queries:\n%s\nwant to contain:\n%s", got, tc.want)
			}
			rc := newResourceCode(spec, "example.com/todo/api", "")
			handlers, err := rc.handlersGo()
			if err != nil {
				t.Fatal(err)
			}
			for _, want := range []string{"total = rows[0].Total", "} else if offset > 0 {", "todoFromStore(row.Todo)"} {
				if !strings.Contains(string(handlers), want) {
					t.Errorf("handlers lack %q:\n%s", want, handlers)
				}
			}
		})
	}
}

func TestParentInsertsTenant(t *testing.T) {
	t.Parallel()
	root := tenantApp(t)
	out, err := run(t.Context(), gen.Input{Root: root, Args: []string{"task", "title:string", "project:ref:project"}, Flags: flagSet(t, "--api-only")})
	if err != nil {
		t.Fatal(err)
	}
	apply(t, root, out.Plan)
	// A grandchild finds the parent of the composite tenant reference.
	spec, err := ParseSpec(root, []string{"step", "task:ref:task"}, "resource")
	if err != nil {
		t.Fatal(err)
	}
	got, err := parentInserts(root, spec)
	if err != nil {
		t.Fatal(err)
	}
	want := []parentInsert{
		{Table: "projects", SQL: "INSERT INTO projects (tenant_id, user_id, name) VALUES ($1, $2, 'sample')", Args: []string{"tenant", "user"}},
		{Table: "tasks", SQL: "INSERT INTO tasks (tenant_id, user_id, title, project_id) VALUES ($1, $2, 'sample', (SELECT max(id) FROM projects))", Args: []string{"tenant", "user"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("parentInserts:\n got %+v\nwant %+v", got, want)
	}
}

func TestHasTenantKey(t *testing.T) {
	t.Parallel()
	const create = "CREATE TABLE projects (id bigint PRIMARY KEY, tenant_id bigint, user_id bigint);\n"
	for _, tc := range []struct {
		name, migration string
		tenant, owner   bool
	}{
		{"inline unique", "CREATE TABLE projects (id bigint, tenant_id bigint, UNIQUE (tenant_id, id));", true, false},
		{"unique index", create + "CREATE UNIQUE INDEX IF NOT EXISTS p_key ON public.projects (tenant_id, id);", true, false},
		{"other column order", "CREATE TABLE projects (id bigint, tenant_id bigint, UNIQUE (id, tenant_id));", false, false},
		{"plain index", create + "CREATE INDEX projects_tenant_id_id_idx ON projects (tenant_id, id);", false, false},
		{"partial index", create + "CREATE UNIQUE INDEX p_key ON projects (tenant_id, id) WHERE tenant_id > 0;", false, false},
		{"other table", create + "CREATE UNIQUE INDEX x ON tasks (tenant_id, id);", false, false},
		{"in Down only", create + "-- +goose Down\nCREATE UNIQUE INDEX x ON projects (tenant_id, id);", false, false},
		{"owner key", create + "CREATE UNIQUE INDEX projects_user_id_id_idx ON projects (user_id, id);", false, true},
		{"inline owner key", "CREATE TABLE projects (id bigint, user_id bigint, UNIQUE (id, user_id));", false, true},
		{"added column and index", "CREATE TABLE projects (id bigint PRIMARY KEY, user_id bigint);\nALTER TABLE projects ADD COLUMN tenant_id bigint REFERENCES tenants(id) ON DELETE CASCADE;\nCREATE UNIQUE INDEX projects_tenant_id_id_idx ON projects (tenant_id, id);", true, false},
		{"added constraint", create + "ALTER TABLE projects ADD CONSTRAINT projects_tenant_key UNIQUE (tenant_id, id);", true, false},
		{"added unnamed constraint", create + "ALTER TABLE ONLY public.projects ADD UNIQUE (tenant_id, id);", true, false},
		{"dropped index", create + "CREATE UNIQUE INDEX projects_tenant_id_id_idx ON projects (tenant_id, id);\nDROP INDEX IF EXISTS projects_tenant_id_id_idx;", false, false},
		{"dropped constraint", create + "ALTER TABLE projects ADD CONSTRAINT k UNIQUE (tenant_id, id);\nALTER TABLE projects DROP CONSTRAINT k;", false, false},
		{"dropped column", "CREATE TABLE projects (id bigint, tenant_id bigint, UNIQUE (tenant_id, id));\nALTER TABLE projects DROP COLUMN tenant_id;", false, false},
		{"moved owner key", create + "CREATE UNIQUE INDEX projects_user_id_id_idx ON projects (user_id, id);\nCREATE UNIQUE INDEX projects_tenant_id_id_idx ON projects (tenant_id, id);\nDROP INDEX projects_user_id_id_idx;", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			write(t, root, map[string]string{"api/db/migrations/00009_key.sql": "-- +goose Up\n" + tc.migration + "\n"})
			def, ok, err := findTable(root, "projects")
			if err != nil || !ok {
				t.Fatalf("findTable = %v, %v", ok, err)
			}
			if got := def.tenantKey(); got != tc.tenant {
				t.Fatalf("tenantKey = %v, want %v (keys %+v)", got, tc.tenant, def.keys)
			}
			if got := def.ownerKey(); got != tc.owner {
				t.Fatalf("ownerKey = %v, want %v (keys %+v)", got, tc.owner, def.keys)
			}
		})
	}
}

// TestKitTableRefs covers references from a tenant resource to kit tables.
// A reference to a kit table is a plain foreign key, also when the kit table
// has tenant_id (ADR 0043 section 5.2).
func TestKitTableRefs(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, pack, field, want string
	}{
		{name: "api keys", pack: "apikeys", field: "key:ref:api_key", want: "    key_id bigint NOT NULL REFERENCES api_keys (id),\n"},
		{name: "billing customers", pack: "billing", field: "customer:ref:billing_customer", want: "    customer_id bigint NOT NULL REFERENCES billing_customers (id),\n"},
		{name: "users", field: "reviewer:ref:user", want: "    reviewer_id bigint NOT NULL REFERENCES users (id),\n"},
		{name: "tenants", field: "team:ref:tenant", want: "    team_id bigint NOT NULL REFERENCES tenants (id),\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := tenantApp(t)
			if tc.pack != "" {
				kit := filepath.Join("..", "..", "templates", "packs", tc.pack, "files", "api", "db", "kit")
				files := map[string]string{}
				entries, err := os.ReadDir(kit)
				if err != nil {
					t.Fatal(err)
				}
				for _, e := range entries {
					data, err := os.ReadFile(filepath.Join(kit, e.Name()))
					if err != nil {
						t.Fatal(err)
					}
					files["api/db/kit/"+e.Name()] = string(data)
				}
				write(t, root, files)
			}
			out, err := run(t.Context(), gen.Input{Root: root, Args: []string{"note", "title:string", tc.field}, Flags: flagSet(t, "--api-only")})
			if err != nil {
				t.Fatal(err)
			}
			migration := planFile(t, out.Plan, "_create_notes.sql")
			if !strings.Contains(migration, tc.want) || strings.Contains(migration, "FOREIGN KEY") {
				t.Fatalf("migration lacks the plain foreign key %q:\n%s", tc.want, migration)
			}
		})
	}
}
