package sms_test

import (
	"errors"
	"io"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stopyellingatme/spinup/kit/auth"
	"github.com/stopyellingatme/spinup/kit/auth/authtest"
	"github.com/stopyellingatme/spinup/kit/jobs"
	"github.com/stopyellingatme/spinup/kit/x/sms"
)

// TestBuyNumberSameKey checks ADR 0054 section 1.1: one key makes one purchase request.
func TestBuyNumberSameKey(t *testing.T) {
	t.Parallel()
	f := newOrders(t)
	first := f.buy(f.A, ord1, "setup-1")
	if first.Status != sms.OrderBought || first.ProviderID != "PN1" || first.TenantID != f.A || first.Number != ord1 || first.Key != "setup-1" {
		t.Fatalf("first = %+v, want bought with PN1", first)
	}
	second := f.buy(f.A, ord1, "setup-1")
	if second.ID != first.ID || second.Status != sms.OrderBought {
		t.Fatalf("second = %+v, want the order %d", second, first.ID)
	}
	if n := len(f.nums.buyCalls()); n != 1 {
		t.Fatalf("%d purchase calls, want 1", n)
	}
	if f.heldBy(ord1) != f.A {
		t.Fatal("sms_numbers has no row of tenant A for the bought number")
	}
}

// TestBuyNumberKeyReused checks a key with another number.
func TestBuyNumberKeyReused(t *testing.T) {
	t.Parallel()
	f := newOrders(t, sms.WithMaxNumbers(5))
	f.buy(f.A, ord1, "setup-1")
	_, err := f.svc.BuyNumber(t.Context(), f.A, ord2, "setup-1")
	wantIs(t, err, sms.ErrOrderKeyReused)
	if n := len(f.nums.buyCalls()); n != 1 {
		t.Fatalf("%d purchase calls, want 1", n)
	}
	if n := f.count(`SELECT count(*) FROM sms_number_orders`); n != 1 {
		t.Fatalf("%d order rows, want 1", n)
	}
}

// TestBuyNumberFailedKey checks ADR 0054 section 3.5: a failed order uses up its key.
func TestBuyNumberFailedKey(t *testing.T) {
	t.Parallel()
	f := newOrders(t)
	f.nums.set(func(p *numbersFake) { p.buyErrs = []error{&sms.BuyError{Refused: true, Code: "number_taken"}} })
	first := f.buy(f.A, ord1, "setup-1")
	if first.Status != sms.OrderFailed || first.Code != "number_taken" {
		t.Fatalf("first = %+v, want failed with number_taken", first)
	}
	again := f.buy(f.A, ord1, "setup-1")
	if again.ID != first.ID || again.Status != sms.OrderFailed {
		t.Fatalf("again = %+v, want the failed order", again)
	}
	if n := len(f.nums.buyCalls()); n != 1 {
		t.Fatalf("%d purchase calls, want 1", n)
	}
}

// TestBuyNumberConcurrent checks two goroutines with one key.
func TestBuyNumberConcurrent(t *testing.T) {
	t.Parallel()
	f := newOrders(t)
	const n = 8
	ids := make([]int64, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			o, err := f.svc.BuyNumber(t.Context(), f.A, ord1, "setup-1")
			ids[i], errs[i] = o.ID, err
		})
	}
	wg.Wait()
	for i := range n {
		if errs[i] != nil || ids[i] != ids[0] {
			t.Fatalf("call %d = %d, %v, want the order %d", i, ids[i], errs[i], ids[0])
		}
	}
	if c := len(f.nums.buyCalls()); c != 1 {
		t.Fatalf("%d purchase calls, want 1", c)
	}
	// A second call while the purchase runs returns the started order.
	g := newGate()
	f.nums.set(func(p *numbersFake) { p.buyHook = g.wait })
	done := make(chan sms.NumberOrder, 1)
	go func() {
		o, _ := f.svc.BuyNumber(t.Context(), f.B, ord2, "setup-b")
		done <- o
	}()
	g.await(t)
	o := f.buy(f.B, ord2, "setup-b")
	if o.Status != sms.OrderStarted {
		t.Fatalf("the second call = %+v, want started", o)
	}
	g.release()
	if o := <-done; o.Status != sms.OrderBought {
		t.Fatalf("the first call = %+v, want bought", o)
	}
	if c := len(f.nums.buyCalls()); c != 2 {
		t.Fatalf("%d purchase calls, want 2", c)
	}
}

// TestBuyNumberTwoTenants checks the index of ADR 0054 section 6.1.
func TestBuyNumberTwoTenants(t *testing.T) {
	t.Parallel()
	f := newOrders(t)
	f.unknownOrder(f.A, ord1, "setup-a")
	_, err := f.svc.BuyNumber(t.Context(), f.B, ord1, "setup-b")
	wantTry(t, err)
	if !strings.Contains(err.Error(), "another live number order holds the number") {
		t.Fatalf("error %v, want the index error", err)
	}
	if n := f.count(`SELECT count(*) FROM sms_number_orders WHERE number = $1`, ord1); n != 1 {
		t.Fatalf("%d orders for the number, want 1", n)
	}
	if n := len(f.nums.buyCalls()); n != 1 {
		t.Fatalf("%d purchase calls, want 1", n)
	}
	// Two tenants at the same moment: one order.
	g := newOrders(t)
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i, tenant := range []int64{g.A, g.B} {
		wg.Go(func() { _, errs[i] = g.svc.BuyNumber(t.Context(), tenant, ord2, "setup") })
	}
	wg.Wait()
	if (errs[0] == nil) == (errs[1] == nil) {
		t.Fatalf("errors = %v, want one success and one failure", errs)
	}
	for _, err := range errs {
		if err != nil {
			wantTry(t, err)
		}
	}
	if n := g.count(`SELECT count(*) FROM sms_number_orders`); n != 1 {
		t.Fatalf("%d orders, want 1", n)
	}
}

// TestBuyNumberMax checks the maximum of ADR 0054 section 5.6.
func TestBuyNumberMax(t *testing.T) {
	t.Parallel()
	f := newOrders(t)
	f.unknownOrder(f.A, ord1, "setup-1")
	_, err := f.svc.BuyNumber(t.Context(), f.A, ord2, "setup-2")
	wantTry(t, err)
	if !strings.Contains(err.Error(), "the maximum is 1") {
		t.Fatalf("error %v, want the maximum", err)
	}
	if n := len(f.nums.buyCalls()); n != 1 {
		t.Fatalf("%d purchase calls, want 1", n)
	}
	if n := f.count(`SELECT count(*) FROM sms_number_orders WHERE tenant_id = $1`, f.A); n != 1 {
		t.Fatalf("%d orders, want 1", n)
	}
	// A bought order counts too, and another tenant has its own maximum.
	f.buy(f.B, ord3, "setup-b")
	if _, err := f.svc.BuyNumber(t.Context(), f.B, ord2, "setup-b2"); err == nil {
		t.Fatal("a second order of tenant B passed")
	}

	g := newOrders(t, sms.WithMaxNumbers(2))
	g.unknownOrder(g.A, ord1, "setup-1")
	if o := g.buy(g.A, ord2, "setup-2"); o.Status != sms.OrderBought {
		t.Fatalf("the second order = %+v, want bought", o)
	}
	if _, err := g.svc.BuyNumber(t.Context(), g.A, ord3, "setup-3"); err == nil {
		t.Fatal("a third order passed with WithMaxNumbers(2)")
	}
}

