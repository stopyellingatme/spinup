package webhooks_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river/rivertype"

	"github.com/stopyellingatme/spinup/kit/auth"
	"github.com/stopyellingatme/spinup/kit/auth/authtest"
	"github.com/stopyellingatme/spinup/kit/jobs"
	"github.com/stopyellingatme/spinup/kit/x/webhooks"
)

// notesTable is a tenant table of an app in the tests.
const notesTable = `CREATE TABLE notes (id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    tenant_id bigint REFERENCES tenants(id), event_key text NOT NULL, body text NOT NULL DEFAULT '')`

func writeNote(ctx context.Context, tx pgx.Tx, ev webhooks.Event) error {
	var tenant any
	if ev.TenantID != 0 {
		tenant = ev.TenantID
	}
	_, err := tx.Exec(ctx, `INSERT INTO notes (tenant_id, event_key) VALUES ($1, $2)`, tenant, ev.Key)
	return err
}

func TestJobRunsTheHandler(t *testing.T) {
	t.Parallel()
	pool := hooksDB(t)
	exec(t, pool, notesTable)
	tenant := int64(count(t, pool, `INSERT INTO tenants (name) VALUES ('Tenant A') RETURNING id`))
	var resolved, handledEv calls
	f := newFixture(t, pool, webhooks.Binding{
		Resolver: func(_ context.Context, _ pgx.Tx, ev webhooks.Event) (int64, error) {
			resolved.add(ev)
			return tenant, nil
		},
		Handlers: map[string]webhooks.Handler{"item_created": func(ctx context.Context, tx pgx.Tx, ev webhooks.Event) error {
			handledEv.add(ev)
			return writeNote(ctx, tx, ev)
		}},
	})
	b := body("item_created", "evt_1")
	f.postOK(b)
	f.clock.Add(time.Minute)
	if n := f.run(); n != 1 {
		t.Fatalf("Run = %d, want 1", n)
	}
	r := resolved.event()
	if resolved.count() != 1 || r.TenantID != 0 || string(r.Payload) != string(b) || r.Attempt != 1 || r.Key != "evt_1" || r.Source != testSource {
		t.Errorf("resolver event = %+v", r)
	}
	h := handledEv.event()
	if handledEv.count() != 1 || h.TenantID != tenant || h.Type != "item_created" || h.ID == 0 || !h.ReceivedAt.Equal(testStart) {
		t.Errorf("handler event = %+v", h)
	}
	e := onlyEvent(t, pool)
	if e.Status != "done" || e.Attempts != 1 || e.TenantID == nil || *e.TenantID != tenant || e.ProcessedAt == nil ||
		!e.ProcessedAt.Equal(testStart.Add(time.Minute)) || e.Code != "" || e.Text != "" {
		t.Fatalf("event = %+v", e)
	}
	if n := count(t, pool, `SELECT count(*) FROM notes WHERE tenant_id = $1 AND event_key = 'evt_1'`, tenant); n != 1 {
		t.Errorf("notes = %d, want 1", n)
	}
	if n := f.run(); n != 0 {
		t.Errorf("a second Run = %d, want 0", n)
	}
}

