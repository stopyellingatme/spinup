package tenancy

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/stopyellingatme/spinup/internal/manifest"
)

func proposalFile(t *testing.T, root, path, data string) {
	t.Helper()
	full := filepath.Join(root, path)
	if err := os.MkdirAll(filepath.Dir(full), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(data), 0644); err != nil {
		t.Fatal(err)
	}
}

func TestProposeScopes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, sql, fixture, table string
		scope                     Scope
		reason                    string
		generated                 bool
	}{
		{name: "tenant inline key", sql: `CREATE TABLE notes (id bigint PRIMARY KEY, tenant_id bigint, UNIQUE (tenant_id, id));`, table: "notes", scope: ScopeTenant},
		{name: "tenant index", sql: `CREATE TABLE notes (id bigint PRIMARY KEY, tenant_id bigint); CREATE UNIQUE INDEX notes_key ON notes (tenant_id, id);`, table: "notes", scope: ScopeTenant, generated: true},
		{name: "old generated", fixture: "old_todos.sql", table: "todos", scope: ScopeTenant, generated: true},
		{name: "old reference", fixture: "old_notes.sql", table: "notes", scope: ScopeTenant, generated: true},
		{name: "old plain index generated", sql: oldPlainIndex, table: "todos", scope: ScopeTenant, generated: true},
		{name: "old plain index handwritten", sql: oldPlainIndex, table: "todos", scope: ScopeTenant},
		{name: "old primary key", sql: `CREATE TABLE notes (id bigint PRIMARY KEY, user_id bigint NOT NULL REFERENCES users(id));`, table: "notes", scope: ScopeTenant},
		{name: "old table primary key", sql: `CREATE TABLE notes (id bigint, user_id bigint NOT NULL REFERENCES users(id), PRIMARY KEY (id));`, table: "notes", scope: ScopeTenant},
		{name: "old named primary key", sql: `CREATE TABLE notes (id bigint, user_id bigint NOT NULL REFERENCES users(id), CONSTRAINT notes_key PRIMARY KEY (id));`, table: "notes", scope: ScopeTenant},
		{name: "old named column primary key", sql: `CREATE TABLE notes (id bigint CONSTRAINT notes_key PRIMARY KEY, user_id bigint NOT NULL REFERENCES users(id));`, table: "notes", scope: ScopeTenant},
		{name: "old added primary key", sql: `CREATE TABLE notes (id bigint, user_id bigint NOT NULL REFERENCES users(id)); ALTER TABLE notes ADD CONSTRAINT notes_key PRIMARY KEY (id);`, table: "notes", scope: ScopeTenant},
		{name: "old composite primary key", sql: `CREATE TABLE notes (id bigint, user_id bigint NOT NULL REFERENCES users(id), PRIMARY KEY (id, user_id));`, table: "notes", scope: ScopeManual, reason: "primary key"},
		{name: "old unique id", sql: `CREATE TABLE notes (id bigint UNIQUE, user_id bigint NOT NULL REFERENCES users(id));`, table: "notes", scope: ScopeManual, reason: "primary key"},
		{name: "old primary text default", sql: `CREATE TABLE notes (id text DEFAULT 'a PRIMARY KEY', user_id bigint NOT NULL REFERENCES users(id));`, table: "notes", scope: ScopeManual, reason: "primary key"},
		{name: "old primary key nullable user", sql: `CREATE TABLE notes (id bigint PRIMARY KEY, user_id bigint REFERENCES users(id));`, table: "notes", scope: ScopeManual, reason: "NOT NULL"},
		{name: "old primary key missing reference", sql: `CREATE TABLE notes (id bigint PRIMARY KEY, user_id bigint NOT NULL);`, table: "notes", scope: ScopeManual, reason: "REFERENCES users"},
		{name: "shared generated", fixture: "shared_todos.sql", table: "todos", scope: ScopeShared, reason: "generated with --shared", generated: true},
		{name: "handwritten user", sql: `CREATE TABLE notes (id bigint, user_id bigint NOT NULL REFERENCES users(id));`, table: "notes", scope: ScopeManual, reason: "unique key (user_id, id)"},
		{name: "handwritten plain", sql: `CREATE TABLE notes (id bigint);`, table: "notes", scope: ScopeManual, reason: "tenant_id"},
		{name: "tenant without key", sql: `CREATE TABLE notes (id bigint, tenant_id bigint);`, table: "notes", scope: ScopeManual, reason: "unique key (tenant_id, id)"},
		{name: "wrong key order", sql: `CREATE TABLE notes (id bigint, tenant_id bigint, UNIQUE (id, tenant_id));`, table: "notes", scope: ScopeManual, reason: "unique key (tenant_id, id)"},
		{name: "extra key column", sql: `CREATE TABLE notes (id bigint, tenant_id bigint, user_id bigint, UNIQUE (tenant_id, id, user_id));`, table: "notes", scope: ScopeManual, reason: "unique key (tenant_id, id)"},
		{name: "partial index", sql: `CREATE TABLE notes (id bigint, tenant_id bigint); CREATE UNIQUE INDEX notes_key ON notes (tenant_id, id) WHERE id > 1;`, table: "notes", scope: ScopeManual, reason: "unique key (tenant_id, id)"},
		{name: "nullable old user", sql: `CREATE TABLE notes (id bigint, user_id bigint REFERENCES users(id), UNIQUE (user_id, id));`, table: "notes", scope: ScopeManual, reason: "NOT NULL"},
		{name: "wrong old type", sql: `CREATE TABLE notes (id bigint, user_id text NOT NULL REFERENCES users(id), UNIQUE (user_id, id));`, table: "notes", scope: ScopeManual, reason: "bigint"},
		{name: "wrong old reference", sql: `CREATE TABLE notes (id bigint, user_id bigint NOT NULL REFERENCES other(id), UNIQUE (user_id, id));`, table: "notes", scope: ScopeManual, reason: "REFERENCES users"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			sql := tc.sql
			if tc.fixture != "" {
				data, err := os.ReadFile(filepath.Join("testdata", tc.fixture))
				if err != nil {
					t.Fatal(err)
				}
				sql = string(data)
			}
			proposalFile(t, root, "api/db/migrations/00019_create.sql", "-- +goose Up\n"+sql)
			lock := manifest.New()
			if tc.generated {
				lock.Files["api/db/queries/"+tc.table+".sql"] = manifest.FileEntry{Template: "gen/resource"}
			}
			got, err := Propose(root, lock)
			if err != nil {
				t.Fatal(err)
			}
			if got.Schema != 1 || got.Confirmed || len(got.Tables) != 1 {
				t.Fatalf("list = %+v", got)
			}
			entry := got.Tables[0]
			if entry.Name != tc.table || entry.Scope != tc.scope || entry.Generated != tc.generated || !strings.Contains(entry.Reason, tc.reason) {
				t.Fatalf("entry = %+v, want %+v", entry, tc)
			}
			if tc.scope == ScopeTenant && entry.Reason != "" {
				t.Fatalf("tenant reason = %q", entry.Reason)
			}
			if _, err := os.Stat(filepath.Join(root, ListPath)); !os.IsNotExist(err) {
				t.Fatalf("Propose wrote a list: %v", err)
			}
		})
	}
}