// TestBuyNumberPreRead checks step 3 of ADR 0054 section 3.2.
func TestBuyNumberPreRead(t *testing.T) {
	t.Parallel()
	f := newOrders(t, sms.WithMaxNumbers(5))
	f.nums.own(sms.OwnedNumber{ProviderID: "PNold", Number: ord1})
	o := f.buy(f.A, ord1, "setup-1")
	if o.Status != sms.OrderFailed || o.Code != "already_owned" {
		t.Fatalf("order = %+v, want failed with already_owned", o)
	}
	f.nums.set(func(p *numbersFake) { p.findErrs = []error{errTransport} })
	o = f.buy(f.A, ord2, "setup-2")
	if o.Status != sms.OrderFailed || o.Code != "precheck_failed" {
		t.Fatalf("order = %+v, want failed with precheck_failed", o)
	}
	if n := len(f.nums.buyCalls()); n != 0 {
		t.Fatalf("%d purchase calls, want none", n)
	}
	if r := f.row(o.ID); r.SentAt != nil {
		t.Fatalf("the order has sent_at %v, want none", r.SentAt)
	}
}

// TestBuyNumberHeldNumber checks step 2 of ADR 0054 section 3.2: a number of sms_numbers.
func TestBuyNumberHeldNumber(t *testing.T) {
	t.Parallel()
	f := newOrders(t)
	for _, tenant := range []int64{f.A, f.B} {
		_, err := f.svc.BuyNumber(t.Context(), tenant, numA1, "setup-1")
		wantTry(t, err)
		if !strings.Contains(err.Error(), "holds the number already") {
			t.Fatalf("error %v, want the held number", err)
		}
	}
	if n := f.count(`SELECT count(*) FROM sms_number_orders`); n != 0 {
		t.Fatalf("%d order rows, want none", n)
	}
	if n := len(f.nums.buyCalls()) + f.nums.findCalls(); n != 0 {
		t.Fatalf("%d calls, want none", n)
	}
}

// TestBuyNumberClaimTag checks ADR 0054 section 3.11.
func TestBuyNumberClaimTag(t *testing.T) {
	t.Parallel()
	f := newOrders(t)
	a := f.buy(f.A, ord1, "setup-a")
	b := f.buy(f.B, ord2, "setup-b")
	calls := f.nums.buyCalls()
	if len(calls) != 2 {
		t.Fatalf("%d purchase calls, want 2", len(calls))
	}
	tag := regexp.MustCompile(`^order-[0-9a-f]{32}$`)
	for i, o := range []sms.NumberOrder{a, b} {
		r := f.row(o.ID)
		if calls[i].inbound != testInbound || r.InboundURL != testInbound {
			t.Errorf("order %d: inbound %q, row %q, want %q", o.ID, calls[i].inbound, r.InboundURL, testInbound)
		}
		if calls[i].tag != r.ClaimTag || !tag.MatchString(r.ClaimTag) {
			t.Errorf("order %d: tag %q, row %q, want the claim tag of the row", o.ID, calls[i].tag, r.ClaimTag)
		}
		if calls[i].number != o.Number {
			t.Errorf("order %d: the purchase got another number", o.ID)
		}
	}
	if calls[0].tag == calls[1].tag {
		t.Fatal("two orders have one tag")
	}
}

// TestBuyNumberResult checks step 6 of ADR 0054 section 3.2.
func TestBuyNumberResult(t *testing.T) {
	t.Parallel()
	f := newOrders(t, sms.WithMaxNumbers(5))
	f.nums.set(func(p *numbersFake) {
		p.buyErrs = []error{&sms.BuyError{Refused: true, Code: "21422"}, &sms.BuyError{Code: "timeout"}, errTransport, &sms.BuyError{Refused: true, Code: "Bad Code"}}
	})
	for _, c := range []struct {
		number string
		status sms.OrderStatus
		code   string
	}{
		{ord1, sms.OrderFailed, "21422"},
		{ord2, sms.OrderUnknown, "timeout"},
		{ord3, sms.OrderUnknown, "adapter_error"},
		{"+15555550144", sms.OrderFailed, "invalid_code"},
	} {
		o := f.buy(f.A, c.number, "key-"+c.number)
		if o.Status != c.status || o.Code != c.code {
			t.Errorf("order = %+v, want %s with %s", o, c.status, c.code)
		}
	}
}

// TestOrderSentAt checks ADR 0054 sections 3.2 step 4 and 4.1.
func TestOrderSentAt(t *testing.T) {
	t.Parallel()
	t.Run("no sent_at", func(t *testing.T) {
		t.Parallel()
		f := newOrders(t)
		f.noBuy()
		id := f.insertStarted(f.A, ord1, "setup-1", false)
		before := f.row(id)
		f.clock.Add(time.Minute)
		o := f.buy(f.A, ord1, "setup-1")
		if o.Status != sms.OrderStarted {
			t.Fatalf("at one minute: %+v, want started", o)
		}
		f.sameRow(id, before, "BuyNumber at one minute")
		f.mustSettle()
		f.sameRow(id, before, "the worker at one minute")
		f.clock.Add(2 * time.Minute)
		o = f.buy(f.A, ord1, "setup-1")
		if o.Status != sms.OrderFailed || o.Code != "not_sent" {
			t.Fatalf("at three minutes: %+v, want failed with not_sent", o)
		}
		if n := f.nums.findCalls(); n != 0 {
			t.Fatalf("%d reads, want none", n)
		}
	})
	t.Run("a step 4 after the settle", func(t *testing.T) {
		t.Parallel()
		f := newOrders(t)
		f.noBuy()
		g := newGate()
		f.nums.set(func(p *numbersFake) { p.findHook = func(bool) { g.wait() } })
		done := make(chan sms.NumberOrder, 1)
		go func() {
			o, err := f.svc.BuyNumber(t.Context(), f.A, ord1, "setup-1")
			if err != nil {
				t.Error(err)
			}
			done <- o
		}()
		g.await(t)
		f.clock.Add(3 * time.Minute)
		f.mustSettle()
		var id int64
		if err := f.pool.QueryRow(t.Context(), `SELECT id FROM sms_number_orders`).Scan(&id); err != nil {
			t.Fatal(err)
		}
		before := f.wantStatus(id, "failed", "not_sent")
		g.release()
		if o := <-done; o.Status != sms.OrderFailed || o.Code != "not_sent" {
			t.Fatalf("BuyNumber = %+v, want the failed order", o)
		}
		f.sameRow(id, before, "step 4 after the settle")
	})
	t.Run("sent_at", func(t *testing.T) {
		t.Parallel()
		f := newOrders(t)
		f.noBuy()
		id := f.insertStarted(f.A, ord1, "setup-1", true)
		f.clock.Add(time.Minute)
		f.mustSettle()
		f.wantStatus(id, "started", "")
		f.clock.Add(2 * time.Minute)
		// The read after the change fails, so the code of the change stays.
		f.nums.set(func(p *numbersFake) { p.findErrs = []error{errTransport} })
		if err := f.settle(); err == nil {
			t.Fatal("the settle with a failed read passed")
		}
		f.wantStatus(id, "unknown", "no_answer")
	})
}

