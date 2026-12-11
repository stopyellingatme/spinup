package connect_test

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/stopyellingatme/spinup/kit/jobs"
	"github.com/stopyellingatme/spinup/kit/testkit"
	"github.com/stopyellingatme/spinup/kit/x/connect"
	"github.com/stopyellingatme/spinup/kit/x/tenants"
)

func TestStrictTenantCascade(t *testing.T) {
	f := newFixture(t, fixtureOptions{opts: []connect.Option{connect.WithAudit()}})
	id := f.connect(f.tt.AdminA, "calendar", "fake-account-1")
	other := f.connect(f.tt.AdminB, "calendar", "fake-account-2")
	for _, table := range []string{"test_links", "test_records"} {
		execSQL(t, f.pool, `CREATE TABLE `+table+` (
 id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
 tenant_id bigint NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
 connection_id bigint NOT NULL,
 detail text NOT NULL,
 FOREIGN KEY (tenant_id, connection_id) REFERENCES connect_connections(tenant_id, id)
)`)
		execSQL(t, f.pool, `INSERT INTO `+table+` (tenant_id,connection_id,detail) VALUES ($1,$2,'synthetic_a'),($3,$4,'synthetic_b')`,
			f.tt.TenantA, id, f.tt.TenantB, other)
	}
	// A direct reference without a cascade must still block the tenant deletion.
	execSQL(t, f.pool, `CREATE TABLE test_duties (tenant_id bigint NOT NULL REFERENCES tenants(id), detail text NOT NULL)`)
	execSQL(t, f.pool, `INSERT INTO test_duties VALUES ($1,'synthetic_a'),($2,'synthetic_b')`, f.tt.TenantA, f.tt.TenantB)
	if err := jobs.MigrationHook(jobs.WithMigrateOutput(io.Discard)).AfterUp(t.Context(), testkit.URL(t, f.pool)); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TENANT_DELETE_LIST", filepath.Join(t.TempDir(), "tenants.jsonl"))
	t.Setenv("REQUEST_TIMEOUT", "30s")
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	s, err := tenants.New(f.pool, tenants.WithClock(f.clock.Now), tenants.WithAudit(), tenants.WithLogger(logger))
	if err != nil {
		t.Fatal(err)
	}
	kept := testkit.SnapshotTenant(t, f.pool, f.tt.TenantB)
	var keptTenant string
	if err := f.pool.QueryRow(t.Context(), `SELECT row_to_json(t)::text FROM tenants t WHERE id=$1`, f.tt.TenantB).Scan(&keptTenant); err != nil {
		t.Fatal(err)
	}
	counts := make(chan int, 8)
	hook := tenants.Hook{Name: "connect.accounts", Order: 200, Run: func(ctx context.Context, tenantID int64) error {
		n, err := f.svc.RemoveTenantStrict(ctx, tenantID)
		counts <- n
		if err != nil {
			return err
		}
		// Both app references must remain valid throughout the hook.
		for _, table := range []string{"test_links", "test_records"} {
			var retained int
			if err := f.pool.QueryRow(ctx, `SELECT count(*) FROM `+table+` a
 JOIN connect_connections c ON (c.tenant_id,c.id)=(a.tenant_id,a.connection_id)
 WHERE a.tenant_id=$1 AND c.status='revoked' AND c.access_token IS NULL AND c.refresh_token IS NULL`, tenantID).Scan(&retained); err != nil {
				return err
			}
			if retained != 1 {
				return fmt.Errorf("the hook lost the reference in %s", table)
			}
		}
		return nil
	}}
	s.AddHook(hook)
	if err := s.MarkNow(t.Context(), f.tt.TenantA, "command:test", "Synthetic removal"); err != nil {
		t.Fatal(err)
	}
	if err := s.ScanDue(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.clock.Add(5 * time.Minute)
	before := f.row(id)
	f.fake.FailNext("/revoke", 500, "synthetic_failure")
	if err := hook.Run(t.Context(), f.tt.TenantA); err == nil || <-counts != 0 {
		t.Fatalf("failed revoke: %v", err)
	}
	if f.row(id).JSON != before.JSON || f.count(`SELECT count(*) FROM audit_events WHERE action='connect.removed'`) != 0 {
		t.Fatal("the failed hook changed the connection or recorded a removal")
	}
	if err := hook.Run(t.Context(), f.tt.TenantA); err != nil {
		t.Fatal(err)
	}
	if n := <-counts; n != 1 {
		t.Fatalf("the retry sanitized %d connections, want 1", n)
	}
	assertStrictSanitized(t, f, id, before)
	clean := f.row(id)
	f.clock.Add(time.Minute)
	if err := hook.Run(t.Context(), f.tt.TenantA); err != nil {
		t.Fatal(err)
	}
	if n := <-counts; n != 0 || f.row(id).JSON != clean.JSON ||
		f.count(`SELECT count(*) FROM audit_events WHERE action='connect.removed'`) != 1 {
		t.Fatalf("the repeated hook changed the connection or event count: %d", n)
	}
	w, err := jobs.NewWorker(f.pool, jobs.WithPollInterval(20*time.Millisecond), jobs.WithLogger(logger))
	if err != nil {
		t.Fatal(err)
	}
	s.Work(w)
	jobID := latestStrictRemoval(t, f)
	// Stop a failed attempt so the test can inspect the direct reference guard.
	execSQL(t, f.pool, `UPDATE river_job SET max_attempts=1 WHERE id=$1`, jobID)
	if err := w.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := w.Stop(ctx); err != nil {
			t.Error(err)
		}
	})
	waitStrictRemoval(t, f, jobID, "discarded")
	if n := <-counts; n != 0 || f.row(id).JSON != clean.JSON {
		t.Fatalf("the lifecycle hook changed a sanitized connection: %d", n)
	}
	var failure string
	if err := f.pool.QueryRow(t.Context(), `SELECT errors::text FROM river_job WHERE id=$1`, jobID).Scan(&failure); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(failure, "the table test_duties still holds rows") || !strings.Contains(failure, "Try:") {
		t.Fatalf("the direct reference did not block deletion: %s", failure)
	}
	for _, table := range []string{"tenants", "connect_connections", "test_links", "test_records", "test_duties"} {
		column := "tenant_id"
		if table == "tenants" {
			column = "id"
		}
		if f.count(`SELECT count(*) FROM `+table+` WHERE `+column+`=$1`, f.tt.TenantA) != 1 {
			t.Fatalf("the blocked deletion changed %s", table)
		}
	}
	// Complete the duty before the real lifecycle retries its final cascade.
	execSQL(t, f.pool, `DELETE FROM test_duties WHERE tenant_id=$1`, f.tt.TenantA)
	if err := s.ScanDue(t.Context()); err != nil {
		t.Fatal(err)
	}
	waitStrictRemoval(t, f, latestStrictRemoval(t, f), "completed")
	if n := <-counts; n != 0 {
		t.Fatalf("the final hook sanitized %d connections, want 0", n)
	}
	for _, table := range []string{"tenants", "connect_connections", "test_links", "test_records", "test_duties", "memberships", "tenant_removals", "audit_events"} {
		column := "tenant_id"
		if table == "tenants" {
			column = "id"
		}
		if f.count(`SELECT count(*) FROM `+table+` WHERE `+column+`=$1`, f.tt.TenantA) != 0 {
			t.Errorf("the cascade retained rows in %s", table)
		}
	}
	if f.fake.Calls("/revoke") != 2 || len(f.fake.Revoked()) != 1 {
		t.Fatal("the lifecycle repeated the revoke or revoked the other account")
	}
	if !reflect.DeepEqual(testkit.SnapshotTenant(t, f.pool, f.tt.TenantB), kept) {
		t.Error("the lifecycle changed the other tenant's rows")
	}
	var afterTenant string
	if err := f.pool.QueryRow(t.Context(), `SELECT row_to_json(t)::text FROM tenants t WHERE id=$1`, f.tt.TenantB).Scan(&afterTenant); err != nil {
		t.Fatal(err)
	}
	if afterTenant != keptTenant {
		t.Error("the lifecycle changed the other tenant")
	}
}

func latestStrictRemoval(t *testing.T, f *fixture) int64 {
	t.Helper()
	var id int64
	if err := f.pool.QueryRow(t.Context(), `SELECT id FROM river_job WHERE kind='tenants.remove'
 AND args->>'tenant_id'=$1 ORDER BY id DESC LIMIT 1`, fmt.Sprint(f.tt.TenantA)).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func waitStrictRemoval(t *testing.T, f *fixture, id int64, want string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for {
		var state, failures string
		if err := f.pool.QueryRow(ctx, `SELECT state,coalesce(errors::text,'') FROM river_job WHERE id=$1`, id).Scan(&state, &failures); err != nil {
			t.Fatal(err)
		}
		if state == want {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatalf("removal state = %s, want %s: %s", state, want, failures)
		case <-tick.C:
		}
	}
}
