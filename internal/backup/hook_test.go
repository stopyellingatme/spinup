package backup

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stopyellingatme/spinup/internal/deploy"
	"github.com/stopyellingatme/spinup/internal/project"
	"github.com/stopyellingatme/spinup/internal/remote"
)

const (
	gooseTableQuery   = "SELECT CASE WHEN to_regclass('public.goose_db_version') IS NULL THEN '-1' ELSE '0' END"
	gooseAppliedQuery = "SELECT version_id FROM goose_db_version WHERE is_applied ORDER BY version_id"
)

const testConfig = "[global]\nrepo1-type=s3\nrepo1-retention-full=4\n"

// newProject writes a project with the backups module and the supplied migrations.
func newProject(t *testing.T, backups bool, retention string, migrations map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	toml := "modules = [\"deploy\", \"backups\"]\n\n[app]\nname = \"todo\"\nmodule = \"example.com/todo\"\n\n[env.staging]\nhost = \"203.0.113.10\"\nuser = \"deploy\"\n"
	if retention != "" {
		toml += "\n[backups]\nretention = \"" + retention + "\"\n"
	}
	files := map[string]string{"spinup.toml": toml, "spinup.lock": `{ "schema": 2, "packs": ["base", "api", "deploy", "backups"] }`}
	if backups {
		files[ConfigPath] = testConfig
	}
	for name, sql := range migrations {
		files[filepath.Join(MigrationsDir, name)] = sql
	}
	for name, data := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

var (
	psRunning = []string{"docker", "compose", "-p", "todo", "ps", "--status", "running", "-q", "postgres"}
	psql      = []string{"docker", "compose", "-p", "todo", "exec", "-T", "postgres", "psql", "-U", "app", "-d", "app", "-X", "-q", "-t", "-A", "-v", "ON_ERROR_STOP=1", "-c"}
)

func releaseHistory(f *remote.Fake, data string) {
	f.Expect("sh", "-c").Return(data, "", 0)
}

func TestHookRegistered(t *testing.T) {
	t.Parallel()
	for _, h := range deploy.PreDeployHooks() {
		if h.Name == HookName {
			return
		}
	}
	t.Fatal("the backup pre-deploy hook is not registered")
}

func TestHookOutOfOrderMigrations(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name    string
		skip    bool
		running bool
	}{
		{"skip backup", true, true},
		{"record rollback safety", false, true},
		{"stopped database", true, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := newProject(t, true, "", map[string]string{
				"00004_drop.sql":    "-- +goose Up\nDROP TABLE todos;\n",
				"00006_applied.sql": "-- +goose Up\n-- spinup:safe\nSELECT 1;\n",
			})
			f := &remote.Fake{}
			releaseHistory(f, `[{"migration_version":"6"}]`)
			container := ""
			if tt.running {
				container = "postgres\n"
			}
			f.Expect(psRunning...).Return(container, "", 0)
			if tt.running {
				f.Expect(append(append([]string(nil), psql...), gooseTableQuery)...).Return("0\n", "", 0)
				f.Expect(append(append([]string(nil), psql...), gooseAppliedQuery)...).Return("6\n", "", 0)
			}
			if !tt.skip {
				f.ExpectUpload("/opt/todo/backups/pgbackrest.conf")
				f.Expect(Command("todo", "--output=json", "info")...).Return(fixture(t, "info.json"), "", 0)
				f.Expect(Command("todo", "--type=diff", "backup")...).Return("", "", 0)
				f.Expect(Command("todo", "--output=json", "info")...).Return(fixture(t, "info.json"), "", 0)
				expectMetrics(f)
			}
			results := map[string]string{}
			ctx := WithDeployOptions(context.Background(), DeployOptions{Dir: dir, SkipBackup: tt.skip})
			err := Hook(ctx, &deploy.HookContext{App: "todo", Remote: f, Results: results})
			switch {
			case tt.skip:
				if err == nil || !strings.Contains(err.Error(), "00004_drop.sql") || !strings.Contains(err.Error(), "Try:") {
					t.Fatalf("err = %v, want refusal for pending migration 4", err)
				}
			case err != nil:
				t.Fatal(err)
			case results[deploy.ResultMigrationsSafe] != "false":
				t.Fatalf("migrations_safe = %q, want false", results[deploy.ResultMigrationsSafe])
			}
			f.AssertDone(t)
		})
	}
}