// TestSettleRead checks each row of the table of ADR 0054 section 4.2.
func TestSettleRead(t *testing.T) {
	t.Parallel()
	t.Run("a match", func(t *testing.T) {
		t.Parallel()
		f := newOrders(t)
		o := f.unknownOrder(f.A, ord1, "setup-1")
		f.noBuy()
		f.lateMatch(o, "PN77")
		f.mustSettle()
		r := f.wantStatus(o.ID, "bought", "")
		if r.ProviderID != "PN77" || f.heldBy(ord1) != f.A {
			t.Fatalf("order = %+v, held by %d, want PN77 and tenant A", r, f.heldBy(ord1))
		}
	})
	for name, change := range map[string]func(*sms.OwnedNumber){
		"another tag":     func(n *sms.OwnedNumber) { n.Tag = "order-00000000000000000000000000000000" },
		"another address": func(n *sms.OwnedNumber) { n.InboundURL = "https://other.example.test/hooks" },
		"no tag":          func(n *sms.OwnedNumber) { n.Tag = "" },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newOrders(t)
			o := f.unknownOrder(f.A, ord1, "setup-1")
			f.noBuy()
			r := f.row(o.ID)
			owned := sms.OwnedNumber{ProviderID: "PN5", Number: ord1, Tag: r.ClaimTag, InboundURL: r.InboundURL}
			change(&owned)
			f.nums.own(owned)
			f.mustSettle()
			f.wantStatus(o.ID, "unknown", "claim_mismatch")
			if f.heldBy(ord1) != 0 {
				t.Fatal("a mismatch made a row of sms_numbers")
			}
		})
	}
	t.Run("an empty read", func(t *testing.T) {
		t.Parallel()
		f := newOrders(t)
		o := f.unknownOrder(f.A, ord1, "setup-1")
		f.noBuy()
		for range 10 {
			f.clock.Add(24 * time.Hour)
			f.mustSettle()
			f.wantStatus(o.ID, "unknown", "not_found_yet")
		}
		if got := f.buy(f.A, ord1, "setup-1"); got.Status != sms.OrderUnknown {
			t.Fatalf("BuyNumber = %+v, want unknown", got)
		}
	})
	t.Run("a failed read", func(t *testing.T) {
		t.Parallel()
		f := newOrders(t)
		o := f.unknownOrder(f.A, ord1, "setup-1")
		f.noBuy()
		before := f.row(o.ID)
		f.clock.Add(time.Hour)
		f.nums.set(func(p *numbersFake) { p.findErrs = []error{errors.New("synthetic " + ord1)} })
		_, err := f.svc.BuyNumber(t.Context(), f.A, ord1, "setup-1")
		wantTry(t, err)
		if !strings.Contains(err.Error(), "order "+itoa(o.ID)) || strings.Contains(err.Error(), "5555550141") {
			t.Fatalf("error %q, want the order ID and no number", err)
		}
		f.sameRow(o.ID, before, "a failed read")
	})
}

// TestSettleLateMatch checks an empty read and then a read with a match: the vendor ended its work late.
func TestSettleLateMatch(t *testing.T) {
	t.Parallel()
	f := newOrders(t)
	o := f.unknownOrder(f.A, ord1, "setup-1")
	f.noBuy()
	f.mustSettle()
	f.wantStatus(o.ID, "unknown", "not_found_yet")
	f.lateMatch(o, "PN9")
	if got := f.buy(f.A, ord1, "setup-1"); got.Status != sms.OrderBought || got.ProviderID != "PN9" {
		t.Fatalf("BuyNumber = %+v, want bought", got)
	}
	if f.heldBy(ord1) != f.A {
		t.Fatal("the number has no row of tenant A")
	}
}

// TestUnknownKeepsReservation checks ADR 0054 section 4.3.
func TestUnknownKeepsReservation(t *testing.T) {
	t.Parallel()
	f := newOrders(t)
	f.unknownOrder(f.A, ord1, "setup-1")
	f.clock.Add(30 * 24 * time.Hour)
	f.mustSettle()
	if _, err := f.svc.BuyNumber(t.Context(), f.A, ord2, "setup-2"); err == nil {
		t.Fatal("tenant A ordered a second number with an unknown order")
	}
	if _, err := f.svc.BuyNumber(t.Context(), f.B, ord1, "setup-b"); err == nil {
		t.Fatal("tenant B ordered the number of an unknown order")
	}
	if n := len(f.nums.buyCalls()); n != 1 {
		t.Fatalf("%d purchase calls, want 1", n)
	}
}

// TestOrderAlert checks ADR 0054 section 4.6.
func TestOrderAlert(t *testing.T) {
	t.Parallel()
	f := newOrders(t)
	o := f.unknownOrder(f.A, ord1, "setup-1")
	f.noBuy()
	text := `sms numbers fail ` + itoa(o.ID)
	step := func(d time.Duration, want int) {
		t.Helper()
		f.clock.Add(d)
		f.mustSettle()
		lines := f.errorLines(text)
		if len(lines) != want {
			t.Fatalf("%d alert lines, want %d:\n%s", len(lines), want, f.logs.String())
		}
		for _, l := range lines {
			if !strings.Contains(l, "Try: ") || !strings.Contains(l, "order_id="+itoa(o.ID)) || !strings.Contains(l, "tenant_id="+itoa(f.A)) {
				t.Fatalf("the alert line %q lacks the order, the tenant, or the Try: line", l)
			}
		}
	}
	step(59*time.Minute, 0)
	step(2*time.Minute, 1)
	step(23*time.Hour, 1)
	step(time.Hour, 2)
}

