package billing

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/stopyellingatme/spinup/kit/auth/authtest"
	"github.com/stopyellingatme/spinup/kit/httpx"
	"github.com/stopyellingatme/spinup/kit/jobs"
	"github.com/stopyellingatme/spinup/kit/x/billing/stripe"
)

const usageMeter = "pages"

// usageFixture is a fixture with the app meters of ADR 0052 part 3 and the
// tenants of authtest.TwoTenants.
type usageFixture struct {
	*fixture
	fx authtest.Fixture
}

// newUsageFixture makes a fixture whose config holds the meters. With no meter
// it holds the meter pages. Each meter is an active meter of the fake.
func newUsageFixture(t *testing.T, fo fixtureOptions, meters ...string) *usageFixture {
	t.Helper()
	if len(meters) == 0 {
		meters = []string{usageMeter}
	}
	if fo.cfg == nil {
		cfg := testConfig()
		fo.cfg = &cfg
	}
	fo.cfg.Meters = append(fo.cfg.Meters, meters...)
	for _, m := range meters {
		fo.meters = append(fo.meters, stripe.Meter{ID: "mtr_" + m, EventName: m, DisplayName: m, Status: "active"})
	}
	f := newFixture(t, fo)
	return &usageFixture{fixture: f, fx: authtest.TwoTenants(t, f.pool, testRoles())}
}

// use returns a valid use of the tenant on the meter pages.
func (f *usageFixture) use(tenant int64, quantity int64, key string) Usage {
	return Usage{TenantID: tenant, Meter: usageMeter, Quantity: quantity, Key: key, At: f.clock.Now()}
}

func (f *usageFixture) record(u Usage) UsageResult {
	f.t.Helper()
	res, err := f.svc.RecordUsage(f.t.Context(), u)
	if err != nil {
		f.t.Fatalf("record: %v", err)
	}
	return res
}

type usageTotals struct {
	total, unbilled, pending, reported, unconfirmed int64
	pendingAt                                       *time.Time
}

// totals returns the totals row of the tenant and the meter, or zero values.
func (f *fixture) totals(tenant int64, meter string) usageTotals {
	f.t.Helper()
	var u usageTotals
	err := f.pool.QueryRow(f.t.Context(), `SELECT total, unbilled, pending, reported, unconfirmed, pending_at FROM billing_usage_totals WHERE tenant_id=$1 AND meter=$2`, tenant, meter).
		Scan(&u.total, &u.unbilled, &u.pending, &u.reported, &u.unconfirmed, &u.pendingAt)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		f.t.Fatal(err)
	}
	return u
}

// live gives the tenant a live subscription through a Checkout of the fake and the sync.
func (f *fixture) live(tenant int64) {
	f.t.Helper()
	f.subscribe(tenant, "pro_monthly")
	f.drain()
}

// pass runs one usage pass and fails the test on an error.
func (f *fixture) pass() {
	f.t.Helper()
	if err := f.svc.ReportUsage(f.t.Context()); err != nil {
		f.t.Fatalf("pass: %v", err)
	}
}

// appEvents returns the accepted meter events of the meter pages.
func (f *fixture) appEvents() []stripe.MeterEvent {
	var out []stripe.MeterEvent
	for _, e := range f.fake.MeterEvents() {
		if e.EventName == usageMeter {
			out = append(out, e)
		}
	}
	return out
}

func TestRecordUsageKeyOnce(t *testing.T) {
	f := newUsageFixture(t, fixtureOptions{})
	a, b := f.fx.TenantA, f.fx.TenantB
	f.live(a)
	if res := f.record(f.use(a, 3, "work:1001")); !res.Recorded || !res.Billable {
		t.Fatalf("first record = %+v, want recorded and billable", res)
	}
	if res := f.record(f.use(a, 3, "work:1001")); res.Recorded || !res.Billable {
		t.Fatalf("second record = %+v, want not recorded and billable", res)
	}
	_, err := f.svc.RecordUsage(t.Context(), f.use(a, 4, "work:1001"))
	if !errors.Is(err, ErrUsageKeyReused) || !strings.Contains(err.Error(), "\nTry: ") {
		t.Fatalf("another quantity = %v, want ErrUsageKeyReused with a Try line", err)
	}
	if got := f.totals(a, usageMeter); got.total != 3 || got.unbilled != 0 {
		t.Fatalf("totals = %+v, want total 3", got)
	}
	if n := f.count(`SELECT count(*) FROM billing_usage_keys WHERE tenant_id=$1`, a); n != 1 {
		t.Fatalf("%d key rows, want 1", n)
	}
	// The same key in another tenant is another use.
	if res := f.record(f.use(b, 3, "work:1001")); !res.Recorded || res.Billable {
		t.Fatalf("tenant B = %+v, want recorded and not billable", res)
	}
	// A retry keeps the Billable value of the first record, also after the tenant got a subscription.
	f.live(b)
	if res := f.record(f.use(b, 3, "work:1001")); res.Recorded || res.Billable {
		t.Fatalf("retry in tenant B = %+v, want not recorded and not billable", res)
	}
	if got := f.totals(b, usageMeter); got.total != 0 || got.unbilled != 3 {
		t.Fatalf("totals of B = %+v, want unbilled 3", got)
	}
}

