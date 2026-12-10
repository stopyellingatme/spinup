package sms_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stopyellingatme/spinup/kit/x/sms"
)

// More numbers of the orders, from the range that is reserved for fiction.
const (
	ord4 = "+15555550144"
	ord5 = "+15555550145"
	ord6 = "+15555550146"
	ord7 = "+15555550147"
	ord8 = "+15555550148"
)

// routerFake is a numbersFake that also implements CallRouter. It records each
// RouteCalls call and each ReleaseNumber call, and it returns what the test programs.
type routerFake struct {
	*numbersFake
	mu     sync.Mutex
	routes []string
	// routeErrs are the next errors of RouteCalls.
	routeErrs []error
	// onRoute runs at the start of RouteCalls, and onRelease runs at the start of ReleaseNumber.
	onRoute   func(providerID string)
	onRelease func(providerID string)
}

func newRouterFake() *routerFake { return &routerFake{numbersFake: newNumbersFake()} }

func (r *routerFake) RouteCalls(_ context.Context, providerID string) error {
	r.mu.Lock()
	r.routes = append(r.routes, providerID)
	hook := r.onRoute
	var err error
	if len(r.routeErrs) > 0 {
		err, r.routeErrs = r.routeErrs[0], r.routeErrs[1:]
	}
	r.mu.Unlock()
	if hook != nil {
		hook(providerID)
	}
	return err
}

func (r *routerFake) ReleaseNumber(ctx context.Context, providerID string) error {
	r.mu.Lock()
	hook := r.onRelease
	r.mu.Unlock()
	if hook != nil {
		hook(providerID)
	}
	return r.numbersFake.ReleaseNumber(ctx, providerID)
}

func (r *routerFake) routeCalls() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.routes...)
}

func (r *routerFake) setRouter(fn func(r *routerFake)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	fn(r)
}

// calls is the fixture of the hand-over: the fixture of the orders with a routerFake.
type calls struct {
	*orders
	router *routerFake
}

func newCalls(t *testing.T) *calls {
	t.Helper()
	r := newRouterFake()
	return &calls{orders: newOrdersWith(t, r.numbersFake, r, sms.WithMaxNumbers(10)), router: r}
}

// routedAt returns calls_routed_at of the order, or nil.
func (f *orders) routedAt(id int64) *time.Time {
	f.t.Helper()
	var at *time.Time
	if err := f.pool.QueryRow(f.t.Context(), `SELECT calls_routed_at FROM sms_number_orders WHERE id = $1`, id).Scan(&at); err != nil {
		f.t.Fatalf("read order %d: %v", id, err)
	}
	return at
}

// route calls RouteCalls and fails the test on an error.
func (f *calls) route(tenantID int64, number string) {
	f.t.Helper()
	if err := f.svc.RouteCalls(f.t.Context(), tenantID, number); err != nil {
		f.t.Fatalf("RouteCalls: %v", err)
	}
}

// TestRouteCalls checks ADR 0054 section 11.4 for a bought order.
func TestRouteCalls(t *testing.T) {
	t.Parallel()
	f := newCalls(t)
	o := f.buy(f.A, ord1, "setup-1")
	if o.Status != sms.OrderBought || !o.CallsRoutedAt.IsZero() {
		t.Fatalf("order = %+v, want bought with no routed calls", o)
	}
	f.route(f.A, ord1)
	if got := f.router.routeCalls(); len(got) != 1 || got[0] != o.ProviderID {
		t.Fatalf("RouteCalls calls = %v, want one call with %s", got, o.ProviderID)
	}
	first := f.routedAt(o.ID)
	if first == nil || !first.Equal(testStart) {
		t.Fatalf("calls_routed_at = %v, want %s", first, testStart)
	}
	// A second call is one more call, and the column keeps its value.
	f.clock.Add(time.Minute)
	f.route(f.A, ord1)
	if got := f.router.routeCalls(); len(got) != 2 || got[1] != o.ProviderID {
		t.Fatalf("RouteCalls calls = %v, want two calls with %s", got, o.ProviderID)
	}
	if again := f.routedAt(o.ID); again == nil || !again.Equal(*first) {
		t.Fatalf("calls_routed_at after the second call = %v, want %s", again, first)
	}
	list, err := f.svc.NumberOrders(t.Context(), f.pool, f.A)
	if err != nil || len(list) != 1 || !list[0].CallsRoutedAt.Equal(testStart) {
		t.Fatalf("NumberOrders = %+v, %v, want CallsRoutedAt %s", list, err, testStart)
	}
}