// TestFailNumberOrder checks ADR 0054 section 4.7.
func TestFailNumberOrder(t *testing.T) {
	t.Parallel()
	f := newOrders(t, sms.WithMaxNumbers(10))
	ctx := t.Context()
	empty := f.unknownOrder(f.A, ord1, "k1")
	found := f.unknownOrder(f.A, ord2, "k2")
	flagEmpty := f.unknownOrder(f.A, ord3, "k3")
	flagFound := f.unknownOrder(f.A, "+15555550144", "k4")
	failedRead := f.unknownOrder(f.A, "+15555550145", "k5")
	started := f.insertStarted(f.A, "+15555550146", "k6", true)
	bought := f.buy(f.A, "+15555550147", "k7")
	f.noBuy()
	// The tag and the address of the vendor hold phone markers (REV-M5c1 finding 1).
	const tagMarker, urlMarker = "+15555550197", "+15555550196"
	f.nums.own(sms.OwnedNumber{ProviderID: "PNx", Number: ord2, Tag: "label " + tagMarker, InboundURL: "https://console.example.test/" + urlMarker})
	f.nums.own(sms.OwnedNumber{ProviderID: "PNy", Number: "+15555550144"})

	f.clock.Add(59 * time.Minute)
	wantTry(t, f.svc.FailNumberOrder(ctx, empty.ID, false))
	f.wantStatus(empty.ID, "unknown", "timeout")
	f.clock.Add(2 * time.Minute)
	for _, id := range []int64{started, bought.ID} {
		wantTry(t, f.svc.FailNumberOrder(ctx, id, false))
	}
	f.wantStatus(started, "started", "")
	f.wantStatus(bought.ID, "bought", "")

	if err := f.svc.FailNumberOrder(ctx, empty.ID, false); err != nil {
		t.Fatal(err)
	}
	f.wantStatus(empty.ID, "failed", "closed_by_operator")
	err := f.svc.FailNumberOrder(ctx, found.ID, false)
	wantTry(t, err)
	if !strings.Contains(err.Error(), "--owned") {
		t.Fatalf("error %q, want the flag", err)
	}
	for _, marker := range []string{"5555550197", "5555550196", "console.example.test"} {
		if strings.Contains(err.Error(), marker) {
			t.Fatalf("error %q holds the value %q of the vendor", err, marker)
		}
	}
	// The command prints the tag and the address in its own output.
	out, cmdErr := f.command("numbers", "fail", itoa(found.ID))
	wantTry(t, cmdErr)
	if !strings.Contains(out, tagMarker) || !strings.Contains(out, "https://console.example.test/"+urlMarker) || strings.Contains(cmdErr.Error(), "5555550197") {
		t.Fatalf("sms numbers fail = %q, %v, want the tag and the address in the output only", out, cmdErr)
	}
	f.wantStatus(found.ID, "unknown", "timeout")
	if err := f.svc.FailNumberOrder(ctx, flagFound.ID, true); err != nil {
		t.Fatal(err)
	}
	f.wantStatus(flagFound.ID, "failed", "closed_by_operator")
	wantTry(t, f.svc.FailNumberOrder(ctx, flagEmpty.ID, true))
	f.wantStatus(flagEmpty.ID, "unknown", "timeout")
	f.nums.set(func(p *numbersFake) { p.findErrs = []error{errTransport, errTransport} })
	wantTry(t, f.svc.FailNumberOrder(ctx, failedRead.ID, false))
	wantTry(t, f.svc.FailNumberOrder(ctx, failedRead.ID, true))
	f.wantStatus(failedRead.ID, "unknown", "timeout")
	wantTry(t, f.svc.FailNumberOrder(ctx, 999999, false))

	// The command runs the same function.
	out, err = f.command("numbers", "fail", itoa(found.ID), "--owned")
	if err != nil || !strings.Contains(out, "failed (closed_by_operator)") || !strings.Contains(out, "SetNumber") {
		t.Fatalf("sms numbers fail --owned = %q, %v", out, err)
	}
	f.wantStatus(found.ID, "failed", "closed_by_operator")
	out, err = f.command("numbers", "fail", itoa(flagEmpty.ID))
	if err != nil || out != "order "+itoa(flagEmpty.ID)+": failed (closed_by_operator)\n" {
		t.Fatalf("sms numbers fail = %q, %v", out, err)
	}
	for _, args := range [][]string{
		{"numbers", "fail"},
		{"numbers", "fail", "x"},
		{"numbers", "fail", "1", "2"},
		{"numbers", "fail", itoa(bought.ID)},
		{"numbers", "fail", "--bogus", "1"},
	} {
		_, err := f.command(args...)
		wantTry(t, err)
	}
}

// TestSettleAgainstRelease checks ADR 0054 section 3.3: a write of a settle
// that read before a release changes no row.
func TestSettleAgainstRelease(t *testing.T) {
	t.Parallel()
	for _, release := range []bool{true, false} {
		name := "two settles"
		if release {
			name = "a release"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newOrders(t)
			o := f.unknownOrder(f.A, ord1, "setup-1")
			f.noBuy()
			f.lateMatch(o, "PN7")
			g := newGate()
			f.nums.set(func(p *numbersFake) {
				p.findHook = func(found bool) {
					if found {
						g.wait()
					}
				}
			})
			done := make(chan error, 1)
			go func() { done <- f.svc.SettleOrders(t.Context()) }()
			g.await(t)
			f.mustSettle()
			f.wantStatus(o.ID, "bought", "")
			want := "bought"
			if release {
				if err := f.svc.ReleaseNumber(t.Context(), f.A, ord1); err != nil {
					t.Fatal(err)
				}
				want = "released"
			}
			before := f.row(o.ID)
			g.release()
			if err := <-done; err != nil {
				t.Fatalf("the first settle: %v", err)
			}
			f.sameRow(o.ID, before, "the first settle")
			if before.Status != want {
				t.Fatalf("the order is %s, want %s", before.Status, want)
			}
			wantRows := 1
			if release {
				wantRows = 0
			}
			if n := f.count(`SELECT count(*) FROM sms_numbers WHERE number = $1`, ord1); n != wantRows {
				t.Fatalf("sms_numbers holds %d rows of the number, want %d", n, wantRows)
			}
		})
	}
}

// TestLateSuccessAnswer checks ADR 0054 section 3.4.
func TestLateSuccessAnswer(t *testing.T) {
	t.Parallel()
	for _, closed := range []bool{true, false} {
		name := "unknown"
		if closed {
			name = "failed"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newOrders(t)
			g := newGate()
			f.nums.set(func(p *numbersFake) { p.buyHook = g.wait })
			done := make(chan sms.NumberOrder, 1)
			go func() {
				o, err := f.svc.BuyNumber(t.Context(), f.A, ord1, "setup-1")
				if err != nil {
					t.Error(err)
				}
				done <- o
			}()
			g.await(t)
			f.clock.Add(3 * time.Minute)
			f.mustSettle()
			var id int64
			if err := f.pool.QueryRow(t.Context(), `SELECT id FROM sms_number_orders`).Scan(&id); err != nil {
				t.Fatal(err)
			}
			f.wantStatus(id, "unknown", "not_found_yet")
			if closed {
				f.clock.Add(time.Hour)
				if err := f.svc.FailNumberOrder(t.Context(), id, false); err != nil {
					t.Fatal(err)
				}
			}
			g.release()
			o := <-done
			if closed {
				if o.Status != sms.OrderFailed || f.heldBy(ord1) != 0 {
					t.Fatalf("order = %+v, want failed with no row of sms_numbers", o)
				}
				lines := f.errorLines("order_id=" + itoa(id))
				if len(lines) != 1 || !strings.Contains(lines[0], "Try: release the number in the console of the vendor, or give it to a tenant with SetNumber.") ||
					!strings.Contains(lines[0], "provider_id=PN1") {
					t.Fatalf("error lines = %q, want one with the Try: line", lines)
				}
				return
			}
			if o.Status != sms.OrderBought || f.heldBy(ord1) != f.A {
				t.Fatalf("order = %+v, want bought", o)
			}
		})
	}
}

