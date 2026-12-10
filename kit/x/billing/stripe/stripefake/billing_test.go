package stripefake

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stopyellingatme/spinup/kit/x/billing/stripe"
	"github.com/stopyellingatme/spinup/kit/x/devfakes"
)

var (
	start = time.Unix(1800000000, 0)
	month = &stripe.Recurring{Interval: "month", IntervalCount: 1, UsageType: "licensed"}
	// included is the example of ADR 0052 section 2.3: the units 1 to 100 cost 0, each
	// later unit costs 2.
	included = []stripe.Tier{{UpTo: 100}, {UnitAmount: 2}}
)

func catalog() []stripe.Price {
	return []stripe.Price{
		{ID: "price_base", LookupKey: "base", Currency: "usd", UnitAmount: 1000, Active: true, Recurring: month, Product: stripe.Product{ID: "prod_base", Name: "Base"}},
		{ID: "price_calls", LookupKey: "calls", Currency: "usd", Active: true, Recurring: &stripe.Recurring{Interval: "month", IntervalCount: 1, UsageType: "metered", Meter: "mtr_calls"},
			BillingScheme: "tiered", TiersMode: "graduated", Tiers: included, Product: stripe.Product{ID: "prod_calls", Name: "Calls"}},
		{ID: "price_setup", LookupKey: "setup", Currency: "usd", UnitAmount: 5000, Active: true, Product: stripe.Product{ID: "prod_setup", Name: "Setup"}},
		{ID: "price_extra", LookupKey: "extra", Currency: "usd", UnitAmount: 700, Active: true, Product: stripe.Product{ID: "prod_extra", Name: "Extra"}},
	}
}

// billingFixture makes a fake with the catalog, a client through Transport, and a
// recorder of the delivered events.
func billingFixture(t *testing.T, o Options) (*Fake, *stripe.Client, *[]stripe.Event) {
	t.Helper()
	o.Secret = "whsec_test"
	o.Now = func() time.Time { return start }
	if o.Prices == nil {
		o.Prices = catalog()
	}
	o.Meters = []stripe.Meter{{ID: "mtr_calls", EventName: "calls", Status: "active"}}
	o.WebhookURL = "http://app.fake/webhook"
	delivered := &[]stripe.Event{}
	o.Deliver = &http.Client{Transport: deliverFunc(func(r *http.Request) (*http.Response, error) {
		var e stripe.Event
		if err := json.NewDecoder(r.Body).Decode(&e); err != nil {
			t.Error(err)
		}
		*delivered = append(*delivered, e)
		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Header: http.Header{}}, nil
	})}
	f := New(o)
	c, err := stripe.New("sk_test_key", stripe.WithBaseURL("http://stripe.fake"), stripe.WithHTTPClient(&http.Client{Transport: f.Transport()}), stripe.WithRetries(0))
	if err != nil {
		t.Fatal(err)
	}
	return f, c, delivered
}

func types(events []stripe.Event) []string {
	out := make([]string, 0, len(events))
	for _, e := range events {
		out = append(out, e.Type)
	}
	return out
}

// subscribe completes a Checkout of the base price, the tiered meter price, and the
// one-time items, and returns the customer and the subscription.
func subscribe(t *testing.T, f *Fake, c *stripe.Client, trial int, oneTime ...string) (string, string) {
	t.Helper()
	id := customer(t, c)
	s, err := c.CreateCheckoutSession(t.Context(), stripe.CheckoutParams{Customer: id, Price: "price_base", MeteredPrices: []string{"price_calls"}, OneTimePrices: oneTime,
		TrialDays: trial, SuccessURL: "https://app/s", CancelURL: "https://app/c", Metadata: map[string]string{"tenant_id": "41"}}, "")
	if err != nil {
		t.Fatal(err)
	}
	sub, err := f.CompleteCheckout(s.ID)
	if err != nil {
		t.Fatal(err)
	}
	return id, sub
}

func usage(t *testing.T, c *stripe.Client, customerID, identifier string, value int64, at time.Time) error {
	t.Helper()
	return c.CreateMeterEvent(t.Context(), stripe.MeterEvent{EventName: "calls", Customer: customerID, Identifier: identifier, Value: value, Timestamp: at})
}

func lineOf(t *testing.T, inv stripe.Invoice, price string) stripe.InvoiceLine {
	t.Helper()
	var found []stripe.InvoiceLine
	for _, l := range inv.Lines {
		if l.Price == price {
			found = append(found, l)
		}
	}
	if len(found) != 1 {
		t.Fatalf("invoice %s has %d lines of %s: %+v", inv.ID, len(found), price, inv.Lines)
	}
	return found[0]
}

func hasLine(inv stripe.Invoice, price string) bool {
	return slices.ContainsFunc(inv.Lines, func(l stripe.InvoiceLine) bool { return l.Price == price })
}

func TestTierAmount(t *testing.T) {
	flat := []stripe.Tier{{UpTo: 10, UnitAmount: 5, FlatAmount: 7}, {UpTo: 20, UnitAmount: 3, FlatAmount: 11}, {UnitAmount: 1}}
	for _, tc := range []struct {
		name     string
		tiers    []stripe.Tier
		quantity int64
		want     int64
	}{
		{"zero bills the flat amount of the first tier", flat, 0, 7},
		{"inside the first tier", flat, 4, 4*5 + 7},
		{"on the limit of the first tier", flat, 10, 10*5 + 7},
		{"one unit above the limit", flat, 11, 10*5 + 7 + 3 + 11},
		{"in the last tier", flat, 25, 10*5 + 7 + 10*3 + 11 + 5},
		{"the example of ADR 0052 section 2.3", included, 130, 60},
		{"included units only", included, 100, 0},
		{"one tier", []stripe.Tier{{UnitAmount: 4, FlatAmount: 1}}, 3, 13},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tierAmount(tc.tiers, tc.quantity); got != tc.want {
				t.Fatalf("amount of %d = %d, want %d", tc.quantity, got, tc.want)
			}
		})
	}
}

