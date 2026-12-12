package billing

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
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
	"github.com/stopyellingatme/spinup/kit/x/billing/stripe"
)

// hookOutsideType is a type of the vendor outside the list of ADR 0032 section 8.3.
const hookOutsideType = "customer.updated"

// otherVersion is an API version of the vendor that is not stripe.APIVersion.
const otherVersion = "2025-03-31.basil"

// hookFixture is a fixture with the setup price, handlers of the app, and the
// tenants of authtest.TwoTenants.
type hookFixture struct {
	*fixture
	fx authtest.Fixture
}

func newHookFixture(t *testing.T, hooks func(*Service)) *hookFixture {
	t.Helper()
	f := newFixture(t, fixtureOptions{cfg: setupConfig(), prices: []stripe.Price{setupStripePrice(nil)}, hooks: hooks})
	return &hookFixture{fixture: f, fx: authtest.TwoTenants(t, f.pool, testRoles())}
}

// seen records the calls of a handler.
type seen struct {
	mu       sync.Mutex
	events   []Event
	invoices []stripe.Invoice
	// tenantInContext is true when a call found a tenant in its context.
	tenantInContext bool
}

func (s *seen) add(ctx context.Context, e Event) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, e)
	if _, ok := auth.TenantFrom(ctx); ok {
		s.tenantInContext = true
	}
}

func (s *seen) handler(err func(n int) error) EventHandler {
	return func(ctx context.Context, e Event) error {
		s.add(ctx, e)
		if err != nil {
			return err(s.count())
		}
		return nil
	}
}

func (s *seen) invoiceHandler() func(context.Context, InvoiceEvent) error {
	return func(ctx context.Context, e InvoiceEvent) error {
		s.add(ctx, e.Event)
		s.mu.Lock()
		defer s.mu.Unlock()
		s.invoices = append(s.invoices, e.Invoice)
		return nil
	}
}

func (s *seen) count() int { s.mu.Lock(); defer s.mu.Unlock(); return len(s.events) }

func (s *seen) list() []Event { s.mu.Lock(); defer s.mu.Unlock(); return slices.Clone(s.events) }

func (s *seen) ids() []string {
	var out []string
	for _, e := range s.list() {
		out = append(out, e.ID)
	}
	return out
}

// hookBody is a signed webhook body of the vendor.
func hookBody(t *testing.T, id, kind, version string, object map[string]any) []byte {
	t.Helper()
	data, err := json.Marshal(object)
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(map[string]any{"id": id, "type": kind, "api_version": version, "created": testStart.Unix(), "data": map[string]any{"object": json.RawMessage(data)}})
	if err != nil {
		t.Fatal(err)
	}
	return body
}

// send posts a body with a signature at the clock of the fixture.
func (f *fixture) send(body []byte) *httptest.ResponseRecorder {
	f.t.Helper()
	return f.post(body, stripe.SignatureHeader(body, testSecret, f.clock.Now()))
}

func customerObject(customer string) map[string]any {
	return map[string]any{"id": customer, "object": "customer"}
}

func invoiceObject(customer string) map[string]any {
	return map[string]any{"id": "in_test", "object": "invoice", "customer": customer, "status": "open", "currency": "usd", "attempt_count": 1,
		"lines": map[string]any{"object": "list", "data": []any{}}}
}

type hookState struct {
	eventType, version string
	tenantID           int64
	object             *string
	queuedAt           time.Time
	deliveredAt        *time.Time
	failedAt           *time.Time
}

// hookRow returns the row of billing_hook_events, and false when it does not exist.
func (f *fixture) hookRow(id string) (hookState, bool) {
	f.t.Helper()
	var h hookState
	err := f.pool.QueryRow(f.t.Context(), `SELECT type, api_version, tenant_id, object::text, queued_at, delivered_at, failed_at FROM billing_hook_events WHERE event_id=$1`, id).
		Scan(&h.eventType, &h.version, &h.tenantID, &h.object, &h.queuedAt, &h.deliveredAt, &h.failedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return h, false
	}
	if err != nil {
		f.t.Fatal(err)
	}
	return h, true
}

func (f *fixture) mustHookRow(id string) hookState {
	f.t.Helper()
	h, ok := f.hookRow(id)
	if !ok {
		f.t.Fatalf("no hook row %s", id)
	}
	return h
}

type hookJob struct {
	id               int64
	eventID, state   string
	attempt          int
	errors, argsText string
}

// hookJobs returns the delivery jobs in insert order.
func (f *fixture) hookJobs() []hookJob {
	f.t.Helper()
	rows, err := f.pool.Query(f.t.Context(), `SELECT id, args->>'event_id', state::text, attempt, COALESCE(array_to_string(errors, ' '), ''), args::text
FROM river_job WHERE kind=$1 ORDER BY id`, deliverKind)
	if err != nil {
		f.t.Fatal(err)
	}
	list, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (hookJob, error) {
		var j hookJob
		err := row.Scan(&j.id, &j.eventID, &j.state, &j.attempt, &j.errors, &j.argsText)
		return j, err
	})
	if err != nil {
		f.t.Fatal(err)
	}
	return list
}

func (f *fixture) jobsOf(eventID string) []hookJob {
	var out []hookJob
	for _, j := range f.hookJobs() {
		if j.eventID == eventID {
			out = append(out, j)
		}
	}
	return out
}

// sqlComplete completes a job in tx as river.JobCompleteTx does, for the tests
// that run the delivery jobs with no River client.
func sqlComplete(ctx context.Context, tx pgx.Tx, jobID int64) error {
	tag, err := tx.Exec(ctx, `UPDATE river_job SET state='completed', finalized_at=now() WHERE id=$1 AND state='running'`, jobID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("the job %d is not running", jobID)
	}
	return nil
}

