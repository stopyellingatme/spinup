package stripefake

import (
	"fmt"
	"slices"
	"time"

	"github.com/stopyellingatme/spinup/kit/x/billing/stripe"
)

// periodLength is the length of a billing period in the fake. CompleteCheckout and
// each period change use it (ADR 0032 section 5.2, ADR 0052 section 4.2).
const periodLength = 30 * 24 * time.Hour

// retryDelay is the time between two payment tries (entry S18).
const retryDelay = 24 * time.Hour

// now returns the clock of the fake. Before the first Advance it reads Options.Now.
// After it, the clock is the last time that Advance reached. The caller holds f.mu.
func (f *Fake) now() time.Time {
	if f.advanced {
		return f.clock
	}
	return f.o.Now()
}

// copyPrices copies the catalog with its tiers. A JSON copy would drop the tiers.
func copyPrices(prices []stripe.Price) []stripe.Price {
	out := slices.Clone(prices)
	for i := range out {
		if out[i].Recurring != nil {
			r := *out[i].Recurring
			out[i].Recurring = &r
		}
		out[i].Tiers = slices.Clone(out[i].Tiers)
	}
	return out
}

// checkPrice fills the type and the billing scheme of a catalog price, and panics on
// a price that breaks a rule of ADR 0052 section 2.1.
func checkPrice(p *stripe.Price) {
	fail := func(reason string) {
		panic(fmt.Sprintf("create Stripe fake: the price %q %s\nTry: correct Options.Prices", p.ID, reason))
	}
	switch p.Type {
	case "":
		p.Type = "one_time"
		if p.Recurring != nil {
			p.Type = "recurring"
		}
	case "recurring":
		if p.Recurring == nil {
			fail("has the type recurring and no Recurring field")
		}
	case "one_time":
		if p.Recurring != nil {
			fail("has the type one_time and a Recurring field")
		}
	default:
		fail("has a type that is not recurring or one_time")
	}
	switch p.BillingScheme {
	case "", "per_unit":
		p.BillingScheme = "per_unit"
		if len(p.Tiers) > 0 || p.TiersMode != "" {
			fail("has tiers and the billing scheme per_unit")
		}
		return
	case "tiered":
	default:
		fail("has a billing scheme that is not per_unit or tiered")
	}
	switch p.TiersMode {
	case "graduated":
	case "volume":
		fail("has the tiers mode volume, which the fake does not know")
	default:
		fail("is tiered and has a tiers mode that is not graduated")
	}
	if len(p.Tiers) < 1 || len(p.Tiers) > 20 {
		fail("must have from 1 to 20 tiers")
	}
	var last int64
	for i, tier := range p.Tiers {
		if tier.UnitAmount < 0 || tier.FlatAmount < 0 {
			fail("has a tier with a negative amount")
		}
		if i == len(p.Tiers)-1 {
			if tier.UpTo != 0 {
				fail("must have UpTo zero in the last tier")
			}
			continue
		}
		if tier.UpTo <= last {
			fail("must have tiers in ascending order, with UpTo zero only in the last tier")
		}
		last = tier.UpTo
	}
}

// amount returns the amount of a quantity of a price. A tiered price uses the rule
// of ADR 0052 section 2.2.
func amount(p stripe.Price, quantity int64) int64 {
	if p.BillingScheme != "tiered" {
		return p.UnitAmount * quantity
	}
	return tierAmount(p.Tiers, quantity)
}

// tierAmount adds, for each tier that the quantity reaches, the units in the tier times
// its unit amount and its flat amount. The quantity zero gives the flat amount of the
// first tier.
func tierAmount(tiers []stripe.Tier, quantity int64) int64 {
	if len(tiers) == 0 {
		return 0
	}
	if quantity <= 0 {
		return tiers[0].FlatAmount
	}
	var total, below int64
	for _, tier := range tiers {
		if quantity <= below {
			break
		}
		upper := quantity
		if tier.UpTo != 0 && tier.UpTo < quantity {
			upper = tier.UpTo
		}
		total += (upper-below)*tier.UnitAmount + tier.FlatAmount
		if tier.UpTo == 0 {
			break
		}
		below = tier.UpTo
	}
	return total
}