// TestAllocationStart checks ADR 0054 section 3.13.
func TestAllocationStart(t *testing.T) {
	t.Parallel()
	f := newOrders(t)
	h := f.newHooks(nil)
	g := newGate()
	f.nums.set(func(p *numbersFake) { p.buyHook = g.wait })
	done := make(chan sms.NumberOrder, 1)
	go func() {
		o, err := f.svc.BuyNumber(t.Context(), f.A, ord1, "setup-1")
		if err != nil {
			t.Error(err)
		}
		done <- o
	}()
	g.await(t)
	f.clock.Add(time.Minute)
	early := h.post(reply("SM9001", person1, ord1, "Hello"))
	h.run()
	if s := h.status(early); s != "unresolved" {
		t.Fatalf("the early reply has the status %s, want unresolved", s)
	}
	g.release()
	o := <-done
	if o.Status != sms.OrderBought {
		t.Fatalf("order = %+v, want bought", o)
	}
	var start time.Time
	if err := f.pool.QueryRow(t.Context(), `SELECT created_at FROM sms_numbers WHERE number = $1`, ord1).Scan(&start); err != nil {
		t.Fatal(err)
	}
	if !start.Equal(f.row(o.ID).CreatedAt) {
		t.Fatalf("the allocation starts at %s, want the created_at %s of the order", start, f.row(o.ID).CreatedAt)
	}
	if err := h.m.Replay(t.Context(), early, false); err != nil {
		t.Fatal(err)
	}
	h.run()
	if s := h.status(early); s != "done" {
		t.Fatalf("the replay has the status %s, want done", s)
	}
	if calls := h.handled(); len(calls) != 1 || calls[0].tenantID != f.A {
		t.Fatalf("handle calls = %+v, want one call in tenant A", calls)
	}
}

// TestAllocationConflict checks ADR 0054 section 3.12: the insert of step 6 fails on the unique rule.
func TestAllocationConflict(t *testing.T) {
	t.Parallel()
	f := newOrders(t)
	g := newGate()
	f.nums.set(func(p *numbersFake) { p.buyHook = g.wait })
	done := make(chan sms.NumberOrder, 1)
	go func() {
		o, err := f.svc.BuyNumber(t.Context(), f.A, ord1, "setup-1")
		if err != nil {
			t.Error(err)
		}
		done <- o
	}()
	g.await(t)
	exec(t, f.pool, `INSERT INTO sms_numbers (number, tenant_id) VALUES ($1, $2)`, ord1, f.B)
	g.release()
	o := <-done
	if o.Status != sms.OrderUnknown || o.Code != "allocation_conflict" || o.ProviderID != "PN1" {
		t.Fatalf("order = %+v, want unknown with allocation_conflict and PN1", o)
	}
	if f.heldBy(ord1) != f.B {
		t.Fatal("the row of tenant B changed")
	}
	if len(f.errorLines("order_id="+itoa(o.ID))) != 1 {
		t.Fatalf("the log has no error line of the order:\n%s", f.logs.String())
	}
}

// TestOrderChecks checks ADR 0054 section 3.12 in SetNumber, RemoveNumber, and PurgeTenant.
func TestOrderChecks(t *testing.T) {
	t.Parallel()
	f := newOrders(t)
	ctx := t.Context()
	o := f.unknownOrder(f.A, ord1, "setup-1")
	for _, tenant := range []int64{f.A, f.B} {
		err := f.svc.SetNumber(ctx, f.pool, tenant, ord1)
		wantIs(t, err, sms.ErrNumberHasOrder)
	}
	if f.heldBy(ord1) != 0 {
		t.Fatal("SetNumber wrote a row for a number with an order")
	}
	_, err := f.svc.PurgeTenant(ctx, f.A)
	wantIs(t, err, sms.ErrNumberHasOrder)
	if !strings.Contains(err.Error(), "ReleaseTenantNumbers") {
		t.Fatalf("error %q does not name ReleaseTenantNumbers", err)
	}
	if _, err := f.svc.PurgeTenant(ctx, f.B); err != nil {
		t.Fatalf("PurgeTenant of tenant B: %v", err)
	}

	f.noBuy()
	f.lateMatch(o, "PN3")
	f.mustSettle()
	f.wantStatus(o.ID, "bought", "")
	var xmin string
	read := func() string {
		t.Helper()
		var x string
		if err := f.pool.QueryRow(ctx, `SELECT xmin::text FROM sms_numbers WHERE number = $1`, ord1).Scan(&x); err != nil {
			t.Fatal(err)
		}
		return x
	}
	xmin = read()
	if err := f.svc.SetNumber(ctx, f.pool, f.A, ord1); err != nil {
		t.Fatalf("SetNumber by the tenant of the bought number: %v", err)
	}
	if read() != xmin {
		t.Fatal("SetNumber wrote the row of the bought number")
	}
	wantIs(t, f.svc.SetNumber(ctx, f.pool, f.B, ord1), sms.ErrNumberHasOrder)
	err = f.svc.RemoveNumber(ctx, f.pool, f.A, ord1)
	wantIs(t, err, sms.ErrNumberHasOrder)
	if !strings.Contains(err.Error(), "ReleaseNumber") {
		t.Fatalf("error %q does not name ReleaseNumber", err)
	}
	// RemoveNumber in a transaction gives the same answer.
	tx, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	wantIs(t, f.svc.RemoveNumber(ctx, tx, f.A, ord1), sms.ErrNumberHasOrder)
	_ = tx.Rollback(ctx)
	if f.heldBy(ord1) != f.A {
		t.Fatal("the row of the bought number is gone")
	}

	if err := f.svc.ReleaseNumber(ctx, f.A, ord1); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.SetNumber(ctx, f.pool, f.B, ord1); err != nil {
		t.Fatalf("SetNumber after the release: %v", err)
	}
	if err := f.svc.RemoveNumber(ctx, f.pool, f.B, ord1); err != nil {
		t.Fatalf("RemoveNumber after the release: %v", err)
	}
	if _, err := f.svc.PurgeTenant(ctx, f.A); err != nil {
		t.Fatalf("PurgeTenant after the release: %v", err)
	}
	// A number with no order works as before.
	if err := f.svc.RemoveNumber(ctx, f.pool, f.A, numA1); err != nil || f.heldBy(numA1) != 0 {
		t.Fatalf("RemoveNumber of a number with no order: %v", err)
	}
}