// TestRouteCallsRefused checks the cases of ADR 0054 section 11.4 that are an error:
// no write and no call.
func TestRouteCallsRefused(t *testing.T) {
	t.Parallel()
	f := newCalls(t)
	ctx := t.Context()
	f.buy(f.B, ord2, "other-tenant")
	started := f.insertStarted(f.A, ord3, "started", true)
	unknown := f.unknownOrder(f.A, ord4, "unknown")
	f.nums.set(func(p *numbersFake) { p.buyErrs = []error{&sms.BuyError{Refused: true, Code: "refused"}} })
	failed := f.buy(f.A, ord5, "failed")
	if failed.Status != sms.OrderFailed {
		t.Fatalf("order = %+v, want failed", failed)
	}
	f.buy(f.A, ord6, "releasing")
	f.nums.set(func(p *numbersFake) { p.releaseErrs = []error{errTransport} })
	wantTry(t, f.svc.ReleaseNumber(ctx, f.A, ord6))
	releasing := f.wantStatus(f.orderOf(f.A, ord6), "releasing", "")
	released := f.buy(f.A, ord7, "released")
	if err := f.svc.ReleaseNumber(ctx, f.A, ord7); err != nil {
		t.Fatal(err)
	}
	f.noBuy()

	before := map[int64]orderRow{}
	for _, id := range []int64{f.orderOf(f.B, ord2), started, unknown.ID, failed.ID, releasing.ID, released.ID} {
		before[id] = f.row(id)
	}
	for _, c := range []struct {
		name   string
		number string
		want   string
	}{
		{"a number with no order", ord8, "no bought order"},
		{"a number of SetNumber", numA1, "SetNumber"},
		{"an order of another tenant", ord2, "no bought order"},
		{"a started order", ord3, "started"},
		{"an unknown order", ord4, "unknown"},
		{"a failed order", ord5, "failed"},
		{"a releasing order", ord6, "releasing"},
		{"a released order", ord7, "released"},
	} {
		err := f.svc.RouteCalls(ctx, f.A, c.number)
		wantTry(t, err)
		if errors.Is(err, sms.ErrCallsNotConfigured) || !strings.Contains(err.Error(), c.want) {
			t.Fatalf("%s: error %q, want the words %q", c.name, err, c.want)
		}
		if strings.Contains(err.Error(), c.number) {
			t.Fatalf("%s: the error holds the number: %q", c.name, err)
		}
	}
	if got := f.router.routeCalls(); len(got) != 0 {
		t.Fatalf("RouteCalls calls = %v, want none", got)
	}
	for id, r := range before {
		f.sameRow(id, r, "RouteCalls")
		if at := f.routedAt(id); at != nil {
			t.Fatalf("order %d has calls_routed_at %s, want none", id, at)
		}
	}
	// A value that is not valid is an error with no read.
	wantTry(t, f.svc.RouteCalls(ctx, 0, ord1))
	wantTry(t, f.svc.RouteCalls(ctx, f.A, "5555550141"))
}

// orderOf returns the ID of the newest order of the tenant for the number.
func (f *orders) orderOf(tenantID int64, number string) int64 {
	f.t.Helper()
	var id int64
	if err := f.pool.QueryRow(f.t.Context(), `SELECT id FROM sms_number_orders WHERE tenant_id = $1 AND number = $2 ORDER BY id DESC LIMIT 1`,
		tenantID, number).Scan(&id); err != nil {
		f.t.Fatalf("read the order of the number: %v", err)
	}
	return id
}

// TestRouteCallsNotConfigured checks ADR 0054 section 11.4: a provider that is no
// CallRouter, and a CallRouter with no trunk.
func TestRouteCallsNotConfigured(t *testing.T) {
	t.Parallel()
	t.Run("no CallRouter", func(t *testing.T) {
		t.Parallel()
		f := newOrders(t)
		o := f.buy(f.A, ord1, "setup-1")
		before := f.row(o.ID)
		wantIs(t, f.svc.RouteCalls(t.Context(), f.A, ord1), sms.ErrCallsNotConfigured)
		f.sameRow(o.ID, before, "RouteCalls")
		if at := f.routedAt(o.ID); at != nil {
			t.Fatalf("calls_routed_at = %s, want none", at)
		}
	})
	t.Run("no trunk", func(t *testing.T) {
		t.Parallel()
		f := newCalls(t)
		o := f.buy(f.A, ord1, "setup-1")
		f.router.setRouter(func(r *routerFake) {
			r.routeErrs = []error{fmt.Errorf("adapter: %w.\nTry: set the trunk", sms.ErrCallsNotConfigured)}
		})
		err := f.svc.RouteCalls(t.Context(), f.A, ord1)
		wantIs(t, err, sms.ErrCallsNotConfigured)
		if got := f.router.routeCalls(); len(got) != 1 {
			t.Fatalf("RouteCalls calls = %v, want one", got)
		}
		// No request reached the vendor, so the order shows no routed calls.
		if at := f.routedAt(o.ID); at != nil {
			t.Fatalf("calls_routed_at = %s, want none after a provider with no trunk", at)
		}
		// A routed order keeps its value after a later call with no trunk.
		f.route(f.A, ord1)
		f.router.setRouter(func(r *routerFake) { r.routeErrs = []error{sms.ErrCallsNotConfigured} })
		wantIs(t, f.svc.RouteCalls(t.Context(), f.A, ord1), sms.ErrCallsNotConfigured)
		if at := f.routedAt(o.ID); at == nil {
			t.Fatal("the call with no trunk removed the value of an order with routed calls")
		}
	})
}

