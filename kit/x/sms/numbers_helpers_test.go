package sms_test

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stopyellingatme/spinup/kit/x/sms"
)

// The numbers of the orders. They are from the range that is reserved for fiction.
const (
	ord1 = "+15555550141"
	ord2 = "+15555550142"
	ord3 = "+15555550143"
)

// testInbound is the inbound address of the tests.
const testInbound = "https://hooks.example.test/webhooks/test_sms"

// buyCall is one call of BuyNumber.
type buyCall struct{ number, inbound, tag string }

// numbersFake is a NumberProvider of the test. It keeps the numbers of a
// synthetic account, records each call, and returns what the test programs. It
// uses no vendor package.
type numbersFake struct {
	mu       sync.Mutex
	owned    map[string]sms.OwnedNumber
	buys     []buyCall
	finds    int
	searches []sms.NumberSearch
	released []string
	// buyErrs are the next results of BuyNumber. A nil entry is a success.
	buyErrs []error
	// findErrs are the next errors of FindNumber.
	findErrs []error
	// releaseErrs are the next errors of ReleaseNumber.
	releaseErrs []error
	// panicBuy makes BuyNumber panic: the settle never calls it (ADR 0054 section 1.2).
	panicBuy bool
	// buyHook runs at the start of BuyNumber, and findHook runs after FindNumber read its result.
	buyHook  func()
	findHook func(found bool)
	n        int
}

func newNumbersFake() *numbersFake { return &numbersFake{owned: map[string]sms.OwnedNumber{}} }

func (p *numbersFake) SearchNumbers(_ context.Context, q sms.NumberSearch) ([]sms.AvailableNumber, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.searches = append(p.searches, q)
	return []sms.AvailableNumber{{Number: ord1, Country: q.Country, SMS: true}}, nil
}

func (p *numbersFake) BuyNumber(_ context.Context, number, inbound, tag string) (sms.OwnedNumber, error) {
	p.mu.Lock()
	if p.panicBuy {
		p.mu.Unlock()
		panic("BuyNumber called in a test that must not buy")
	}
	p.buys = append(p.buys, buyCall{number, inbound, tag})
	hook := p.buyHook
	var err error
	if len(p.buyErrs) > 0 {
		err, p.buyErrs = p.buyErrs[0], p.buyErrs[1:]
	}
	p.mu.Unlock()
	if hook != nil {
		hook()
	}
	if err != nil {
		return sms.OwnedNumber{}, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.n++
	o := sms.OwnedNumber{ProviderID: fmt.Sprintf("PN%d", p.n), Number: number, Tag: tag, InboundURL: inbound}
	p.owned[number] = o
	return o, nil
}

func (p *numbersFake) FindNumber(_ context.Context, number string) (sms.OwnedNumber, error) {
	p.mu.Lock()
	p.finds++
	var err error
	if len(p.findErrs) > 0 {
		err, p.findErrs = p.findErrs[0], p.findErrs[1:]
	}
	o, ok := p.owned[number]
	hook := p.findHook
	p.mu.Unlock()
	if hook != nil {
		hook(err == nil && ok)
	}
	switch {
	case err != nil:
		return sms.OwnedNumber{}, err
	case !ok:
		return sms.OwnedNumber{}, sms.ErrNumberNotOwned
	}
	return o, nil
}

func (p *numbersFake) ReleaseNumber(_ context.Context, providerID string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.releaseErrs) > 0 {
		var err error
		err, p.releaseErrs = p.releaseErrs[0], p.releaseErrs[1:]
		if err != nil {
			return err
		}
	}
	for k, o := range p.owned {
		if o.ProviderID == providerID {
			delete(p.owned, k)
		}
	}
	p.released = append(p.released, providerID)
	return nil
}

// own puts a number into the account, as a purchase of a person or a late purchase of the vendor.
func (p *numbersFake) own(o sms.OwnedNumber) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.owned[o.Number] = o
}

func (p *numbersFake) set(fn func(p *numbersFake)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	fn(p)
}

func (p *numbersFake) buyCalls() []buyCall {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]buyCall(nil), p.buys...)
}

func (p *numbersFake) findCalls() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.finds
}

func (p *numbersFake) releases() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.released...)
}

// guardedFake is a numbersFake that implements PurchaseGuard.
type guardedFake struct {
	*numbersFake
	mu  sync.Mutex
	err error
}

func (g *guardedFake) CanBuy() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.err
}

func (g *guardedFake) allow() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.err = nil
}

// gate blocks a hook until the test opens it.
type gate struct {
	entered chan struct{}
	open    chan struct{}
	once    sync.Once
}

func newGate() *gate { return &gate{entered: make(chan struct{}), open: make(chan struct{})} }

// wait is the hook: the first call signals and blocks, each later call passes.
func (g *gate) wait() {
	first := false
	g.once.Do(func() { first = true })
	if !first {
		return
	}
	close(g.entered)
	<-g.open
}

func (g *gate) await(t *testing.T) {
	t.Helper()
	select {
	case <-g.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("the hook did not run")
	}
}

func (g *gate) release() { close(g.open) }

// orders is the fixture of the number orders: the fixture of the texts with a numbersFake.
type orders struct {
	*fixture
	nums *numbersFake
}

// newOrders builds the fixture with WithNumbers and the inbound address of the tests.
func newOrders(t *testing.T, opts ...sms.Option) *orders {
	t.Helper()
	nums := newNumbersFake()
	return newOrdersWith(t, nums, nums, opts...)
}

func newOrdersWith(t *testing.T, nums *numbersFake, p sms.NumberProvider, opts ...sms.Option) *orders {
	t.Helper()
	f := newFixture(t, append([]sms.Option{sms.WithNumbers(p)}, opts...)...)
	if err := f.svc.UseInboundURL(testInbound); err != nil {
		t.Fatal(err)
	}
	return &orders{fixture: f, nums: nums}
}

