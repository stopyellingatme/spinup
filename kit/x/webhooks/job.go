package webhooks

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/stopyellingatme/spinup/kit/audit"
	"github.com/stopyellingatme/spinup/kit/jobs"
)

// The job kinds of the module (ADR 0044 section 7).
const (
	kindProcess = "webhooks_process"
	kindPrune   = "webhooks_prune"
)

// lostAfter is the age of queued_at after which Reconcile marks a pending event as lost (7.9).
const lostAfter = 24 * time.Hour

// upkeepEvery is the interval of the upkeep job (7.8).
const upkeepEvery = time.Hour

// secondStatement limits the statement that records a failed try.
const secondStatement = 10 * time.Second

// processArgs are the arguments of the job webhooks_process. It is not a tenant
// job, because the tenant is not known when the job is queued (7.1).
type processArgs struct {
	EventID int64 `json:"event_id"`
}

func (processArgs) Kind() string { return kindProcess }

// pruneArgs are the arguments of the upkeep job webhooks_prune.
type pruneArgs struct{}

func (pruneArgs) Kind() string { return kindPrune }

// Work registers the job kinds of the module on the worker.
// It adds the upkeep job with PeriodicOnStart and an interval of one hour.
func (m *Module) Work(w *jobs.Worker) { m.work(w, w.PeriodicOnStart) }

func (m *Module) work(w *jobs.Worker, periodic func(time.Duration, jobs.Args)) {
	jobs.Register(w, func(ctx context.Context, j jobs.Job[processArgs]) error {
		return m.process(ctx, j.Args.EventID, j.Attempt)
	})
	jobs.Register(w, func(ctx context.Context, _ jobs.Job[pruneArgs]) error { return m.upkeep(ctx) })
	periodic(upkeepEvery, pruneArgs{})
}

// tryError is the error of a failed try. Its text is "webhooks: event <id>: <code>".
// It does not wrap the cause, because River stores the text of a job error in
// the job row and in its log (7.3).
type tryError struct {
	id   int64
	code string
}

func (e *tryError) Error() string { return fmt.Sprintf("webhooks: event %d: %s", e.id, e.code) }

// panicError is a recovered panic of a resolver or a handler. It keeps only the
// Go type of the panic value.
type panicError struct{ valueType string }

func (e *panicError) Error() string { return "webhooks: " + fixedTexts[codePanic] }

func recovered(v any) error { return &panicError{valueType: fmt.Sprintf("%T", v)} }

func callResolver(ctx context.Context, r Resolver, tx pgx.Tx, ev Event) (tenant int64, err error) {
	defer func() {
		if v := recover(); v != nil {
			tenant, err = 0, recovered(v)
		}
	}()
	return r(ctx, tx, ev)
}

func callHandler(ctx context.Context, h Handler, tx pgx.Tx, ev Event) (err error) {
	defer func() {
		if v := recover(); v != nil {
			err = recovered(v)
		}
	}()
	return h(ctx, tx, ev)
}