func (f *fixture) exec(query string, args ...any) {
	f.t.Helper()
	if _, err := f.pool.Exec(f.t.Context(), query, args...); err != nil {
		f.t.Fatal(err)
	}
}

// runDeliveries runs each available or retryable delivery job one time, as the
// worker does. A job that returns an error gets the state retryable, and a
// cancelled job gets the state cancelled. It returns the errors of the jobs.
func (f *fixture) runDeliveries() []error {
	f.t.Helper()
	f.svc.hooks.complete = sqlComplete
	var errs []error
	for _, j := range f.hookJobs() {
		if j.state != "available" && j.state != "retryable" {
			continue
		}
		f.exec(`UPDATE river_job SET state='running', attempt=attempt+1, attempted_at=now() WHERE id=$1`, j.id)
		err := f.svc.deliver(f.t.Context(), j.id, j.eventID)
		var cancel *rivertype.JobCancelError
		switch {
		case err == nil:
			f.exec(`UPDATE river_job SET state='completed', finalized_at=now() WHERE id=$1 AND state='running'`, j.id)
		case errors.As(err, &cancel):
			f.exec(`UPDATE river_job SET state='cancelled', finalized_at=now(), errors=array_append(errors, jsonb_build_object('error', $2::text)) WHERE id=$1`, j.id, err.Error())
		default:
			f.exec(`UPDATE river_job SET state='retryable', errors=array_append(errors, jsonb_build_object('error', $2::text)) WHERE id=$1`, j.id, err.Error())
		}
		if err != nil {
			errs = append(errs, err)
		}
	}
	return errs
}

func (f *fixture) mustDeliver() {
	f.t.Helper()
	if errs := f.runDeliveries(); len(errs) > 0 {
		f.t.Fatalf("deliveries: %v", errors.Join(errs...))
	}
}

// logLines returns the log lines of the level that hold each text.
func (f *fixture) logLines(level string, texts ...string) []string {
	var out []string
	for _, line := range strings.Split(f.logs.String(), "\n") {
		if !strings.Contains(line, "level="+level) {
			continue
		}
		all := true
		for _, text := range texts {
			all = all && strings.Contains(line, text)
		}
		if all {
			out = append(out, line)
		}
	}
	return out
}

// eventOf returns the ID of the event of the fake with the type whose object has the ID.
func (f *fixture) eventOf(kind, objectID string) string {
	f.t.Helper()
	for _, e := range f.fake.Events() {
		var object struct {
			ID string `json:"id"`
		}
		if e.Type == kind && json.Unmarshal(e.Data.Object, &object) == nil && object.ID == objectID {
			return e.ID
		}
	}
	f.t.Fatalf("the fake sent no %s event for %s", kind, objectID)
	return ""
}

// TestHookTypes checks ADR 0052 sections 12.1 and 12.2.
func TestHookTypes(t *testing.T) {
	var outside, listed seen
	f := newHookFixture(t, func(s *Service) {
		s.OnEvent(hookOutsideType, outside.handler(nil))
		s.OnEvent("customer.subscription.updated", listed.handler(nil))
	})
	customer := f.customer(f.fx.TenantA)

	// A type with no handler and outside the list stores nothing.
	expect(t, f.send(hookBody(t, "evt_none", "charge.refunded", stripe.APIVersion, map[string]any{"id": "ch_1", "object": "charge", "customer": customer})), http.StatusOK)
	if n := f.count(`SELECT count(*) FROM billing_events WHERE event_id='evt_none'`); n != 0 {
		t.Fatalf("a type with no handler stored %d event rows", n)
	}
	if _, ok := f.hookRow("evt_none"); ok {
		t.Fatal("a type with no handler stored a hook row")
	}

	// A type outside the list with a handler is stored and delivered with no sync.
	expect(t, f.send(hookBody(t, "evt_out", hookOutsideType, stripe.APIVersion, customerObject(customer))), http.StatusOK)
	if n := f.count(`SELECT count(*) FROM billing_events WHERE event_id='evt_out'`); n != 1 {
		t.Fatalf("%d event rows, want 1", n)
	}
	if h := f.mustHookRow("evt_out"); h.tenantID != f.fx.TenantA || h.eventType != hookOutsideType || h.version != stripe.APIVersion || h.object == nil {
		t.Fatalf("hook row = %+v", h)
	}
	if n := f.count(`SELECT count(*) FROM river_job WHERE kind=$1 AND args->>'event_id'='evt_out'`, SyncArgs{}.Kind()); n != 0 {
		t.Fatalf("a type outside the list queued %d sync jobs", n)
	}

	// A type of the list with a handler gets the sync job and the delivery.
	expect(t, f.send(hookBody(t, "evt_listed", "customer.subscription.updated", stripe.APIVersion, map[string]any{"id": "sub_x", "object": "subscription", "customer": customer})), http.StatusOK)
	if n := f.count(`SELECT count(*) FROM river_job WHERE kind=$1 AND args->>'event_id'='evt_listed'`, SyncArgs{}.Kind()); n != 1 {
		t.Fatalf("%d sync jobs for a listed type, want 1", n)
	}
	f.mustDeliver()
	if got := outside.ids(); !slices.Equal(got, []string{"evt_out"}) {
		t.Fatalf("outside handler calls = %v", got)
	}
	if got := listed.ids(); !slices.Equal(got, []string{"evt_listed"}) {
		t.Fatalf("listed handler calls = %v", got)
	}
	e := outside.list()[0]
	if e.TenantID != f.fx.TenantA || e.Type != hookOutsideType || e.APIVersion != stripe.APIVersion || !e.CreatedAt.Equal(testStart) || !strings.Contains(string(e.Object), customer) {
		t.Fatalf("event = %+v", e)
	}
}