func TestHook(t *testing.T) {
	t.Parallel()
	safe := "-- +goose Up\n-- spinup:safe adds a nullable column\nALTER TABLE todos ADD COLUMN note text;\n"
	unsafe := "-- +goose Up\nALTER TABLE todos DROP COLUMN note;\n"
	gooseExists := func(f *remote.Fake, version string) {
		f.Expect(append(append([]string(nil), psql...), gooseTableQuery)...).Return("0\n", "", 0)
		f.Expect(append(append([]string(nil), psql...), gooseAppliedQuery)...).Return(version+"\n", "", 0)
	}
	backupRun := func(f *remote.Fake) {
		f.ExpectUpload("/opt/todo/backups/pgbackrest.conf")
		f.Expect(Command("todo", "--output=json", "info")...).Return(fixture(t, "info.json"), "", 0)
		f.Expect(Command("todo", "--type=diff", "backup")...).Return("", "", 0)
		f.Expect(Command("todo", "--output=json", "info")...).Return(fixture(t, "info.json"), "", 0)
		expectMetrics(f)
	}
	for _, tt := range []struct {
		name       string
		backups    bool
		retention  string
		migrations map[string]string
		skip       bool
		script     func(f *remote.Fake)
		out, err   string
		upload     string
	}{
		{name: "no backups module", out: "does not use the backups module", script: func(*remote.Fake) {}},
		{name: "first deploy", backups: true, out: "first deploy", script: func(f *remote.Fake) {
			releaseHistory(f, "")
		}},
		{name: "diff backup", backups: true, out: "backup: 20261015-082351F_20261015-082353D (diff)", script: func(f *remote.Fake) {
			releaseHistory(f, "[{}]")
			f.Expect(psRunning...).Return("4f2a\n", "", 0)
			backupRun(f)
		}},
		{name: "retention from spinup.toml", backups: true, retention: "8", out: "backup: 20261015", upload: "repo1-retention-full=8\n", script: func(f *remote.Fake) {
			releaseHistory(f, "[{}]")
			f.Expect(psRunning...).Return("4f2a\n", "", 0)
			backupRun(f)
		}},
		{name: "skip with safe migrations", backups: true, skip: true, out: "skipped (--skip-backup)",
			migrations: map[string]string{"00001_init.sql": unsafe, "00002_note.sql": safe},
			script: func(f *remote.Fake) {
				releaseHistory(f, "[{}]")
				f.Expect(psRunning...).Return("4f2a\n", "", 0)
				gooseExists(f, "1")
			}},
		{name: "skip refused for unsafe migration", backups: true, skip: true, err: "00003_drop.sql",
			migrations: map[string]string{"00001_init.sql": unsafe, "00002_note.sql": safe, "00003_drop.sql": unsafe},
			script: func(f *remote.Fake) {
				releaseHistory(f, "[{}]")
				f.Expect(psRunning...).Return("4f2a\n", "", 0)
				gooseExists(f, "1")
			}},
		{name: "skip refused on a database without goose", backups: true, skip: true, err: "00001_init.sql",
			migrations: map[string]string{"00001_init.sql": unsafe},
			script: func(f *remote.Fake) {
				releaseHistory(f, "[{}]")
				f.Expect(psRunning...).Return("4f2a\n", "", 0)
				f.Expect(append(append([]string(nil), psql...), gooseTableQuery)...).Return("-1\n", "", 0)
			}},
		{name: "skip refused when the check fails", backups: true, skip: true, err: "could not be checked",
			script: func(f *remote.Fake) {
				releaseHistory(f, "[{}]")
				f.Expect(psRunning...).Return("4f2a\n", "", 0)
				f.Expect(psql...).Return("", "psql: error\n", 2)
			}},
		{name: "backup failure stops the deploy", backups: true, err: "pre-deploy backup", script: func(f *remote.Fake) {
			releaseHistory(f, "[{}]")
			f.Expect(psRunning...).Return("4f2a\n", "", 0)
			f.ExpectUpload("/opt/todo/backups/pgbackrest.conf")
			f.Expect(Command("todo", "--output=json", "info")...).Return("", "P00 ERROR: [039]: HTTP request failed\n", 39)
		}},
		{name: "docker fails", backups: true, err: "list the running postgres container", script: func(f *remote.Fake) {
			releaseHistory(f, "[{}]")
			f.Expect(psRunning...).Return("", "Cannot connect to the Docker daemon\n", 1)
		}},
		{name: "stopped database after a release fails", backups: true, err: "start postgres", script: func(f *remote.Fake) {
			releaseHistory(f, "[{}]")
			f.Expect(psRunning...).Return("", "", 0)
		}},
		{name: "stopped database skips only safe migrations", backups: true, skip: true, out: "skipped (--skip-backup)", migrations: map[string]string{"00002_note.sql": safe}, script: func(f *remote.Fake) {
			releaseHistory(f, `[{"migration_version":"1"}]`)
			f.Expect(psRunning...).Return("", "", 0)
		}},
		{name: "stopped database refuses unsafe migrations", backups: true, skip: true, err: "00002_drop.sql", migrations: map[string]string{"00002_drop.sql": unsafe}, script: func(f *remote.Fake) {
			releaseHistory(f, `[{"migration_version":"1"}]`)
			f.Expect(psRunning...).Return("", "", 0)
		}},
		{name: "invalid retention", backups: true, retention: "weekly", err: "[backups] retention", script: func(*remote.Fake) {}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := newProject(t, tt.backups, tt.retention, tt.migrations)
			f := &remote.Fake{}
			tt.script(f)
			var out strings.Builder
			ctx := WithDeployOptions(context.Background(), DeployOptions{Dir: dir, SkipBackup: tt.skip})
			err := Hook(ctx, &deploy.HookContext{Env: project.Env{Name: "staging"}, App: "todo", Release: "20261015T000000Z-0123456789ab", Remote: f, Out: &out})
			if tt.err != "" {
				if err == nil || !strings.Contains(err.Error(), tt.err) || !strings.Contains(err.Error(), "Try:") {
					t.Fatalf("err = %v, want %q and a Try line", err, tt.err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(out.String(), tt.out) {
				t.Fatalf("output %q does not contain %q", out.String(), tt.out)
			}
			f.AssertDone(t)
			if uploads := f.Uploads(); tt.upload != "" && (len(uploads) != 1 || !strings.Contains(string(uploads[0].Data), tt.upload)) {
				t.Fatalf("uploads = %+v, want %q", uploads, tt.upload)
			}
		})
	}
}

func TestHookThroughRunHooks(t *testing.T) {
	t.Parallel()
	dir := newProject(t, true, "", map[string]string{"00001_init.sql": "-- +goose Up\nDROP TABLE x;\n"})
	f := &remote.Fake{}
	releaseHistory(f, "[{}]")
	f.Expect(psRunning...).Return("4f2a\n", "", 0)
	f.Expect(append(append([]string(nil), psql...), gooseTableQuery)...).Return("-1\n", "", 0)
	ctx := WithDeployOptions(context.Background(), DeployOptions{Dir: dir, SkipBackup: true})
	err := deploy.RunHooks(ctx, []deploy.Hook{{Name: HookName, Run: Hook}}, &deploy.HookContext{App: "todo", Remote: f})
	if err == nil || !strings.Contains(err.Error(), `deploy hook "backup" failed`) {
		t.Fatalf("err = %v", err)
	}
	f.AssertDone(t)
	if err := Hook(context.Background(), nil); err == nil {
		t.Fatal("Hook accepted a nil context")
	}
}

func TestDeployOptions(t *testing.T) {
	t.Parallel()
	if got := DeployOptionsFrom(context.Background()); got != (DeployOptions{}) {
		t.Fatalf("empty context gives %+v", got)
	}
	want := DeployOptions{Dir: "/srv/app", SkipBackup: true}
	if got := DeployOptionsFrom(WithDeployOptions(context.Background(), want)); got != want {
		t.Fatalf("got %+v", got)
	}
}

func TestHasSafeMarker(t *testing.T) {
	t.Parallel()
	for sql, want := range map[string]bool{
		"-- spinup:safe\nALTER TABLE x ADD COLUMN y int;": true,
		"  -- spinup:safe adds a column\n":                true,
		"-- spinup:safe\t(reason)\n":                      true,
		"-- spinup:safely\n":                              false,
		"-- spinup:allow-destructive drop\n":              false,
		"SELECT 1; -- spinup:safe\n":                      false,
		"":                                                false,
	} {
		if got := HasSafeMarker([]byte(sql)); got != want {
			t.Errorf("HasSafeMarker(%q) = %v, want %v", sql, got, want)
		}
	}
}

func TestUnsafePending(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	files := map[string]string{
		"00001_init.sql":   "DROP TABLE a;",
		"00002_safe.sql":   "-- spinup:safe\nCREATE TABLE b (id int);",
		"00010_drop.sql":   "DROP TABLE b;",
		"00003_alter.sql":  "ALTER TABLE a DROP COLUMN c;",
		"embed.go":         "package migrations",
		"notes_readme.sql": "-- no version",
	}
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got, err := UnsafePending(dir, []int64{1})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"00003_alter.sql", "00010_drop.sql"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("UnsafePending = %q, want %q", got, want)
	}
	if got, _ := UnsafePending(dir, []int64{1, 2, 3, 10}); len(got) != 0 {
		t.Fatalf("all applied gives %q", got)
	}
	if _, err := UnsafePending(filepath.Join(dir, "missing"), nil); err == nil {
		t.Fatal("missing directory succeeded")
	}
}

func TestHookRecordsResults(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name      string
		migration string
		wantSafe  string
		applied   string
		queryCode int
		skip      bool
	}{
		{name: "safe pending migration", migration: "-- +goose Up\n-- spinup:safe adds a nullable column\nALTER TABLE todos ADD COLUMN note text;\n", wantSafe: "true", applied: "1\n6\n"},
		{name: "unsafe pending migration", migration: "-- +goose Up\nALTER TABLE todos DROP COLUMN note;\n", wantSafe: "false", applied: "1\n6\n"},
		{name: "unsafe migration already applied", migration: "-- +goose Up\nALTER TABLE todos DROP COLUMN note;\n", wantSafe: "true", applied: "1\n2\n6\n"},
		{name: "unknown safety", migration: "-- spinup:safe\nSELECT 1;\n", wantSafe: "false", queryCode: 1},
		{name: "skip safe lower migration", migration: "-- spinup:safe\nSELECT 1;\n", wantSafe: "true", applied: "1\n6\n", skip: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := newProject(t, true, "", map[string]string{"00002_note.sql": tt.migration})
			f := &remote.Fake{}
			releaseHistory(f, "[{}]")
			f.Expect(psRunning...).Return("4f2a\n", "", 0)
			f.Expect(append(append([]string(nil), psql...), gooseTableQuery)...).Return("0\n", "", 0)
			f.Expect(append(append([]string(nil), psql...), gooseAppliedQuery)...).Return(tt.applied, "query failed", tt.queryCode)
			if !tt.skip {
				f.ExpectUpload("/opt/todo/backups/pgbackrest.conf")
				f.Expect(Command("todo", "--output=json", "info")...).Return(fixture(t, "info.json"), "", 0)
				f.Expect(Command("todo", "--type=diff", "backup")...).Return("", "", 0)
				f.Expect(Command("todo", "--output=json", "info")...).Return(fixture(t, "info.json"), "", 0)
				expectMetrics(f)
			}
			results := map[string]string{}
			ctx := WithDeployOptions(context.Background(), DeployOptions{Dir: dir, SkipBackup: tt.skip})
			var out strings.Builder
			if err := Hook(ctx, &deploy.HookContext{App: "todo", Release: "r1", Remote: f, Out: &out, Results: results}); err != nil {
				t.Fatal(err)
			}
			f.AssertDone(t)
			if results[deploy.ResultMigrationsSafe] != tt.wantSafe {
				t.Fatalf("migrations_safe = %q, want %q", results[deploy.ResultMigrationsSafe], tt.wantSafe)
			}
			if tt.skip {
				if results[deploy.ResultBackupTime] != "" {
					t.Fatal("skipped backup recorded a recovery time")
				}
			} else if _, err := time.Parse(time.RFC3339, results[deploy.ResultBackupTime]); err != nil {
				t.Fatalf("backup time %q: %v", results[deploy.ResultBackupTime], err)
			}
		})
	}
}