func TestRecordUsageTx(t *testing.T) {
	f := newUsageFixture(t, fixtureOptions{})
	a := f.fx.TenantA
	f.live(a)
	tx, err := f.pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if res, err := f.svc.RecordUsageTx(t.Context(), tx, f.use(a, 5, "work:1001")); err != nil || !res.Recorded {
		t.Fatalf("record in tx = %+v, %v", res, err)
	}
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if n := f.count(`SELECT count(*) FROM billing_usage_keys`); n != 0 {
		t.Fatalf("%d key rows after a rollback", n)
	}
	if got := f.totals(a, usageMeter); got.total != 0 {
		t.Fatalf("totals after a rollback = %+v", got)
	}
	err = pgx.BeginFunc(t.Context(), f.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `SELECT 1`); err != nil {
			return err
		}
		_, err := f.svc.RecordUsageTx(t.Context(), tx, f.use(a, 5, "work:1001"))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if n := f.count(`SELECT count(*) FROM billing_usage_keys WHERE tenant_id=$1 AND quantity=5`, a); n != 1 {
		t.Fatalf("%d key rows after a commit, want 1", n)
	}
	if got := f.totals(a, usageMeter); got.total != 5 {
		t.Fatalf("totals after a commit = %+v, want 5", got)
	}
}

// usageRefusals are the refusals of ADR 0052 section 9.2. Each changes a valid use.
func usageRefusals(now time.Time) map[string]struct {
	change func(*Usage)
	want   string
} {
	return map[string]struct {
		change func(*Usage)
		want   string
	}{
		"tenant zero":      {func(u *Usage) { u.TenantID = 0 }, "the tenant ID 0 is not positive"},
		"tenant missing":   {func(u *Usage) { u.TenantID = 999999 }, "the tenant 999999 does not exist"},
		"meter unknown":    {func(u *Usage) { u.Meter = "other" }, `the meter "other" is not in [billing] meters`},
		"quantity zero":    {func(u *Usage) { u.Quantity = 0 }, "the quantity 0 is not 1 to 1000000000"},
		"quantity high":    {func(u *Usage) { u.Quantity = 1_000_000_001 }, "the quantity 1000000001 is not 1 to 1000000000"},
		"key empty":        {func(u *Usage) { u.Key = "" }, "the key has 0 bytes"},
		"key long":         {func(u *Usage) { u.Key += strings.Repeat("x", 201-len(u.Key)) }, "the key has 201 bytes"},
		"key control":      {func(u *Usage) { u.Key += "\x07" }, "the key holds a byte that is not printable ASCII"},
		"at zero":          {func(u *Usage) { u.At = time.Time{} }, "At is zero"},
		"at too old":       {func(u *Usage) { u.At = now.Add(-61 * 24 * time.Hour) }, "more than 60 days before"},
		"at in the future": {func(u *Usage) { u.At = now.Add(6 * time.Minute) }, "more than 5 minutes after"},
	}
}

func TestRecordUsageRefusals(t *testing.T) {
	f := newUsageFixture(t, fixtureOptions{})
	a := f.fx.TenantA
	f.live(a)
	for name, tc := range usageRefusals(f.clock.Now()) {
		t.Run(name, func(t *testing.T) {
			u := f.use(a, 3, "work:1001")
			tc.change(&u)
			res, err := f.svc.RecordUsage(t.Context(), u)
			if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "\nTry: ") {
				t.Fatalf("record = %+v, %v; want %q and a Try line", res, err, tc.want)
			}
		})
	}
	if n := f.count(`SELECT count(*) FROM billing_usage_keys`); n != 0 {
		t.Fatalf("%d key rows after the refusals", n)
	}
	// The limits pass.
	edge := f.use(a, 1_000_000_000, strings.Repeat("k", 200))
	edge.At = f.clock.Now().Add(-60 * 24 * time.Hour)
	if res := f.record(edge); !res.Recorded {
		t.Fatalf("the limits = %+v", res)
	}
	ahead := f.use(a, 1, "work:1002")
	ahead.At = f.clock.Now().Add(5 * time.Minute)
	f.record(ahead)
}