func expectPanic(t *testing.T, name string, fn func()) {
	t.Helper()
	t.Run(name, func(t *testing.T) {
		defer func() {
			r := recover()
			if r == nil {
				t.Fatal("no panic")
			}
			if msg := fmt.Sprint(r); !strings.Contains(msg, "\nTry: ") {
				t.Fatalf("panic %q has no Try line", msg)
			}
		}()
		fn()
	})
}

func TestNewRefusesBadTiers(t *testing.T) {
	tiered := func(edit func(*stripe.Price)) func() {
		return func() {
			p := stripe.Price{ID: "price_t", Active: true, Recurring: month, BillingScheme: "tiered", TiersMode: "graduated", Tiers: slices.Clone(included)}
			edit(&p)
			New(Options{Secret: "s", Prices: []stripe.Price{p}})
		}
	}
	tooMany := make([]stripe.Tier, 21)
	for i := range 20 {
		tooMany[i].UpTo = int64(i + 1)
	}
	for name, edit := range map[string]func(*stripe.Price){
		"the mode volume":          func(p *stripe.Price) { p.TiersMode = "volume" },
		"no mode":                  func(p *stripe.Price) { p.TiersMode = "" },
		"no tiers":                 func(p *stripe.Price) { p.Tiers = nil },
		"21 tiers":                 func(p *stripe.Price) { p.Tiers = tooMany },
		"a last tier with a limit": func(p *stripe.Price) { p.Tiers = []stripe.Tier{{UpTo: 100}, {UpTo: 200, UnitAmount: 2}} },
		"an open tier before the last": func(p *stripe.Price) {
			p.Tiers = []stripe.Tier{{UpTo: 0}, {UpTo: 100}, {UnitAmount: 2}}
		},
		"tiers in descending order": func(p *stripe.Price) { p.Tiers = []stripe.Tier{{UpTo: 100}, {UpTo: 50}, {UnitAmount: 2}} },
		"two equal limits":          func(p *stripe.Price) { p.Tiers = []stripe.Tier{{UpTo: 100}, {UpTo: 100}, {UnitAmount: 2}} },
		"a negative amount":         func(p *stripe.Price) { p.Tiers = []stripe.Tier{{UpTo: 100, UnitAmount: -1}, {UnitAmount: 2}} },
		"tiers with per_unit":       func(p *stripe.Price) { p.BillingScheme = "per_unit" },
		"an unknown scheme":         func(p *stripe.Price) { p.BillingScheme = "package" },
	} {
		expectPanic(t, name, tiered(edit))
	}
	// The valid price is accepted.
	tiered(func(*stripe.Price) {})()
}

func TestNewPaymentOptions(t *testing.T) {
	f := New(Options{Secret: "s"})
	if f.o.PaymentRetries != 3 || f.o.FinalStatus != "canceled" {
		t.Fatalf("defaults = %d, %q", f.o.PaymentRetries, f.o.FinalStatus)
	}
	for _, status := range []string{"canceled", "unpaid", "past_due"} {
		if got := New(Options{Secret: "s", FinalStatus: status}).o.FinalStatus; got != status {
			t.Fatalf("FinalStatus = %q, want %q", got, status)
		}
	}
	for _, status := range []string{"paused", "active", "Canceled"} {
		expectPanic(t, "FinalStatus "+status, func() { New(Options{Secret: "s", FinalStatus: status}) })
	}
	expectPanic(t, "negative retries", func() { New(Options{Secret: "s", PaymentRetries: -1}) })
}

func TestPriceAnswerFields(t *testing.T) {
	f, _, _ := billingFixture(t, Options{})
	res := raw(t, f, "GET", "/v1/prices", url.Values{"lookup_keys[]": {"calls", "setup"}}, nil)
	expectCode(t, res, 200, "")
	var list struct{ Data []map[string]json.RawMessage }
	if err := json.Unmarshal(res.Body.Bytes(), &list); err != nil || len(list.Data) != 2 {
		t.Fatalf("%s, %v", res.Body, err)
	}
	want := map[string][3]string{"price_calls": {`"recurring"`, `"tiered"`, `"graduated"`}, "price_setup": {`"one_time"`, `"per_unit"`, `""`}}
	for _, p := range list.Data {
		var id string
		_ = json.Unmarshal(p["id"], &id)
		w := want[id]
		if string(p["type"]) != w[0] || string(p["billing_scheme"]) != w[1] || string(p["tiers_mode"]) != w[2] {
			t.Fatalf("price %s = %v", id, p)
		}
		if _, ok := p["tiers"]; ok {
			t.Fatalf("price %s holds tiers", id)
		}
	}
}