func TestHookKitMigrations(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, sql, rows, table  string
		running, skip, wantSafe bool
	}{
		{name: "unsafe kit beside applied app version", sql: "DROP TABLE users;", table: "0\n", running: true, skip: true},
		{name: "applied kit is safe", sql: "DROP TABLE users;", rows: "2\n", table: "0\n", running: true, skip: true, wantSafe: true},
		{name: "new safe kit", sql: "-- spinup:safe\nSELECT 1;", table: "-1\n", running: true, skip: true, wantSafe: true},
		{name: "stopped database refuses unsafe kit", sql: "DROP TABLE users;", skip: true},
		{name: "rollback safety includes kit", sql: "DROP TABLE users;", table: "0\n", running: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := newProject(t, true, "", map[string]string{"00002_app.sql": "-- spinup:safe\nSELECT 1;"})
			dir := filepath.Join(root, "api/db/kit")
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "00002_kit.sql"), []byte(tc.sql), 0o644); err != nil {
				t.Fatal(err)
			}
			f := &remote.Fake{}
			releaseHistory(f, "[{}]")
			running := ""
			if tc.running {
				running = "postgres\n"
			}
			f.Expect(psRunning...).Return(running, "", 0)
			if tc.running {
				query := "SELECT CASE WHEN to_regclass('public.spinup_kit_version') IS NULL THEN '-1' ELSE '0' END"
				f.Expect(append(append([]string(nil), psql...), query)...).Return(tc.table, "", 0)
				if tc.table != "-1\n" {
					f.Expect(append(append([]string(nil), psql...), "SELECT version_id FROM spinup_kit_version WHERE is_applied ORDER BY version_id")...).Return(tc.rows, "", 0)
				}
				f.Expect(append(append([]string(nil), psql...), gooseTableQuery)...).Return("0\n", "", 0)
				f.Expect(append(append([]string(nil), psql...), gooseAppliedQuery)...).Return("2\n", "", 0)
			}
			if !tc.skip {
				f.ExpectUpload("/opt/todo/backups/pgbackrest.conf")
				f.Expect(Command("todo", "--output=json", "info")...).Return(fixture(t, "info.json"), "", 0)
				f.Expect(Command("todo", "--type=diff", "backup")...).Return("", "", 0)
				f.Expect(Command("todo", "--output=json", "info")...).Return(fixture(t, "info.json"), "", 0)
				expectMetrics(f)
			}
			results := map[string]string{}
			ctx := WithDeployOptions(t.Context(), DeployOptions{Dir: root, SkipBackup: tc.skip})
			err := Hook(ctx, &deploy.HookContext{App: "todo", Remote: f, Results: results})
			if tc.skip && !tc.wantSafe {
				if err == nil || !strings.Contains(err.Error(), "kit 00002_kit.sql") || !strings.Contains(err.Error(), "Try:") {
					t.Fatalf("error = %v", err)
				}
			} else if err != nil || results[deploy.ResultMigrationsSafe] != strconv.FormatBool(tc.wantSafe) {
				t.Fatalf("result = %v, %v", results, err)
			}
			f.AssertDone(t)
		})
	}
}