// TestUsageKeyNotInErrorsOrLogs checks ADR 0052 section 9.4: no error and no log line holds a key.
func TestUsageKeyNotInErrorsOrLogs(t *testing.T) {
	const marker = "marker-5150"
	f := newUsageFixture(t, fixtureOptions{})
	a := f.fx.TenantA
	f.live(a)
	key := "work:" + marker
	f.record(f.use(a, 3, key))
	var errs []error
	for _, tc := range usageRefusals(f.clock.Now()) {
		u := f.use(a, 3, key)
		tc.change(&u)
		if u.Key != "" && !strings.Contains(u.Key, marker) {
			u.Key = key + u.Key
		}
		if _, err := f.svc.RecordUsage(t.Context(), u); err != nil {
			errs = append(errs, err)
		}
	}
	_, err := f.svc.RecordUsage(t.Context(), f.use(a, 4, key))
	errs = append(errs, err)
	f.fake.FailNext("/v1/billing/meter_events", 500, "false")
	errs = append(errs, f.svc.ReportUsage(t.Context()))
	if len(errs) != 13 {
		t.Fatalf("%d errors, want 13", len(errs))
	}
	for i, err := range errs {
		if err == nil {
			t.Fatalf("error %d is nil", i)
		}
		if strings.Contains(err.Error(), marker) {
			t.Errorf("error %d holds the key: %v", i, err)
		}
	}
	f.pass()
	if strings.Contains(f.logs.String(), marker) {
		t.Errorf("a log line holds the key: %s", f.logs)
	}
	for _, e := range f.fake.MeterEvents() {
		if strings.Contains(e.Identifier, marker) {
			t.Errorf("the identifier %q holds the key", e.Identifier)
		}
	}
	if len(f.appEvents()) != 1 {
		t.Fatalf("events = %+v, want one", f.fake.MeterEvents())
	}
}

// TestUsageWithNoSubscription checks ADR 0052 section 11.6 for a tenant with no subscription row.
func TestUsageWithNoSubscription(t *testing.T) {
	f := newUsageFixture(t, fixtureOptions{})
	b := f.fx.TenantB
	if res := f.record(f.use(b, 3, "work:1001")); !res.Recorded || res.Billable {
		t.Fatalf("record = %+v, want recorded and not billable", res)
	}
	if got := f.totals(b, usageMeter); got.total != 0 || got.unbilled != 3 {
		t.Fatalf("totals = %+v, want unbilled 3 and total 0", got)
	}
	f.pass()
	f.live(b)
	f.pass()
	if got := f.appEvents(); len(got) != 0 {
		t.Fatalf("events of the old use = %+v", got)
	}
	if res := f.record(f.use(b, 4, "work:1002")); !res.Recorded || !res.Billable {
		t.Fatalf("new record = %+v, want billable", res)
	}
	f.pass()
	if got := f.appEvents(); len(got) != 1 || got[0].Value != 4 || got[0].Identifier != fmt.Sprintf("usage:%d:4:pages", b) {
		t.Fatalf("events = %+v, want the new use only", got)
	}
	if got := f.totals(b, usageMeter); got.total != 4 || got.unbilled != 3 || got.reported != 4 {
		t.Fatalf("totals = %+v", got)
	}
}