const oldPlainIndex = `CREATE TABLE todos (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    user_id bigint NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    title text NOT NULL,
    done boolean NOT NULL,
    due date,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX todos_user_id_id_idx ON todos (user_id, id);`

func TestProposeGeneratedRequiresResourceQuery(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		path, source string
		generated    bool
	}{
		{"api/db/queries/notes.sql", "gen/resource", true},
		{"api/db/queries/notes.sql", "gen/model", false},
		{"api/internal/handlers/notes.go", "gen/resource", false},
		{"api/db/queries/other.sql", "gen/resource", false},
	} {
		t.Run(tc.path+tc.source, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			proposalFile(t, root, "api/db/migrations/19_notes.sql", `CREATE TABLE notes (id bigint, tenant_id bigint, UNIQUE (tenant_id, id));`)
			lock := manifest.New()
			lock.Files[tc.path] = manifest.FileEntry{Template: tc.source}
			got, err := Propose(root, lock)
			if err != nil || len(got.Tables) != 1 || got.Tables[0].Generated != tc.generated {
				t.Fatalf("list = %+v, error = %v", got, err)
			}
		})
	}
}

func TestProposeEffectiveAppSchema(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	proposalFile(t, root, "api/db/kit/1_kit.sql", `CREATE TABLE users (id bigint);`)
	proposalFile(t, root, "api/db/migrations/2_create.sql", `-- +goose Up
CREATE TABLE zetas (id bigint);
CREATE TABLE notes (id bigint, user_id bigint NOT NULL REFERENCES users(id));
CREATE UNIQUE INDEX notes_user_id_id_idx ON notes (user_id, id);
CREATE TABLE removed (id bigint);
-- +goose Down
CREATE TABLE down_only (id bigint);
DROP TABLE notes;`)
	proposalFile(t, root, "api/db/migrations/10_move.sql", `-- +goose Up
ALTER TABLE notes DISABLE TRIGGER USER;
ALTER TABLE notes ADD COLUMN tenant_id bigint REFERENCES tenants(id) ON DELETE CASCADE;
UPDATE notes AS r SET tenant_id = t.id FROM tenants AS t WHERE t.personal_user_id = r.user_id;
ALTER TABLE notes ALTER COLUMN tenant_id SET NOT NULL;
CREATE UNIQUE INDEX notes_tenant_id_id_idx ON notes (tenant_id, id);
CREATE INDEX notes_user_id_idx ON notes (user_id);
ALTER TABLE notes ENABLE TRIGGER USER;
DROP INDEX notes_user_id_id_idx;
DROP TABLE removed;
-- +goose Down
DROP TABLE zetas;`)
	got, err := Propose(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := []Table{{Name: "notes", Scope: ScopeTenant}, {Name: "zetas", Scope: ScopeManual, Reason: "no tenant_id or user_id column"}}
	if !reflect.DeepEqual(got.Tables, want) {
		t.Fatalf("tables = %+v, want %+v", got.Tables, want)
	}
}

func TestProposeRemovedKeys(t *testing.T) {
	t.Parallel()
	for _, change := range []string{
		`ALTER TABLE notes DROP CONSTRAINT notes_key;`,
		`ALTER TABLE notes DROP COLUMN tenant_id;`,
	} {
		root := t.TempDir()
		proposalFile(t, root, "api/db/migrations/1_create.sql", `CREATE TABLE notes (id bigint, tenant_id bigint, CONSTRAINT notes_key UNIQUE (tenant_id, id));`)
		proposalFile(t, root, "api/db/migrations/2_drop.sql", change)
		got, err := Propose(root, nil)
		if err != nil || got.Tables[0].Scope != ScopeManual {
			t.Fatalf("list = %+v, error = %v", got, err)
		}
	}
}

func TestProposeMigrationOrder(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	proposalFile(t, root, "api/db/migrations/2_notes.sql", "CREATE TABLE notes (id bigint); CREATE TABLE removed (id bigint);")
	proposalFile(t, root, "api/db/migrations/00019_tenancy.sql", "ALTER TABLE notes ADD COLUMN tenant_id bigint; CREATE UNIQUE INDEX notes_key ON notes (tenant_id, id);")
	proposalFile(t, root, "api/db/migrations/a_remove.sql", "DROP TABLE removed; DROP INDEX notes_key;")
	proposalFile(t, root, "api/db/migrations/z_key.sql", "CREATE UNIQUE INDEX notes_key ON notes (tenant_id, id);")
	got, err := Propose(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := []Table{{Name: "notes", Scope: ScopeTenant}}
	if !reflect.DeepEqual(got.Tables, want) {
		t.Fatalf("tables = %+v, want %+v", got.Tables, want)
	}
}

func TestProposeMissingAndUnreadable(t *testing.T) {
	t.Parallel()
	got, err := Propose(t.TempDir(), nil)
	if err != nil || got.Schema != 1 || got.Confirmed || len(got.Tables) != 0 {
		t.Fatalf("list = %+v, error = %v", got, err)
	}
	root := t.TempDir()
	proposalFile(t, root, "api/db/migrations/1_ok.sql", "SELECT 1;")
	if err := os.Symlink(filepath.Join(root, "missing"), filepath.Join(root, "api/db/migrations/2_bad.sql")); err != nil {
		t.Fatal(err)
	}
	_, err = Propose(root, nil)
	if err == nil || !strings.Contains(err.Error(), "2_bad.sql") || !strings.HasPrefix(strings.Split(strings.TrimSpace(err.Error()), "\n")[1], "Try:") {
		t.Fatalf("error = %v", err)
	}
}

func TestProposeUnrecognizedTableDefinition(t *testing.T) {
	t.Parallel()
	for _, sql := range []string{
		`CREATE TABLE imports AS SELECT 1 AS id;`,
		`CREATE TABLE imports (id bigint) WITH (fillfactor = 80);`,
	} {
		root := t.TempDir()
		proposalFile(t, root, "api/db/migrations/1_imports.sql", sql)
		list, err := Propose(root, nil)
		if err != nil || len(list.Tables) != 1 || list.Tables[0].Name != "imports" || list.Tables[0].Scope != ScopeManual || list.Tables[0].Reason == "" {
			t.Fatalf("list=%+v error=%v", list, err)
		}
	}
}

// TestProposeAlterations covers ALTER TABLE actions after a table that gets
// the scope tenant. Propose applies the actions that it reads. Each other
// action that can change the columns or keys of the rules makes the table
// manual, so no stale scope stays (ADR 0043 section 7.5).
func TestProposeAlterations(t *testing.T) {
	t.Parallel()
	const old = `CREATE TABLE notes (id bigint, title text, user_id bigint NOT NULL REFERENCES users(id), CONSTRAINT notes_key UNIQUE (user_id, id));`
	const moved = `CREATE TABLE notes (id bigint, title text, tenant_id bigint NOT NULL, CONSTRAINT notes_key UNIQUE (tenant_id, id));`
	const primary = `CREATE TABLE notes (id bigint PRIMARY KEY, user_id bigint NOT NULL REFERENCES users(id));`
	for _, tc := range []struct {
		name, create, change, table, reason string
		scope                               Scope
	}{
		{name: "primary drop not null", create: primary, change: `ALTER TABLE notes ALTER COLUMN user_id DROP NOT NULL;`, table: "notes", scope: ScopeManual, reason: "NOT NULL"},
		{name: "primary rename column", create: primary, change: `ALTER TABLE notes RENAME COLUMN id TO old_id;`, table: "notes", scope: ScopeManual, reason: "RENAME COLUMN"},
		{name: "primary drop column", create: primary, change: `ALTER TABLE notes DROP COLUMN id;`, table: "notes", scope: ScopeManual, reason: "primary key"},
		{name: "primary drop constraint", create: primary, change: `ALTER TABLE notes DROP CONSTRAINT notes_pkey;`, table: "notes", scope: ScopeManual, reason: "primary key"},
		{name: "primary replaced by unique id", create: primary, change: `ALTER TABLE notes DROP CONSTRAINT notes_pkey; ALTER TABLE notes ADD CONSTRAINT notes_pkey UNIQUE (id);`, table: "notes", scope: ScopeManual, reason: "primary key"},
		{name: "primary replaced by unique pair", create: primary, change: `ALTER TABLE notes DROP CONSTRAINT notes_pkey; ALTER TABLE notes ADD CONSTRAINT notes_pkey UNIQUE (user_id, id);`, table: "notes", scope: ScopeTenant},
		{name: "primary column replaced", create: primary, change: `ALTER TABLE notes DROP COLUMN id; ALTER TABLE notes ADD COLUMN id bigint; ALTER TABLE notes ADD CONSTRAINT notes_pkey UNIQUE (id);`, table: "notes", scope: ScopeManual, reason: "primary key"},
		{name: "primary drop named constraint", create: `CREATE TABLE notes (id bigint, user_id bigint NOT NULL REFERENCES users(id), CONSTRAINT notes_key PRIMARY KEY (id));`, change: `ALTER TABLE notes DROP CONSTRAINT notes_key;`, table: "notes", scope: ScopeManual, reason: "primary key"},
		{name: "primary unknown action", create: primary, change: `ALTER TABLE notes INHERIT parents;`, table: "notes", scope: ScopeManual, reason: "INHERIT"},
		{name: "drop not null", create: old, change: `ALTER TABLE notes ALTER COLUMN user_id DROP NOT NULL;`, table: "notes", scope: ScopeManual, reason: "NOT NULL"},
		{name: "drop not null without column", create: old, change: `ALTER TABLE notes ALTER user_id DROP NOT NULL;`, table: "notes", scope: ScopeManual, reason: "NOT NULL"},
		{name: "drop and set not null", create: old, change: `ALTER TABLE notes ALTER COLUMN user_id DROP NOT NULL; ALTER TABLE notes ALTER COLUMN user_id SET NOT NULL;`, table: "notes", scope: ScopeTenant},
		{name: "drop column", create: old, change: `ALTER TABLE notes DROP COLUMN user_id;`, table: "notes", scope: ScopeManual, reason: "no tenant_id or user_id column"},
		{name: "rename column", create: old, change: `ALTER TABLE notes RENAME COLUMN user_id TO maker_id;`, table: "notes", scope: ScopeManual, reason: "RENAME COLUMN"},
		{name: "rename column without keyword", create: moved, change: `ALTER TABLE notes RENAME tenant_id TO team_id;`, table: "notes", scope: ScopeManual, reason: "RENAME"},
		{name: "rename table", create: moved, change: `ALTER TABLE notes RENAME TO memos;`, table: "memos", scope: ScopeManual, reason: "RENAME TO"},
		{name: "rename constraint", create: moved, change: `ALTER TABLE notes RENAME CONSTRAINT notes_key TO notes_tenant_key;`, table: "notes", scope: ScopeManual, reason: "RENAME CONSTRAINT"},
		{name: "column type", create: old, change: `ALTER TABLE notes ALTER COLUMN user_id TYPE text;`, table: "notes", scope: ScopeManual, reason: "ALTER COLUMN user_id TYPE"},
		{name: "column type with set data", create: moved, change: `ALTER TABLE notes ALTER COLUMN id SET DATA TYPE integer;`, table: "notes", scope: ScopeManual, reason: "ALTER COLUMN id SET DATA TYPE"},
		{name: "unknown table action", create: moved, change: `ALTER TABLE notes INHERIT parents;`, table: "notes", scope: ScopeManual, reason: "INHERIT"},
		{name: "default of another column", create: moved, change: `ALTER TABLE notes ALTER COLUMN title SET DEFAULT '', ALTER COLUMN title TYPE varchar(200);`, table: "notes", scope: ScopeTenant},
		{name: "default of a rule column", create: moved, change: `ALTER TABLE notes ALTER COLUMN tenant_id DROP DEFAULT;`, table: "notes", scope: ScopeTenant},
		{name: "triggers and security", create: moved, change: `ALTER TABLE notes DISABLE TRIGGER USER; ALTER TABLE notes ENABLE TRIGGER USER; ALTER TABLE notes OWNER TO app; ALTER TABLE notes SET (fillfactor = 80);`, table: "notes", scope: ScopeTenant},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			proposalFile(t, root, "api/db/migrations/1_create.sql", tc.create)
			proposalFile(t, root, "api/db/migrations/2_alter.sql", "-- +goose Up\n"+tc.change+"\n-- +goose Down\nALTER TABLE notes RENAME TO other;\n")
			got, err := Propose(root, nil)
			if err != nil || len(got.Tables) != 1 {
				t.Fatalf("list = %+v, error = %v", got, err)
			}
			entry := got.Tables[0]
			if entry.Name != tc.table || entry.Scope != tc.scope || !strings.Contains(entry.Reason, tc.reason) {
				t.Fatalf("entry = %+v, want %s %s %q", entry, tc.table, tc.scope, tc.reason)
			}
			if tc.scope == ScopeTenant && entry.Reason != "" {
				t.Fatalf("tenant reason = %q", entry.Reason)
			}
		})
	}
}
