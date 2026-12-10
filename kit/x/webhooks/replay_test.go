package webhooks_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/stopyellingatme/spinup/kit/x/webhooks"
)

// TestReplay follows ADR 0044 section 9.4.
func TestReplay(t *testing.T) {
	t.Parallel()
	pool := hooksDB(t)
	exec(t, pool, notesTable)
	var c calls
	f := newFixture(t, pool, webhooks.Binding{Default: func(ctx context.Context, tx pgx.Tx, ev webhooks.Event) error {
		c.add(ev)
		return writeNote(ctx, tx, ev)
	}})
	ids := map[string]int64{}
	for _, status := range []string{"failed", "unresolved", "ignored", "done", "pending"} {
		f.postOK(body("item_created", "evt_"+status))
		list := rows(t, pool)
		ids[status] = list[len(list)-1].ID
		if status != "pending" {
			exec(t, pool, `UPDATE webhook_events SET status = $2 WHERE id = $1`, ids[status], status)
		}
	}
	exec(t, pool, `DELETE FROM river_job`)
	f.clock.Add(time.Hour)
	ctx := t.Context()

	for _, status := range []string{"failed", "unresolved", "ignored"} {
		if err := f.m.Replay(ctx, ids[status], false); err != nil {
			t.Fatalf("replay %s: %v", status, err)
		}
		if e := event(t, pool, ids[status]); e.Status != "pending" || !e.QueuedAt.Equal(testStart.Add(time.Hour)) {
			t.Errorf("%s after the replay: %+v", status, e)
		}
	}
	if n := jobCount(t, pool); n != 3 {
		t.Fatalf("jobs = %d, want 3", n)
	}
	for _, status := range []string{"pending", "done"} {
		wantTry(t, f.m.Replay(ctx, ids[status], false))
		if e := event(t, pool, ids[status]); e.Status != status {
			t.Errorf("a refused replay changed %s: %+v", status, e)
		}
	}
	if n := jobCount(t, pool); n != 3 {
		t.Fatalf("jobs = %d after two refusals, want 3", n)
	}

	// With force a done event runs again, and a pending event gets a second job.
	if err := f.m.Replay(ctx, ids["done"], true); err != nil {
		t.Fatal(err)
	}
	if err := f.m.Replay(ctx, ids["pending"], true); err != nil {
		t.Fatal(err)
	}
	if n := jobCount(t, pool); n != 5 {
		t.Fatalf("jobs = %d, want 5", n)
	}
	if n := f.run(); n != 5 {
		t.Fatalf("Run = %d, want 5", n)
	}
	if c.count() != 5 {
		t.Errorf("handler calls = %d, want 5", c.count())
	}
	if n := count(t, pool, `SELECT count(*) FROM notes WHERE event_key = 'evt_pending'`); n != 1 {
		t.Errorf("the pending event committed %d times, want 1", n)
	}
	// The second job of the pending event finds it done.
	if err := f.m.Process(ctx, ids["pending"], 1); err != nil || c.count() != 5 {
		t.Errorf("the second job: %v, handler calls %d", err, c.count())
	}

	wantTry(t, f.m.Replay(ctx, 999999, false))
	exec(t, pool, `UPDATE webhook_events SET payload = NULL WHERE status <> 'pending'`)
	for status, id := range ids {
		for _, force := range []bool{false, true} {
			wantTry(t, f.m.Replay(ctx, id, force))
			if e := event(t, pool, id); e.Status != "done" {
				t.Errorf("%s: a refused replay changed the event: %+v", status, e)
			}
		}
	}
}