// TestUsageAfterALeftCheckout checks ADR 0052 section 11.6 for a person who left
// the Checkout page: a customer row and no subscription row.
func TestUsageAfterALeftCheckout(t *testing.T) {
	cfg := setupConfig()
	cfg.Meters = []string{usageMeter}
	tf := newTenantsFixture(t, fixtureOptions{cfg: cfg, meters: []stripe.Meter{{ID: "mtr_pages", EventName: usageMeter, Status: "active"}}})
	a := tf.fx.TenantA
	session := sessionOf(t, tf.checkout(tf.fx.AdminA, "pro_monthly"))
	if n := tf.count(`SELECT count(*) FROM billing_customers WHERE tenant_id=$1`, a); n != 1 {
		t.Fatalf("%d customer rows, want 1", n)
	}
	if n := tf.count(`SELECT count(*) FROM billing_subscriptions WHERE tenant_id=$1`, a); n != 0 {
		t.Fatalf("%d subscription rows, want 0", n)
	}
	res, err := tf.svc.RecordUsage(t.Context(), Usage{TenantID: a, Meter: usageMeter, Quantity: 3, Key: "work:1001", At: tf.clock.Now()})
	if err != nil || res.Billable {
		t.Fatalf("record = %+v, %v; want not billable", res, err)
	}
	if _, err := tf.fake.CompleteCheckout(session); err != nil {
		t.Fatal(err)
	}
	tf.drain()
	tf.pass()
	if got := tf.appEvents(); len(got) != 0 {
		t.Fatalf("events of the old use = %+v", got)
	}
	res, err = tf.svc.RecordUsage(t.Context(), Usage{TenantID: a, Meter: usageMeter, Quantity: 2, Key: "work:1002", At: tf.clock.Now()})
	if err != nil || !res.Billable {
		t.Fatalf("new record = %+v, %v; want billable", res, err)
	}
	tf.pass()
	if got := tf.appEvents(); len(got) != 1 || got[0].Value != 2 {
		t.Fatalf("events = %+v, want the new use", got)
	}
}

// TestUsageBillableStatuses checks the live statuses of ADR 0032 for the billable rule.
func TestUsageBillableStatuses(t *testing.T) {
	f := newUsageFixture(t, fixtureOptions{})
	// The expected values are written out, so a change of liveStatuses
	// fails this test (ADR 0052 section 11.6).
	billable := map[string]bool{"active": true, "trialing": true, "past_due": true,
		"incomplete": false, "incomplete_expired": false, "canceled": false, "unpaid": false, "paused": false}
	for i, status := range []string{"active", "trialing", "past_due", "incomplete", "incomplete_expired", "canceled", "unpaid", "paused"} {
		tenant := f.tenant(f.user(fmt.Sprintf("status%d@example.com", i), "staff"))
		if _, err := f.pool.Exec(t.Context(), `INSERT INTO billing_subscriptions(id, customer_id, status, tenant_id) VALUES($1, $2, $3, $4)`,
			"sub_status_"+strconv.Itoa(i), "cus_status_"+strconv.Itoa(i), status, tenant); err != nil {
			t.Fatal(err)
		}
		res := f.record(f.use(tenant, 1, "work:1001"))
		if want := billable[status]; res.Billable != want {
			t.Errorf("status %s: Billable = %v, want %v", status, res.Billable, want)
		}
	}
}

// TestUsagePass checks ADR 0052 sections 11.2, 11.4, and 11.5 for one tenant.
func TestUsagePass(t *testing.T) {
	f := newUsageFixture(t, fixtureOptions{})
	a := f.fx.TenantA
	f.live(a)
	customer := f.customer(a)
	at := f.clock.Now()
	f.record(f.use(a, 3, "work:1001"))
	f.record(f.use(a, 4, "work:1002"))
	f.clock.Add(10 * time.Minute)
	f.pass()
	got := f.appEvents()
	if len(got) != 1 {
		t.Fatalf("events = %+v, want one", got)
	}
	e := got[0]
	if e.Value != 7 || e.Customer != customer || e.Identifier != fmt.Sprintf("usage:%d:7:pages", a) || !e.Timestamp.Equal(at.Add(10*time.Minute)) {
		t.Fatalf("event = %+v", e)
	}
	if got := f.totals(a, usageMeter); got.total != 7 || got.pending != 7 || got.reported != 7 || got.unconfirmed != 0 {
		t.Fatalf("totals = %+v", got)
	}
	before := f.requests("/v1/billing/meter_events")
	f.pass()
	if n := f.requests("/v1/billing/meter_events"); n != before {
		t.Fatalf("a second pass sent %d events", n-before)
	}
	f.record(f.use(a, 2, "work:1003"))
	f.pass()
	if got := f.appEvents(); len(got) != 2 || got[1].Value != 2 || got[1].Identifier != fmt.Sprintf("usage:%d:9:pages", a) {
		t.Fatalf("events = %+v", got)
	}
}