// line makes an invoice line for a quantity of a price.
func (f *Fake) line(p stripe.Price, quantity int64, start, end time.Time) stripe.InvoiceLine {
	return stripe.InvoiceLine{ID: f.id("il_"), Description: fmt.Sprintf("%d x %s", quantity, productName(p)), Currency: p.Currency, Price: p.ID,
		Amount: amount(p, quantity), Quantity: quantity, PeriodStart: start, PeriodEnd: end}
}

// productName is the product name of a price, or the price ID with no name.
func productName(p stripe.Price) string {
	if p.Product.Name != "" {
		return p.Product.Name
	}
	return p.ID
}

// addInvoice sums the lines, stores the invoice, and returns it.
func (f *Fake) addInvoice(inv stripe.Invoice) *stripe.Invoice {
	for _, l := range inv.Lines {
		inv.Total += l.Amount
	}
	inv.AmountDue = inv.Total
	inv.AmountRemaining = inv.Total
	stored := &inv
	f.invoices = append(f.invoices, stored)
	return stored
}

// firstInvoice makes the paid invoice of a completed Checkout (ADR 0052 sections 3.2 and 3.3).
// It holds one line for each licensed price for the first period, and one line for each
// one-time item. In a trial, each licensed line has the amount zero (entry S14).
func (f *Fake) firstInvoice(sub stripe.Subscription, state *checkoutState, now, end time.Time) *stripe.Invoice {
	inv := stripe.Invoice{ID: f.id("in_"), Customer: sub.Customer, Subscription: sub.ID, BillingReason: "subscription_create", PeriodStart: now, PeriodEnd: now}
	if len(state.prices) > 0 {
		inv.Currency = state.prices[0].Currency
	}
	for _, p := range state.prices {
		if p.Recurring.UsageType == "metered" {
			continue
		}
		l := f.line(p, 1, now, end)
		if state.trialDays > 0 {
			l.Amount = 0
			l.Description = "Trial period for " + productName(p)
		}
		inv.Lines = append(inv.Lines, l)
	}
	for _, item := range state.oneTime {
		inv.Lines = append(inv.Lines, f.line(item.price, item.quantity, now, now))
	}
	stored := f.addInvoice(inv)
	stored.Status = "paid"
	stored.AmountPaid = stored.Total
	stored.AmountRemaining = 0
	if stored.Total > 0 {
		stored.AttemptCount = 1
	}
	return stored
}

// invoiceObject is the invoice in the wire form of the pinned API version (ADR 0052 section 1.3).
func (f *Fake) invoiceObject(inv stripe.Invoice) map[string]any {
	lines := make([]map[string]any, 0, len(inv.Lines))
	for _, l := range inv.Lines {
		var pricing any
		if l.Price != "" {
			product := ""
			for _, p := range f.o.Prices {
				if p.ID == l.Price {
					product = p.Product.ID
				}
			}
			pricing = map[string]any{"type": "price_details", "price_details": map[string]any{"price": l.Price, "product": product}}
		}
		lines = append(lines, map[string]any{"id": l.ID, "object": "line_item", "invoice": inv.ID, "amount": l.Amount, "currency": l.Currency,
			"description": l.Description, "quantity": l.Quantity, "period": map[string]any{"start": unix(l.PeriodStart), "end": unix(l.PeriodEnd)},
			"pricing": pricing, "parent": map[string]any{"type": "subscription_item_details", "subscription_item_details": map[string]any{"subscription": inv.Subscription}}})
	}
	var next, parent any
	if !inv.NextPaymentAttempt.IsZero() {
		next = inv.NextPaymentAttempt.Unix()
	}
	if inv.Subscription != "" {
		parent = map[string]any{"type": "subscription_details", "subscription_details": map[string]any{"subscription": inv.Subscription, "metadata": map[string]string{}}}
	}
	return map[string]any{"id": inv.ID, "object": "invoice", "customer": inv.Customer, "status": inv.Status, "billing_reason": inv.BillingReason,
		"currency": inv.Currency, "subtotal": inv.Total, "total": inv.Total, "amount_due": inv.AmountDue, "amount_paid": inv.AmountPaid,
		"amount_remaining": inv.AmountRemaining, "attempt_count": inv.AttemptCount, "attempted": inv.AttemptCount > 0, "next_payment_attempt": next,
		"period_start": unix(inv.PeriodStart), "period_end": unix(inv.PeriodEnd), "parent": parent, "livemode": false,
		"lines": map[string]any{"object": "list", "data": lines, "has_more": false, "total_count": len(lines)}}
}