// TestPurchaseGuard checks each case of ADR 0054 section 5.1.
func TestPurchaseGuard(t *testing.T) {
	t.Parallel()
	noRows := func(f *fixture) {
		t.Helper()
		if n := f.count(`SELECT count(*) FROM sms_number_orders`); n != 0 {
			t.Fatalf("%d order rows, want none", n)
		}
	}
	t.Run("no WithNumbers", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		_, err := f.svc.BuyNumber(t.Context(), f.A, ord1, "setup-1")
		wantIs(t, err, sms.ErrPurchaseRefused)
		noRows(f)
	})
	t.Run("no inbound address", func(t *testing.T) {
		t.Parallel()
		nums := newNumbersFake()
		f := newFixture(t, sms.WithNumbers(nums))
		_, err := f.svc.BuyNumber(t.Context(), f.A, ord1, "setup-1")
		wantIs(t, err, sms.ErrPurchaseRefused)
		if err := f.svc.UseInboundURL(testInbound); err != nil {
			t.Fatal(err)
		}
		if err := f.svc.UseInboundURL("http://hooks.example.test/x"); err == nil {
			t.Fatal("UseInboundURL took an http URL")
		}
		_, err = f.svc.BuyNumber(t.Context(), f.A, ord1, "setup-1")
		wantIs(t, err, sms.ErrPurchaseRefused)
		if n := len(nums.buyCalls()) + nums.findCalls(); n != 0 {
			t.Fatalf("%d calls, want none", n)
		}
		noRows(f)
	})
	t.Run("the adapter refuses", func(t *testing.T) {
		t.Parallel()
		g := &guardedFake{numbersFake: newNumbersFake(), err: errors.New("synthetic: the destination is not allowed")}
		f := newOrdersWith(t, g.numbersFake, g)
		_, err := f.svc.BuyNumber(t.Context(), f.A, ord1, "setup-1")
		wantIs(t, err, sms.ErrPurchaseRefused)
		if n := len(g.buyCalls()) + g.findCalls(); n != 0 {
			t.Fatalf("%d calls, want none", n)
		}
		noRows(f.fixture)
		g.allow()
		o, err := f.svc.BuyNumber(t.Context(), f.A, ord1, "setup-1")
		if err != nil || o.Status != sms.OrderBought {
			t.Fatalf("BuyNumber after the guard allows = %+v, %v, want bought", o, err)
		}
	})
}

// TestUseInboundURL checks ADR 0054 section 5.5.
func TestUseInboundURL(t *testing.T) {
	t.Parallel()
	svc, err := sms.New(lazyPool(t), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"", "/webhooks/test_sms", "hooks.example.test/x", "http://hooks.example.test/x", "http://localhost.example.test/x",
		"ftp://hooks.example.test/x", "http://10.0.0.1/x", "mailto:hooks@example.test"} {
		wantTry(t, svc.UseInboundURL(bad))
	}
	for _, good := range []string{"https://hooks.example.test/webhooks/test_sms", "http://127.0.0.1:8080/webhooks/test_sms",
		"http://127.5.0.1/x", "http://localhost:8080/x", "http://LOCALHOST./x", "http://[::1]:8080/x"} {
		if err := svc.UseInboundURL(good); err != nil {
			t.Errorf("UseInboundURL(%q): %v", good, err)
		}
	}
}

// TestReleaseNumber checks ADR 0054 sections 3.8, 3.9, and 4.8.
func TestReleaseNumber(t *testing.T) {
	t.Parallel()
	f := newOrders(t, sms.WithMaxNumbers(2))
	ctx := t.Context()
	err := f.svc.ReleaseNumber(ctx, f.A, numA1)
	wantTry(t, err)
	if !strings.Contains(err.Error(), "RemoveNumber") {
		t.Fatalf("error %q does not name RemoveNumber", err)
	}
	wantTry(t, f.svc.ReleaseNumber(ctx, f.A, ord3))

	a := f.buy(f.A, ord1, "setup-1")
	b := f.buy(f.A, ord2, "setup-2")
	if err := f.svc.ReleaseNumber(ctx, f.A, ord2); err != nil {
		t.Fatal(err)
	}
	f.wantStatus(b.ID, "released", "")
	if f.heldBy(ord2) != 0 {
		t.Fatal("the released number has a row")
	}
	// Tenant B cannot release a number of tenant A.
	wantTry(t, f.svc.ReleaseNumber(ctx, f.B, ord1))

	f.nums.set(func(p *numbersFake) { p.releaseErrs = []error{errTransport} })
	err = f.svc.ReleaseNumber(ctx, f.A, ord1)
	wantTry(t, err)
	f.wantStatus(a.ID, "releasing", "")
	if f.heldBy(ord1) != 0 {
		t.Fatal("the first transaction kept the row of the number")
	}
	f.noBuy()
	f.clock.Add(time.Minute)
	f.mustSettle()
	f.wantStatus(a.ID, "releasing", "")
	f.clock.Add(2 * time.Minute)
	f.mustSettle()
	f.wantStatus(a.ID, "released", "")
	if got := f.nums.releases(); len(got) != 2 || got[0] != "PN2" || got[1] != "PN1" {
		t.Fatalf("releases = %v, want PN2 and PN1", got)
	}
}

// TestSettleOrdersJob checks ADR 0054 section 4.5: the job settles each open order of each tenant.
func TestSettleOrdersJob(t *testing.T) {
	t.Parallel()
	f := newOrders(t)
	a := f.unknownOrder(f.A, ord1, "setup-a")
	b := f.unknownOrder(f.B, ord2, "setup-b")
	f.noBuy()
	f.lateMatch(a, "PNa")
	f.lateMatch(b, "PNb")
	f.mustSettle()
	f.wantStatus(a.ID, "bought", "")
	f.wantStatus(b.ID, "bought", "")
	if f.heldBy(ord1) != f.A || f.heldBy(ord2) != f.B {
		t.Fatal("the settle gave a number to the wrong tenant")
	}
}