// TestHookOneTransaction checks ADR 0052 section 13.1: the event row, the hook
// row, and the job exist together or not at all.
func TestHookOneTransaction(t *testing.T) {
	var calls seen
	f := newHookFixture(t, func(s *Service) { s.OnEvent(hookOutsideType, calls.handler(nil)) })
	customer := f.customer(f.fx.TenantA)
	f.svc.hooks.stop = func(stage string) error {
		if stage == "webhook:job" {
			return errors.New("the test stops the insert of the job")
		}
		return nil
	}
	body := hookBody(t, "evt_tx", hookOutsideType, stripe.APIVersion, customerObject(customer))
	expect(t, f.send(body), http.StatusInternalServerError)
	if n := f.count(`SELECT count(*) FROM billing_events WHERE event_id='evt_tx'`); n != 0 {
		t.Fatalf("%d event rows after a failed job insert", n)
	}
	if _, ok := f.hookRow("evt_tx"); ok {
		t.Fatal("a hook row exists after a failed job insert")
	}
	f.svc.hooks.stop = nil

	// A failure after the job insert rolls back the event, the hook row, and the
	// job. A deferred trigger fails the commit of the transaction, so the job
	// must live in that transaction. A job that a second connection inserted
	// would stay.
	f.exec(`CREATE FUNCTION billing_test_fail_commit() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'the test fails the commit'; END $$`)
	f.exec(`CREATE CONSTRAINT TRIGGER billing_test_fail_commit AFTER INSERT ON billing_hook_events DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION billing_test_fail_commit()`)
	expect(t, f.send(body), http.StatusInternalServerError)
	f.exec(`DROP TRIGGER billing_test_fail_commit ON billing_hook_events`)
	f.exec(`DROP FUNCTION billing_test_fail_commit()`)
	if n := f.count(`SELECT count(*) FROM billing_events WHERE event_id='evt_tx'`); n != 0 {
		t.Fatalf("%d event rows after a failed commit", n)
	}
	if _, ok := f.hookRow("evt_tx"); ok {
		t.Fatal("a hook row exists after a failed commit")
	}
	if n := f.count(`SELECT count(*) FROM river_job WHERE args->>'event_id'='evt_tx'`); n != 0 {
		t.Fatalf("%d jobs after a failed commit, want 0: the job is outside the transaction", n)
	}

	// The vendor sends the event again, and now it is stored.
	expect(t, f.send(body), http.StatusOK)
	f.mustHookRow("evt_tx")
	// A repeat adds no second row and no second job.
	expect(t, f.send(body), http.StatusOK)
	if n := f.count(`SELECT count(*) FROM billing_hook_events`); n != 1 {
		t.Fatalf("%d hook rows after a repeat", n)
	}
	if got := f.jobsOf("evt_tx"); len(got) != 1 {
		t.Fatalf("%d delivery jobs after a repeat", len(got))
	}
}

// TestHookRetryAndSuccess checks ADR 0052 section 13.2.
func TestHookRetryAndSuccess(t *testing.T) {
	var calls seen
	f := newHookFixture(t, func(s *Service) {
		s.OnEvent(hookOutsideType, calls.handler(func(n int) error {
			if n == 1 {
				return errors.New("the app is not ready")
			}
			return nil
		}))
	})
	customer := f.customer(f.fx.TenantA)
	expect(t, f.send(hookBody(t, "evt_retry", hookOutsideType, stripe.APIVersion, customerObject(customer))), http.StatusOK)
	errs := f.runDeliveries()
	if len(errs) != 1 || !strings.Contains(errs[0].Error(), "evt_retry") || !strings.Contains(errs[0].Error(), "the app is not ready") || !strings.Contains(errs[0].Error(), "\nTry: ") {
		t.Fatalf("errors = %v", errs)
	}
	if h := f.mustHookRow("evt_retry"); h.object == nil || h.deliveredAt != nil || h.failedAt != nil {
		t.Fatalf("after a handler error, the row = %+v, want the object and no end", h)
	}
	if j := f.jobsOf("evt_retry"); len(j) != 1 || j[0].state != "retryable" {
		t.Fatalf("jobs = %+v", j)
	}
	f.mustDeliver()
	h := f.mustHookRow("evt_retry")
	if h.deliveredAt == nil || h.object != nil || h.failedAt != nil {
		t.Fatalf("after a success, the row = %+v, want delivered_at and no object", h)
	}
	if j := f.jobsOf("evt_retry"); len(j) != 1 || j[0].state != "completed" || j[0].attempt != 2 {
		t.Fatalf("jobs = %+v", j)
	}
	// A delivered row ends each later job at once.
	f.exec(`UPDATE river_job SET state='available', finalized_at=NULL WHERE kind=$1`, deliverKind)
	f.mustDeliver()
	if calls.count() != 2 {
		t.Fatalf("the handler ran %d times, want 2", calls.count())
	}
}

// TestHookStopBeforeCommit checks ADR 0052 section 13.3.
func TestHookStopBeforeCommit(t *testing.T) {
	var calls seen
	f := newHookFixture(t, func(s *Service) { s.OnEvent(hookOutsideType, calls.handler(nil)) })
	customer := f.customer(f.fx.TenantA)
	expect(t, f.send(hookBody(t, "evt_twice", hookOutsideType, stripe.APIVersion, customerObject(customer))), http.StatusOK)
	stopped := false
	f.svc.hooks.stop = func(stage string) error {
		if stage == "deliver:commit" && !stopped {
			stopped = true
			return errors.New("the test stops the worker")
		}
		return nil
	}
	if errs := f.runDeliveries(); len(errs) != 1 {
		t.Fatalf("errors = %v, want the stop", errs)
	}
	if h := f.mustHookRow("evt_twice"); h.deliveredAt != nil || h.object == nil {
		t.Fatalf("after the stop, the row = %+v, want it open with its object", h)
	}
	f.mustDeliver()
	// The promise is at least one call, not exactly one call: a stop after the
	// handler and before the commit calls the handler again with the same event.
	if got := calls.ids(); !slices.Equal(got, []string{"evt_twice", "evt_twice"}) {
		t.Fatalf("handler calls = %v, want two calls with the same Event.ID", got)
	}
	if h := f.mustHookRow("evt_twice"); h.deliveredAt == nil {
		t.Fatalf("row = %+v, want delivered", h)
	}
}