// process runs one try of the job of the event (ADR 0044 section 7.2). The try
// is one transaction with a lock on the event row. An event that is not pending
// ends the job with no work.
func (m *Module) process(ctx context.Context, id int64, attempt int) error {
	ctx = audit.WithActor(ctx, audit.System(audit.SourceJob, kindProcess))
	tx, err := m.pool.Begin(ctx)
	if err != nil {
		return m.dbError(ctx, id, "begin the transaction", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	ev := Event{ID: id, Attempt: attempt}
	var tenant *int64
	var status string
	// queued is the queued_at of the read. A replay sets a new value, so each
	// update of the job requires this value. A stale failure then changes no row (7.3, 9.4).
	var queued time.Time
	err = tx.QueryRow(ctx, `SELECT source, event_type, event_key, tenant_id, payload, status, received_at, queued_at
FROM webhook_events WHERE id = $1 FOR UPDATE`, id).Scan(&ev.Source, &ev.Type, &ev.Key, &tenant, &ev.Payload, &status, &ev.ReceivedAt, &queued)
	if errors.Is(err, pgx.ErrNoRows) {
		// The delete of its tenant removed the event.
		return nil
	}
	if err != nil {
		return m.dbError(ctx, id, "lock the event", err)
	}
	if status != statusPending {
		return nil
	}
	b := m.bindings[ev.Source]
	var h Handler
	if b != nil {
		h = b.handler(ev.Type)
	}
	if h == nil {
		// The app has no binding or no handler for the event now (4.5).
		if _, err := tx.Exec(ctx, `UPDATE webhook_events SET status = 'ignored' WHERE id = $1`, id); err != nil {
			return m.dbError(ctx, id, "mark the event as ignored", err)
		}
		if err := tx.Commit(ctx); err != nil {
			return m.dbError(ctx, id, "commit", err)
		}
		m.logger.WarnContext(ctx, "webhooks: the event has no handler, so it is ignored", "event_id", id, "source", ev.Source, "type", ev.Type)
		return nil
	}
	if err := audit.Bind(ctx, tx); err != nil {
		return m.dbError(ctx, id, "bind the audit actor", err)
	}
	if tenant != nil {
		ev.TenantID = *tenant
	} else {
		resolved, err := callResolver(ctx, b.Resolver, tx, ev)
		var pe *panicError
		if errors.Is(err, ErrUnresolved) && !errors.As(err, &pe) {
			return m.unresolved(ctx, tx, ev, queued)
		}
		if err != nil {
			return m.failTry(ctx, tx, ev, queued, codeResolver, err)
		}
		if resolved != 0 {
			if _, err := tx.Exec(ctx, `UPDATE webhook_events SET tenant_id = $2 WHERE id = $1`, id, resolved); err != nil {
				return m.failTry(ctx, tx, ev, queued, codeResolver, err)
			}
		}
		ev.TenantID = resolved
	}
	if err := callHandler(ctx, h, tx, ev); err != nil {
		var pe *panicError
		if errors.Is(err, ErrUnresolved) && !errors.As(err, &pe) {
			return m.unresolved(ctx, tx, ev, queued)
		}
		return m.failTry(ctx, tx, ev, queued, codeHandler, err)
	}
	if _, err := tx.Exec(ctx, `UPDATE webhook_events SET status = 'done', processed_at = $2, attempts = attempts + 1,
    last_error_code = '', last_error = '' WHERE id = $1 AND queued_at = $3`, id, m.now(), queued); err != nil {
		return m.failTry(ctx, tx, ev, queued, codeHandler, err)
	}
	if err := tx.Commit(ctx); err != nil {
		// A deferred constraint of a handler write fails at the commit.
		return m.failTry(ctx, tx, ev, queued, codeHandler, err)
	}
	return nil
}

// dbError is a failure of a statement of the module. kit/jobs runs the job again.
func (m *Module) dbError(ctx context.Context, id int64, action string, err error) error {
	m.logger.ErrorContext(ctx, "webhooks: the job cannot "+action, "event_id", id, causeAttr(err))
	return fmt.Errorf("webhooks: event %d: cannot %s: %w", id, action, err)
}

// classify returns the code and the text that the store keeps for err (5.5).
func classify(err error, code string) (string, string) {
	var pe *panicError
	if errors.As(err, &pe) {
		return codePanic, fixedTexts[codePanic]
	}
	var fe *failError
	if errors.As(err, &fe) && codePattern.MatchString(fe.code) {
		return fe.code, fe.text
	}
	return code, fixedTexts[code]
}

// causeOf returns the log attribute of the cause: the Go type of a panic value,
// or the Go type of the error.
func causeOf(err error) slog.Attr {
	var pe *panicError
	if errors.As(err, &pe) {
		return slog.String("cause_type", pe.valueType)
	}
	var fe *failError
	if errors.As(err, &fe) {
		if fe.cause == nil {
			return slog.String("cause_type", "")
		}
		return causeAttr(fe.cause)
	}
	return causeAttr(err)
}

// afterRollbackKey is the context key of a test hook. A failed try calls the
// hook after its rollback and before the statement that records the failure.
type afterRollbackKey struct{}

func afterRollback(ctx context.Context) {
	if hook, ok := ctx.Value(afterRollbackKey{}).(func()); ok {
		hook()
	}
}

// failTry rolls the try back and records it in a second statement (7.3). With
// no try left the status is failed. The statement requires the queued_at of the
// read, so it does not change an event that a replay queued again in the gap.
func (m *Module) failTry(ctx context.Context, tx pgx.Tx, ev Event, queued time.Time, code string, err error) error {
	_ = tx.Rollback(context.WithoutCancel(ctx))
	afterRollback(ctx)
	code, text := classify(err, code)
	last := ev.Attempt >= m.maxAttempts
	m.logger.WarnContext(ctx, "webhooks: a try of an event failed", "event_id", ev.ID, "source", ev.Source, "type", ev.Type,
		"attempt", ev.Attempt, "last", last, "code", code, "text", text, causeOf(err))
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), secondStatement)
	defer cancel()
	if _, dbErr := m.pool.Exec(ctx, `UPDATE webhook_events SET attempts = attempts + 1, last_error_code = $2, last_error = $3,
    status = CASE WHEN $4 THEN 'failed' ELSE status END WHERE id = $1 AND status = 'pending' AND queued_at = $5`,
		ev.ID, code, text, last, queued); dbErr != nil {
		m.logger.ErrorContext(ctx, "webhooks: cannot record a failed try", "event_id", ev.ID, causeAttr(dbErr))
	}
	return &tryError{id: ev.ID, code: code}
}