// TestUsageIdentifier checks ADR 0052 section 11.4.
func TestUsageIdentifier(t *testing.T) {
	long := "m" + strings.Repeat("x", 89)
	f := newUsageFixture(t, fixtureOptions{}, "meter_31026", "meter_31761", long)
	a := f.fx.TenantA
	f.live(a)
	for _, m := range []string{"meter_31026", "meter_31761", long} {
		u := f.use(a, 5, "work:1001")
		u.Meter = m
		f.record(u)
	}
	f.pass()
	sum := sha256.Sum256([]byte(long))
	want := map[string]string{
		"meter_31026": fmt.Sprintf("usage:%d:5:meter_31026", a),
		"meter_31761": fmt.Sprintf("usage:%d:5:meter_31761", a),
		long:          fmt.Sprintf("usage:%d:5:sha256:%s", a, hex.EncodeToString(sum[:])[:32]),
	}
	events := f.fake.MeterEvents()
	if len(events) != 3 {
		t.Fatalf("the fake counts %d events, want 3: %+v", len(events), events)
	}
	for _, e := range events {
		if e.Identifier != want[e.EventName] || e.Value != 5 {
			t.Errorf("event %+v, want the identifier %s", e, want[e.EventName])
		}
		if len(e.Identifier) > 100 {
			t.Errorf("the identifier %q has %d bytes", e.Identifier, len(e.Identifier))
		}
	}
	// The longest meter name and the largest numbers stay in 100 bytes.
	id := usageIdentifier(1<<62, 1<<62, "m"+strings.Repeat("x", 99))
	if len(id) > 100 || !strings.Contains(id, ":sha256:") {
		t.Fatalf("identifier %q (%d bytes)", id, len(id))
	}
	if id := usageIdentifier(1001, 7, "pages"); id != "usage:1001:7:pages" {
		t.Fatalf("identifier %q", id)
	}
}

// stopReporter sends each event to next. When stop is set, it cancels the
// context of the pass after a send that passed, so the commit of reported fails.
type stopReporter struct {
	mu     sync.Mutex
	next   Reporter
	stop   bool
	cancel context.CancelFunc
}

func (r *stopReporter) Report(ctx context.Context, e stripe.MeterEvent) error {
	if err := r.next.Report(ctx, e); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.stop && r.cancel != nil {
		r.cancel()
		r.stop = false
	}
	return nil
}

// stoppedPass runs a pass that stops after the first send and before the commit of reported.
func (f *fixture) stoppedPass(rep *stopReporter) error {
	ctx, cancel := context.WithCancel(f.t.Context())
	defer cancel()
	rep.mu.Lock()
	rep.stop, rep.cancel = true, cancel
	rep.mu.Unlock()
	return f.svc.ReportUsage(ctx)
}

// TestUsageStopBeforeTheCommit checks ADR 0052 section 11.2: a stop between the
// send and the commit of reported. The next pass sends the same event again.
func TestUsageStopBeforeTheCommit(t *testing.T) {
	rep := &stopReporter{}
	f := newUsageFixture(t, fixtureOptions{opts: []Option{WithReporter(rep)}})
	rep.next = MeterReporter{Client: f.client}
	a := f.fx.TenantA
	f.live(a)
	f.record(f.use(a, 3, "work:1001"))
	if err := f.stoppedPass(rep); err == nil {
		t.Fatal("the stopped pass did not fail")
	}
	if got := f.totals(a, usageMeter); got.pending != 3 || got.reported != 0 {
		t.Fatalf("totals after the stop = %+v, want pending 3 and reported 0", got)
	}
	f.clock.Add(time.Hour)
	f.pass()
	if n := f.requests("/v1/billing/meter_events"); n != 2 {
		t.Fatalf("%d sends, want 2", n)
	}
	sent := f.fake.Requests()
	var ids, values []string
	for _, r := range sent {
		if r.Path == "/v1/billing/meter_events" {
			ids, values = append(ids, r.Form.Get("identifier")), append(values, r.Form.Get("payload[value]"))
		}
	}
	if ids[0] != ids[1] || values[0] != values[1] || values[0] != "3" {
		t.Fatalf("identifiers %v and values %v, want the same event two times", ids, values)
	}
	if got := f.appEvents(); len(got) != 1 || got[0].Value != 3 {
		t.Fatalf("the fake counts %+v, want one event of 3", got)
	}
	if got := f.totals(a, usageMeter); got.reported != 3 || got.unconfirmed != 0 {
		t.Fatalf("totals = %+v", got)
	}
}