// TestHookCancel checks ADR 0052 section 13.4.
func TestHookCancel(t *testing.T) {
	var calls seen
	f := newHookFixture(t, func(s *Service) {
		s.OnEvent(hookOutsideType, calls.handler(func(int) error { return jobs.Cancel(errors.New("the app refuses the event")) }))
	})
	customer := f.customer(f.fx.TenantA)
	expect(t, f.send(hookBody(t, "evt_cancel", hookOutsideType, stripe.APIVersion, customerObject(customer))), http.StatusOK)
	f.mustDeliver()
	h := f.mustHookRow("evt_cancel")
	if h.failedAt == nil || h.object != nil || h.deliveredAt != nil {
		t.Fatalf("row = %+v, want failed_at and no object", h)
	}
	if j := f.jobsOf("evt_cancel"); len(j) != 1 || j[0].state != "completed" {
		t.Fatalf("jobs = %+v, want one completed job", j)
	}
	if lines := f.logLines("ERROR", "event_id=evt_cancel"); len(lines) != 1 || !strings.Contains(lines[0], "the app refuses the event") {
		t.Fatalf("error lines = %q, want one", lines)
	}
}

// TestHookNoTenant checks ADR 0052 section 12.5.
func TestHookNoTenant(t *testing.T) {
	var calls seen
	f := newHookFixture(t, func(s *Service) { s.OnEvent(hookOutsideType, calls.handler(nil)) })
	expect(t, f.send(hookBody(t, "evt_nocus", hookOutsideType, stripe.APIVersion, map[string]any{"id": "x_1", "object": "thing"})), http.StatusOK)
	expect(t, f.send(hookBody(t, "evt_unknown", hookOutsideType, stripe.APIVersion, customerObject("cus_unknown"))), http.StatusOK)
	f.mustDeliver()
	for _, id := range []string{"evt_nocus", "evt_unknown"} {
		if _, ok := f.hookRow(id); ok {
			t.Errorf("%s has a hook row", id)
		}
		if lines := f.logLines("WARN", "event_id="+id, "type="+hookOutsideType); len(lines) != 1 {
			t.Errorf("%s: warning lines = %q, want one", id, lines)
		}
	}
	if calls.count() != 0 {
		t.Fatalf("the handler ran %d times", calls.count())
	}
}

// TestHookTenant checks ADR 0052 section 12.4.
func TestHookTenant(t *testing.T) {
	var calls seen
	f := newHookFixture(t, func(s *Service) { s.OnEvent(hookOutsideType, calls.handler(nil)) })
	a, b := f.customer(f.fx.TenantA), f.customer(f.fx.TenantB)
	expect(t, f.send(hookBody(t, "evt_a", hookOutsideType, stripe.APIVersion, customerObject(a))), http.StatusOK)
	expect(t, f.send(hookBody(t, "evt_b", hookOutsideType, stripe.APIVersion, customerObject(b))), http.StatusOK)
	f.mustDeliver()
	want := map[string]int64{"evt_a": f.fx.TenantA, "evt_b": f.fx.TenantB}
	for _, e := range calls.list() {
		if e.TenantID != want[e.ID] {
			t.Errorf("%s got the tenant %d, want %d", e.ID, e.TenantID, want[e.ID])
		}
	}
	if calls.count() != 2 {
		t.Fatalf("the handler ran %d times, want 2", calls.count())
	}
	if calls.tenantInContext {
		t.Fatal("the context of a handler holds a tenant")
	}
}

// TestHookSweep checks each line of ADR 0052 section 13.5.
func TestHookSweep(t *testing.T) {
	var calls seen
	f := newHookFixture(t, func(s *Service) { s.OnEvent(hookOutsideType, calls.handler(nil)) })
	customer := f.customer(f.fx.TenantA)
	body := hookBody(t, "evt_sweep", hookOutsideType, stripe.APIVersion, customerObject(customer))
	expect(t, f.send(body), http.StatusOK)

	// A row of 25 hours with no delivery gets a new job and a new queued_at.
	f.clock.Add(25 * time.Hour)
	f.pass()
	if j := f.jobsOf("evt_sweep"); len(j) != 2 {
		t.Fatalf("%d jobs after the first sweep, want 2", len(j))
	}
	if h := f.mustHookRow("evt_sweep"); !h.queuedAt.Equal(f.clock.Now()) {
		t.Fatalf("queued_at = %s, want %s", h.queuedAt, f.clock.Now())
	}
	// A second sweep in the same hour adds no job.
	f.clock.Add(30 * time.Minute)
	f.pass()
	if j := f.jobsOf("evt_sweep"); len(j) != 2 {
		t.Fatalf("%d jobs after the second sweep, want 2", len(j))
	}
	// A row of 10 days gets failed_at, loses its object, and gives one error.
	f.clock.Add(10*24*time.Hour - 25*time.Hour - 30*time.Minute)
	f.pass()
	h := f.mustHookRow("evt_sweep")
	if h.failedAt == nil || h.object != nil || h.deliveredAt != nil {
		t.Fatalf("after 10 days, the row = %+v", h)
	}
	if lines := f.logLines("ERROR", "event_id=evt_sweep", "type="+hookOutsideType, "tenant_id="+strconv.FormatInt(f.fx.TenantA, 10)); len(lines) != 1 {
		t.Fatalf("error lines = %q, want one", lines)
	}
	if j := f.jobsOf("evt_sweep"); len(j) != 2 {
		t.Fatalf("%d jobs after 10 days, want 2", len(j))
	}
	f.pass()
	if lines := f.logLines("ERROR", "event_id=evt_sweep"); len(lines) != 1 {
		t.Fatalf("a second sweep wrote the error again: %q", lines)
	}
	// A row of 31 days is deleted. A repeat of the vendor then adds no hook row,
	// because the row of billing_events stays.
	f.clock.Add(21 * 24 * time.Hour)
	f.pass()
	if _, ok := f.hookRow("evt_sweep"); ok {
		t.Fatal("the row of 31 days still exists")
	}
	expect(t, f.send(body), http.StatusOK)
	if _, ok := f.hookRow("evt_sweep"); ok {
		t.Fatal("a repeat after the delete added a hook row")
	}
	if calls.count() != 0 {
		t.Fatalf("the handler ran %d times", calls.count())
	}
}

