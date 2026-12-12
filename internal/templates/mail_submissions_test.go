package templates_test

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stopyellingatme/spinup/internal/templates"
	"github.com/stopyellingatme/spinup/internal/testutil"
	"github.com/stopyellingatme/spinup/kit/db"
	"github.com/stopyellingatme/spinup/kit/testkit"
)

const mailSubmissionsPath = "api/db/kit/00030_mail_submissions.sql"

func TestMailSubmissionsRender(t *testing.T) {
	t.Parallel()
	for _, modules := range []string{"", "auth", "jobs", "auth,jobs", "mail", "auth,mail", "mail,jobs", "auth,mail,jobs"} {
		t.Run(modules, func(t *testing.T) {
			t.Parallel()
			packs := []string{"base", "api", "web"}
			if modules != "" {
				packs = append(packs, strings.Split(modules, ",")...)
			}
			tree := testutil.RenderPack(t, packs, map[string]any{"app_name": "app", "module": "example.com/app", "modules": modules})
			_, err := fs.Stat(tree, mailSubmissionsPath)
			if modules == "auth,mail,jobs" {
				if err != nil {
					t.Fatal(err)
				}
			} else if !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("unexpected ledger migration: %v", err)
			}
		})
	}
}

func TestMailSubmissionsManaged(t *testing.T) {
	t.Parallel()
	pack, err := templates.Load(templates.Embedded(), "mail")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range pack.Files {
		if file.Path == mailSubmissionsPath {
			if file.Class != "managed" || file.Source != "files/"+mailSubmissionsPath {
				t.Fatalf("unexpected ledger declaration: %+v", file)
			}
			return
		}
	}
	t.Fatal("the mail pack has no ledger migration")
}

func TestMailSubmissionsMarkers(t *testing.T) {
	t.Parallel()
	data, err := fs.ReadFile(templates.Embedded(), "mail/files/"+mailSubmissionsPath)
	if err != nil {
		t.Fatal(err)
	}
	up, down, found := strings.Cut(string(data), "-- +goose Down")
	if !found || !strings.HasPrefix(up, "-- +goose Up\n") {
		t.Fatal("the migration lacks an Up or Down part")
	}
	if !strings.Contains(up, "-- spinup:safe") || !strings.Contains(down, "-- spinup:allow-destructive") {
		t.Error("the migration lacks a safety marker")
	}
	const actor = `SELECT set_config('spinup.audit', '{"kind":"system","source":"migrate"}', true);`
	for name, part := range map[string]string{"Up": up, "Down": down} {
		for line := range strings.SplitSeq(part, "\n") {
			line = strings.TrimSpace(line)
			if line == "" || strings.HasPrefix(line, "--") {
				continue
			}
			if line != actor {
				t.Errorf("the first %s statement is %q, want the audit actor", name, line)
			}
			break
		}
	}
}

