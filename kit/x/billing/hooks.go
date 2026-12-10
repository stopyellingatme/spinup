package billing

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"github.com/riverqueue/river/rivertype"

	"github.com/stopyellingatme/spinup/kit/jobs"
	"github.com/stopyellingatme/spinup/kit/x/billing/stripe"
)

// Event is one event of the vendor that the kit delivers to the app (ADR 0052 section 12).
type Event struct {
	// ID is the event ID of the vendor. It is the key for a handler that must run one time.
	ID   string
	Type string
	// TenantID is the tenant of the customer of the event.
	TenantID int64
	// CreatedAt is the time that the vendor gave the event.
	CreatedAt time.Time
	// APIVersion is the API version of the vendor in which the object is written.
	APIVersion string
	// Object is the object of the event, as the vendor sent it.
	Object json.RawMessage
}

// EventHandler handles one event in a job. An error makes the job try again.
//
// The kit calls a handler at least one time for each event with a tenant,
// while the worker runs inside 9 days. It does not promise exactly one call: a
// stop of the worker after the handler and before the commit of the delivery
// calls the handler again with the same event. Use Event.ID to do the work one
// time, for example with a unique column. The kit promises no order between two
// events. The context holds no tenant: read Event.TenantID. Return
// jobs.Cancel(err) to end the delivery with no more tries. Put no text of the
// object into an error, because the job table stores the error text.
type EventHandler func(ctx context.Context, e Event) error

// InvoiceEvent is an invoice event with the parsed invoice.
type InvoiceEvent struct {
	Event
	// Invoice is the invoice of the event object.
	Invoice stripe.Invoice
}

const (
	// deliverKind is the job kind of a delivery (ADR 0052 section 13.1).
	deliverKind = "billing.deliver_event"
	// deliverAttempts is the number of tries of a delivery job.
	deliverAttempts = 20
	// setupPaidTwiceType is the kit event of a second payment of the one-time item (section 8.10).
	setupPaidTwiceType = "billing.setup_paid_twice"
	// kitTypePrefix starts each event type of the kit. The vendor has no type with it.
	kitTypePrefix = "billing."
	// hookRequeueAfter is the age of queued_at after which the sweep queues a new job.
	hookRequeueAfter = 24 * time.Hour
	// hookFailAfter is the age of received_at after which the sweep ends a delivery.
	hookFailAfter = 9 * 24 * time.Hour
	// hookDeleteAfter is the age of received_at after which the sweep deletes a row.
	hookDeleteAfter = 30 * 24 * time.Hour
	// hookRequeueLimit is the largest number of rows that one sweep queues again.
	hookRequeueLimit = 1000
)

// deliverArgs are the arguments of a delivery job. The object stays in the row (section 13.7).
type deliverArgs struct {
	EventID string `json:"event_id"`
}

func (deliverArgs) Kind() string { return deliverKind }

// hookSet holds the handlers of the app and the seams of the tests.
type hookSet struct {
	mu       sync.Mutex
	handlers map[string]EventHandler
	// sealedBy names the first call of Register or Routes. After it, a handler cannot be added.
	sealedBy string
	// stop stops the webhook or the delivery at a stage in a test. It is nil otherwise.
	stop func(stage string) error
	// complete marks the job as completed in tx. Nil uses river.JobCompleteTx.
	complete func(ctx context.Context, tx pgx.Tx, jobID int64) error
}

// OnEvent registers h for one event type of the vendor. The webhook then
// accepts the type, stores the event with its object, and a job calls h
// (ADR 0052 sections 12 and 13). OnEvent does no check of the API version: h
// reads Event.APIVersion when the form of the object matters to it.
//
// It panics on an empty type, on a type that starts with "billing.", on a nil
// h, on a second handler for the type, and after Register or Routes.
func (s *Service) OnEvent(eventType string, h EventHandler) {
	if eventType == "" {
		panic("billing: OnEvent needs an event type. Try: pass a type of the vendor, such as invoice.paid.")
	}
	if strings.HasPrefix(eventType, kitTypePrefix) {
		panic(fmt.Sprintf("billing: OnEvent(%q): a type that starts with %q is a type of the kit. Try: use OnSetupPaidTwice for billing.setup_paid_twice.", eventType, kitTypePrefix))
	}
	s.addHandler("OnEvent", eventType, h)
}