func TestCheckoutOneTimeItems(t *testing.T) {
	recurring := make([]stripe.Price, 0, 22)
	oneTime := make([]stripe.Price, 0, 22)
	for i := range 22 {
		recurring = append(recurring, stripe.Price{ID: fmt.Sprintf("price_r%d", i), Active: true, Recurring: month})
		oneTime = append(oneTime, stripe.Price{ID: fmt.Sprintf("price_o%d", i), Active: true})
	}
	f, c, _ := billingFixture(t, Options{Prices: append(recurring, oneTime...)})
	id := customer(t, c)
	form := func(nRecurring, nOneTime int) url.Values {
		v := url.Values{"mode": {"subscription"}, "ui_mode": {"hosted_page"}, "customer": {id}, "success_url": {"https://app"}, "cancel_url": {"https://app"}}
		n := 0
		for i := range nRecurring {
			v.Set(fmt.Sprintf("line_items[%d][price]", n), recurring[i].ID)
			v.Set(fmt.Sprintf("line_items[%d][quantity]", n), "1")
			n++
		}
		for i := range nOneTime {
			v.Set(fmt.Sprintf("line_items[%d][price]", n), oneTime[i].ID)
			v.Set(fmt.Sprintf("line_items[%d][quantity]", n), "1")
			n++
		}
		return v
	}
	expectCode(t, raw(t, f, "POST", "/v1/checkout/sessions", form(1, 1), nil), 200, "")
	expectCode(t, raw(t, f, "POST", "/v1/checkout/sessions", form(20, 20), nil), 200, "")
	for name, v := range map[string]url.Values{
		"21 recurring items": form(21, 0),
		"21 one-time items":  form(1, 21),
		"only one-time":      form(0, 1),
		"a one-time item with no quantity": func() url.Values {
			v := form(1, 1)
			v.Del("line_items[1][quantity]")
			return v
		}(),
		"a one-time item with the quantity 0": func() url.Values {
			v := form(1, 1)
			v.Set("line_items[1][quantity]", "0")
			return v
		}(),
	} {
		t.Run(name, func(t *testing.T) {
			expectCode(t, raw(t, f, "POST", "/v1/checkout/sessions", v, nil), 400, "")
		})
	}
	// The client sends each one-time price as a line item with the quantity 1.
	if _, err := c.CreateCheckoutSession(t.Context(), stripe.CheckoutParams{Customer: id, Price: "price_r0", OneTimePrices: []string{"price_o0", "price_o1"}, SuccessURL: "https://app/s", CancelURL: "https://app/c"}, ""); err != nil {
		t.Fatal(err)
	}
	reqs := f.Requests()
	last := reqs[len(reqs)-1].Form
	if last.Get("line_items[1][price]") != "price_o0" || last.Get("line_items[1][quantity]") != "1" || last.Get("line_items[2][price]") != "price_o1" || last.Get("line_items[2][quantity]") != "1" {
		t.Fatalf("form = %s", last.Encode())
	}
}

func TestCheckoutExpiresAt(t *testing.T) {
	f, c, _ := billingFixture(t, Options{})
	id := customer(t, c)
	params := stripe.CheckoutParams{Customer: id, Price: "price_base", SuccessURL: "https://app/s", CancelURL: "https://app/c"}
	for _, offset := range []time.Duration{29 * time.Minute, 25 * time.Hour} {
		params.ExpiresAt = start.Add(offset)
		if _, err := c.CreateCheckoutSession(t.Context(), params, ""); err == nil {
			t.Fatalf("accepted expires_at %s after the clock", offset)
		}
	}
	for _, offset := range []time.Duration{30 * time.Minute, 24 * time.Hour} {
		params.ExpiresAt = start.Add(offset)
		s, err := c.CreateCheckoutSession(t.Context(), params, "")
		if err != nil || s.ExpiresAt != start.Add(offset).Unix() {
			t.Fatalf("expires_at %s: %+v, %v", offset, s, err)
		}
	}
	params.ExpiresAt = time.Time{}
	s, err := c.CreateCheckoutSession(t.Context(), params, "")
	if err != nil || s.ExpiresAt != start.Add(24*time.Hour).Unix() || s.Status != "open" || s.URL == "" {
		t.Fatalf("default end time: %+v, %v", s, err)
	}
	if err := f.Advance(start.Add(24*time.Hour - time.Second)); err != nil {
		t.Fatal(err)
	}
	if got, err := c.GetCheckoutSession(t.Context(), s.ID); err != nil || got.Status != "open" || got.URL == "" {
		t.Fatalf("before the end time: %+v, %v", got, err)
	}
	if err := f.Advance(start.Add(24*time.Hour + time.Second)); err != nil {
		t.Fatal(err)
	}
	got, err := c.GetCheckoutSession(t.Context(), s.ID)
	if err != nil || got.Status != "expired" || got.URL != "" || got.ExpiresAt != s.ExpiresAt {
		t.Fatalf("after the end time: %+v, %v", got, err)
	}
	if _, err := f.CompleteCheckout(s.ID); err == nil || !strings.Contains(err.Error(), "expired") {
		t.Fatalf("completed an expired session: %v", err)
	}
}