// TestReleaseTenantNumbers checks ADR 0054 sections 6.3 and 6.5.
func TestReleaseTenantNumbers(t *testing.T) {
	t.Parallel()
	t.Run("release and delete", func(t *testing.T) {
		t.Parallel()
		f := newOrders(t, sms.WithMaxNumbers(5))
		ctx := t.Context()
		f.buy(f.A, ord1, "k1")
		f.buy(f.A, ord2, "k2")
		f.nums.set(func(p *numbersFake) { p.buyErrs = []error{&sms.BuyError{Refused: true, Code: "refused"}} })
		f.buy(f.A, ord3, "k3")
		f.buy(f.B, "+15555550144", "kb")
		if _, err := f.pool.Exec(ctx, `DELETE FROM tenants WHERE id = $1`, f.A); err == nil || !strings.Contains(err.Error(), "sms_number_orders_tenant_id_fkey") {
			t.Fatalf("the delete of a tenant with orders: %v, want the foreign key", err)
		}
		f.noBuy()
		f.nums.set(func(p *numbersFake) { p.releaseErrs = []error{nil, errTransport} })
		n, err := f.svc.ReleaseTenantNumbers(ctx, f.A)
		wantTry(t, err)
		if n != 1 {
			t.Fatalf("the first call released %d numbers, want 1", n)
		}
		if c := f.count(`SELECT count(*) FROM sms_number_orders WHERE tenant_id = $1`, f.A); c != 3 {
			t.Fatalf("the failed call left %d rows, want 3", c)
		}
		n, err = f.svc.ReleaseTenantNumbers(ctx, f.A)
		if err != nil || n != 1 {
			t.Fatalf("the second call = %d, %v, want 1 and no error", n, err)
		}
		if c := f.count(`SELECT count(*) FROM sms_number_orders WHERE tenant_id = $1`, f.A); c != 0 {
			t.Fatalf("%d rows of tenant A, want none", c)
		}
		if c := f.count(`SELECT count(*) FROM sms_number_orders WHERE tenant_id = $1`, f.B); c != 1 {
			t.Fatalf("%d rows of tenant B, want 1", c)
		}
		exec(t, f.pool, `DELETE FROM tenants WHERE id = $1`, f.A)
	})
	t.Run("an unknown order", func(t *testing.T) {
		t.Parallel()
		f := newOrders(t, sms.WithMaxNumbers(5))
		f.buy(f.A, ord1, "k1")
		o := f.unknownOrder(f.A, ord2, "k2")
		f.noBuy()
		_, err := f.svc.ReleaseTenantNumbers(t.Context(), f.A)
		wantTry(t, err)
		if !strings.Contains(err.Error(), "order "+itoa(o.ID)) || !strings.Contains(err.Error(), "sms numbers fail "+itoa(o.ID)) {
			t.Fatalf("error %q, want the order ID and the command", err)
		}
		if c := f.count(`SELECT count(*) FROM sms_number_orders WHERE tenant_id = $1`, f.A); c != 2 {
			t.Fatalf("%d rows, want 2", c)
		}
		f.wantStatus(o.ID, "unknown", "not_found_yet")
		if len(f.nums.releases()) != 0 {
			t.Fatal("the call released a number before it stopped")
		}
	})
	t.Run("a started order", func(t *testing.T) {
		t.Parallel()
		f := newOrders(t, sms.WithMaxNumbers(5))
		f.noBuy()
		id := f.insertStarted(f.A, ord1, "k1", false)
		n, err := f.svc.ReleaseTenantNumbers(t.Context(), f.A)
		if err != nil || n != 0 {
			t.Fatalf("ReleaseTenantNumbers = %d, %v", n, err)
		}
		if c := f.count(`SELECT count(*) FROM sms_number_orders WHERE id = $1`, id); c != 0 {
			t.Fatal("the not_sent order is still there")
		}
	})
}

// TestSearchNumbers checks ADR 0054 section 3.7.
func TestSearchNumbers(t *testing.T) {
	t.Parallel()
	nums := newNumbersFake()
	svc, err := sms.New(lazyPool(t), nil, sms.WithNumbers(nums))
	if err != nil {
		t.Fatal(err)
	}
	list, err := svc.SearchNumbers(t.Context(), 1001, sms.NumberSearch{Country: "US", AreaCode: "555"})
	if err != nil || len(list) != 1 {
		t.Fatalf("SearchNumbers = %v, %v", list, err)
	}
	if nums.searches[0].Limit != 10 {
		t.Fatalf("limit = %d, want 10", nums.searches[0].Limit)
	}
	for _, q := range []sms.NumberSearch{{}, {Country: "us"}, {Country: "US", AreaCode: "5a"}, {Country: "US", Contains: "+1"}, {Country: "US", Limit: 51}, {Country: "US", Limit: -1}} {
		_, err := svc.SearchNumbers(t.Context(), 1001, q)
		wantTry(t, err)
	}
	wantTry(t, func() error { _, err := svc.SearchNumbers(t.Context(), 0, sms.NumberSearch{Country: "US"}); return err }())
	plain, err := sms.New(lazyPool(t), nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = plain.SearchNumbers(t.Context(), 1001, sms.NumberSearch{Country: "US"})
	wantTry(t, err)
}

// TestNumberOrders checks that the list of a tenant holds only its orders, the newest first.
func TestNumberOrders(t *testing.T) {
	t.Parallel()
	pool := smsDB(t)
	fx := authtest.TwoTenants(t, pool, auth.DefaultRoles())
	nums := newNumbersFake()
	c := &clock{now: testStart}
	svc, err := sms.New(pool, nil, sms.WithNumbers(nums), sms.WithMaxNumbers(5), sms.WithClock(c.Now),
		sms.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))))
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.UseInboundURL(testInbound); err != nil {
		t.Fatal(err)
	}
	var ids []int64
	for i, number := range []string{ord1, ord2, ord3} {
		c.Add(time.Minute)
		o, err := svc.BuyNumber(t.Context(), fx.TenantA, number, "key-"+itoa(int64(i)))
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, o.ID)
	}
	if _, err := svc.BuyNumber(t.Context(), fx.TenantB, "+15555550144", "key-b"); err != nil {
		t.Fatal(err)
	}
	list, err := svc.NumberOrders(t.Context(), pool, fx.TenantA)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 3 || list[0].ID != ids[2] || list[1].ID != ids[1] || list[2].ID != ids[0] {
		t.Fatalf("NumberOrders = %+v, want the three orders of tenant A, newest first", list)
	}
	for _, o := range list {
		if o.TenantID != fx.TenantA || o.Status != sms.OrderBought || o.Key == "" || !o.CallsRoutedAt.IsZero() {
			t.Fatalf("order %+v, want a bought order of tenant A", o)
		}
	}
	if _, err := svc.NumberOrders(t.Context(), pool, 0); err == nil {
		t.Fatal("NumberOrders took the tenant 0")
	}
}