func TestJobErrors(t *testing.T) {
	t.Parallel()
	cause := errors.New("cause with secret-marker")
	for _, c := range []struct {
		name     string
		resolver webhooks.Resolver
		handler  webhooks.Handler
		code     string
		text     string
	}{
		{"a handler error", nil, func(ctx context.Context, tx pgx.Tx, ev webhooks.Event) error {
			_ = writeNote(ctx, tx, ev)
			return cause
		}, "handler_error", "the handler failed"},
		{"a resolver error", func(context.Context, pgx.Tx, webhooks.Event) (int64, error) { return 0, cause }, nil,
			"resolver_error", "the resolver failed"},
		{"a Fail error", nil, func(ctx context.Context, tx pgx.Tx, ev webhooks.Event) error {
			_ = writeNote(ctx, tx, ev)
			return webhooks.Fail("row_upsert", "the upsert of the row failed", cause)
		}, "row_upsert", "the upsert of the row failed"},
		{"a Fail code outside the pattern", nil, func(context.Context, pgx.Tx, webhooks.Event) error {
			return webhooks.Fail("Bad Code", "some text", cause)
		}, "handler_error", "the handler failed"},
		{"a Fail code of the resolver outside the pattern", func(context.Context, pgx.Tx, webhooks.Event) (int64, error) {
			return 0, webhooks.Fail("", "some text", cause)
		}, nil, "resolver_error", "the resolver failed"},
		{"a handler panic", nil, func(ctx context.Context, tx pgx.Tx, ev webhooks.Event) error {
			_ = writeNote(ctx, tx, ev)
			panic("panic with secret-marker")
		}, "panic", "the resolver or the handler panicked"},
		{"a resolver panic", func(context.Context, pgx.Tx, webhooks.Event) (int64, error) {
			panic(errors.New("panic with secret-marker"))
		}, nil, "panic", "the resolver or the handler panicked"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			pool := hooksDB(t)
			exec(t, pool, notesTable)
			handler := c.handler
			if handler == nil {
				handler = writeNote
			}
			f := newFixture(t, pool, webhooks.Binding{Resolver: c.resolver, Default: handler}, webhooks.WithMaxAttempts(2))
			f.postOK(body("item_created", "evt_1"))
			id := onlyEvent(t, pool).ID
			err := f.m.Process(t.Context(), id, 1)
			want := "webhooks: event " + itoa(id) + ": " + c.code
			if err == nil || err.Error() != want {
				t.Fatalf("job error = %v, want %q", err, want)
			}
			if errors.Is(err, cause) {
				t.Error("the job error wraps the cause")
			}
			e := onlyEvent(t, pool)
			if e.Status != "pending" || e.Attempts != 1 || e.Code != c.code || e.Text != c.text || e.ProcessedAt != nil || e.TenantID != nil {
				t.Fatalf("event after the first try = %+v", e)
			}
			if n := count(t, pool, `SELECT count(*) FROM notes`); n != 0 {
				t.Errorf("the write of the handler is visible: %d notes", n)
			}
			if strings.Contains(f.logs.String(), "secret-marker") {
				t.Errorf("the log holds the text of the cause: %s", f.logs)
			}
			if !strings.Contains(f.logs.String(), c.code) {
				t.Errorf("the log has no code %s: %s", c.code, f.logs)
			}
			if err := f.m.Process(t.Context(), id, 2); err == nil {
				t.Fatal("the last try returned no error")
			}
			if e := onlyEvent(t, pool); e.Status != "failed" || e.Attempts != 2 || e.Code != c.code {
				t.Fatalf("event after the last try = %+v", e)
			}
		})
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

func TestFail(t *testing.T) {
	t.Parallel()
	cause := errors.New("the cause")
	err := webhooks.Fail("row_upsert", "the upsert of the row failed", cause)
	if !errors.Is(err, cause) {
		t.Error("errors.Is does not reach the cause")
	}
	if strings.Contains(err.Error(), "the cause") {
		t.Errorf("the text %q holds the cause", err)
	}
	var te *testError
	if !errors.As(webhooks.Fail("x", "y", &testError{}), &te) {
		t.Error("errors.As does not reach the cause")
	}
}

type testError struct{}

func (*testError) Error() string { return "test error" }

func TestSuccessClearsTheError(t *testing.T) {
	t.Parallel()
	pool := hooksDB(t)
	fail := true
	f := newFixture(t, pool, webhooks.Binding{Default: func(context.Context, pgx.Tx, webhooks.Event) error {
		if fail {
			return webhooks.Fail("not_yet", "the row is not there yet", nil)
		}
		return nil
	}})
	f.postOK(body("item_created", "evt_1"))
	f.run()
	if e := onlyEvent(t, pool); e.Code != "not_yet" || e.Status != "pending" {
		t.Fatalf("event = %+v", e)
	}
	fail = false
	f.run()
	if e := onlyEvent(t, pool); e.Status != "done" || e.Code != "" || e.Text != "" || e.Attempts != 2 {
		t.Fatalf("event = %+v, want done with no error", e)
	}
}

func TestFailTextIsCut(t *testing.T) {
	t.Parallel()
	pool := hooksDB(t)
	f := newFixture(t, pool, webhooks.Binding{Default: func(context.Context, pgx.Tx, webhooks.Event) error {
		return webhooks.Fail("long_text", strings.Repeat("é", 150), nil)
	}})
	f.postOK(body("item_created", "evt_1"))
	f.run()
	if e := onlyEvent(t, pool); e.Code != "long_text" || len(e.Text) > 200 || len(e.Text) < 198 || !strings.HasPrefix(e.Text, "é") || strings.ContainsRune(e.Text, '�') {
		t.Fatalf("event = %+v, want a text of at most 200 bytes", e)
	}
}

func TestUnresolved(t *testing.T) {
	t.Parallel()
	pool := hooksDB(t)
	var c calls
	f := newFixture(t, pool, webhooks.Binding{
		Resolver: func(context.Context, pgx.Tx, webhooks.Event) (int64, error) { return 0, webhooks.ErrUnresolved },
		Default:  handled(&c),
	})
	f.postOK(body("item_created", "evt_1"))
	id := onlyEvent(t, pool).ID
	err := f.m.Process(t.Context(), id, 1)
	if err == nil {
		t.Fatal("the job returned no error")
	}
	var cancelled *rivertype.JobCancelError
	if !errors.As(err, &cancelled) {
		t.Errorf("the job error %v is not a cancel", err)
	}
	if want := "webhooks: event " + itoa(id) + ": unresolved"; !strings.Contains(err.Error(), want) {
		t.Errorf("the job error %q does not hold %q", err, want)
	}
	if c.count() != 0 {
		t.Error("the handler ran")
	}
	if e := onlyEvent(t, pool); e.Status != "unresolved" || e.Code != "unresolved" || e.Text != "the tenant of the event is not known" || e.Attempts != 1 {
		t.Fatalf("event = %+v", e)
	}
}

func TestResolverZeroKeepsNoTenant(t *testing.T) {
	t.Parallel()
	pool := hooksDB(t)
	var c calls
	f := newFixture(t, pool, webhooks.Binding{Default: handled(&c)})
	f.postOK(body("item_created", "evt_1"))
	f.run()
	if c.count() != 1 || c.event().TenantID != 0 {
		t.Fatalf("handler calls %d, event %+v", c.count(), c.event())
	}
	if e := onlyEvent(t, pool); e.Status != "done" || e.TenantID != nil {
		t.Fatalf("event = %+v, want done with no tenant", e)
	}
}

func TestHandlerUnresolvedCancelsJob(t *testing.T) {
	t.Parallel()
	pool := hooksDB(t)
	exec(t, pool, notesTable)
	f := newFixture(t, pool, webhooks.Binding{Default: func(ctx context.Context, tx pgx.Tx, ev webhooks.Event) error {
		if err := writeNote(ctx, tx, ev); err != nil {
			return err
		}
		return webhooks.Fail("inbound_refused", "the vendor refused confirmation", webhooks.ErrUnresolved)
	}})
	f.postOK(body("item_created", "evt_refused"))
	id := onlyEvent(t, pool).ID
	err := f.m.Process(t.Context(), id, 1)
	var cancelled *rivertype.JobCancelError
	if !errors.As(err, &cancelled) {
		t.Fatalf("the handler refusal returned %v, want a job cancel", err)
	}
	if e := onlyEvent(t, pool); e.Status != "unresolved" || e.Attempts != 1 {
		t.Fatalf("event = %+v, want a permanent refusal", e)
	}
	if count(t, pool, `SELECT count(*) FROM notes`) != 0 || f.run() != 0 {
		t.Fatal("the refusal committed a write or retried the job")
	}
}

func TestJobOfFinishedEventDoesNothing(t *testing.T) {
	t.Parallel()
	pool := hooksDB(t)
	var c calls
	f := newFixture(t, pool, webhooks.Binding{Default: handled(&c)})
	for i, status := range []string{"done", "failed", "unresolved", "ignored"} {
		f.postOK(body("item_created", "evt_"+status))
		id := rows(t, pool)[i].ID
		exec(t, pool, `UPDATE webhook_events SET status = $2 WHERE id = $1`, id, status)
		if err := f.m.Process(t.Context(), id, 1); err != nil {
			t.Errorf("%s: job error %v", status, err)
		}
		if e := event(t, pool, id); e.Status != status || e.Attempts != 0 {
			t.Errorf("%s: event changed: %+v", status, e)
		}
	}
	if err := f.m.Process(t.Context(), 999999, 1); err != nil {
		t.Errorf("an unknown event: job error %v", err)
	}
	if c.count() != 0 {
		t.Errorf("the handler ran %d times", c.count())
	}
}

func TestTwoJobsRunTheHandlerOneTime(t *testing.T) {
	t.Parallel()
	pool := hooksDB(t)
	exec(t, pool, notesTable)
	var c calls
	f := newFixture(t, pool, webhooks.Binding{Default: func(ctx context.Context, tx pgx.Tx, ev webhooks.Event) error {
		c.add(ev)
		time.Sleep(50 * time.Millisecond)
		return writeNote(ctx, tx, ev)
	}})
	f.postOK(body("item_created", "evt_1"))
	id := onlyEvent(t, pool).ID
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			if err := f.m.Process(t.Context(), id, 1); err != nil {
				t.Errorf("job error %v", err)
			}
		})
	}
	wg.Wait()
	if c.count() != 1 || count(t, pool, `SELECT count(*) FROM notes`) != 1 {
		t.Fatalf("handler calls = %d, want 1", c.count())
	}
	if e := onlyEvent(t, pool); e.Status != "done" || e.Attempts != 1 {
		t.Fatalf("event = %+v", e)
	}
}