// unresolved marks the event as unresolved and cancels the job (7.4). Like
// failTry, it requires the queued_at of the read.
func (m *Module) unresolved(ctx context.Context, tx pgx.Tx, ev Event, queued time.Time) error {
	_ = tx.Rollback(context.WithoutCancel(ctx))
	afterRollback(ctx)
	m.logger.WarnContext(ctx, "webhooks: "+fixedTexts[codeUnresolved], "event_id", ev.ID, "source", ev.Source, "type", ev.Type,
		"attempt", ev.Attempt, "code", codeUnresolved)
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), secondStatement)
	defer cancel()
	if _, err := m.pool.Exec(ctx, `UPDATE webhook_events SET status = 'unresolved', attempts = attempts + 1, last_error_code = $2,
    last_error = $3 WHERE id = $1 AND status = 'pending' AND queued_at = $4`, ev.ID, codeUnresolved, fixedTexts[codeUnresolved], queued); err != nil {
		return m.dbError(ctx, ev.ID, "mark the event as unresolved", err)
	}
	return jobs.Cancel(&tryError{id: ev.ID, code: codeUnresolved})
}

// Reconcile marks each pending event whose job is lost as failed (7.9). It returns the number of events.
// An event is lost when it is pending and its queued_at is more than 24 hours old.
func (m *Module) Reconcile(ctx context.Context) (int64, error) {
	tag, err := m.pool.Exec(ctx, `UPDATE webhook_events SET status = 'failed', last_error_code = $2, last_error = $3
WHERE status = 'pending' AND queued_at < $1`, m.now().Add(-lostAfter), codeJobLost, fixedTexts[codeJobLost])
	if err != nil {
		return 0, fmt.Errorf("webhooks: cannot mark the lost events: %w\nTry: check the database connection, and run the kit migrations (spinup db migrate)", err)
	}
	if n := tag.RowsAffected(); n > 0 {
		m.logger.WarnContext(ctx, "webhooks: marked the pending events with no job as failed", "events", n, "code", codeJobLost)
	}
	return tag.RowsAffected(), nil
}

// Prune removes the payload of each finished event that arrived before the cutoff (5.8). It keeps each row.
// It returns the number of payloads that it removed.
func (m *Module) Prune(ctx context.Context, before time.Time) (int64, error) {
	tag, err := m.pool.Exec(ctx, `UPDATE webhook_events SET payload = NULL
WHERE payload IS NOT NULL AND status <> 'pending' AND received_at < $1`, before)
	if err != nil {
		return 0, fmt.Errorf("webhooks: cannot remove the old payloads: %w\nTry: check the database connection, and run the kit migrations (spinup db migrate)", err)
	}
	return tag.RowsAffected(), nil
}

// upkeep is the job webhooks_prune (7.8).
func (m *Module) upkeep(ctx context.Context) error {
	if _, err := m.Reconcile(ctx); err != nil {
		return err
	}
	if m.retention == 0 {
		return nil
	}
	n, err := m.Prune(ctx, m.now().Add(-m.retention))
	if err != nil {
		return err
	}
	if n > 0 {
		m.logger.InfoContext(ctx, "webhooks: removed the payloads of old events", "payloads", n)
	}
	return nil
}

// runPending works each pending event one time, in the order of the IDs, and
// returns the number of events. A failed try counts as a worked event.
func (m *Module) runPending(ctx context.Context) (int, error) {
	rows, err := m.pool.Query(ctx, `SELECT id, attempts FROM webhook_events WHERE status = 'pending' ORDER BY id`)
	if err != nil {
		return 0, err
	}
	type pending struct {
		id       int64
		attempts int
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (pending, error) {
		var p pending
		err := r.Scan(&p.id, &p.attempts)
		return p, err
	})
	if err != nil {
		return 0, err
	}
	n := 0
	for _, p := range list {
		if err := m.process(ctx, p.id, p.attempts+1); err != nil {
			var te *tryError
			if !errors.As(err, &te) {
				return n, err
			}
		}
		n++
	}
	return n, nil
}

// runOne works the pending event id one time and leaves each other pending event
// as it is. It reports false when the event is not pending. A failed try counts as a worked event.
func (m *Module) runOne(ctx context.Context, id int64) (bool, error) {
	var attempts int
	err := m.pool.QueryRow(ctx, `SELECT attempts FROM webhook_events WHERE id = $1 AND status = 'pending'`, id).Scan(&attempts)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if err := m.process(ctx, id, attempts+1); err != nil {
		var te *tryError
		if !errors.As(err, &te) {
			return false, err
		}
	}
	return true, nil
}