// TestHookPaymentFailed checks ADR 0052 section 14.1 with a failed payment of the fake.
func TestHookPaymentFailed(t *testing.T) {
	var calls seen
	f := newHookFixture(t, func(s *Service) { s.OnPaymentFailed(calls.invoiceHandler()) })
	a := f.fx.TenantA
	f.live(a)
	before := f.entitlement(a)
	customer := f.customer(a)
	f.fake.FailPayments(customer, true)
	f.clock.Add(30*24*time.Hour + time.Minute)
	if err := f.fake.Advance(f.clock.Now()); err != nil {
		t.Fatal(err)
	}
	f.drain()
	f.mustDeliver()
	if calls.count() != 1 {
		t.Fatalf("OnPaymentFailed ran %d times, want 1", calls.count())
	}
	inv := calls.invoices[0]
	if inv.AttemptCount != 1 || inv.NextPaymentAttempt.IsZero() || inv.Customer != customer || inv.Status != "open" {
		t.Fatalf("invoice = %+v, want AttemptCount 1 and a NextPaymentAttempt", inv)
	}
	if e := calls.list()[0]; e.TenantID != a || e.Type != "invoice.payment_failed" {
		t.Fatalf("event = %+v", e)
	}
	// The entitlement follows the status of the subscription. The kit removes no access.
	after := f.entitlement(a)
	if after.Plan != before.Plan || !slices.Equal(after.Features, before.Features) || after.Status != "past_due" {
		t.Fatalf("entitlement = %+v, before %+v", after, before)
	}
}

// TestHookInvoicePaid checks ADR 0052 section 12.6 for OnInvoicePaid.
func TestHookInvoicePaid(t *testing.T) {
	var calls seen
	f := newHookFixture(t, func(s *Service) { s.OnInvoicePaid(calls.invoiceHandler()) })
	a := f.fx.TenantA
	sub := f.subscribe(a, "pro_monthly")
	f.drain()
	f.mustDeliver()
	if calls.count() != 1 {
		t.Fatalf("OnInvoicePaid ran %d times, want 1", calls.count())
	}
	inv := calls.invoices[0]
	if inv.Subscription != sub || inv.Status != "paid" || len(inv.Lines) == 0 || inv.Lines[0].Price != "price_pro_m" {
		t.Fatalf("invoice = %+v", inv)
	}
	if e := calls.list()[0]; e.APIVersion != stripe.APIVersion || e.TenantID != a {
		t.Fatalf("event = %+v", e)
	}
	// An object that Event.Invoice refuses fails the job. The error holds the event ID and no text of the object.
	object := map[string]any{"id": "ch_secret_text", "object": "charge", "customer": f.customer(a)}
	expect(t, f.send(hookBody(t, "evt_bad", "invoice.paid", stripe.APIVersion, object)), http.StatusOK)
	errs := f.runDeliveries()
	if len(errs) != 1 || !strings.Contains(errs[0].Error(), "evt_bad") || strings.Contains(errs[0].Error(), "ch_secret_text") || !strings.Contains(errs[0].Error(), "\nTry: ") {
		t.Fatalf("errors = %v", errs)
	}
	if h := f.mustHookRow("evt_bad"); h.deliveredAt != nil || h.failedAt != nil {
		t.Fatalf("row = %+v, want open", h)
	}
	if calls.count() != 1 {
		t.Fatalf("OnInvoicePaid ran %d times, want 1", calls.count())
	}
}

// startWorker runs the jobs of the service with River until the test ends.
func (f *fixture) startWorker() {
	f.t.Helper()
	w, err := jobs.NewWorker(f.pool, jobs.WithPollInterval(50*time.Millisecond), jobs.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))))
	if err != nil {
		f.t.Fatal(err)
	}
	f.svc.Register(w)
	if err := w.Start(context.Background()); err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = w.Stop(ctx)
	})
}