// buy calls BuyNumber and fails the test on an error.
func (f *orders) buy(tenantID int64, number, key string) sms.NumberOrder {
	f.t.Helper()
	o, err := f.svc.BuyNumber(f.t.Context(), tenantID, number, key)
	if err != nil {
		f.t.Fatalf("BuyNumber: %v", err)
	}
	return o
}

// unknownOrder makes an order that the purchase left unknown: the vendor gave no answer.
func (f *orders) unknownOrder(tenantID int64, number, key string) sms.NumberOrder {
	f.t.Helper()
	f.nums.set(func(p *numbersFake) { p.buyErrs = append(p.buyErrs, &sms.BuyError{Code: "timeout"}) })
	o := f.buy(tenantID, number, key)
	if o.Status != sms.OrderUnknown {
		f.t.Fatalf("order = %+v, want unknown", o)
	}
	return o
}

// lateMatch puts the number of the order into the account with the tag and the address of the order.
func (f *orders) lateMatch(o sms.NumberOrder, providerID string) {
	f.t.Helper()
	r := f.row(o.ID)
	f.nums.own(sms.OwnedNumber{ProviderID: providerID, Number: o.Number, Tag: r.ClaimTag, InboundURL: r.InboundURL})
}

// noBuy makes each later BuyNumber call panic.
func (f *orders) noBuy() { f.nums.set(func(p *numbersFake) { p.panicBuy = true }) }

// orderRow is one row of sms_number_orders, as the tests read it.
type orderRow struct {
	ID         int64
	TenantID   int64
	Number     string
	Status     string
	Code       string
	ProviderID string
	ClaimTag   string
	InboundURL string
	SentAt     *time.Time
	AlertedAt  *time.Time
	// RoutedAt is calls_routed_at.
	RoutedAt  *time.Time
	CreatedAt time.Time
	UpdatedAt time.Time
}

func (f *orders) row(id int64) orderRow {
	f.t.Helper()
	var r orderRow
	if err := f.pool.QueryRow(f.t.Context(), `SELECT id, tenant_id, number, status, code, provider_id, claim_tag, inbound_url, sent_at, alerted_at, calls_routed_at, created_at, updated_at
FROM sms_number_orders WHERE id = $1`, id).Scan(&r.ID, &r.TenantID, &r.Number, &r.Status, &r.Code, &r.ProviderID, &r.ClaimTag,
		&r.InboundURL, &r.SentAt, &r.AlertedAt, &r.RoutedAt, &r.CreatedAt, &r.UpdatedAt); err != nil {
		f.t.Fatalf("read order %d: %v", id, err)
	}
	return r
}

// text is the row as one string, for a comparison of two reads.
func (r orderRow) text() string {
	at := func(t *time.Time) string {
		if t == nil {
			return "-"
		}
		return t.UTC().Format(time.RFC3339Nano)
	}
	return fmt.Sprintf("%d %d %s %s %q %q %s %s %s %s %s %s %s", r.ID, r.TenantID, r.Number, r.Status, r.Code, r.ProviderID, r.ClaimTag,
		r.InboundURL, at(r.SentAt), at(r.AlertedAt), at(r.RoutedAt), at(&r.CreatedAt), at(&r.UpdatedAt))
}

// sameRow fails the test when the order row differs from before.
func (f *orders) sameRow(id int64, before orderRow, what string) {
	f.t.Helper()
	if got := f.row(id).text(); got != before.text() {
		f.t.Fatalf("%s changed the row:\n got %s\nwant %s", what, got, before.text())
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

func (f *orders) wantStatus(id int64, status, code string) orderRow {
	f.t.Helper()
	r := f.row(id)
	if r.Status != status || r.Code != code {
		f.t.Fatalf("order %d = %s %q, want %s %q", id, r.Status, r.Code, status, code)
	}
	return r
}

// insertStarted inserts a started order directly, as a process that stopped after step 2 or step 4.
func (f *orders) insertStarted(tenantID int64, number, key string, sent bool) int64 {
	f.t.Helper()
	now := f.clock.Now()
	var sentAt *time.Time
	if sent {
		sentAt = &now
	}
	var id int64
	if err := f.pool.QueryRow(f.t.Context(), `INSERT INTO sms_number_orders (tenant_id, key, number, status, claim_tag, inbound_url, sent_at, created_at, updated_at)
VALUES ($1, $2, $3, 'started', 'order-' || md5($2), $4, $5, $6, $6) RETURNING id`, tenantID, key, number, testInbound, sentAt, now).Scan(&id); err != nil {
		f.t.Fatal(err)
	}
	return id
}

func (f *orders) settle() error {
	f.t.Helper()
	return f.svc.SettleOrders(f.t.Context())
}

func (f *orders) mustSettle() {
	f.t.Helper()
	if err := f.settle(); err != nil {
		f.t.Fatalf("SettleOrders: %v", err)
	}
}

// heldBy returns the tenant of the number in sms_numbers, or 0.
func (f *orders) heldBy(number string) int64 {
	f.t.Helper()
	var id int64
	_ = f.pool.QueryRow(f.t.Context(), `SELECT tenant_id FROM sms_numbers WHERE number = $1`, number).Scan(&id)
	return id
}

// errorLines returns the log lines with the level error that hold text.
func (f *orders) errorLines(text string) []string {
	var out []string
	for line := range strings.SplitSeq(f.logs.String(), "\n") {
		if strings.Contains(line, "level=ERROR") && strings.Contains(line, text) {
			out = append(out, line)
		}
	}
	return out
}

var errTransport = errors.New("synthetic transport failure")