// TestRouteCallsStoresFirst checks ADR 0054 section 11.4: the column has its value
// before the call, and a failed call keeps it.
func TestRouteCallsStoresFirst(t *testing.T) {
	t.Parallel()
	f := newCalls(t)
	o := f.buy(f.A, ord1, "setup-1")
	var atCall *time.Time
	f.router.setRouter(func(r *routerFake) {
		r.routeErrs = []error{errTransport}
		r.onRoute = func(string) { atCall = f.routedAt(o.ID) }
	})
	err := f.svc.RouteCalls(t.Context(), f.A, ord1)
	wantTry(t, err)
	if !errors.Is(err, errTransport) || errors.Is(err, sms.ErrCallsNotConfigured) {
		t.Fatalf("error %v, want the cause of the provider", err)
	}
	if strings.Contains(err.Error(), errTransport.Error()) {
		t.Fatalf("the error holds the text of the cause: %q", err)
	}
	if atCall == nil {
		t.Fatal("calls_routed_at had no value during the call")
	}
	if at := f.routedAt(o.ID); at == nil || !at.Equal(*atCall) {
		t.Fatalf("calls_routed_at after the failed call = %v, want %s", at, atCall)
	}
}

// event is one step of a release, with the state of the order at that step.
type event struct {
	what, status string
	held         int64
}

// TestReleaseRoutedCalls checks ADR 0054 section 11.6: the function runs after the
// first commit and before the release at the vendor.
func TestReleaseRoutedCalls(t *testing.T) {
	t.Parallel()
	f := newCalls(t)
	o := f.buy(f.A, ord1, "setup-1")
	f.route(f.A, ord1)
	var (
		mu     sync.Mutex
		events []event
	)
	record := func(what string) {
		r := f.row(o.ID)
		mu.Lock()
		defer mu.Unlock()
		events = append(events, event{what, r.Status, f.heldBy(ord1)})
	}
	var gotTenant int64
	var gotNumber string
	f.svc.BeforeRelease(func(_ context.Context, tenantID int64, number string) error {
		gotTenant, gotNumber = tenantID, number
		record("before release")
		return nil
	})
	f.router.setRouter(func(r *routerFake) { r.onRelease = func(string) { record("vendor release") } })
	if err := f.svc.ReleaseNumber(t.Context(), f.A, ord1); err != nil {
		t.Fatal(err)
	}
	want := []event{{"before release", "releasing", 0}, {"vendor release", "releasing", 0}}
	if fmt.Sprint(events) != fmt.Sprint(want) {
		t.Fatalf("events = %v, want %v", events, want)
	}
	if gotTenant != f.A || gotNumber != ord1 {
		t.Fatalf("the function got the tenant %d and the number %q, want %d and %q", gotTenant, gotNumber, f.A, ord1)
	}
	f.wantStatus(o.ID, "released", "")
	if got := f.nums.releases(); len(got) != 1 || got[0] != o.ProviderID {
		t.Fatalf("releases = %v, want %s", got, o.ProviderID)
	}
}

// TestReleaseRoutedCallsFails checks ADR 0054 section 11.6: an error of the function
// stops the release, and the worker job runs the function again.
func TestReleaseRoutedCallsFails(t *testing.T) {
	t.Parallel()
	f := newCalls(t)
	o := f.buy(f.A, ord1, "setup-1")
	f.route(f.A, ord1)
	errForget := errors.New("synthetic failure of the function")
	var (
		mu   sync.Mutex
		runs int
		fail = true
	)
	f.svc.BeforeRelease(func(context.Context, int64, string) error {
		mu.Lock()
		defer mu.Unlock()
		runs++
		if fail {
			return errForget
		}
		return nil
	})
	err := f.svc.ReleaseNumber(t.Context(), f.A, ord1)
	wantTry(t, err)
	if !errors.Is(err, errForget) {
		t.Fatalf("error %v, want the error of the function", err)
	}
	f.wantStatus(o.ID, "releasing", "")
	if got := f.nums.releases(); len(got) != 0 {
		t.Fatalf("releases = %v, want none after an error of the function", got)
	}
	mu.Lock()
	fail = false
	mu.Unlock()
	f.noBuy()
	f.clock.Add(3 * time.Minute)
	f.mustSettle()
	f.wantStatus(o.ID, "released", "")
	if runs != 2 {
		t.Fatalf("the function ran %d times, want 2", runs)
	}
	if got := f.nums.releases(); len(got) != 1 || got[0] != o.ProviderID {
		t.Fatalf("releases = %v, want %s", got, o.ProviderID)
	}
}