func (f *fixture) waitFor(what string, cond func() bool) {
	f.t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			f.t.Fatalf("timeout: %s", what)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// TestHookAPIVersion checks the version rule of ADR 0052 sections 12.6 and 13.1
// through the full path: the webhook, the row, and the job in River.
func TestHookAPIVersion(t *testing.T) {
	var calls seen
	f := newHookFixture(t, func(s *Service) { s.OnInvoicePaid(calls.invoiceHandler()) })
	customer := f.customer(f.fx.TenantA)
	expect(t, f.send(hookBody(t, "evt_old", "invoice.paid", otherVersion, invoiceObject(customer))), http.StatusOK)
	expect(t, f.send(hookBody(t, "evt_pin", "invoice.paid", stripe.APIVersion, invoiceObject(customer))), http.StatusOK)
	if h := f.mustHookRow("evt_old"); h.version != otherVersion {
		t.Fatalf("the row holds the version %q, want %q", h.version, otherVersion)
	}
	f.startWorker()
	f.waitFor("both deliveries end", func() bool {
		old, _ := f.hookRow("evt_old")
		pin, _ := f.hookRow("evt_pin")
		return old.failedAt != nil && pin.deliveredAt != nil
	})
	if got := calls.ids(); !slices.Equal(got, []string{"evt_pin"}) {
		t.Fatalf("OnInvoicePaid calls = %v, want only evt_pin", got)
	}
	if e := calls.list()[0]; e.APIVersion != stripe.APIVersion {
		t.Fatalf("APIVersion = %q", e.APIVersion)
	}
	if h := f.mustHookRow("evt_old"); h.object != nil {
		t.Fatal("the failed row still holds its object")
	}
	for _, id := range []string{"evt_old", "evt_pin"} {
		f.waitFor("the job of "+id+" completes", func() bool {
			j := f.jobsOf(id)
			return len(j) == 1 && j[0].state == "completed"
		})
		if j := f.jobsOf(id); j[0].attempt != 1 || j[0].errors != "" {
			t.Fatalf("job of %s = %+v, want one try and no error", id, j[0])
		}
	}
	lines := f.logLines("ERROR", "event_id=evt_old")
	if len(lines) != 1 || !strings.Contains(lines[0], otherVersion) || !strings.Contains(lines[0], stripe.APIVersion) || !strings.Contains(lines[0], "Try:") {
		t.Fatalf("error lines = %q, want one with both versions and a Try line", lines)
	}

	// A handler of OnEvent for the same type gets the event with that version.
	var plain seen
	g := newHookFixture(t, func(s *Service) { s.OnEvent("invoice.paid", plain.handler(nil)) })
	expect(t, g.send(hookBody(t, "evt_old", "invoice.paid", otherVersion, invoiceObject(g.customer(g.fx.TenantA)))), http.StatusOK)
	g.mustDeliver()
	if got := plain.list(); len(got) != 1 || got[0].APIVersion != otherVersion {
		t.Fatalf("OnEvent calls = %+v, want one with the version %q", got, otherVersion)
	}
}

// setupParams is a Checkout session of tenant with the one-time item and the metadata key setup_price.
func setupParams(customer string, tenant int64, setup bool) stripe.CheckoutParams {
	p := stripe.CheckoutParams{Customer: customer, Price: "price_pro_m", ClientReferenceID: strconv.FormatInt(tenant, 10),
		SuccessURL: testOrigin + "/settings/billing", CancelURL: testOrigin + "/pricing", Metadata: map[string]string{"tenant_id": strconv.FormatInt(tenant, 10)}}
	if setup {
		p.OneTimePrices = []string{"price_pro_setup"}
		p.Metadata["setup_price"] = "pro_setup"
	}
	return p
}

func (f *fixture) completeSession(p stripe.CheckoutParams) string {
	f.t.Helper()
	session, err := f.client.CreateCheckoutSession(f.t.Context(), p, "")
	if err != nil {
		f.t.Fatal(err)
	}
	if _, err := f.fake.CompleteCheckout(session.ID); err != nil {
		f.t.Fatal(err)
	}
	return session.ID
}

func (f *fixture) setupMark(tenant int64) (at *time.Time, session *string) {
	f.t.Helper()
	err := f.pool.QueryRow(f.t.Context(), `SELECT setup_paid_at, setup_paid_session FROM billing_checkout_sessions WHERE tenant_id=$1`, tenant).Scan(&at, &session)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		f.t.Fatal(err)
	}
	return at, session
}

// TestHookSetupPaidTwice checks ADR 0052 section 8.10.
func TestHookSetupPaidTwice(t *testing.T) {
	for _, withHandler := range []bool{true, false} {
		t.Run(fmt.Sprintf("handler=%v", withHandler), func(t *testing.T) {
			var calls seen
			f := newHookFixture(t, func(s *Service) {
				if withHandler {
					s.OnSetupPaidTwice(calls.handler(nil))
				}
			})
			a := f.fx.TenantA
			customer := f.customer(a)
			first, err := f.client.CreateCheckoutSession(t.Context(), setupParams(customer, a, true), "")
			if err != nil {
				t.Fatal(err)
			}
			second, err := f.client.CreateCheckoutSession(t.Context(), setupParams(customer, a, true), "")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.fake.CompleteCheckout(first.ID); err != nil {
				t.Fatal(err)
			}
			at, session := f.setupMark(a)
			if at == nil || session == nil || *session != first.ID {
				t.Fatalf("after the first payment, the mark = %v %v, want the first session", at, session)
			}
			if _, err := f.fake.CompleteCheckout(second.ID); err != nil {
				t.Fatal(err)
			}
			if _, again := f.setupMark(a); again == nil || *again != first.ID {
				t.Fatalf("the second payment changed the mark to %v", again)
			}
			secondEvent := f.eventOf("checkout.session.completed", second.ID)
			tenant := "tenant_id=" + strconv.FormatInt(a, 10)
			lines := f.logLines("ERROR", tenant, first.ID, second.ID, secondEvent)
			if len(lines) != 1 {
				t.Fatalf("error lines = %q, want one with the tenant, both sessions, and the event", lines)
			}
			hookID := secondEvent + ":setup_paid_twice"
			if withHandler {
				h := f.mustHookRow(hookID)
				if h.eventType != setupPaidTwiceType || h.tenantID != a {
					t.Fatalf("hook row = %+v", h)
				}
				f.mustDeliver()
				got := calls.list()
				if len(got) != 1 || got[0].ID != hookID || got[0].Type != setupPaidTwiceType || got[0].TenantID != a || !strings.Contains(string(got[0].Object), second.ID) {
					t.Fatalf("OnSetupPaidTwice calls = %+v", got)
				}
			} else if n := f.count(`SELECT count(*) FROM billing_hook_events`); n != 0 {
				t.Fatalf("with no handler, %d hook rows exist", n)
			}
			// A repeat of each event adds nothing.
			rows, jobsBefore := f.count(`SELECT count(*) FROM billing_hook_events`), len(f.hookJobs())
			for _, id := range []string{f.eventOf("checkout.session.completed", first.ID), secondEvent} {
				if err := f.fake.Resend(id); err != nil {
					t.Fatal(err)
				}
			}
			if n := f.count(`SELECT count(*) FROM billing_hook_events`); n != rows || len(f.hookJobs()) != jobsBefore {
				t.Fatalf("a repeat added hook rows (%d, was %d) or jobs", n, rows)
			}
			if lines := f.logLines("ERROR", tenant, second.ID); len(lines) != 1 {
				t.Fatalf("a repeat wrote the error again: %q", lines)
			}
			for _, r := range f.fake.Requests() {
				if strings.Contains(r.Path, "refund") {
					t.Fatalf("the kit sent a refund request: %s %s", r.Method, r.Path)
				}
			}
			// A session with no metadata key setup_price writes no mark.
			b := f.fx.TenantB
			f.completeSession(setupParams(f.customer(b), b, false))
			if at, _ := f.setupMark(b); at != nil {
				t.Fatalf("a session with no setup_price wrote setup_paid_at %v", at)
			}
		})
	}
}

