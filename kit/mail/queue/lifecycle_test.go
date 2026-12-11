package queue

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stopyellingatme/spinup/kit/jobs"
	"github.com/stopyellingatme/spinup/kit/mail"
	"github.com/stopyellingatme/spinup/kit/x/tenants"
)

func TestTenantRemovalCleansAllMailStates(t *testing.T) {
	p, f, q := fixture(t)
	for _, state := range []string{"available", "completed", "cancelled", "discarded"} {
		enqueue(t, q, f.TenantA, state)
		if state == "completed" {
			if err := q.deliver(t.Context(), f.TenantA, sendArgs{TenantID: f.TenantA, Key: state, Message: message()}, &mail.Capture{}); err != nil {
				t.Fatal(err)
			}
		}
		if state != "available" {
			execSQL(t, p, `UPDATE river_job SET state=$1::river_job_state,finalized_at=now() WHERE args->>'key'=$1`, state)
		}
	}
	enqueue(t, q, f.TenantA, "discarded")
	if count(t, p, `SELECT count(*) FROM river_job WHERE kind='mail.send_tenant'`) != 4 {
		t.Fatal("duplicate enqueue replaced a discarded job")
	}
	if count(t, p, `SELECT count(*) FROM mail_submissions WHERE sent_at IS NOT NULL`) != 1 {
		t.Fatal("completed receipt is missing")
	}
	enqueue(t, q, f.TenantB, "kept")
	t.Setenv("TENANT_DELETE_LIST", filepath.Join(t.TempDir(), "deletions.jsonl"))
	now := time.Now().UTC()
	var advanced atomic.Bool
	s, err := tenants.New(p, tenants.WithClock(func() time.Time {
		if advanced.Load() {
			return now.Add(24 * time.Hour)
		}
		return now
	}))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.MarkNow(t.Context(), f.TenantA, "command:test", "Synthetic removal"); err != nil {
		t.Fatal(err)
	}
	if err := s.ScanDue(t.Context()); err != nil {
		t.Fatal(err)
	}
	advanced.Store(true)
	w, err := jobs.NewWorker(p, jobs.WithPollInterval(20*time.Millisecond), jobs.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))))
	if err != nil {
		t.Fatal(err)
	}
	s.Work(w)
	start(t, w)
	await(t, func() bool { return count(t, p, `SELECT count(*) FROM tenants WHERE id=$1`, f.TenantA) == 0 })
	if count(t, p, `SELECT count(*) FROM river_job WHERE kind='mail.send_tenant' AND (args->>'tenant_id')::bigint=$1`, f.TenantA) != 0 || count(t, p, `SELECT count(*) FROM mail_submissions WHERE tenant_id=$1`, f.TenantA) != 0 {
		t.Fatal("tenant mail survived removal")
	}
	if count(t, p, `SELECT count(*) FROM river_job WHERE kind='mail.send_tenant'`) != 1 || count(t, p, `SELECT count(*) FROM mail_submissions`) != 1 {
		t.Fatal("other tenant mail was removed")
	}
	t.Log("Tenant removal deletes queued, completed, cancelled, and discarded mail. The other tenant retains its mail.")
}

func TestTenantLockCoversDelivery(t *testing.T) {
	p, f, q := fixture(t)
	enqueue(t, q, f.TenantA, "lock")
	entered, release := make(chan struct{}), make(chan struct{})
	capture := &mail.Capture{}
	transport := transportFunc(func(ctx context.Context, m mail.Message) error {
		close(entered)
		select {
		case <-release:
			return capture.Send(ctx, m)
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	result := make(chan error, 1)
	go func() {
		result <- q.deliver(ctx, f.TenantA, sendArgs{TenantID: f.TenantA, Key: "lock", Message: message()}, transport)
	}()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("delivery did not reach transport")
	}
	tx, err := p.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(t.Context(), `SELECT id FROM tenants WHERE id=$1 FOR UPDATE NOWAIT`, f.TenantA); err == nil {
		t.Fatal("delivery did not hold the tenant lock")
	}
	close(release)
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	execSQL(t, p, `UPDATE tenants SET state='removing',delete_after=now(),removing_at=now() WHERE id=$1`, f.TenantA)
	safeError(t, q.deliver(t.Context(), f.TenantA, sendArgs{TenantID: f.TenantA, Key: "lock", Message: message()}, capture))
	execSQL(t, p, `DELETE FROM tenants WHERE id=$1`, f.TenantA)
	safeError(t, q.deliver(t.Context(), f.TenantA, sendArgs{TenantID: f.TenantA, Key: "lock", Message: message()}, capture))
	if len(capture.Messages()) != 1 {
		t.Fatal("inactive tenant reached transport")
	}
}