func TestHandlerHasTheAuditActor(t *testing.T) {
	t.Parallel()
	pool := hooksDB(t)
	var setting string
	f := newFixture(t, pool, webhooks.Binding{Default: func(ctx context.Context, tx pgx.Tx, _ webhooks.Event) error {
		return tx.QueryRow(ctx, `SELECT coalesce(current_setting('spinup.audit', true), '')`).Scan(&setting)
	}})
	f.postOK(body("item_created", "evt_1"))
	f.run()
	if !strings.Contains(setting, `"kind":"system"`) || !strings.Contains(setting, `"source":"job"`) || !strings.Contains(setting, webhooks.KindProcess) {
		t.Fatalf("spinup.audit = %q, want the system actor of the job", setting)
	}
}

// TestTenantIsolation follows ADR 0044 section 14.3.
func TestTenantIsolation(t *testing.T) {
	t.Parallel()
	pool := hooksDB(t)
	exec(t, pool, notesTable)
	exec(t, pool, `CREATE TABLE vendor_accounts (vendor_id text PRIMARY KEY, tenant_id bigint NOT NULL REFERENCES tenants(id))`)
	roles := auth.Roles{Names: []string{"owner", "viewer"}, Admin: "owner", Default: "viewer"}
	fx := authtest.TwoTenants(t, pool, roles)
	exec(t, pool, `INSERT INTO vendor_accounts VALUES ('acct_a', $1), ('acct_b', $2)`, fx.TenantA, fx.TenantB)
	f := newFixture(t, pool, webhooks.Binding{
		Resolver: func(ctx context.Context, tx pgx.Tx, ev webhooks.Event) (int64, error) {
			var in struct {
				Account string `json:"account"`
			}
			if err := webhooks.DecodeJSON(ev.Payload, &in); err != nil {
				return 0, err
			}
			var tenant int64
			err := tx.QueryRow(ctx, `SELECT tenant_id FROM vendor_accounts WHERE vendor_id = $1`, in.Account).Scan(&tenant)
			if errors.Is(err, pgx.ErrNoRows) {
				return 0, webhooks.ErrUnresolved
			}
			return tenant, err
		},
		Default: writeNote,
	})
	b := body("item_created", "evt_1", "account", "acct_a")
	f.postOK(b)
	f.run()
	f.postOK(b)
	if f.run() != 0 {
		t.Error("a second copy ran again")
	}
	list := func(tenant int64) int {
		return count(t, pool, `SELECT count(*) FROM notes WHERE tenant_id = $1`, tenant)
	}
	if list(fx.TenantA) != 1 || list(fx.TenantB) != 0 {
		t.Fatalf("notes of A = %d, of B = %d, want 1 and 0", list(fx.TenantA), list(fx.TenantB))
	}
	if e := onlyEvent(t, pool); e.TenantID == nil || *e.TenantID != fx.TenantA {
		t.Fatalf("event = %+v, want tenant A", e)
	}
}

