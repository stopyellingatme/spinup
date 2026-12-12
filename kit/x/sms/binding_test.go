package sms_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/stopyellingatme/spinup/kit/testkit"
	"github.com/stopyellingatme/spinup/kit/x/sms"
	"github.com/stopyellingatme/spinup/kit/x/sms/smstest"
	"github.com/stopyellingatme/spinup/kit/x/webhooks"
	"github.com/stopyellingatme/spinup/kit/x/webhooks/webhookstest"
)

// TestBindingStop checks the flow of ADR 0050 sections 6.4, 6.5, and 15.4.
func TestBindingStop(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := t.Context()
	f.optIn(f.A, person1, "f1")
	committed := -1
	h := f.newHooks(func(context.Context, pgx.Tx, int64, sms.Inbound) error {
		// A read on another connection sees the ledger row, so it is committed before handle.
		committed = f.count(`SELECT count(*) FROM sms_consent WHERE tenant_id = $1 AND number = $2 AND kind = 'stop'`, f.A, person1)
		return nil
	})
	in := reply("SM0001", person1, numA1, " Stop ")
	id := h.post(in)
	if id == 0 {
		t.Fatal("the post stored no event")
	}
	h.run()
	if s := h.status(id); s != "done" {
		t.Fatalf("event status = %s, want done", s)
	}
	if committed != 1 {
		t.Fatalf("handle saw %d stop rows, want 1 committed row", committed)
	}
	list := f.ledger(f.A, person1)
	last := list[len(list)-1]
	if len(list) != 2 || last.Kind != "stop" || last.Source != "inbound" || last.SourceRef != "SM0001" || !last.At.Equal(h.receivedAt(id)) {
		t.Fatalf("ledger = %+v, want the stop of the reply with the arrival time", list)
	}
	calls := h.handled()
	if len(calls) != 1 || calls[0].tenantID != f.A || calls[0].in.Keyword != sms.KeywordStop || calls[0].in.ID != "SM0001" {
		t.Fatalf("handle calls = %+v", calls)
	}

	// A second copy of the event makes no second row, and neither does a replay.
	h.post(in)
	h.run()
	if err := h.m.Replay(ctx, id, true); err != nil {
		t.Fatal(err)
	}
	h.run()
	if n := f.count(`SELECT count(*) FROM sms_consent WHERE kind = 'stop'`); n != 1 {
		t.Fatalf("the ledger holds %d stop rows, want 1", n)
	}
	if len(h.handled()) != 2 {
		t.Fatalf("handle ran %d times, want 2 (the first run and the replay)", len(h.handled()))
	}

	// A stop holds for each number of the tenant (6.5).
	for _, from := range []string{numA1, numA2} {
		m := msg("k-" + from)
		m.From = from
		_, err := f.send(f.A, m)
		wantIs(t, err, sms.ErrNoConsent)
	}
	if f.requests() != 0 {
		t.Fatalf("the sender got %d requests, want 0", f.requests())
	}

	// A reply to a number of no tenant is unresolved.
	other := h.post(reply("SM0002", person1, numFree, "STOP"))
	h.run()
	if s := h.status(other); s != "unresolved" {
		t.Fatalf("a reply to a free number: status %s, want unresolved", s)
	}

	// A binding needs a receiver.
	svc, err := sms.New(f.pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = svc.Binding(nil)
	wantTry(t, err)
}

// TestBindingHandleFails checks that a stop holds when handle fails each time (6.4),
// and that each try keeps one row of the key table (7.5).
func TestBindingHandleFails(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.optIn(f.A, person1, "f1")
	exec(t, f.pool, `CREATE TABLE app_replies (body text NOT NULL)`)
	h := f.newHooks(func(ctx context.Context, tx pgx.Tx, _ int64, _ sms.Inbound) error {
		if _, err := tx.Exec(ctx, `INSERT INTO app_replies VALUES ('synthetic')`); err != nil {
			return err
		}
		return errors.New("synthetic handle failure")
	}, webhooks.WithMaxAttempts(3))
	id := h.post(reply("SM0001", person1, numA1, "STOP"))
	keyRow := func() {
		t.Helper()
		var n int
		var owner int64
		if err := f.pool.QueryRow(t.Context(), `SELECT count(*), max(event_id) FROM sms_inbound_keys`).Scan(&n, &owner); err != nil {
			t.Fatal(err)
		}
		if n != 1 || owner != id {
			t.Fatalf("the key table holds %d rows with the event %d, want 1 row with the event %d", n, owner, id)
		}
	}
	h.run()
	if n := f.count(`SELECT count(*) FROM sms_consent WHERE kind = 'stop'`); n != 1 {
		t.Fatalf("after the first try the ledger holds %d stop rows, want 1", n)
	}
	keyRow()
	h.run()
	keyRow()
	h.run()
	keyRow()
	if s := h.status(id); s != "failed" {
		t.Fatalf("event status = %s, want failed", s)
	}
	if len(h.handled()) != 3 {
		t.Fatalf("handle ran %d times, want 3", len(h.handled()))
	}
	if n := f.count(`SELECT count(*) FROM sms_consent WHERE kind = 'stop'`); n != 1 {
		t.Fatalf("the ledger holds %d stop rows, want 1", n)
	}
	if st := f.state(f.A, person1); st.Allowed {
		t.Fatal("the failed handle removed the stop")
	}
	for _, from := range []string{numA1, numA2} {
		m := msg("k-" + from)
		m.From = from
		_, err := f.send(f.A, m)
		wantIs(t, err, sms.ErrNoConsent)
	}
	if f.requests() != 0 {
		t.Fatalf("the sender got %d requests, want 0", f.requests())
	}
	if n := f.count(`SELECT count(*) FROM app_replies`); n != 0 {
		t.Fatalf("the rows of the failed handle stayed: %d", n)
	}
}

// TestLateStart checks the order rule of ADR 0050 section 6.7.
func TestLateStart(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	h := f.newHooks(nil)
	starts := func(number string) int {
		return f.count(`SELECT count(*) FROM sms_consent WHERE tenant_id = $1 AND number = $2 AND kind = 'start'`, f.A, number)
	}

	// A START arrives, then a STOP. The event of the STOP runs first.
	f.optIn(f.A, person1, "f1")
	start := h.post(reply("SM-start-1", person1, numA1, "START"))
	f.clock.Add(time.Minute)
	stop := h.post(reply("SM-stop-1", person1, numA1, "STOP"))
	h.runOnly(stop)
	h.run()
	if s := h.status(start); s != "done" {
		t.Fatalf("the late start: status %s, want done", s)
	}
	if starts(person1) != 0 {
		t.Fatal("the late START added a row")
	}
	if f.state(f.A, person1).Allowed {
		t.Fatal("the late START opened the number")
	}
	var line string
	for l := range strings.SplitSeq(f.logs.String(), "\n") {
		if strings.Contains(l, "late_start") {
			if line != "" {
				t.Fatalf("two log lines hold late_start:\n%s\n%s", line, l)
			}
			line = l
		}
	}
	if line == "" || strings.Contains(line, person1[2:]) {
		t.Fatalf("the late_start line = %q, want one line with no number", line)
	}
	calls := h.handled()
	if len(calls) != 2 || calls[1].in.Keyword != sms.KeywordStart {
		t.Fatalf("handle calls = %+v, want the stop and then the start", calls)
	}

	// A START that arrives after the STOP opens the number.
	f.clock.Add(time.Minute)
	h.post(reply("SM-start-2", person1, numA1, "START"))
	h.run()
	if starts(person1) != 1 || !f.state(f.A, person1).Allowed {
		t.Fatal("a START after the STOP did not open the number")
	}

	// A START whose event has the same time as the stop row adds no row.
	f.optIn(f.A, person2, "f2")
	stop = h.post(reply("SM-stop-3", person2, numA1, "STOP"))
	h.post(reply("SM-start-3", person2, numA1, "start"))
	h.runOnly(stop)
	h.run()
	if starts(person2) != 0 || f.state(f.A, person2).Allowed {
		t.Fatal("a START with the time of the STOP opened the number")
	}

	// An older START after an OptOut of the app adds no row.
	f.optIn(f.A, person3, "f3")
	h.post(reply("SM-start-4", person3, numA1, "START"))
	f.clock.Add(time.Minute)
	f.optOut(f.A, person3, "c3")
	h.run()
	if starts(person3) != 0 || f.state(f.A, person3).Allowed {
		t.Fatal("a START that is older than the OptOut opened the number")
	}
}

// TestMovedNumberAfterTenantRemoval checks ADR 0050 section 7.5: a copy of an
// old reply of a removed tenant writes nothing in the next tenant.
func TestMovedNumberAfterTenantRemoval(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	h := f.newHooks(nil)
	in := reply("SM0001", person1, numA1, "START")
	id := h.post(in)
	h.run()
	if s := h.status(id); s != "done" || !f.state(f.A, person1).Allowed {
		t.Fatalf("the first reply: status %s", s)
	}
	exec(t, f.pool, `DELETE FROM tenants WHERE id = $1`, f.A)
	if n := f.count(`SELECT count(*) FROM webhook_events WHERE id = $1`, id); n != 0 {
		t.Fatal("the delete of the tenant kept its event")
	}
	if n := f.count(`SELECT count(*) FROM sms_inbound_keys WHERE event_key = 'SM0001' AND event_id = $1`, id); n != 1 {
		t.Fatal("the delete of the tenant removed the key row")
	}
	f.clock.Add(time.Minute)
	f.setNumber(f.B, numA1)
	copyID := h.post(in)
	if copyID == 0 {
		t.Fatal("the copy made no event")
	}
	h.run()
	if s := h.status(copyID); s != "unresolved" {
		t.Fatalf("the copy: status %s, want unresolved", s)
	}
	if len(f.ledger(f.B, person1)) != 0 || f.state(f.B, person1).Allowed {
		t.Fatal("the copy wrote consent in tenant B")
	}
	if len(h.handled()) != 1 {
		t.Fatalf("handle ran %d times, want 1", len(h.handled()))
	}
}

// TestMovedNumberAllocation checks ADR 0050 section 7.4: a reply resolves only
// to the allocation that was active when it arrived.
func TestMovedNumberAllocation(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := t.Context()
	h := f.newHooks(nil)
	early := h.post(reply("SM0001", person2, numA1, "START"))
	f.clock.Add(time.Minute)
	if err := f.svc.RemoveNumber(ctx, f.pool, f.A, numA1); err != nil {
		t.Fatal(err)
	}
	f.clock.Add(time.Minute)
	f.setNumber(f.B, numA1)
	check := func(when string) {
		t.Helper()
		if s := h.status(early); s != "unresolved" {
			t.Fatalf("%s: the early reply has the status %s, want unresolved", when, s)
		}
		if len(f.ledger(f.A, person2)) != 0 || len(f.ledger(f.B, person2)) != 0 {
			t.Fatalf("%s: the early reply wrote a ledger row", when)
		}
		if len(h.handled()) != 0 {
			t.Fatalf("%s: handle ran", when)
		}
	}
	h.run()
	check("the first run")
	if err := h.m.Replay(ctx, early, false); err != nil {
		t.Fatal(err)
	}
	h.run()
	check("the replay")

	f.clock.Add(time.Minute)
	late := h.post(reply("SM0002", person2, numA1, "START"))
	h.run()
	if s := h.status(late); s != "done" {
		t.Fatalf("the late reply: status %s, want done", s)
	}
	if !f.state(f.B, person2).Allowed || len(f.ledger(f.A, person2)) != 0 {
		t.Fatal("the late reply does not belong to tenant B")
	}
	if calls := h.handled(); len(calls) != 1 || calls[0].tenantID != f.B {
		t.Fatalf("handle calls = %+v, want one call in tenant B", calls)
	}
}

// TestReplyDuringBlockedTransfer checks REV-M4c2 finding 1 (ADR 0050 section
// 7.4). Tenant A ends the allocation of a number in a transaction that is still
// open: with RemoveNumber, or with the removal of the tenant. Tenant B gives the
// number to itself and waits for that transaction. A reply arrives while B
// waits. After both commit, the reply belongs to no allocation: the start of
// the allocation of B is the time after the wait, not before it.
func TestReplyDuringBlockedTransfer(t *testing.T) {
	t.Parallel()
	for name, end := range map[string]func(*fixture, pgx.Tx) error{
		"RemoveNumber": func(f *fixture, tx pgx.Tx) error { return f.svc.RemoveNumber(f.t.Context(), tx, f.A, numA1) },
		"the removal of the tenant": func(f *fixture, tx pgx.Tx) error {
			_, err := tx.Exec(f.t.Context(), `DELETE FROM tenants WHERE id = $1`, f.A)
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			ctx := t.Context()
			h := f.newHooks(nil)
			tx, err := f.pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
			if err := end(f, tx); err != nil {
				t.Fatal(err)
			}
			f.clock.Add(time.Minute)
			done := make(chan error, 1)
			go func() { done <- f.svc.SetNumber(ctx, f.pool, f.B, numA1) }()
			waitForLock(t, f.pool)
			f.clock.Add(time.Minute)
			id := h.post(reply("SM0001", person1, numA1, "START"))
			f.clock.Add(time.Minute)
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			h.run()
			if s := h.status(id); s != "unresolved" {
				t.Fatalf("the reply during the transfer has the status %s, want unresolved", s)
			}
			if len(f.ledger(f.B, person1)) != 0 || len(f.ledger(f.A, person1)) != 0 || len(h.handled()) != 0 {
				t.Fatal("the reply during the transfer wrote consent or ran handle")
			}
			// A reply after the transfer belongs to tenant B.
			f.clock.Add(time.Minute)
			late := h.post(reply("SM0002", person1, numA1, "START"))
			h.run()
			if s := h.status(late); s != "done" || !f.state(f.B, person1).Allowed {
				t.Fatalf("the reply after the transfer: status %s, want done with consent in tenant B", s)
			}
		})
	}
}