// TestHookOrder checks ADR 0052 section 13.6: invoice.paid comes before checkout.session.completed.
func TestHookOrder(t *testing.T) {
	var calls seen
	f := newHookFixture(t, func(s *Service) { s.OnInvoicePaid(calls.invoiceHandler()) })
	a := f.fx.TenantA
	// The fake sends nothing to the app while the Checkout completes.
	app := f.h
	f.h = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	sub := f.subscribe(a, "pro_monthly")
	f.h = app
	var paid, completed, created string
	for _, e := range f.fake.Events() {
		switch e.Type {
		case "invoice.paid":
			paid = e.ID
		case "checkout.session.completed":
			completed = e.ID
		case "customer.subscription.created":
			created = e.ID
		}
	}
	for _, id := range []string{paid, completed, created} {
		if err := f.fake.Resend(id); err != nil {
			t.Fatal(err)
		}
	}
	f.drain()
	f.mustDeliver()
	if calls.count() != 1 || calls.invoices[0].Subscription != sub {
		t.Fatalf("OnInvoicePaid calls = %d", calls.count())
	}
	if e := f.entitlement(a); e.Plan != "pro" {
		t.Fatalf("entitlement = %+v", e)
	}
}

// TestHookNoObjectText checks ADR 0052 section 13.7: no log line, no job
// argument, and no error of the kit holds text of the object.
func TestHookNoObjectText(t *testing.T) {
	const marker = "object-marker-5e1f"
	f := newHookFixture(t, func(s *Service) {
		s.OnPaymentFailed(func(context.Context, InvoiceEvent) error { return errors.New("the app is not ready") })
		s.OnEvent(hookOutsideType, func(context.Context, Event) error { return jobs.Cancel(errors.New("the app refuses the event")) })
		s.OnEvent("charge.updated", func(_ context.Context, e Event) error { panic(string(e.Object)) })
	})
	customer := f.customer(f.fx.TenantA)
	invoice := invoiceObject(customer)
	invoice["description"], invoice["customer_name"] = marker, marker
	events := map[string][]byte{
		"evt_m_retry":   hookBody(t, "evt_m_retry", "invoice.payment_failed", stripe.APIVersion, invoice),
		"evt_m_version": hookBody(t, "evt_m_version", "invoice.payment_failed", otherVersion, invoice),
		"evt_m_parse":   hookBody(t, "evt_m_parse", "invoice.payment_failed", stripe.APIVersion, map[string]any{"id": marker, "object": "charge", "customer": customer}),
		"evt_m_cancel":  hookBody(t, "evt_m_cancel", hookOutsideType, stripe.APIVersion, map[string]any{"id": customer, "object": "customer", "name": marker}),
		"evt_m_panic":   hookBody(t, "evt_m_panic", "charge.updated", stripe.APIVersion, map[string]any{"id": "ch_1", "object": "charge", "customer": customer, "description": marker}),
		"evt_m_open":    hookBody(t, "evt_m_open", hookOutsideType+"x", stripe.APIVersion, map[string]any{"id": customer, "object": "customer", "name": marker}),
	}
	for _, body := range events {
		expect(t, f.send(body), http.StatusOK)
	}
	if n := f.count(`SELECT count(*) FROM billing_hook_events WHERE object::text LIKE '%' || $1 || '%'`, marker); n != 5 {
		t.Fatalf("%d rows hold the marker, want 5", n)
	}
	var all []error
	all = append(all, f.runDeliveries()...)
	all = append(all, f.runDeliveries()...)
	// A row with no delivery ends after 9 days.
	f.exec(`INSERT INTO billing_hook_events(event_id,type,tenant_id,created_at,received_at,queued_at,api_version,object) VALUES('evt_m_old',$1,$2,$3,$3,$3,$4,$5)`,
		hookOutsideType, f.fx.TenantA, f.clock.Now(), stripe.APIVersion, `{"name":"`+marker+`"}`)
	f.clock.Add(10 * 24 * time.Hour)
	if err := f.svc.ReportUsage(t.Context()); err != nil {
		all = append(all, err)
	}
	if len(all) == 0 {
		t.Fatal("no delivery failed, so the test checks nothing")
	}
	for _, err := range all {
		if strings.Contains(err.Error(), marker) {
			t.Errorf("an error holds text of the object: %v", err)
		}
	}
	if strings.Contains(f.logs.String(), marker) {
		t.Errorf("the log holds text of the object:\n%s", f.logs)
	}
	if n := f.count(`SELECT count(*) FROM river_job WHERE args::text LIKE '%' || $1 || '%' OR array_to_string(errors, ' ') LIKE '%' || $1 || '%'`, marker); n != 0 {
		t.Errorf("%d job rows hold text of the object", n)
	}
	if lines := f.logLines("ERROR", "event_id=evt_m_old"); len(lines) != 1 {
		t.Errorf("the sweep error lines = %q", lines)
	}
}