// OnInvoicePaid registers h for "invoice.paid". The job parses the object with
// stripe.Event.Invoice. An event of another API version ends the delivery
// with an error and does not call h.
func (s *Service) OnInvoicePaid(h func(ctx context.Context, e InvoiceEvent) error) {
	s.addHandler("OnInvoicePaid", "invoice.paid", invoiceHandler(h))
}

// OnPaymentFailed registers h for "invoice.payment_failed". Invoice.AttemptCount
// and Invoice.NextPaymentAttempt tell h where the vendor is in its tries. The
// kit removes no access at a failed payment (ADR 0052 section 14).
func (s *Service) OnPaymentFailed(h func(ctx context.Context, e InvoiceEvent) error) {
	s.addHandler("OnPaymentFailed", "invoice.payment_failed", invoiceHandler(h))
}

// OnSetupPaidTwice registers h for the kit event "billing.setup_paid_twice" (section 8.10).
// The object of the event is the Checkout session of the second payment.
func (s *Service) OnSetupPaidTwice(h EventHandler) {
	s.addHandler("OnSetupPaidTwice", setupPaidTwiceType, h)
}

func (s *Service) addHandler(caller, eventType string, h EventHandler) {
	if h == nil {
		panic(fmt.Sprintf("billing: %s(%q) got a nil handler. Try: pass a function.", caller, eventType))
	}
	s.hooks.mu.Lock()
	defer s.hooks.mu.Unlock()
	if s.hooks.sealedBy != "" {
		panic(fmt.Sprintf("billing: %s(%q) after %s. Try: register each handler before Register and Routes, in appbilling.Hooks.", caller, eventType, s.hooks.sealedBy))
	}
	if _, ok := s.hooks.handlers[eventType]; ok {
		panic(fmt.Sprintf("billing: %s(%q): the type has a handler. Try: register one handler for each type.", caller, eventType))
	}
	if s.hooks.handlers == nil {
		s.hooks.handlers = map[string]EventHandler{}
	}
	s.hooks.handlers[eventType] = h
}

// seal ends the registration of handlers. The first caller is named in the panic of a late handler.
func (s *Service) seal(by string) {
	s.hooks.mu.Lock()
	defer s.hooks.mu.Unlock()
	if s.hooks.sealedBy == "" {
		s.hooks.sealedBy = by
	}
}

// handler returns the handler of the type.
func (s *Service) handler(eventType string) (EventHandler, bool) {
	s.hooks.mu.Lock()
	defer s.hooks.mu.Unlock()
	h, ok := s.hooks.handlers[eventType]
	return h, ok
}

// hooked reports whether the webhook delivers an event of the type: a handler
// exists, and the type is not a type of the kit.
func (s *Service) hooked(eventType string) bool {
	if strings.HasPrefix(eventType, kitTypePrefix) {
		return false
	}
	_, ok := s.handler(eventType)
	return ok
}

// hasHooks reports whether a handler is registered.
func (s *Service) hasHooks() bool {
	s.hooks.mu.Lock()
	defer s.hooks.mu.Unlock()
	return len(s.hooks.handlers) > 0
}

func (s *Service) stopAt(stage string) error {
	if s.hooks.stop == nil {
		return nil
	}
	return s.hooks.stop(stage)
}