func TestHookProjectsKitAdoption(t *testing.T) {
	t.Parallel()
	for _, skip := range []bool{false, true} {
		t.Run(strconv.FormatBool(skip), func(t *testing.T) {
			t.Parallel()
			root := newProject(t, true, "", map[string]string{"00009_app.sql": "-- spinup:safe\nSELECT 1;"})
			dir := filepath.Join(root, "api/db/kit")
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{"00002_auth.sql", "00007_auth_version.sql"} {
				if err := os.WriteFile(filepath.Join(dir, name), []byte("-- +goose Up\nSELECT 1;"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			f := &remote.Fake{}
			releaseHistory(f, "[{}]")
			f.Expect(psRunning...).Return("postgres\n", "", 0)
			f.Expect(append(append([]string(nil), psql...), "SELECT CASE WHEN to_regclass('public.spinup_kit_version') IS NULL THEN '-1' ELSE '0' END")...).Return("-1\n", "", 0)
			f.Expect(append(append([]string(nil), psql...), gooseTableQuery)...).Return("0\n", "", 0)
			f.Expect(append(append([]string(nil), psql...), gooseAppliedQuery)...).Return("1\n2\n7\n9\n", "", 0)
			if !skip {
				f.ExpectUpload("/opt/todo/backups/pgbackrest.conf")
				f.Expect(Command("todo", "--output=json", "info")...).Return(fixture(t, "info.json"), "", 0)
				f.Expect(Command("todo", "--type=diff", "backup")...).Return("", "", 0)
				f.Expect(Command("todo", "--output=json", "info")...).Return(fixture(t, "info.json"), "", 0)
				expectMetrics(f)
			}
			results := map[string]string{}
			ctx := WithDeployOptions(t.Context(), DeployOptions{Dir: root, SkipBackup: skip})
			err := Hook(ctx, &deploy.HookContext{App: "todo", Remote: f, Results: results})
			if err != nil || results[deploy.ResultMigrationsSafe] != "true" {
				t.Fatalf("results = %v, error = %v", results, err)
			}
			f.AssertDone(t)
		})
	}
}