// TestOnEventPanics checks the panics of ADR 0052 section 12.
func TestOnEventPanics(t *testing.T) {
	f := newFixture(t, fixtureOptions{})
	fresh := func() *Service {
		s, err := New(f.pool, testConfig(), f.client, WithPublicOrigin(testOrigin), WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))))
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	ok := func(context.Context, Event) error { return nil }
	okInvoice := func(context.Context, InvoiceEvent) error { return nil }
	for name, tc := range map[string]struct {
		call func()
		want string
	}{
		"empty type":     {func() { fresh().OnEvent("", ok) }, "needs an event type"},
		"kit type":       {func() { fresh().OnEvent("billing.setup_paid_twice", ok) }, "type of the kit"},
		"nil handler":    {func() { fresh().OnEvent(hookOutsideType, nil) }, "nil handler"},
		"nil typed":      {func() { fresh().OnPaymentFailed(nil) }, "nil handler"},
		"nil setup":      {func() { fresh().OnSetupPaidTwice(nil) }, "nil handler"},
		"second handler": {func() { s := fresh(); s.OnEvent("invoice.paid", ok); s.OnInvoicePaid(okInvoice) }, "the type has a handler"},
		"after Register": {func() {
			s := fresh()
			w, err := jobs.NewWorker(f.pool)
			if err != nil {
				t.Fatal(err)
			}
			s.Register(w)
			s.OnEvent(hookOutsideType, ok)
		}, "after Register"},
		"after Routes": {func() { f.svc.OnPaymentFailed(okInvoice) }, "after Routes"},
	} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				v := recover()
				msg, _ := v.(string)
				if v == nil || !strings.Contains(msg, tc.want) || !strings.Contains(msg, "Try:") {
					t.Fatalf("panic = %v, want %q and a Try line", v, tc.want)
				}
			}()
			tc.call()
		})
	}
	// Three handlers of three forms on one service do not panic.
	s := fresh()
	s.OnEvent(hookOutsideType, ok)
	s.OnInvoicePaid(okInvoice)
	s.OnPaymentFailed(okInvoice)
	s.OnSetupPaidTwice(ok)
}

// TestRegisterHooks checks the first paragraph of ADR 0052 section 11: a
// handler adds the delivery job and the periodic usage job, so the sweep runs.
func TestRegisterHooks(t *testing.T) {
	f := newFixture(t, fixtureOptions{})
	quiet := WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil)))
	ok := func(context.Context, Event) error { return nil }
	plain, err := New(f.pool, Config{DefaultPlan: "free", Plans: []Plan{{Name: "free"}}}, f.client, WithPublicOrigin(testOrigin), quiet)
	if err != nil {
		t.Fatal(err)
	}
	plain.OnEvent(hookOutsideType, ok)
	w, err := jobs.NewWorker(f.pool)
	if err != nil {
		t.Fatal(err)
	}
	plain.Register(w)
	if got := w.Kinds(); !slices.Equal(got, []string{deliverKind, "billing.report_usage", "billing.sync_customer"}) {
		t.Fatalf("kinds = %v", got)
	}
	// A plan with a meter, no API key store, and no meter of the app: the pass sweeps and fails not.
	noKeys, err := New(f.pool, testConfig(), f.client, WithPublicOrigin(testOrigin), quiet)
	if err != nil {
		t.Fatal(err)
	}
	noKeys.OnEvent(hookOutsideType, ok)
	if err := noKeys.ReportUsage(t.Context()); err != nil {
		t.Fatalf("pass = %v", err)
	}
}

// TestRegisterHooksSchedule checks that Register adds the periodic usage job
// every 15 minutes, and that this job queues an old, undelivered hook event
// again (ADR 0052 sections 11 and 13.5).
func TestRegisterHooksSchedule(t *testing.T) {
	var calls seen
	f := newHookFixture(t, func(s *Service) { s.OnEvent(hookOutsideType, calls.handler(nil)) })
	w, err := jobs.NewWorker(f.pool)
	if err != nil {
		t.Fatal(err)
	}
	f.svc.Register(w)
	schedules := periodicSchedules(t, w)
	if len(schedules) != 1 || schedules[0].every != 15*time.Minute || schedules[0].args.Kind() != (UsageArgs{}).Kind() {
		t.Fatalf("periodic schedules = %+v, want one usage job every 15 minutes", schedules)
	}

	// An event of 25 hours that no worker delivered. It has no delivery job.
	old := f.clock.Now().Add(-25 * time.Hour)
	f.exec(`INSERT INTO billing_hook_events(event_id,type,tenant_id,created_at,received_at,queued_at,api_version,object) VALUES('evt_aged',$1,$2,$3,$3,$3,$4,'{}')`,
		hookOutsideType, f.fx.TenantA, old, stripe.APIVersion)

	// The job of the schedule runs in a worker and queues the event again.
	if err := w.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = w.Stop(context.Background()) })
	if _, err := f.svc.jobs.Insert(t.Context(), schedules[0].args); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(20 * time.Second)
	for len(f.jobsOf("evt_aged")) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the periodic job did not queue the old hook event again")
		}
		time.Sleep(50 * time.Millisecond)
	}
	if h := f.mustHookRow("evt_aged"); !h.queuedAt.Equal(f.clock.Now()) {
		t.Fatalf("queued_at = %s, want %s", h.queuedAt, f.clock.Now())
	}
}