func TestWorkRegistersTheJobs(t *testing.T) {
	t.Parallel()
	pool := lazyPool(t)
	for _, retention := range []time.Duration{0, 30 * 24 * time.Hour} {
		m, err := webhooks.New(pool, []webhooks.Binding{binding("one")}, webhooks.WithRetention(retention))
		if err != nil {
			t.Fatal(err)
		}
		w, err := jobs.NewWorker(pool, jobs.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))))
		if err != nil {
			t.Fatal(err)
		}
		var every []time.Duration
		var kinds []string
		m.WorkWith(w, func(d time.Duration, args jobs.Args) { every = append(every, d); kinds = append(kinds, args.Kind()) })
		if got := strings.Join(w.Kinds(), ","); got != webhooks.KindProcess+","+webhooks.KindPrune {
			t.Errorf("kinds = %s", got)
		}
		if len(every) != 1 || every[0] != time.Hour || kinds[0] != webhooks.KindPrune {
			t.Errorf("retention %s: periodic = %v %v, want one hour of %s", retention, every, kinds, webhooks.KindPrune)
		}
	}
	// Work itself uses PeriodicOnStart, so it needs a worker that has not started.
	m, _ := webhooks.New(pool, nil)
	w, _ := jobs.NewWorker(pool)
	m.Work(w)
	if len(w.Kinds()) != 2 {
		t.Errorf("Work registered %v", w.Kinds())
	}
}

func TestUpkeep(t *testing.T) {
	t.Parallel()
	for _, retention := range []time.Duration{0, 30 * 24 * time.Hour} {
		t.Run(retention.String(), func(t *testing.T) {
			t.Parallel()
			pool := hooksDB(t)
			f := newFixture(t, pool, webhooks.Binding{Default: handled(&calls{})}, webhooks.WithRetention(retention))
			f.postOK(body("item_created", "evt_done"))
			f.run()
			f.postOK(body("item_created", "evt_lost"))
			f.clock.Add(31 * 24 * time.Hour)
			if err := f.m.Upkeep(t.Context()); err != nil {
				t.Fatal(err)
			}
			list := rows(t, pool)
			if list[1].Status != "failed" || list[1].Code != "job_lost" {
				t.Errorf("lost event = %+v, want job_lost", list[1])
			}
			pruned := list[0].Payload == nil
			if pruned != (retention != 0) {
				t.Errorf("retention %s: payload removed = %t", retention, pruned)
			}
			// The lost event is failed now, and it is older than the retention.
			if (list[1].Payload == nil) != (retention != 0) {
				t.Errorf("retention %s: payload of the lost event removed = %t", retention, list[1].Payload == nil)
			}
		})
	}
}