// invoiceHandler parses the invoice of the event and calls h (section 12.6).
// An event of another API version ends the delivery. A parse error fails the try.
func invoiceHandler(h func(ctx context.Context, e InvoiceEvent) error) EventHandler {
	if h == nil {
		return nil
	}
	return func(ctx context.Context, e Event) error {
		inv, err := e.stripeEvent().Invoice()
		if err != nil {
			err = fmt.Errorf("billing: event %s: %w", e.ID, err)
			if e.APIVersion != stripe.APIVersion {
				return jobs.Cancel(err)
			}
			return err
		}
		return h(ctx, InvoiceEvent{Event: e, Invoice: inv})
	}
}

// stripeEvent is the client event of the row: the ID, the type, the version, and the object.
func (e Event) stripeEvent() stripe.Event {
	out := stripe.Event{ID: e.ID, Type: e.Type, APIVersion: e.APIVersion, Created: e.CreatedAt.Unix()}
	out.Data.Object = e.Object
	return out
}

// hookRow is one row of billing_hook_events.
type hookRow struct {
	id, eventType, version string
	tenantID               int64
	createdAt              time.Time
	object                 json.RawMessage
}

// insertHook stores the hook event and queues its delivery job in tx (section 13.1).
// A known event ID adds nothing.
func (s *Service) insertHook(ctx context.Context, tx pgx.Tx, row hookRow) error {
	var object any
	if len(row.object) > 0 {
		object = []byte(row.object)
	}
	now := s.now()
	tag, err := tx.Exec(ctx, `INSERT INTO billing_hook_events(event_id,type,tenant_id,created_at,received_at,queued_at,api_version,object)
VALUES($1,$2,$3,$4,$5,$5,$6,$7) ON CONFLICT (event_id) DO NOTHING`, row.id, row.eventType, row.tenantID, row.createdAt, now, row.version, object)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return nil
	}
	if err := s.stopAt("webhook:job"); err != nil {
		return err
	}
	_, err = s.jobs.InsertTx(ctx, tx, deliverArgs{EventID: row.id}, jobs.Queue(jobs.DefaultQueue), jobs.MaxAttempts(deliverAttempts))
	return err
}