// waitForLock waits until a session of the database of pool waits for a lock.
func waitForLock(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if count(t, pool, `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'`) > 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("no session waits for a lock after 10s")
}

// TestPoolSize checks REV-M4c2 finding 2 and REV-M4c45 finding 4. The binding
// takes a second connection while the event holds one, so New refuses a pool of
// one. With a pool of two, two stop replies that arrive at once both reach the
// ledger: two events that run at the same time each hold one connection, so
// each resolver waits for a connection until the context of its try ends. The
// try fails, and the retry of the webhooks module commits the row (4.4).
func TestPoolSize(t *testing.T) {
	t.Parallel()
	cfg, err := pgxpool.ParseConfig("postgres://nobody@127.0.0.1:1/none?connect_timeout=1")
	if err != nil {
		t.Fatal(err)
	}
	cfg.MaxConns = 1
	one, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(one.Close)
	_, err = sms.New(one, nil)
	wantTry(t, err)
	if !strings.Contains(err.Error(), "2") || strings.Contains(err.Error(), "1") {
		t.Fatalf("the error %q does not name the minimum of two connections, or it repeats the value of the pool", err)
	}

	base := smsDB(t)
	cfg, err = pgxpool.ParseConfig(testkit.URL(t, base))
	if err != nil {
		t.Fatal(err)
	}
	cfg.MaxConns = 2
	two, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(two.Close)
	gate := &gatedReceiver{Receiver: smstest.NewReceiver(testSource, testSecret)}
	f := newFixtureOn(t, two, sms.WithReceiver(gate))
	f.optIn(f.A, person1, "form-1")
	f.optIn(f.A, person2, "form-2")
	h := f.newHooks(nil, webhooks.WithMaxAttempts(10))
	var wg sync.WaitGroup
	codes := make([]int, 2)
	for i, from := range []string{person1, person2} {
		wg.Go(func() {
			w := webhookstest.Post(t, h.m, testSource, testSecret, smstest.Payload(reply(fmt.Sprintf("SM000%d", i+1), from, numA1, "STOP")))
			codes[i] = w.Code
		})
	}
	wg.Wait()
	if codes[0] != 204 || codes[1] != 204 {
		t.Fatalf("the posts answered %v, want 204 and 204", codes)
	}
	rows, err := f.pool.Query(t.Context(), `SELECT id FROM webhook_events ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil || len(ids) != 2 {
		t.Fatalf("the store has the events %v (%v), want 2", ids, err)
	}

	// work runs one try of the event id with a context that ends after timeout.
	work := func(id int64, timeout time.Duration) (bool, string) {
		ctx, cancel := context.WithTimeout(t.Context(), timeout)
		defer cancel()
		tb := &boundedTB{T: t, ctx: ctx}
		worked := webhookstest.RunOnly(tb, h.m, id)
		return worked, tb.failure()
	}

	// Round 1: both events run at the same time. The gate holds each parse of
	// the resolver until both tries hold a connection, so the pool is full and
	// neither resolver gets its second connection before its context ends.
	gate.arm(2)
	worked := make([]bool, 2)
	failures := make([]string, 2)
	for i, id := range ids {
		wg.Go(func() { worked[i], failures[i] = work(id, time.Second) })
	}
	wg.Wait()
	gate.arm(0)
	if !gate.met() {
		t.Fatal("the two tries did not reach the resolver at the same time, so the test does not show the contention")
	}
	for i, id := range ids {
		if !worked[i] || failures[i] != "" {
			t.Fatalf("the try of the event %d: worked %v, failure %q", id, worked[i], failures[i])
		}
		var attempts int
		if err := f.pool.QueryRow(t.Context(), `SELECT attempts FROM webhook_events WHERE id = $1`, id).Scan(&attempts); err != nil {
			t.Fatal(err)
		}
		if st := h.status(id); st != "pending" || attempts != 1 {
			t.Fatalf("after the first round the event %d is %s with %d attempts, want pending with 1", id, st, attempts)
		}
	}
	if n := f.count(`SELECT count(*) FROM sms_consent WHERE kind = 'stop'`); n != 0 {
		t.Fatalf("the ledger has %d stop rows after the failed round, want 0", n)
	}

	// The retries: the job of each event runs again after a delay, so the tries
	// do not start at the same time.
	for range 3 {
		for _, id := range ids {
			if h.status(id) != "pending" {
				continue
			}
			if _, failure := work(id, 10*time.Second); failure != "" {
				t.Fatalf("the retry of the event %d: %s", id, failure)
			}
		}
	}
	for _, id := range ids {
		if st := h.status(id); st != "done" {
			t.Fatalf("the event %d is %s after the retries, want done", id, st)
		}
	}
	for _, p := range []string{person1, person2} {
		if f.state(f.A, p).Allowed {
			t.Fatal("a stop reply did not reach the ledger")
		}
	}
	if n := f.count(`SELECT count(*) FROM sms_consent WHERE kind = 'stop' AND source = 'inbound'`); n != 2 {
		t.Fatalf("the ledger has %d stop rows, want 2", n)
	}
}

// gatedReceiver is a test receiver whose parse can wait for other parse calls.
// The resolver parses the payload while its try holds the event row and one connection.
type gatedReceiver struct {
	sms.Receiver
	mu      sync.Mutex
	want    int
	arrived int
	open    chan struct{}
	reached bool
}

// arm makes the next n calls of ParseInbound wait until n calls arrived. Zero turns the gate off.
func (g *gatedReceiver) arm(n int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.want, g.arrived, g.open = n, 0, make(chan struct{})
	if n > 0 {
		g.reached = false
	}
}

// met reports whether the last armed gate opened because each call arrived.
func (g *gatedReceiver) met() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.reached
}

func (g *gatedReceiver) ParseInbound(payload []byte) (sms.Inbound, error) {
	g.mu.Lock()
	open := g.open
	wait := g.arrived < g.want
	if wait {
		g.arrived++
		if g.arrived == g.want {
			g.reached = true
			close(open)
		}
	}
	g.mu.Unlock()
	if wait {
		// The wait is bounded, so a missing call cannot hang the test: met then reports false.
		select {
		case <-open:
		case <-time.After(10 * time.Second):
		}
	}
	return g.Receiver.ParseInbound(payload)
}

// boundedTB gives webhookstest.RunOnly a context that ends, and records a
// failure in place of a stop of the test, so a goroutine can call it.
type boundedTB struct {
	*testing.T
	ctx context.Context
	mu  sync.Mutex
	msg string
}

func (b *boundedTB) Context() context.Context { return b.ctx }

func (b *boundedTB) Fatalf(format string, args ...any) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.msg = fmt.Sprintf(format, args...)
}

func (b *boundedTB) failure() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.msg
}
