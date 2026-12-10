package webhooks

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/stopyellingatme/spinup/kit/jobs"
)

// replayError is a refused replay. status is the HTTP status of the admin route.
type replayError struct {
	status int
	msg    string
}

func (e *replayError) Error() string { return e.msg }

// Replay queues one stored event again, by the rules of 9.4.
// It sets the status pending and queued_at, and it queues a job, in one transaction.
// It refuses an event with no payload. With no force it refuses a pending event
// and a done event. With force it queues a second job for a pending event, which
// does no harm, and it runs a done event again. It does not check the signature again.
func (m *Module) Replay(ctx context.Context, id int64, force bool) error {
	if m.jobs == nil {
		return errNoJobs
	}
	return pgx.BeginFunc(ctx, m.pool, func(tx pgx.Tx) error {
		var status, source, typ string
		var hasPayload bool
		err := tx.QueryRow(ctx, `SELECT status, source, event_type, payload IS NOT NULL FROM webhook_events WHERE id = $1 FOR UPDATE`, id).
			Scan(&status, &source, &typ, &hasPayload)
		if errors.Is(err, pgx.ErrNoRows) {
			return &replayError{http.StatusNotFound, fmt.Sprintf("webhooks: no event has the ID %d.\nTry: list the events with the command webhooks list", id)}
		}
		if err != nil {
			return fmt.Errorf("webhooks: cannot read the event %d: %w\nTry: check the database connection", id, err)
		}
		b := m.bindings[source]
		switch {
		case !hasPayload:
			return &replayError{http.StatusConflict, fmt.Sprintf("webhooks: the event %d has no payload, because the prune removed it after the retention, so it cannot run again.\nTry: ask the vendor to send the event again, or raise WEBHOOKS_RETENTION_DAYS for later events", id)}
		case !force && (status == statusPending || status == statusDone):
			return &replayError{http.StatusConflict, fmt.Sprintf("webhooks: the event %d is %s, so a replay needs force.\nTry: replay it with --force (or the body {\"force\": true}) to run it again", id, status)}
		case b == nil:
			return &replayError{http.StatusConflict, fmt.Sprintf("webhooks: the source %q of the event %d has no binding in this app.\nTry: add the binding of the source to Bindings, then replay the event", source, id)}
		case status == statusIgnored && b.handler(typ) == nil:
			return &replayError{http.StatusConflict, fmt.Sprintf("webhooks: the type %q of the event %d has no handler.\nTry: add a handler for the type to the binding of %q, then replay the event", typ, id, source)}
		}
		if _, err := tx.Exec(ctx, `UPDATE webhook_events SET status = 'pending', queued_at = $2, processed_at = NULL WHERE id = $1`, id, m.now()); err != nil {
			return fmt.Errorf("webhooks: cannot replay the event %d: %w\nTry: check the database connection", id, err)
		}
		if _, err := m.jobs.InsertTx(ctx, tx, processArgs{EventID: id}, jobs.MaxAttempts(m.maxAttempts)); err != nil {
			return fmt.Errorf("webhooks: cannot queue the job of the event %d: %w", id, err)
		}
		return nil
	})
}