// setupPaid is the step of ADR 0052 section 8.10. It runs in the transaction
// of the webhook for a completed Checkout session that holds the metadata key
// setup_price. The first payment marks the tenant. A payment through another
// session is a second payment: it writes one error and, with a handler,
// stores the kit event billing.setup_paid_twice. The kit makes no refund.
func (s *Service) setupPaid(ctx context.Context, tx pgx.Tx, event stripe.Event, tenantID int64, sessionID string) error {
	now := s.now()
	var paid string
	err := tx.QueryRow(ctx, `INSERT INTO billing_checkout_sessions(tenant_id,setup_paid_at,setup_paid_session,updated_at) VALUES($1,$2,$3,$2)
ON CONFLICT (tenant_id) DO UPDATE SET setup_paid_at=excluded.setup_paid_at,setup_paid_session=excluded.setup_paid_session,updated_at=excluded.updated_at
WHERE billing_checkout_sessions.setup_paid_at IS NULL
RETURNING setup_paid_session`, tenantID, now, sessionID).Scan(&paid)
	if err == nil {
		return nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if err := tx.QueryRow(ctx, `SELECT COALESCE(setup_paid_session,'') FROM billing_checkout_sessions WHERE tenant_id=$1`, tenantID).Scan(&paid); err != nil {
		return err
	}
	if paid == sessionID {
		return nil
	}
	s.logger.ErrorContext(ctx, "billing: the tenant paid the one-time item two times, and the kit makes no refund. Try: refund the second payment in the Stripe Dashboard, or handle the event with OnSetupPaidTwice.",
		"tenant_id", tenantID, "first_session", paid, "second_session", sessionID, "event_id", event.ID)
	if _, ok := s.handler(setupPaidTwiceType); !ok {
		return nil
	}
	return s.insertHook(ctx, tx, hookRow{id: event.ID + ":setup_paid_twice", eventType: setupPaidTwiceType, version: event.APIVersion,
		tenantID: tenantID, createdAt: time.Unix(event.Created, 0).UTC(), object: event.Data.Object})
}

// setupSession returns the session ID of a completed Checkout session whose
// metadata holds the key setup_price, or "".
func setupSession(event stripe.Event) string {
	if event.Type != "checkout.session.completed" {
		return ""
	}
	var session struct {
		ID       string            `json:"id"`
		Metadata map[string]string `json:"metadata"`
	}
	if json.Unmarshal(event.Data.Object, &session) != nil || session.ID == "" {
		return ""
	}
	if _, ok := session.Metadata["setup_price"]; !ok {
		return ""
	}
	return session.ID
}

// deliverJob is the job function of the kind billing.deliver_event.
func (s *Service) deliverJob(ctx context.Context, job jobs.Job[deliverArgs]) error {
	return s.deliver(ctx, job.ID, job.Args.EventID)
}

// deliver does the steps of ADR 0052 section 13.2 for one hook event.
func (s *Service) deliver(ctx context.Context, jobID int64, eventID string) error {
	var e Event
	var object []byte
	var done bool
	err := s.pool.QueryRow(ctx, `SELECT type,tenant_id,created_at,api_version,object,(delivered_at IS NOT NULL OR failed_at IS NOT NULL)
FROM billing_hook_events WHERE event_id=$1`, eventID).Scan(&e.Type, &e.TenantID, &e.CreatedAt, &e.APIVersion, &object, &done)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return deliverError(eventID, err)
	}
	if done {
		return nil
	}
	e.ID, e.Object = eventID, object
	e.CreatedAt = e.CreatedAt.UTC()
	var herr error
	if h, ok := s.handler(e.Type); ok {
		herr = callHandler(ctx, h, e)
	} else {
		herr = jobs.Cancel(fmt.Errorf("billing: event %s: no handler is registered for the type %q\nTry: register the handler in appbilling.Hooks, or turn off the type at the webhook endpoint of the vendor", e.ID, e.Type))
	}
	var cancel *rivertype.JobCancelError
	switch {
	case herr == nil:
		return s.finishDelivery(ctx, jobID, e, "delivered_at")
	case errors.As(herr, &cancel):
		if err := s.finishDelivery(ctx, jobID, e, "failed_at"); err != nil {
			return err
		}
		reason := herr
		if inner := errors.Unwrap(cancel); inner != nil {
			reason = inner
		}
		s.logger.ErrorContext(ctx, "billing: the delivery of a hook event ended with no more tries. Try: read the error, and fix the handler or the webhook endpoint.",
			"event_id", e.ID, "type", e.Type, "tenant_id", e.TenantID, "error", reason)
		return nil
	default:
		return tryLine(fmt.Errorf("billing: the handler of the event %s (%s) failed: %w", e.ID, e.Type, herr), "fix the handler. The job tries the event again")
	}
}

// callHandler calls h and turns a panic into an error. The error names only
// the type of the panic value, because the value can hold text of the object.
func callHandler(ctx context.Context, h EventHandler, e Event) (err error) {
	defer func() {
		if v := recover(); v != nil {
			err = fmt.Errorf("billing: event %s: the handler panicked with a value of the type %T", e.ID, v)
		}
	}()
	return h(ctx, e)
}