// TestUsagePendingTooOld checks ADR 0052 section 11.3.
func TestUsagePendingTooOld(t *testing.T) {
	rep := &stopReporter{}
	f := newUsageFixture(t, fixtureOptions{opts: []Option{WithReporter(rep)}})
	rep.next = MeterReporter{Client: f.client}
	a := f.fx.TenantA
	f.live(a)
	f.record(f.use(a, 3, "work:1001"))
	if err := f.stoppedPass(rep); err == nil {
		t.Fatal("the stopped pass did not fail")
	}
	before := f.requests("/v1/billing/meter_events")
	f.clock.Add(24 * time.Hour)
	err := f.svc.ReportUsage(t.Context())
	if err == nil || !strings.Contains(err.Error(), strconv.FormatInt(a, 10)) || !strings.Contains(err.Error(), `"pages"`) ||
		!strings.Contains(err.Error(), " 3 units") || !strings.Contains(err.Error(), "\nTry: ") {
		t.Fatalf("pass = %v, want the tenant, the meter, the number, and a Try line", err)
	}
	if n := f.requests("/v1/billing/meter_events"); n != before {
		t.Fatalf("the pass sent %d events, want none", n-before)
	}
	if got := f.totals(a, usageMeter); got.unconfirmed != 3 || got.reported != 3 || got.pending != 3 {
		t.Fatalf("totals = %+v, want unconfirmed 3 and reported 3", got)
	}
	f.pass()
	f.record(f.use(a, 2, "work:1002"))
	f.pass()
	got := f.appEvents()
	if last := got[len(got)-1]; last.Value != 2 || last.Identifier != fmt.Sprintf("usage:%d:5:pages", a) {
		t.Fatalf("events = %+v", got)
	}
	if got := f.totals(a, usageMeter); got.reported != 5 || got.unconfirmed != 3 {
		t.Fatalf("totals = %+v", got)
	}
}

// TestUsageKeyDelete checks ADR 0052 section 10.4.
func TestUsageKeyDelete(t *testing.T) {
	f := newUsageFixture(t, fixtureOptions{})
	b := f.fx.TenantB
	start := f.clock.Now()
	old := f.use(b, 3, "work:1001")
	f.record(old)
	f.clock.Add(2 * 24 * time.Hour)
	f.record(f.use(b, 4, "work:1002"))
	f.clock.Add(89 * 24 * time.Hour)
	if d := f.clock.Now().Sub(start); d != 91*24*time.Hour {
		t.Fatalf("clock moved %s", d)
	}
	f.pass()
	var keys []string
	rows, err := f.pool.Query(t.Context(), `SELECT key FROM billing_usage_keys ORDER BY key`)
	if err != nil {
		t.Fatal(err)
	}
	keys, err = pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(keys, []string{"work:1002"}) {
		t.Fatalf("keys = %v, want the row of 89 days only", keys)
	}
	before := f.totals(b, usageMeter)
	if _, err := f.svc.RecordUsage(t.Context(), old); err == nil || !strings.Contains(err.Error(), "more than 60 days before") {
		t.Fatalf("retry of the deleted use = %v, want the age refusal", err)
	}
	if after := f.totals(b, usageMeter); after != before {
		t.Fatalf("totals %+v, want %+v", after, before)
	}
	// One pass deletes at most 5,000 rows.
	if _, err := f.pool.Exec(t.Context(), `INSERT INTO billing_usage_keys(tenant_id, meter, key, quantity, billable, used_at, created_at)
SELECT $1, 'pages', 'bulk:' || g, 1, false, $2, $2 FROM generate_series(1, 5002) AS g`, b, start); err != nil {
		t.Fatal(err)
	}
	f.pass()
	if n := f.count(`SELECT count(*) FROM billing_usage_keys WHERE key LIKE 'bulk:%'`); n != 2 {
		t.Fatalf("%d old rows after one pass, want 2", n)
	}
	f.pass()
	if n := f.count(`SELECT count(*) FROM billing_usage_keys`); n != 1 {
		t.Fatalf("%d rows after two passes, want 1", n)
	}
}