// TestReleaseRoutedCallsNoFunction checks ADR 0054 section 11.6 for a process with no function.
func TestReleaseRoutedCallsNoFunction(t *testing.T) {
	t.Parallel()
	f := newCalls(t)
	ctx := t.Context()
	o := f.buy(f.A, ord1, "setup-1")
	f.route(f.A, ord1)
	before := f.row(o.ID)
	err := f.svc.ReleaseNumber(ctx, f.A, ord1)
	wantTry(t, err)
	if !strings.Contains(err.Error(), "BeforeRelease") {
		t.Fatalf("error %q does not name BeforeRelease", err)
	}
	f.sameRow(o.ID, before, "ReleaseNumber")
	if f.heldBy(ord1) != f.A {
		t.Fatal("the refused release removed the row of sms_numbers")
	}
	if _, err := f.svc.ReleaseTenantNumbers(ctx, f.A); err == nil {
		t.Fatal("ReleaseTenantNumbers released an order with routed calls and no function")
	}
	f.sameRow(o.ID, before, "ReleaseTenantNumbers")

	// A releasing order with routed calls: the worker does not touch it and writes one error line in each run.
	other := f.buy(f.A, ord2, "setup-2")
	f.nums.set(func(p *numbersFake) { p.releaseErrs = []error{errTransport} })
	wantTry(t, f.svc.ReleaseNumber(ctx, f.A, ord2))
	exec(t, f.pool, `UPDATE sms_number_orders SET calls_routed_at = updated_at WHERE id = $1`, other.ID)
	stuck := f.wantStatus(other.ID, "releasing", "")
	wantTry(t, f.svc.ReleaseNumber(ctx, f.A, ord2))
	f.noBuy()
	f.clock.Add(3 * time.Minute)
	for run := 1; run <= 2; run++ {
		f.mustSettle()
		f.sameRow(other.ID, stuck, "the worker job")
		if lines := f.errorLines(fmt.Sprintf("order %d", other.ID)); len(lines) != run {
			t.Fatalf("after run %d the log has %d error lines of the order, want %d:\n%s", run, len(lines), run, f.logs)
		}
	}
	if got := f.nums.releases(); len(got) != 0 {
		t.Fatalf("releases = %v, want none", got)
	}
}

// TestReleaseNoRoutedCalls checks that the function does not run for an order with no routed calls.
func TestReleaseNoRoutedCalls(t *testing.T) {
	t.Parallel()
	f := newCalls(t)
	o := f.buy(f.A, ord1, "setup-1")
	runs := 0
	f.svc.BeforeRelease(func(context.Context, int64, string) error { runs++; return nil })
	if err := f.svc.ReleaseNumber(t.Context(), f.A, ord1); err != nil {
		t.Fatal(err)
	}
	if runs != 0 {
		t.Fatalf("the function ran %d times, want none", runs)
	}
	f.wantStatus(o.ID, "released", "")

	// A service with no function releases an order with no routed calls as before.
	g := newCalls(t)
	p := g.buy(g.A, ord1, "setup-1")
	if err := g.svc.ReleaseNumber(t.Context(), g.A, ord1); err != nil {
		t.Fatal(err)
	}
	g.wantStatus(p.ID, "released", "")
}

// TestReleaseTenantNumbersRoutedCalls checks that ReleaseTenantNumbers runs the
// function for each order with routed calls (ADR 0054 section 11.6).
func TestReleaseTenantNumbersRoutedCalls(t *testing.T) {
	t.Parallel()
	f := newCalls(t)
	f.buy(f.A, ord1, "k1")
	f.buy(f.A, ord2, "k2")
	f.buy(f.A, ord3, "k3")
	f.route(f.A, ord1)
	f.route(f.A, ord3)
	var (
		mu  sync.Mutex
		got []string
	)
	f.svc.BeforeRelease(func(_ context.Context, tenantID int64, number string) error {
		mu.Lock()
		defer mu.Unlock()
		got = append(got, fmt.Sprintf("%d %s", tenantID, number))
		return nil
	})
	f.noBuy()
	n, err := f.svc.ReleaseTenantNumbers(t.Context(), f.A)
	if err != nil || n != 3 {
		t.Fatalf("ReleaseTenantNumbers = %d, %v, want 3", n, err)
	}
	want := []string{fmt.Sprintf("%d %s", f.A, ord1), fmt.Sprintf("%d %s", f.A, ord3)}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("the function ran for %v, want %v", got, want)
	}
	if len(f.nums.releases()) != 3 {
		t.Fatalf("releases = %v, want 3", f.nums.releases())
	}
}