// TestNumbersCommand checks the lines of ADR 0054 section 9.1.
func TestNumbersCommand(t *testing.T) {
	t.Parallel()
	f := newOrders(t)
	const marker = "KEY-MARKER-ZP4"
	a := f.buy(f.A, ord1, marker+"-a")
	f.clock.Add(time.Minute)
	b := f.unknownOrder(f.B, ord2, marker+"-b")
	out, err := f.command("numbers")
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	if len(lines) != 2 || !strings.HasPrefix(lines[0], itoa(b.ID)+" tenant="+itoa(f.B)) || !strings.HasPrefix(lines[1], itoa(a.ID)+" tenant="+itoa(f.A)) {
		t.Fatalf("sms numbers printed:\n%s", out)
	}
	if !strings.Contains(lines[1], "number="+ord1+" status=bought code=- provider_id=PN1 calls_routed=- created=") ||
		!strings.Contains(lines[0], "status=unknown code=timeout provider_id=-") {
		t.Fatalf("sms numbers printed:\n%s", out)
	}
	if strings.Contains(out, marker) {
		t.Fatalf("sms numbers printed a key:\n%s", out)
	}
	out, err = f.command("numbers", "--tenant", itoa(f.A))
	if err != nil || strings.Count(out, "\n") != 1 || !strings.HasPrefix(out, itoa(a.ID)+" ") {
		t.Fatalf("sms numbers --tenant = %q, %v", out, err)
	}
	for _, args := range [][]string{{"numbers", "--tenant", "-1"}, {"numbers", "--tenant", "x"}, {"numbers", "extra"}, {"numbers", "--bogus"}} {
		_, err := f.command(args...)
		wantTry(t, err)
	}
}

// TestOrderKeyMarkers checks that no log line and no error text holds an order key (ADR 0054 section 6.7).
func TestOrderKeyMarkers(t *testing.T) {
	t.Parallel()
	const marker = "KEY-MARKER-ZP4"
	f := newOrders(t, sms.WithMaxNumbers(3))
	ctx := t.Context()
	var errs []error
	try := func(_ sms.NumberOrder, err error) { errs = append(errs, err) }
	key := func(s string) string { return marker + "-" + s }

	try(f.svc.BuyNumber(ctx, f.A, ord1, key("bought")))
	try(f.svc.BuyNumber(ctx, f.A, ord2, key("bought")))
	f.nums.set(func(p *numbersFake) { p.buyErrs = []error{&sms.BuyError{Refused: true, Code: "refused"}} })
	try(f.svc.BuyNumber(ctx, f.A, ord2, key("refused")))
	f.nums.set(func(p *numbersFake) { p.buyErrs = []error{errTransport} })
	try(f.svc.BuyNumber(ctx, f.A, ord3, key("unknown")))
	try(f.svc.BuyNumber(ctx, f.A, "+15555550144", key("max")))
	try(f.svc.BuyNumber(ctx, f.B, ord3, key("index")))
	try(f.svc.BuyNumber(ctx, f.B, numA1, key("held")))
	try(f.svc.BuyNumber(ctx, f.B, ord2, marker+"\x01"))
	f.nums.own(sms.OwnedNumber{ProviderID: "PNx", Number: "+15555550145"})
	try(f.svc.BuyNumber(ctx, f.B, "+15555550145", key("owned")))
	f.nums.set(func(p *numbersFake) { p.findErrs = []error{errTransport} })
	try(f.svc.BuyNumber(ctx, f.A, ord3, key("unknown")))
	f.clock.Add(2 * time.Hour)
	errs = append(errs, f.settle(), f.svc.FailNumberOrder(ctx, 1, false))
	f.nums.set(func(p *numbersFake) { p.releaseErrs = []error{errTransport} })
	errs = append(errs, f.svc.ReleaseNumber(ctx, f.A, ord1))
	_, err := f.svc.ReleaseTenantNumbers(ctx, f.A)
	errs = append(errs, err)
	_, err = f.svc.PurgeTenant(ctx, f.A)
	errs = append(errs, err)
	for _, args := range [][]string{{"numbers", "fail", marker}, {"numbers", "--tenant", marker}, {"numbers", marker}} {
		_, err := f.command(args...)
		errs = append(errs, err)
	}
	n := 0
	for _, err := range errs {
		if err == nil {
			continue
		}
		n++
		if strings.Contains(err.Error(), marker) {
			t.Errorf("the error holds the key: %q", err)
		}
	}
	if n < 12 {
		t.Fatalf("the test made %d errors, want at least 12", n)
	}
	logs := f.logs.String()
	if !strings.Contains(logs, "order_id=") || !strings.Contains(logs, "level=ERROR") {
		t.Fatalf("the log lacks the lines of the orders:\n%s", logs)
	}
	for line := range strings.SplitSeq(logs, "\n") {
		if strings.Contains(line, marker) {
			t.Errorf("the log line holds the key: %s", line)
		}
	}
}

// TestSettleWork checks that Work adds the job sms.settle_orders only with a NumberProvider (ADR 0054 section 4.5).
func TestSettleWork(t *testing.T) {
	t.Parallel()
	f := newOrders(t)
	w, err := jobs.NewWorker(f.pool)
	if err != nil {
		t.Fatal(err)
	}
	every := map[string]time.Duration{}
	f.svc.WorkWith(w, func(d time.Duration, a jobs.Args) { every[a.Kind()] = d })
	if every[sms.KindSettleOrders] != 15*time.Minute || every[sms.KindUpkeep] != time.Hour {
		t.Fatalf("periodic = %v, want the settle each 15 minutes and the upkeep each hour", every)
	}
	if !slices.Contains(w.Kinds(), sms.KindSettleOrders) {
		t.Fatalf("kinds = %v, want %s", w.Kinds(), sms.KindSettleOrders)
	}
	w2, err := jobs.NewWorker(f.pool)
	if err != nil {
		t.Fatal(err)
	}
	f.svc.Work(w2)
	if !slices.Contains(w2.Kinds(), sms.KindSettleOrders) {
		t.Fatalf("Work: kinds = %v", w2.Kinds())
	}
	plain := newFixture(t)
	w3, err := jobs.NewWorker(plain.pool)
	if err != nil {
		t.Fatal(err)
	}
	plain.svc.Work(w3)
	if slices.Contains(w3.Kinds(), sms.KindSettleOrders) {
		t.Fatalf("a service with no NumberProvider registered %s", sms.KindSettleOrders)
	}
}

// TestBuyNumberChecks checks step 1 of ADR 0054 section 3.2.
func TestBuyNumberChecks(t *testing.T) {
	t.Parallel()
	nums := newNumbersFake()
	svc, err := sms.New(lazyPool(t), nil, sms.WithNumbers(nums))
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.UseInboundURL(testInbound); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		tenant      int64
		number, key string
	}{
		{0, ord1, "k"},
		{1001, "5555550141", "k"},
		{1001, ord1, ""},
		{1001, ord1, strings.Repeat("k", 201)},
		{1001, ord1, "key\n"},
		{1001, ord1, "kéy"},
	} {
		_, err := svc.BuyNumber(t.Context(), c.tenant, c.number, c.key)
		wantTry(t, err)
	}
	for _, n := range []int{0, 101} {
		_, err := sms.New(lazyPool(t), nil, sms.WithMaxNumbers(n))
		wantTry(t, err)
	}
	if len(nums.buyCalls())+nums.findCalls() != 0 {
		t.Fatal("a refused call reached the provider")
	}
}