func unix(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.Unix()
}

// Advance moves the clock of the fake to t and does each period change and each payment try
// that is due at or before t, in the order of their times. It delivers the events of each one.
// It returns an error when t is before the clock, and the first delivery error.
func (f *Fake) Advance(t time.Time) error {
	f.mu.Lock()
	if now := f.now(); t.Before(now) {
		f.mu.Unlock()
		return fmt.Errorf("advance the Stripe fake: the time %s is before the clock of the fake (%s)\nTry: give a time at or after the clock", t.UTC().Format(time.RFC3339), now.UTC().Format(time.RFC3339))
	}
	var first error
	for {
		events, ok := f.step(t)
		if !ok {
			break
		}
		f.mu.Unlock()
		for _, event := range events {
			if err := f.deliver(event); err != nil && first == nil {
				first = err
			}
		}
		f.mu.Lock()
	}
	f.clock, f.advanced = t, true
	f.mu.Unlock()
	return first
}

// billed reports whether a subscription gets payment tries.
func billed(status string) bool {
	return status == "active" || status == "trialing" || status == "past_due"
}

// cycles reports whether a subscription gets period changes. An unpaid subscription
// gets them with draft invoices and no payment try (entry S29).
func cycles(status string) bool {
	return billed(status) || status == "unpaid"
}

// step does the earliest period change or payment try that is due at or before t.
// A payment try comes before a period change at the same time. It moves the clock to
// the time of the step and returns its events. The caller holds f.mu.
func (f *Fake) step(t time.Time) ([]stripe.Event, bool) {
	var retry *stripe.Invoice
	sub := -1
	var at time.Time
	for _, inv := range f.invoices {
		if inv.Status == "open" && !inv.NextPaymentAttempt.IsZero() && !inv.NextPaymentAttempt.After(t) && (retry == nil || inv.NextPaymentAttempt.Before(at)) {
			retry, at = inv, inv.NextPaymentAttempt
		}
	}
	for i := range f.subscriptions {
		p := f.periods[f.subscriptions[i].ID]
		if p == nil || !cycles(f.subscriptions[i].Status) || p.end.After(t) {
			continue
		}
		if (retry == nil && sub < 0) || p.end.Before(at) {
			retry, sub, at = nil, i, p.end
		}
	}
	if retry == nil && sub < 0 {
		return nil, false
	}
	f.clock, f.advanced = at, true
	if retry != nil {
		for i := range f.subscriptions {
			if f.subscriptions[i].ID == retry.Subscription {
				return f.pay(retry, &f.subscriptions[i], false), true
			}
		}
		retry.NextPaymentAttempt = time.Time{}
		return nil, true
	}
	return f.periodEnd(&f.subscriptions[sub]), true
}

// periodEnd makes the invoice of the period that ended, moves the period ahead, and tries
// the payment (ADR 0052 section 4.2). The usage of a trial is not billed (entry S28). An
// unpaid subscription gets a draft invoice with no payment try (entry S29). Each period
// change sends customer.subscription.updated with the new period (entry S30). The caller
// holds f.mu.
func (f *Fake) periodEnd(sub *stripe.Subscription) []stripe.Event {
	p := f.periods[sub.ID]
	start, end := p.end, p.end.Add(periodLength)
	trial := sub.TrialEnd != 0 && p.end.Unix() <= sub.TrialEnd
	inv := stripe.Invoice{ID: f.id("in_"), Customer: sub.Customer, Subscription: sub.ID, BillingReason: "subscription_cycle", PeriodStart: p.start, PeriodEnd: p.end, Status: "open"}
	for i, item := range sub.Items {
		price := f.catalogPrice(item.Price)
		if inv.Currency == "" {
			inv.Currency = price.Currency
		}
		switch {
		case price.Recurring != nil && price.Recurring.UsageType == "metered":
			if !trial {
				inv.Lines = append(inv.Lines, f.line(price, f.usage(sub.Customer, price, p.start, p.end), p.start, p.end))
			}
		default:
			inv.Lines = append(inv.Lines, f.line(price, 1, start, end))
		}
		sub.Items[i].CurrentPeriodEnd = end.Unix()
	}
	p.start, p.end = start, end
	if sub.Status == "unpaid" {
		inv.Status = "draft"
		f.addInvoice(inv)
		return []stripe.Event{f.event("customer.subscription.updated", f.subscriptionObject(*sub))}
	}
	return f.pay(f.addInvoice(inv), sub, true)
}