// meteredPlanFixture is a fixture with the plan metered: a setup price and a
// graduated price on the meter pages with 100 included units (ADR 0052 section 18.3).
func meteredPlanFixture(t *testing.T) *usageFixture {
	cfg := testConfig()
	cfg.Plans = append(cfg.Plans, Plan{Name: "metered", Prices: []string{"pages_monthly"}, Features: []string{"basic"}, SetupPrice: "metered_setup"})
	month := &stripe.Recurring{Interval: "month", IntervalCount: 1, UsageType: "metered", Meter: "mtr_pages"}
	prices := []stripe.Price{
		{ID: "price_pages", LookupKey: "pages_monthly", Currency: "usd", Active: true, Recurring: month, BillingScheme: "tiered", TiersMode: "graduated",
			Tiers: []stripe.Tier{{UpTo: 100, FlatAmount: 2000}, {UnitAmount: 5}}, Product: stripe.Product{ID: "prod_pages", Name: "Pages"}},
		{ID: "price_metered_setup", LookupKey: "metered_setup", Currency: "usd", UnitAmount: 5000, Active: true, Type: "one_time", Product: stripe.Product{ID: "prod_msetup", Name: "Setup"}},
	}
	return newUsageFixture(t, fixtureOptions{cfg: &cfg, prices: prices})
}

// checkoutMetered completes a Checkout of the plan metered for tenant A through the route.
func (f *usageFixture) checkoutMetered() string {
	f.t.Helper()
	mux := http.NewServeMux()
	f.svc.Routes(f.auth)(mux)
	tf := &tenantsFixture{fixture: f.fixture, fx: f.fx, h: httpx.Chain(mux, f.auth.Middleware())}
	session := sessionOf(f.t, tf.checkout(f.fx.AdminA, "pages_monthly"))
	if _, err := f.fake.CompleteCheckout(session); err != nil {
		f.t.Fatal(err)
	}
	f.drain()
	if e := f.entitlement(f.fx.TenantA); e.Plan != "metered" || e.Status != "active" {
		f.t.Fatalf("entitlement = %+v, want the plan metered", e)
	}
	return f.customer(f.fx.TenantA)
}

// to moves the clock of the service and the clock of the fake to t. The service
// clock moves first, so the webhook accepts the signed events of the steps. Each
// step in the tests is less than 5 minutes before t.
func (f *fixture) to(t time.Time) {
	f.t.Helper()
	f.clock.Add(t.Sub(f.clock.Now()))
	if err := f.fake.Advance(t); err != nil {
		f.t.Fatal(err)
	}
	f.drain()
}

// meteredLine returns the quantity and the amount of the line of the price.
func meteredLine(t *testing.T, inv stripe.Invoice, price string) (int64, int64) {
	t.Helper()
	for _, l := range inv.Lines {
		if l.Price == price {
			return l.Quantity, l.Amount
		}
	}
	t.Fatalf("invoice %s has no line of %s: %+v", inv.ID, price, inv.Lines)
	return 0, 0
}

// TestUsagePeriodBoundary checks ADR 0052 section 11.5: a use before the period
// end with a pass after it is on the invoice of the next period.
func TestUsagePeriodBoundary(t *testing.T) {
	f := meteredPlanFixture(t)
	customer := f.checkoutMetered()
	end := testStart.Add(30 * 24 * time.Hour)
	f.to(end.Add(-time.Minute))
	f.record(f.use(f.fx.TenantA, 150, "work:1001"))
	f.to(end.Add(time.Minute))
	f.pass()
	f.to(end.Add(30*24*time.Hour + time.Minute))
	invoices := f.fake.Invoices(customer)
	if len(invoices) != 3 {
		t.Fatalf("%d invoices, want 3", len(invoices))
	}
	if q, _ := meteredLine(t, invoices[1], "price_pages"); q != 0 {
		t.Fatalf("the invoice of the period that ended has %d units, want 0", q)
	}
	if q, amount := meteredLine(t, invoices[2], "price_pages"); q != 150 || amount != 2250 {
		t.Fatalf("the invoice of the next period has %d units and %d, want 150 and 2250", q, amount)
	}
}

// TestUsageFullFlow is the flow of ADR 0052 section 18.3.
func TestUsageFullFlow(t *testing.T) {
	f := meteredPlanFixture(t)
	customer := f.checkoutMetered()
	f.clock.Add(time.Hour)
	f.record(f.use(f.fx.TenantA, 120, "work:1001"))
	f.record(f.use(f.fx.TenantA, 60, "work:1002"))
	f.pass()
	f.to(testStart.Add(30*24*time.Hour + time.Minute))
	invoices := f.fake.Invoices(customer)
	if len(invoices) != 2 {
		t.Fatalf("%d invoices, want 2", len(invoices))
	}
	first := invoices[0]
	if len(first.Lines) != 1 || first.Lines[0].Price != "price_metered_setup" || first.Lines[0].Amount != 5000 || first.Total != 5000 {
		t.Fatalf("first invoice = %+v, want the setup line of 5000", first)
	}
	// 180 units: 100 included units with the flat amount 2000, then 80 units of 5.
	if q, amount := meteredLine(t, invoices[1], "price_pages"); q != 180 || amount != 2400 || invoices[1].Total != 2400 {
		t.Fatalf("second invoice = %+v, want 180 units and 2400", invoices[1])
	}
}