// TestPrune follows ADR 0044 sections 5.8 and 14.4.
func TestPrune(t *testing.T) {
	t.Parallel()
	pool := hooksDB(t)
	f := newFixture(t, pool, webhooks.Binding{Default: handled(&calls{})})
	statuses := []string{"done", "failed", "unresolved", "ignored", "pending"}
	for _, status := range statuses {
		f.postOK(body("item_created", "evt_"+status))
	}
	tenant := int64(count(t, pool, `INSERT INTO tenants (name) VALUES ('Tenant A') RETURNING id`))
	for i, e := range rows(t, pool) {
		exec(t, pool, `UPDATE webhook_events SET status = $2, tenant_id = $3, attempts = 3, last_error_code = 'row_upsert',
			last_error = 'the upsert failed', processed_at = $4 WHERE id = $1`, e.ID, statuses[i], tenant, testStart.Add(time.Minute))
	}
	before := rows(t, pool)
	// A newer finished event keeps its payload.
	f.clock.Add(48 * time.Hour)
	f.postOK(body("item_created", "evt_new"))
	exec(t, pool, `UPDATE webhook_events SET status = 'done' WHERE event_key = 'evt_new'`)

	n, err := f.m.Prune(t.Context(), testStart.Add(24*time.Hour))
	if err != nil || n != 4 {
		t.Fatalf("Prune = %d, %v, want 4", n, err)
	}
	after := rows(t, pool)
	if len(after) != 6 {
		t.Fatalf("rows = %d, want 6", len(after))
	}
	for i, e := range after[:5] {
		b := before[i]
		if (e.Payload == nil) != (statuses[i] != "pending") {
			t.Errorf("%s: payload %q", statuses[i], e.Payload)
		}
		e.Payload, b.Payload = nil, nil
		if e.Key != b.Key || e.Type != b.Type || *e.TenantID != *b.TenantID || e.Status != b.Status || e.Attempts != b.Attempts ||
			e.Code != b.Code || e.Text != b.Text || !e.ReceivedAt.Equal(b.ReceivedAt) || !e.QueuedAt.Equal(b.QueuedAt) || !e.ProcessedAt.Equal(*b.ProcessedAt) {
			t.Errorf("%s: the prune changed the row: %+v, was %+v", statuses[i], e, b)
		}
	}
	if after[5].Payload == nil {
		t.Error("the prune removed the payload of a newer event")
	}
	if n, err := f.m.Prune(t.Context(), testStart.Add(24*time.Hour)); err != nil || n != 0 {
		t.Fatalf("a second Prune = %d, %v, want 0", n, err)
	}
	wantTry(t, f.m.Replay(t.Context(), after[1].ID, false))
}

// TestCopyAfterThePrune follows ADR 0044 section 14.4.
func TestCopyAfterThePrune(t *testing.T) {
	t.Parallel()
	pool := hooksDB(t)
	var c calls
	f := newFixture(t, pool, webhooks.Binding{Default: handled(&c)}, webhooks.WithRetention(30*24*time.Hour))
	b := body("item_created", "evt_1")
	f.postOK(b)
	f.run()
	f.clock.Add(31 * 24 * time.Hour)
	if err := f.m.Upkeep(t.Context()); err != nil {
		t.Fatal(err)
	}
	if e := onlyEvent(t, pool); e.Payload != nil || e.Status != "done" {
		t.Fatalf("event after the prune = %+v", e)
	}
	exec(t, pool, `DELETE FROM river_job`)
	f.postOK(b)
	if len(rows(t, pool)) != 1 || jobCount(t, pool) != 0 {
		t.Fatalf("the copy made a row or a job: rows %d, jobs %d", len(rows(t, pool)), jobCount(t, pool))
	}
	if f.run() != 0 || c.count() != 1 {
		t.Fatalf("handler calls = %d, want 1", c.count())
	}
}

// TestLostJob follows ADR 0044 sections 7.9 and 14.4.
func TestLostJob(t *testing.T) {
	t.Parallel()
	pool := hooksDB(t)
	var c calls
	f := newFixture(t, pool, webhooks.Binding{Default: handled(&c)})
	f.postOK(body("item_created", "evt_lost"))
	f.clock.Add(2 * time.Hour)
	f.postOK(body("item_created", "evt_young"))
	exec(t, pool, `DELETE FROM river_job`)
	lost, young := rows(t, pool)[0].ID, rows(t, pool)[1].ID

	// 25 hours after the first event, and 23 hours after the second one.
	f.clock.Add(23 * time.Hour)
	n, err := f.m.Reconcile(t.Context())
	if err != nil || n != 1 {
		t.Fatalf("Reconcile = %d, %v, want 1", n, err)
	}
	if e := event(t, pool, lost); e.Status != "failed" || e.Code != "job_lost" || e.Text != "the job of the event is gone" || e.Payload == nil {
		t.Fatalf("lost event = %+v", e)
	}
	if e := event(t, pool, young); e.Status != "pending" || e.Code != "" {
		t.Fatalf("young event = %+v", e)
	}
	// A job that runs for the marked event does no work.
	if err := f.m.Process(t.Context(), lost, 1); err != nil || c.count() != 0 {
		t.Fatalf("job of the marked event: %v, handler calls %d", err, c.count())
	}
	if err := f.m.Replay(t.Context(), lost, false); err != nil {
		t.Fatal(err)
	}
	if err := f.m.Process(t.Context(), lost, 1); err != nil {
		t.Fatal(err)
	}
	if c.count() != 1 || event(t, pool, lost).Status != "done" {
		t.Fatalf("handler calls = %d, event %+v", c.count(), event(t, pool, lost))
	}
	if n, _ := f.m.Reconcile(t.Context()); n != 0 {
		t.Errorf("a second Reconcile = %d, want 0", n)
	}
}