// catalogPrice returns the catalog price with its tiers, or the price of the item when
// the catalog lost it.
func (f *Fake) catalogPrice(p stripe.Price) stripe.Price {
	for _, c := range f.o.Prices {
		if c.ID == p.ID {
			return c
		}
	}
	return p
}

// usage sums the meter events of a customer for the meter of a price whose timestamp is
// in the period. The start is in the period, and the end is not (entry S16).
func (f *Fake) usage(customer string, p stripe.Price, start, end time.Time) int64 {
	name := ""
	for _, m := range f.o.Meters {
		if m.ID == p.Recurring.Meter {
			name = m.EventName
		}
	}
	var total int64
	for _, e := range f.meterEvents {
		if e.Customer == customer && e.EventName == name && !e.Timestamp.Before(start) && e.Timestamp.Before(end) {
			total += e.Value
		}
	}
	return total
}

// pay tries the payment of an open invoice (ADR 0052 section 5). A renewal is the try
// of a period change: it always ends with one subscription event, which holds the new
// period (entry S30). A try that passes makes a past_due or trialing subscription active
// (entry S28). The caller holds f.mu.
func (f *Fake) pay(inv *stripe.Invoice, sub *stripe.Subscription, renewal bool) []stripe.Event {
	if !billed(sub.Status) {
		inv.NextPaymentAttempt = time.Time{}
		return nil
	}
	var events []stripe.Event
	kind := ""
	if inv.Total > 0 {
		inv.AttemptCount++
	}
	switch {
	case inv.Total == 0 || !f.failPay[inv.Customer]:
		inv.Status = "paid"
		inv.AmountPaid = inv.Total
		inv.AmountRemaining = 0
		inv.NextPaymentAttempt = time.Time{}
		events = append(events, f.event("invoice.paid", f.invoiceObject(*inv)))
		if sub.Status == "past_due" || sub.Status == "trialing" {
			sub.Status = "active"
			kind = "customer.subscription.updated"
		}
	case inv.AttemptCount > f.o.PaymentRetries:
		inv.NextPaymentAttempt = time.Time{}
		events = append(events, f.event("invoice.payment_failed", f.invoiceObject(*inv)))
		sub.Status = f.o.FinalStatus
		kind = "customer.subscription.updated"
		if sub.Status == "canceled" {
			kind = "customer.subscription.deleted"
		}
	default:
		inv.NextPaymentAttempt = f.now().Add(retryDelay)
		events = append(events, f.event("invoice.payment_failed", f.invoiceObject(*inv)))
		if sub.Status != "past_due" {
			sub.Status = "past_due"
			kind = "customer.subscription.updated"
		}
	}
	if kind == "" && renewal {
		kind = "customer.subscription.updated"
	}
	if kind != "" {
		events = append(events, f.event(kind, f.subscriptionObject(*sub)))
	}
	return events
}

// Invoices returns the invoices of a customer. The oldest is first.
func (f *Fake) Invoices(customerID string) []stripe.Invoice {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []stripe.Invoice
	for _, inv := range f.invoices {
		if inv.Customer == customerID {
			c := *inv
			c.Lines = slices.Clone(inv.Lines)
			out = append(out, c)
		}
	}
	return out
}

// FailPayments makes each later payment try for the customer fail (true) or pass (false).
// The first payment of a Checkout session never fails (ADR 0052 section 5.5).
func (f *Fake) FailPayments(customerID string, fail bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failPay[customerID] = fail
}