// TestUsageFailedSend checks ADR 0052 section 11.7.
func TestUsageFailedSend(t *testing.T) {
	f := newUsageFixture(t, fixtureOptions{}, "exports", usageMeter)
	a, b := f.fx.TenantA, f.fx.TenantB
	if a > b {
		t.Fatalf("tenant A %d is after tenant B %d", a, b)
	}
	f.live(a)
	f.live(b)
	for _, tenant := range []int64{a, b} {
		for _, m := range []string{"exports", usageMeter} {
			u := f.use(tenant, 2, "work:1001")
			u.Meter = m
			f.record(u)
		}
	}
	f.fake.FailNext("/v1/billing/meter_events", 500, "false")
	err := f.svc.ReportUsage(t.Context())
	if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("tenant %d", a)) || !strings.Contains(err.Error(), `"exports"`) || !strings.Contains(err.Error(), "\nTry: ") {
		t.Fatalf("pass = %v, want the tenant, the meter, and a Try line", err)
	}
	if got := f.totals(a, usageMeter); got.reported != 0 || got.pending != 0 {
		t.Fatalf("the pass went on for tenant A: %+v", got)
	}
	for _, m := range []string{"exports", usageMeter} {
		if got := f.totals(b, m); got.reported != 2 {
			t.Fatalf("tenant B, meter %s: %+v, want reported 2", m, got)
		}
	}
	f.pass()
	for _, m := range []string{"exports", usageMeter} {
		if got := f.totals(a, m); got.reported != 2 {
			t.Fatalf("tenant A, meter %s after the retry: %+v", m, got)
		}
	}
	if n := len(f.fake.MeterEvents()); n != 4 {
		t.Fatalf("the fake counts %d events, want 4", n)
	}
	// The job fails with the pass.
	f.fake.FailNext("/v1/billing/meter_events", 500, "false")
	f.record(f.use(a, 1, "work:1002"))
	if _, err := f.svc.reportUsage(t.Context()); err == nil {
		t.Fatal("the job did not fail")
	}
}

// TestUsagePassWithNoAPIKeys checks ADR 0052 section 11.1: a pass with no API key store does the meters of the app.
func TestUsagePassWithNoAPIKeys(t *testing.T) {
	f := newUsageFixture(t, fixtureOptions{})
	a := f.fx.TenantA
	f.live(a)
	svc, err := New(f.pool, f.svc.cfg, f.client, WithPublicOrigin(testOrigin), WithClock(f.clock.Now), WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.RecordUsage(t.Context(), f.use(a, 3, "work:1001")); err != nil {
		t.Fatal(err)
	}
	if err := svc.ReportUsage(t.Context()); err != nil {
		t.Fatalf("pass with no API key store = %v", err)
	}
	if got := f.appEvents(); len(got) != 1 || got[0].Value != 3 {
		t.Fatalf("events = %+v", got)
	}
}

// TestRegisterAppMeters checks the first paragraph of ADR 0052 section 11.
func TestRegisterAppMeters(t *testing.T) {
	f := newFixture(t, fixtureOptions{})
	quiet := WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil)))
	plain := Config{DefaultPlan: "free", Plans: []Plan{{Name: "free"}}}
	meters := plain
	meters.Meters = []string{usageMeter}
	for name, tc := range map[string]struct {
		cfg  Config
		want []string
	}{
		"meters and no API key store": {meters, []string{"billing.report_usage", "billing.sync_customer"}},
		"neither":                     {plain, []string{"billing.sync_customer"}},
	} {
		t.Run(name, func(t *testing.T) {
			svc, err := New(f.pool, tc.cfg, f.client, WithPublicOrigin(testOrigin), quiet)
			if err != nil {
				t.Fatal(err)
			}
			w, err := jobs.NewWorker(f.pool)
			if err != nil {
				t.Fatal(err)
			}
			svc.Register(w)
			if got := w.Kinds(); !slices.Equal(got, tc.want) {
				t.Fatalf("kinds = %v, want %v", got, tc.want)
			}
		})
	}
}