func TestMailSubmissionsDatabase(t *testing.T) {
	if os.Getenv("DATABASE_URL") == "" {
		t.Skip("DATABASE_URL is empty")
	}
	tree := testutil.RenderPack(t, []string{"base", "api", "web", "auth", "mail", "jobs"},
		map[string]any{"app_name": "app", "module": "example.com/app", "modules": "auth,mail,jobs"})
	if _, err := fs.Stat(tree, mailSubmissionsPath); err != nil {
		t.Fatal(err)
	}
	allKit, err := fs.Sub(tree, "api/db/kit")
	if err != nil {
		t.Fatal(err)
	}
	// KitDown reverts the newest kit migration. Keep the migrations up to 00030, so that it reverts the ledger.
	kitFS := fstest.MapFS{}
	entries, err := fs.ReadDir(allKit, ".")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".sql") || e.Name() > "00030_~" {
			continue
		}
		data, err := fs.ReadFile(allKit, e.Name())
		if err != nil {
			t.Fatal(err)
		}
		kitFS[e.Name()] = &fstest.MapFile{Data: data}
	}
	pool := testkit.DB(t)
	m, err := db.NewMigrator(testkit.URL(t, pool), fstest.MapFS{}, db.WithKitMigrations(kitFS), db.WithOutput(io.Discard))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close() })
	if err := m.KitUp(t.Context()); err != nil {
		t.Fatalf("apply the kit migrations: %v", err)
	}

	tenantA := mailSubmissionsCount(t, pool, `INSERT INTO tenants (name) VALUES ('Tenant A') RETURNING id`)
	tenantB := mailSubmissionsCount(t, pool, `INSERT INTO tenants (name) VALUES ('Tenant B') RETURNING id`)
	hash := []byte(strings.Repeat("h", 32))
	const insert = `INSERT INTO mail_submissions (tenant_id, key, message_sha256) VALUES ($1, $2, $3)`
	for _, tenant := range []int64{tenantA, tenantB} {
		mailSubmissionsExec(t, pool, insert, tenant, "shared/key", hash)
	}
	for _, key := range []string{"a", strings.Repeat("Z", 200), "A.Z_z:9/-"} {
		mailSubmissionsExec(t, pool, insert, tenantA, key, hash)
	}
	var created time.Time
	var job *int64
	var sent *time.Time
	if err := pool.QueryRow(t.Context(), `SELECT created_at, job_id, sent_at FROM mail_submissions WHERE tenant_id = $1 AND key = 'shared/key'`, tenantB).Scan(&created, &job, &sent); err != nil {
		t.Fatal(err)
	}
	if created.IsZero() || job != nil || sent != nil {
		t.Fatalf("unexpected defaults: created_at=%v, job_id=%v, sent_at=%v", created, job, sent)
	}
	// A job identifier works without a River table or a retained job.
	mailSubmissionsExec(t, pool, `UPDATE mail_submissions SET job_id = 42, sent_at = now() WHERE tenant_id = $1`, tenantB)
	if n := mailSubmissionsCount(t, pool, `SELECT count(*) FROM pg_constraint WHERE conrelid = 'mail_submissions'::regclass AND contype = 'f'`); n != 1 {
		t.Fatalf("the ledger has %d foreign keys, want only the tenant reference", n)
	}
	if n := mailSubmissionsCount(t, pool, `SELECT count(*) FROM pg_trigger WHERE tgrelid = 'mail_submissions'::regclass AND NOT tgisinternal`); n != 0 {
		t.Fatalf("the ledger has %d custom triggers", n)
	}

	for _, tc := range []struct {
		name, key, code string
		tenant          any
		hash            []byte
	}{
		{"duplicate key", "shared/key", "23505", tenantA, hash},
		{"duplicate key with another hash", "shared/key", "23505", tenantA, []byte(strings.Repeat("x", 32))},
		{"empty key", "", "23514", tenantA, hash},
		{"invalid first character", "_key", "23514", tenantA, hash},
		{"space in key", "a b", "23514", tenantA, hash},
		{"long key", strings.Repeat("a", 201), "23514", tenantA, hash},
		{"non ASCII key", "é", "23514", tenantA, hash},
		{"empty hash", "empty-hash", "23514", tenantA, []byte{}},
		{"short hash", "short-hash", "23514", tenantA, hash[:31]},
		{"long hash", "long-hash", "23514", tenantA, append([]byte("x"), hash...)},
		{"null hash", "null-hash", "23502", tenantA, nil},
		{"null tenant", "null-tenant", "23502", nil, hash},
		{"absent tenant", "absent-tenant", "23503", int64(-1), hash},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := pool.Exec(t.Context(), insert, tc.tenant, tc.key, tc.hash)
			var pgErr *pgconn.PgError
			if !errors.As(err, &pgErr) || pgErr.Code != tc.code {
				t.Fatalf("insert: %v, want SQLSTATE %s", err, tc.code)
			}
		})
	}
	if _, err := pool.Exec(t.Context(), insert, tenantA, nil, hash); err == nil {
		t.Error("a null key was accepted")
	}
	kept := testkit.SnapshotTenant(t, pool, tenantB)
	mailSubmissionsExec(t, pool, `DELETE FROM tenants WHERE id = $1`, tenantA)
	testkit.AssertTenantRemoved(t, pool, tenantA, kept)
	if n := mailSubmissionsCount(t, pool, `SELECT count(*) FROM mail_submissions WHERE tenant_id = $1`, tenantB); n != 1 {
		t.Fatalf("the retained tenant has %d ledger rows, want 1", n)
	}

	if err := m.KitDown(t.Context()); err != nil {
		t.Fatalf("revert migration 00030: %v", err)
	}
	if n := mailSubmissionsCount(t, pool, `SELECT count(*) FROM pg_class WHERE oid = to_regclass('public.mail_submissions')`); n != 0 {
		t.Fatal("the Down part retained the ledger")
	}
	if n := mailSubmissionsCount(t, pool, `SELECT count(*) FROM tenants WHERE id = $1`, tenantB); n != 1 {
		t.Fatal("the Down part removed the retained tenant")
	}
	if err := m.KitUp(t.Context()); err != nil {
		t.Fatalf("apply migration 00030 again: %v", err)
	}
	mailSubmissionsExec(t, pool, insert, tenantB, "shared/key", hash)
}

func mailSubmissionsExec(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func mailSubmissionsCount(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) int64 {
	t.Helper()
	var n int64
	if err := pool.QueryRow(t.Context(), sql, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return n
}