// finishDelivery sets the column (delivered_at or failed_at), clears the
// object, and completes the job in one transaction.
func (s *Service) finishDelivery(ctx context.Context, jobID int64, e Event, column string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return deliverError(e.ID, err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	query := `UPDATE billing_hook_events SET delivered_at=$2, object=NULL WHERE event_id=$1 AND delivered_at IS NULL AND failed_at IS NULL`
	if column == "failed_at" {
		query = `UPDATE billing_hook_events SET failed_at=$2, object=NULL WHERE event_id=$1 AND delivered_at IS NULL AND failed_at IS NULL`
	}
	if _, err := tx.Exec(ctx, query, e.ID, s.now()); err != nil {
		return deliverError(e.ID, err)
	}
	complete := s.hooks.complete
	if complete == nil {
		complete = riverComplete
	}
	if err := complete(ctx, tx, jobID); err != nil {
		return deliverError(e.ID, err)
	}
	if err := s.stopAt("deliver:commit"); err != nil {
		return deliverError(e.ID, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return deliverError(e.ID, err)
	}
	return nil
}

// riverComplete marks the running job as completed in tx (ADR 0052 section 13.2).
func riverComplete(ctx context.Context, tx pgx.Tx, jobID int64) error {
	job := &river.Job[deliverArgs]{JobRow: &rivertype.JobRow{ID: jobID, State: rivertype.JobStateRunning}}
	_, err := river.JobCompleteTx[*riverpgxv5.Driver](ctx, tx, job)
	return err
}

func deliverError(eventID string, err error) error {
	return tryLine(fmt.Errorf("billing: cannot deliver the hook event %s: %w", eventID, err), "check the database connection. The job tries the event again")
}

// sweepHooks does the three lines of ADR 0052 section 13.5. The usage pass
// calls it after the meters, outside the lock of a tenant.
func (s *Service) sweepHooks(ctx context.Context) error {
	now := s.now()
	var failures []error
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT event_id FROM billing_hook_events
WHERE delivered_at IS NULL AND failed_at IS NULL AND queued_at < $1 AND received_at >= $2
ORDER BY received_at LIMIT $3 FOR UPDATE SKIP LOCKED`, now.Add(-hookRequeueAfter), now.Add(-hookFailAfter), hookRequeueLimit)
		if err != nil {
			return err
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil || len(ids) == 0 {
			return err
		}
		if s.jobs == nil {
			return errors.New("the service has no jobs client\nTry: pass billing.WithJobs")
		}
		for _, id := range ids {
			if _, err := s.jobs.InsertTx(ctx, tx, deliverArgs{EventID: id}, jobs.Queue(jobs.DefaultQueue), jobs.MaxAttempts(deliverAttempts)); err != nil {
				return err
			}
		}
		_, err = tx.Exec(ctx, `UPDATE billing_hook_events SET queued_at=$2 WHERE event_id = ANY($1)`, ids, now)
		return err
	})
	if err != nil {
		failures = append(failures, sweepError("queue the open hook events again", err))
	}
	rows, err := s.pool.Query(ctx, `UPDATE billing_hook_events SET failed_at=$1, object=NULL
WHERE delivered_at IS NULL AND failed_at IS NULL AND received_at < $2 RETURNING event_id, type, tenant_id`, now, now.Add(-hookFailAfter))
	if err == nil {
		type ended struct {
			id, eventType string
			tenantID      int64
		}
		var list []ended
		list, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (ended, error) {
			var e ended
			err := row.Scan(&e.id, &e.eventType, &e.tenantID)
			return e, err
		})
		for _, e := range list {
			s.logger.ErrorContext(ctx, "billing: a hook event was not delivered within 9 days, so the kit ends it. Try: read the errors of its delivery jobs, and do the work of the event by hand.",
				"event_id", e.id, "type", e.eventType, "tenant_id", e.tenantID)
		}
	}
	if err != nil {
		failures = append(failures, sweepError("end the old hook events", err))
	}
	if _, err := s.pool.Exec(ctx, `DELETE FROM billing_hook_events WHERE received_at < $1`, now.Add(-hookDeleteAfter)); err != nil {
		failures = append(failures, sweepError("delete the hook events that are older than 30 days", err))
	}
	return errors.Join(failures...)
}

func sweepError(action string, err error) error {
	return tryLine(fmt.Errorf("billing: the sweep cannot %s: %w", action, err), "check the database connection and run spinup db migrate up, then retry")
}