func TestExpireCheckoutSession(t *testing.T) {
	f, c, delivered := billingFixture(t, Options{})
	id := customer(t, c)
	params := stripe.CheckoutParams{Customer: id, Price: "price_base", SuccessURL: "https://app/s", CancelURL: "https://app/c"}
	open, err := c.CreateCheckoutSession(t.Context(), params, "")
	if err != nil {
		t.Fatal(err)
	}
	got, err := c.ExpireCheckoutSession(t.Context(), open.ID)
	if err != nil || got.ID != open.ID || got.Status != "expired" || got.URL != "" {
		t.Fatalf("expire: %+v, %v", got, err)
	}
	reqs := f.Requests()
	if r := reqs[len(reqs)-1]; r.Method != http.MethodPost || r.Path != "/v1/checkout/sessions/"+open.ID+"/expire" {
		t.Fatalf("request = %s %s", r.Method, r.Path)
	}
	if len(f.Events()) != 0 || len(*delivered) != 0 {
		t.Fatalf("the expire request sent events: %v", types(f.Events()))
	}
	if read, err := c.GetCheckoutSession(t.Context(), open.ID); err != nil || read.Status != "expired" || read.URL != "" {
		t.Fatalf("read: %+v, %v", read, err)
	}
	if _, err := c.ExpireCheckoutSession(t.Context(), open.ID); err == nil {
		t.Fatal("expired an expired session")
	}
	if _, err := f.CompleteCheckout(open.ID); err == nil {
		t.Fatal("completed an expired session")
	}
	done, err := c.CreateCheckoutSession(t.Context(), params, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.CompleteCheckout(done.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := c.ExpireCheckoutSession(t.Context(), done.ID); err == nil {
		t.Fatal("expired a complete session")
	}
	if read, err := c.GetCheckoutSession(t.Context(), done.ID); err != nil || read.Status != "complete" || read.URL != "" {
		t.Fatalf("complete session: %+v, %v", read, err)
	}
	if _, err := f.CompleteCheckout(done.ID); err == nil || !strings.Contains(err.Error(), "complete") {
		t.Fatalf("completed a complete session: %v", err)
	}
	if _, err := c.ExpireCheckoutSession(t.Context(), "cs_missing"); err == nil {
		t.Fatal("expired a missing session")
	}
	expectCode(t, raw(t, f, "POST", "/v1/checkout/sessions/"+done.ID+"/expire", url.Values{"unknown": {"x"}}, nil), 400, "parameter_unknown")
}

func TestCheckoutIdempotencyKeepsOneSession(t *testing.T) {
	f, c, _ := billingFixture(t, Options{})
	id := customer(t, c)
	params := stripe.CheckoutParams{Customer: id, Price: "price_base", OneTimePrices: []string{"price_setup"}, SuccessURL: "https://app/s", CancelURL: "https://app/c"}
	one, err := c.CreateCheckoutSession(t.Context(), params, "checkout:41:1")
	if err != nil {
		t.Fatal(err)
	}
	two, err := c.CreateCheckoutSession(t.Context(), params, "checkout:41:1")
	if err != nil || two.ID != one.ID || two.URL != one.URL {
		t.Fatalf("second answer %+v, %v", two, err)
	}
	f.mu.Lock()
	n := len(f.sessions)
	f.mu.Unlock()
	if n != 1 {
		t.Fatalf("the fake holds %d sessions, want 1", n)
	}
}

func TestSessionEventHoldsMetadata(t *testing.T) {
	f, c, _ := billingFixture(t, Options{})
	subscribe(t, f, c, 0, "price_setup")
	for _, e := range f.Events() {
		var object struct {
			Object   string            `json:"object"`
			Metadata map[string]string `json:"metadata"`
		}
		if err := json.Unmarshal(e.Data.Object, &object); err != nil {
			t.Fatal(err)
		}
		if object.Object == "checkout.session" && object.Metadata["tenant_id"] != "41" {
			t.Fatalf("event %s: metadata = %v", e.Type, object.Metadata)
		}
	}
}

func TestFirstInvoice(t *testing.T) {
	t.Run("no trial", func(t *testing.T) {
		f, c, delivered := billingFixture(t, Options{})
		cus, sub := subscribe(t, f, c, 0, "price_setup", "price_extra")
		if got := types(*delivered); !slices.Equal(got, []string{"checkout.session.completed", "customer.subscription.created", "invoice.paid"}) {
			t.Fatalf("events = %v", got)
		}
		invoices := f.Invoices(cus)
		if len(invoices) != 1 {
			t.Fatalf("invoices = %+v", invoices)
		}
		inv := invoices[0]
		if inv.BillingReason != "subscription_create" || inv.Status != "paid" || inv.Subscription != sub || inv.Customer != cus || inv.Currency != "usd" ||
			inv.Total != 6700 || inv.AmountPaid != 6700 || inv.AmountDue != 6700 || inv.AmountRemaining != 0 || len(inv.Lines) != 3 || hasLine(inv, "price_calls") {
			t.Fatalf("invoice = %+v", inv)
		}
		if l := lineOf(t, inv, "price_base"); l.Amount != 1000 || l.Quantity != 1 || !l.PeriodStart.Equal(start) || !l.PeriodEnd.Equal(start.Add(periodLength)) {
			t.Fatalf("base line = %+v", l)
		}
		if l := lineOf(t, inv, "price_setup"); l.Amount != 5000 || l.Quantity != 1 {
			t.Fatalf("setup line = %+v", l)
		}
		if l := lineOf(t, inv, "price_extra"); l.Amount != 700 || l.Quantity != 1 {
			t.Fatalf("extra line = %+v", l)
		}
	})
	// A trial invoice holds one zero-amount line for each licensed price, and no line
	// for a metered price (review REV-M6c2 finding 4, entry S14).
	trialEnd := start.Add(14 * 24 * time.Hour)
	t.Run("trial with a one-time item", func(t *testing.T) {
		f, c, _ := billingFixture(t, Options{})
		cus, _ := subscribe(t, f, c, 14, "price_setup")
		inv := f.Invoices(cus)[0]
		if len(inv.Lines) != 2 || hasLine(inv, "price_calls") || inv.Total != 5000 || inv.Status != "paid" {
			t.Fatalf("invoice = %+v", inv)
		}
		if l := lineOf(t, inv, "price_setup"); l.Amount != 5000 || l.Quantity != 1 {
			t.Fatalf("setup line = %+v", l)
		}
		if l := lineOf(t, inv, "price_base"); l.Amount != 0 || l.Quantity != 1 || !l.PeriodStart.Equal(start) || !l.PeriodEnd.Equal(trialEnd) || !strings.Contains(l.Description, "Trial") {
			t.Fatalf("trial line = %+v", l)
		}
	})
	t.Run("trial with no one-time item", func(t *testing.T) {
		f, c, delivered := billingFixture(t, Options{})
		cus, _ := subscribe(t, f, c, 14)
		inv := f.Invoices(cus)[0]
		if len(inv.Lines) != 1 || lineOf(t, inv, "price_base").Amount != 0 || inv.Total != 0 || inv.Status != "paid" {
			t.Fatalf("invoice = %+v", inv)
		}
		if got := types(*delivered); got[len(got)-1] != "invoice.paid" {
			t.Fatalf("events = %v", got)
		}
	})
	t.Run("the first payment never fails", func(t *testing.T) {
		f, c, _ := billingFixture(t, Options{})
		id := customer(t, c)
		f.FailPayments(id, true)
		s, err := c.CreateCheckoutSession(t.Context(), stripe.CheckoutParams{Customer: id, Price: "price_base", SuccessURL: "https://app/s", CancelURL: "https://app/c"}, "")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.CompleteCheckout(s.ID); err != nil {
			t.Fatal(err)
		}
		if inv := f.Invoices(id)[0]; inv.Status != "paid" {
			t.Fatalf("invoice = %+v", inv)
		}
	})
}

func TestPeriodChangeWithTieredUsage(t *testing.T) {
	f, c, delivered := billingFixture(t, Options{})
	cus, sub := subscribe(t, f, c, 0, "price_setup")
	end := start.Add(periodLength)
	// A meter event at the exact start of the period is in it.
	if err := usage(t, c, cus, "u1", 30, start); err != nil {
		t.Fatal(err)
	}
	if err := f.Advance(end.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	if n := len(f.Invoices(cus)); n != 1 {
		t.Fatalf("%d invoices before the period end", n)
	}
	if err := usage(t, c, cus, "u2", 100, end.Add(-2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	// A meter event at the exact end of the period is in the next period.
	if err := usage(t, c, cus, "u3", 1000, end); err != nil {
		t.Fatal(err)
	}
	before := len(*delivered)
	if err := f.Advance(end); err != nil {
		t.Fatal(err)
	}
	invoices := f.Invoices(cus)
	if len(invoices) != 2 {
		t.Fatalf("invoices = %+v", invoices)
	}
	inv := invoices[1]
	if inv.BillingReason != "subscription_cycle" || inv.Status != "paid" || inv.Subscription != sub || !inv.PeriodStart.Equal(start) || !inv.PeriodEnd.Equal(end) || hasLine(inv, "price_setup") {
		t.Fatalf("invoice = %+v", inv)
	}
	if l := lineOf(t, inv, "price_base"); l.Amount != 1000 || !l.PeriodStart.Equal(end) || !l.PeriodEnd.Equal(end.Add(periodLength)) {
		t.Fatalf("base line = %+v", l)
	}
	if l := lineOf(t, inv, "price_calls"); l.Quantity != 130 || l.Amount != 60 || !l.PeriodStart.Equal(start) || !l.PeriodEnd.Equal(end) {
		t.Fatalf("calls line = %+v", l)
	}
	if inv.Total != 1060 || inv.AmountPaid != 1060 {
		t.Fatalf("total = %d, paid = %d", inv.Total, inv.AmountPaid)
	}
	// A renewal sends invoice.paid, then customer.subscription.updated with the new
	// period (review REV-M6c2 finding 3, entry S30).
	if got := types((*delivered)[before:]); !slices.Equal(got, []string{"invoice.paid", "customer.subscription.updated"}) {
		t.Fatalf("events = %v", got)
	}
	checkPeriod(t, (*delivered)[before+1], "active", end, end.Add(periodLength))
	subs, err := c.ListSubscriptions(t.Context(), cus)
	if err != nil || subs[0].Items[0].CurrentPeriodEnd != end.Add(periodLength).Unix() {
		t.Fatalf("subscription = %+v, %v", subs, err)
	}
	// The event at the end of the first period is billed in the second period.
	if err := f.Advance(end.Add(periodLength)); err != nil {
		t.Fatal(err)
	}
	invoices = f.Invoices(cus)
	if len(invoices) != 3 || hasLine(invoices[2], "price_setup") {
		t.Fatalf("invoices = %+v", invoices)
	}
	if l := lineOf(t, invoices[2], "price_calls"); l.Quantity != 1000 || l.Amount != 1800 {
		t.Fatalf("second calls line = %+v", l)
	}
}

func TestAdvanceThreePeriods(t *testing.T) {
	f, c, _ := billingFixture(t, Options{})
	cus, _ := subscribe(t, f, c, 0)
	if err := f.Advance(start.Add(3 * periodLength)); err != nil {
		t.Fatal(err)
	}
	invoices := f.Invoices(cus)
	if len(invoices) != 4 {
		t.Fatalf("%d invoices, want 4", len(invoices))
	}
	for i, inv := range invoices[1:] {
		from := start.Add(time.Duration(i) * periodLength)
		if inv.BillingReason != "subscription_cycle" || !inv.PeriodStart.Equal(from) || !inv.PeriodEnd.Equal(from.Add(periodLength)) {
			t.Fatalf("invoice %d = %+v", i+1, inv)
		}
	}
	events := f.Events()[3:]
	if len(events) != 6 {
		t.Fatalf("events = %v", types(events))
	}
	for i, e := range events {
		want := "invoice.paid"
		if i%2 == 1 {
			want = "customer.subscription.updated"
		}
		if e.Type != want || e.Created != start.Add(time.Duration(i/2+1)*periodLength).Unix() {
			t.Fatalf("event %d = %s at %d", i, e.Type, e.Created)
		}
	}
	err := f.Advance(start.Add(time.Hour))
	if err == nil || !strings.Contains(err.Error(), "before the clock") || !strings.Contains(err.Error(), "\nTry: ") {
		t.Fatalf("moved the clock back: %v", err)
	}
}

func TestMeterEventWindowFollowsTheClock(t *testing.T) {
	f, c, _ := billingFixture(t, Options{})
	id := customer(t, c)
	now := start.Add(40 * 24 * time.Hour)
	if err := f.Advance(now); err != nil {
		t.Fatal(err)
	}
	for i, at := range []time.Time{now.Add(-35*24*time.Hour - time.Second), now.Add(5*time.Minute + time.Second), start} {
		if err := usage(t, c, id, "refused"+strconv.Itoa(i), 1, at); err == nil {
			t.Fatalf("accepted the timestamp %s", at)
		}
	}
	for i, at := range []time.Time{now.Add(-35 * 24 * time.Hour), now.Add(5 * time.Minute), now} {
		if err := usage(t, c, id, "accepted"+strconv.Itoa(i), 1, at); err != nil {
			t.Fatalf("refused the timestamp %s: %v", at, err)
		}
	}
}

// checkPeriod reads a subscription event and checks its status and the period of each item.
func checkPeriod(t *testing.T, e stripe.Event, status string, from, to time.Time) {
	t.Helper()
	var object struct {
		Status string `json:"status"`
		Items  struct {
			Data []struct {
				Start int64 `json:"current_period_start"`
				End   int64 `json:"current_period_end"`
			} `json:"data"`
		} `json:"items"`
	}
	if err := json.Unmarshal(e.Data.Object, &object); err != nil {
		t.Fatal(err)
	}
	if e.Type != "customer.subscription.updated" || object.Status != status || len(object.Items.Data) == 0 {
		t.Fatalf("event %s = %s", e.Type, e.Data.Object)
	}
	for _, item := range object.Items.Data {
		if item.Start != from.Unix() || item.End != to.Unix() {
			t.Fatalf("event %s has the period %d to %d, want %d to %d", e.Type, item.Start, item.End, from.Unix(), to.Unix())
		}
	}
}

// TestTrialEnd covers review REV-M6c2 finding 1 (entry S28). The trial is the first
// period. The vendor does not bill its usage, and the first payment after it makes
// the subscription active.
func TestTrialEnd(t *testing.T) {
	day := 24 * time.Hour
	trialEnd := start.Add(60 * day)
	f, c, delivered := billingFixture(t, Options{})
	cus, _ := subscribe(t, f, c, 60)
	if sub := subscriptionStatus(t, c, cus); sub.Status != "trialing" || sub.Items[0].CurrentPeriodEnd != trialEnd.Unix() {
		t.Fatalf("subscription = %+v", sub)
	}
	if err := f.Advance(start.Add(30 * day)); err != nil {
		t.Fatal(err)
	}
	if err := usage(t, c, cus, "trial", 500, start.Add(30*day)); err != nil {
		t.Fatal(err)
	}
	if n := len(f.Invoices(cus)); n != 1 {
		t.Fatalf("%d invoices in the trial, want 1", n)
	}
	before := len(*delivered)
	if err := f.Advance(trialEnd); err != nil {
		t.Fatal(err)
	}
	invoices := f.Invoices(cus)
	if len(invoices) != 2 {
		t.Fatalf("invoices = %+v", invoices)
	}
	inv := invoices[1]
	if inv.BillingReason != "subscription_cycle" || inv.Status != "paid" || inv.Total != 1000 || !inv.PeriodStart.Equal(start) || !inv.PeriodEnd.Equal(trialEnd) {
		t.Fatalf("invoice = %+v", inv)
	}
	for _, l := range inv.Lines {
		if l.Price == "price_calls" && l.Amount != 0 {
			t.Fatalf("the trial usage is billed: %+v", l)
		}
	}
	if l := lineOf(t, inv, "price_base"); l.Amount != 1000 || !l.PeriodStart.Equal(trialEnd) || !l.PeriodEnd.Equal(trialEnd.Add(periodLength)) {
		t.Fatalf("base line = %+v", l)
	}
	if got := types((*delivered)[before:]); !slices.Equal(got, []string{"invoice.paid", "customer.subscription.updated"}) {
		t.Fatalf("events = %v", got)
	}
	checkPeriod(t, (*delivered)[before+1], "active", trialEnd, trialEnd.Add(periodLength))
	if got := subscriptionStatus(t, c, cus).Status; got != "active" {
		t.Fatalf("status = %s", got)
	}
	// The next period bills no usage of the trial.
	if err := f.Advance(trialEnd.Add(periodLength)); err != nil {
		t.Fatal(err)
	}
	invoices = f.Invoices(cus)
	if len(invoices) != 3 {
		t.Fatalf("invoices = %+v", invoices)
	}
	if l := lineOf(t, invoices[2], "price_calls"); l.Quantity != 0 || l.Amount != 0 {
		t.Fatalf("calls line = %+v", l)
	}
}

// TestTrialEndPaymentFails checks that a failed first payment after a trial gives past_due.
func TestTrialEndPaymentFails(t *testing.T) {
	trialEnd := start.Add(14 * 24 * time.Hour)
	f, c, delivered := billingFixture(t, Options{})
	cus, _ := subscribe(t, f, c, 14)
	f.FailPayments(cus, true)
	before := len(*delivered)
	if err := f.Advance(trialEnd); err != nil {
		t.Fatal(err)
	}
	if got := types((*delivered)[before:]); !slices.Equal(got, []string{"invoice.payment_failed", "customer.subscription.updated"}) {
		t.Fatalf("events = %v", got)
	}
	checkPeriod(t, (*delivered)[before+1], "past_due", trialEnd, trialEnd.Add(periodLength))
}

// TestUnpaidMakesDraftInvoices covers review REV-M6c2 finding 2 (entry S29). After the
// final status unpaid, each new period makes a draft invoice with no payment try.
func TestUnpaidMakesDraftInvoices(t *testing.T) {
	end := start.Add(periodLength)
	f, c, delivered := billingFixture(t, Options{FinalStatus: "unpaid"})
	cus, _ := subscribe(t, f, c, 0)
	f.FailPayments(cus, true)
	if err := f.Advance(end.Add(3 * 24 * time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got := subscriptionStatus(t, c, cus).Status; got != "unpaid" {
		t.Fatalf("status = %s", got)
	}
	f.FailPayments(cus, false)
	before := len(*delivered)
	next := end.Add(periodLength)
	if err := f.Advance(next); err != nil {
		t.Fatal(err)
	}
	invoices := f.Invoices(cus)
	if len(invoices) != 3 {
		t.Fatalf("%d invoices, want 3: %+v", len(invoices), invoices)
	}
	inv := invoices[2]
	if inv.Status != "draft" || inv.BillingReason != "subscription_cycle" || inv.AttemptCount != 0 || !inv.NextPaymentAttempt.IsZero() || inv.AmountPaid != 0 ||
		inv.Total != 1000 || !inv.PeriodStart.Equal(end) || !inv.PeriodEnd.Equal(next) {
		t.Fatalf("invoice = %+v", inv)
	}
	if got := types((*delivered)[before:]); !slices.Equal(got, []string{"customer.subscription.updated"}) {
		t.Fatalf("events = %v", got)
	}
	checkPeriod(t, (*delivered)[before], "unpaid", next, next.Add(periodLength))
	if got := subscriptionStatus(t, c, cus).Status; got != "unpaid" {
		t.Fatalf("status = %s", got)
	}
	// No payment try comes for the draft.
	before = len(*delivered)
	if err := f.Advance(next.Add(10 * 24 * time.Hour)); err != nil {
		t.Fatal(err)
	}
	if n := len(*delivered) - before; n != 0 {
		t.Fatalf("%d events after the draft", n)
	}
}

func subscriptionStatus(t *testing.T, c *stripe.Client, cus string) stripe.Subscription {
	t.Helper()
	subs, err := c.ListSubscriptions(t.Context(), cus)
	if err != nil || len(subs) != 1 {
		t.Fatalf("subscriptions = %+v, %v", subs, err)
	}
	return subs[0]
}

func TestFailedPayment(t *testing.T) {
	end := start.Add(periodLength)
	for _, final := range []string{"canceled", "unpaid", "past_due"} {
		t.Run(final, func(t *testing.T) {
			f, c, delivered := billingFixture(t, Options{FinalStatus: final})
			cus, _ := subscribe(t, f, c, 0)
			f.FailPayments(cus, true)
			before := len(*delivered)
			if err := f.Advance(end); err != nil {
				t.Fatal(err)
			}
			inv := f.Invoices(cus)[1]
			if inv.Status != "open" || inv.AttemptCount != 1 || !inv.NextPaymentAttempt.Equal(end.Add(24*time.Hour)) || inv.AmountPaid != 0 || inv.AmountRemaining != 1000 {
				t.Fatalf("invoice = %+v", inv)
			}
			sub := subscriptionStatus(t, c, cus)
			if sub.Status != "past_due" {
				t.Fatalf("status = %s", sub.Status)
			}
			// The period moves ahead also when the payment fails (entry S20).
			if sub.Items[0].CurrentPeriodEnd != end.Add(periodLength).Unix() {
				t.Fatalf("period end = %d", sub.Items[0].CurrentPeriodEnd)
			}
			if got := types((*delivered)[before:]); !slices.Equal(got, []string{"invoice.payment_failed", "customer.subscription.updated"}) {
				t.Fatalf("events = %v", got)
			}
			failed, err := (*delivered)[before].Invoice()
			if err != nil || failed.AttemptCount != 1 || !failed.NextPaymentAttempt.Equal(end.Add(24*time.Hour)) || failed.Status != "open" {
				t.Fatalf("event invoice = %+v, %v", failed, err)
			}
			before = len(*delivered)
			// The 3 retries of the default come one day apart.
			if err := f.Advance(end.Add(3 * 24 * time.Hour)); err != nil {
				t.Fatal(err)
			}
			last := "customer.subscription.updated"
			if final == "canceled" {
				last = "customer.subscription.deleted"
			}
			if got := types((*delivered)[before:]); !slices.Equal(got, []string{"invoice.payment_failed", "invoice.payment_failed", "invoice.payment_failed", last}) {
				t.Fatalf("events = %v", got)
			}
			inv = f.Invoices(cus)[1]
			if inv.Status != "open" || inv.AttemptCount != 4 || !inv.NextPaymentAttempt.IsZero() {
				t.Fatalf("invoice = %+v", inv)
			}
			if got := subscriptionStatus(t, c, cus).Status; got != final {
				t.Fatalf("status = %s, want %s", got, final)
			}
			// No later try comes.
			before = len(*delivered)
			if err := f.Advance(end.Add(10 * 24 * time.Hour)); err != nil {
				t.Fatal(err)
			}
			if n := len(*delivered) - before; n != 0 {
				t.Fatalf("%d events after the last try", n)
			}
		})
	}
}

func TestPaymentPassesAfterFailure(t *testing.T) {
	end := start.Add(periodLength)
	f, c, delivered := billingFixture(t, Options{PaymentRetries: 2})
	cus, _ := subscribe(t, f, c, 0)
	f.FailPayments(cus, true)
	if err := f.Advance(end); err != nil {
		t.Fatal(err)
	}
	f.FailPayments(cus, false)
	before := len(*delivered)
	if err := f.Advance(end.Add(24 * time.Hour)); err != nil {
		t.Fatal(err)
	}
	inv := f.Invoices(cus)[1]
	if inv.Status != "paid" || inv.AttemptCount != 2 || inv.AmountPaid != 1000 || inv.AmountRemaining != 0 || !inv.NextPaymentAttempt.IsZero() {
		t.Fatalf("invoice = %+v", inv)
	}
	if got := subscriptionStatus(t, c, cus).Status; got != "active" {
		t.Fatalf("status = %s", got)
	}
	if got := types((*delivered)[before:]); !slices.Equal(got, []string{"invoice.paid", "customer.subscription.updated"}) {
		t.Fatalf("events = %v", got)
	}
}

func TestEventInvoiceReadsTheFake(t *testing.T) {
	f, c, _ := billingFixture(t, Options{})
	cus, sub := subscribe(t, f, c, 0, "price_setup")
	if err := usage(t, c, cus, "u1", 130, start.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	f.FailPayments(cus, true)
	if err := f.Advance(start.Add(periodLength)); err != nil {
		t.Fatal(err)
	}
	stored := f.Invoices(cus)
	var read []stripe.Invoice
	for _, e := range f.Events() {
		if !strings.HasPrefix(e.Type, "invoice.") {
			if _, err := e.Invoice(); err == nil {
				t.Fatalf("event %s is not an invoice and gave no error", e.Type)
			}
			continue
		}
		inv, err := e.Invoice()
		if err != nil {
			t.Fatal(err)
		}
		read = append(read, inv)
	}
	if len(read) != 2 || read[0].Subscription != sub || read[1].NextPaymentAttempt.IsZero() {
		t.Fatalf("read = %+v", read)
	}
	for i := range read {
		got, _ := json.Marshal(read[i])
		want, _ := json.Marshal(utc(stored[i]))
		if string(got) != string(want) {
			t.Fatalf("invoice %d from the event =\n%s\nwant\n%s", i, got, want)
		}
	}
	if l := lineOf(t, read[1], "price_calls"); l.Quantity != 130 || l.Amount != 60 {
		t.Fatalf("calls line = %+v", l)
	}
}

// utc gives each time of an invoice in UTC, as Event.Invoice does.
func utc(inv stripe.Invoice) stripe.Invoice {
	conv := func(t time.Time) time.Time {
		if t.IsZero() {
			return t
		}
		return t.UTC()
	}
	inv.NextPaymentAttempt, inv.PeriodStart, inv.PeriodEnd = conv(inv.NextPaymentAttempt), conv(inv.PeriodStart), conv(inv.PeriodEnd)
	for i := range inv.Lines {
		inv.Lines[i].PeriodStart, inv.Lines[i].PeriodEnd = conv(inv.Lines[i].PeriodStart), conv(inv.Lines[i].PeriodEnd)
	}
	return inv
}

func TestProvenance(t *testing.T) {
	if err := devfakes.CheckFacts(Provenance, []string{expireRoute}); err != nil {
		t.Fatal(err)
	}
	if len(Provenance) != 30 {
		t.Fatalf("%d entries, want 30", len(Provenance))
	}
	byID := map[string]devfakes.Fact{}
	for _, fact := range Provenance {
		byID[fact.ID] = fact
	}
	// Review REV-M6c2 findings 5 and 6.
	if s3 := byID["S3"]; s3.URL != "https://docs.stripe.com/subscriptions/pricing-models/tiered-pricing#add-a-flat-rate" {
		t.Fatalf("S3 cites %s", s3.URL)
	}
	if s17 := byID["S17"]; s17.Status != "partly" || !strings.Contains(s17.Reason, "Automations") {
		t.Fatalf("S17 = %+v", s17)
	}
	for i, fact := range Provenance {
		if want := "S" + strconv.Itoa(i+1); fact.ID != want {
			t.Fatalf("entry %d has the ID %s, want %s", i+1, fact.ID, want)
		}
		if fact.URL != "" && !strings.HasPrefix(fact.URL, "https://docs.stripe.com/") {
			t.Fatalf("entry %s has the page %s", fact.ID, fact.URL)
		}
	}
}
