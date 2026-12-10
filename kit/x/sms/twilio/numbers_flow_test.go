package twilio_test

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stopyellingatme/spinup/kit/jobs"
	"github.com/stopyellingatme/spinup/kit/x/sms"
	"github.com/stopyellingatme/spinup/kit/x/sms/twilio"
	"github.com/stopyellingatme/spinup/kit/x/sms/twilio/twiliofake"
	"github.com/stopyellingatme/spinup/kit/x/webhooks"
	"github.com/stopyellingatme/spinup/kit/x/webhooks/webhookstest"
)

// fictionArea is the area code of the search of the flow. The fake offers the numbers
// 555-0100 to 555-0104 of it, which are in the range that is reserved for fiction.
const fictionArea = "201"

var fictionOffer = regexp.MustCompile(`^\+1201555010[0-4]$`)

// failBuy is a transport over the fake. When it is armed, it calls FailNext on the
// purchase path just before the next purchase, so that the fake answers 500 and buys
// nothing. A read of the same path does not use the failure up.
//
// When lose is set, the next purchase goes through lostAnswer: the fake buys, and the
// answer gets lost. The value is the status of lostAnswer, and -1 means the time limit.
type failBuy struct {
	fake  *twiliofake.Fake
	next  http.RoundTripper
	armed atomic.Bool
	lose  atomic.Int64
}

func (b *failBuy) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Method == http.MethodPost && r.URL.Path == numbersPath {
		if b.armed.CompareAndSwap(true, false) {
			b.fake.FailNext(numbersPath, http.StatusInternalServerError, 0)
		}
		if status := b.lose.Swap(0); status != 0 {
			return lostAnswer{next: b.next, status: int(max(status, 0))}.RoundTrip(r)
		}
	}
	return b.next.RoundTrip(r)
}

// numbersFlow is the service with the number side of the real adapter, the fake, and a webhooks module.
type numbersFlow struct {
	*flow
	buy *failBuy
}

// newNumbersFlow builds the service as the two programs do (ADR 0054 section 9.3):
// WithNumbers with the adapter, then UseInboundURL with Module.URL after the module exists.
func newNumbersFlow(t *testing.T) *numbersFlow {
	t.Helper()
	pool := flowDB(t)
	ctx := t.Context()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	fl := &flow{t: t, pool: pool, target: &inProcess{}}
	if err := pool.QueryRow(ctx, `INSERT INTO tenants (name) VALUES ('Tenant A') RETURNING id`).Scan(&fl.tenant); err != nil {
		t.Fatal(err)
	}
	fl.fake = twiliofake.New(twiliofake.Options{AccountSID: testSID, AuthToken: testToken, Now: clock, Client: &http.Client{Transport: fl.target}})
	buy := &failBuy{fake: fl.fake, next: fl.fake.Transport()}
	p, err := twilio.New(configDev(), twilio.Env{AccountSID: testSID, AuthToken: testToken}, twilio.WithTransport(buy), twilio.NoWait())
	if err != nil {
		t.Fatal(err)
	}
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	fl.svc, err = sms.New(pool, p, sms.WithVendorStorage(sms.KeepAtVendor), sms.WithClock(clock), sms.WithReceiver(p),
		sms.WithNumbers(p), sms.WithMaxNumbers(5), sms.WithLogger(quiet))
	if err != nil {
		t.Fatal(err)
	}
	b, err := fl.svc.Binding(nil)
	if err != nil {
		t.Fatal(err)
	}
	jc, err := jobs.New(pool, jobs.WithLogger(quiet))
	if err != nil {
		t.Fatal(err)
	}
	fl.m, err = webhooks.New(pool, []webhooks.Binding{b}, webhooks.WithJobs(jc), webhooks.WithClock(clock), webhooks.WithLogger(quiet), webhooks.WithOrigin(hookOrigin))
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.Handle(webhooks.Pattern, fl.m)
	fl.target.h = mux
	address, err := fl.m.URL("twilio_sms")
	if err != nil {
		t.Fatal(err)
	}
	if err := fl.svc.UseInboundURL(address); err != nil {
		t.Fatal(err)
	}
	return &numbersFlow{flow: fl, buy: buy}
}

// purchases returns the number of purchase requests at the fake.
func (nf *numbersFlow) purchases() int {
	n := 0
	for _, r := range nf.fake.Requests() {
		if r.Method == http.MethodPost && r.Path == numbersPath {
			n++
		}
	}
	return n
}

// buyNumber calls BuyNumber and fails the test on an error.
func (nf *numbersFlow) buyNumber(number, key string) sms.NumberOrder {
	nf.t.Helper()
	o, err := nf.svc.BuyNumber(nf.t.Context(), nf.tenant, number, key)
	if err != nil {
		nf.t.Fatalf("BuyNumber: %v", err)
	}
	return o
}

// claim returns the claim tag and the inbound address of an order.
func (nf *numbersFlow) claim(id int64) (tag, inbound string) {
	nf.t.Helper()
	if err := nf.pool.QueryRow(nf.t.Context(), `SELECT claim_tag, inbound_url FROM sms_number_orders WHERE id = $1`, id).Scan(&tag, &inbound); err != nil {
		nf.t.Fatal(err)
	}
	return tag, inbound
}

// owned returns the entry of number in the account of the fake.
func (nf *numbersFlow) owned(number string) (twiliofake.OwnedNumber, bool) {
	i := slices.IndexFunc(nf.fake.Owned(), func(o twiliofake.OwnedNumber) bool { return o.Number == number })
	if i < 0 {
		return twiliofake.OwnedNumber{}, false
	}
	return nf.fake.Owned()[i], true
}

// lateBuy is the work of a vendor that bought after the answer got lost: one purchase at the
// fake with the claim tag and the inbound address of the order.
func (nf *numbersFlow) lateBuy(number string, id int64) {
	nf.t.Helper()
	tag, inbound := nf.claim(id)
	form := url.Values{"PhoneNumber": {number}, "SmsUrl": {inbound}, "SmsMethod": {http.MethodPost}, "FriendlyName": {tag}}
	r, err := http.NewRequestWithContext(nf.t.Context(), http.MethodPost, "https://api.twilio.com"+numbersPath, strings.NewReader(form.Encode()))
	if err != nil {
		nf.t.Fatal(err)
	}
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.SetBasicAuth(testSID, testToken)
	res, err := nf.fake.Transport().RoundTrip(r)
	if err != nil {
		nf.t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusCreated {
		nf.t.Fatalf("the late purchase at the fake got %d, want 201", res.StatusCode)
	}
}

// TestNumbersFlow is the flow test of ADR 0054 section 9.7 with PostgreSQL, the real
// service, the real adapter, and the fake: a search, a purchase, the guard of one key,
// a number of the account, an order with no answer, a late purchase, a STOP to the
// bought number, and a release.
func TestNumbersFlow(t *testing.T) {
	t.Parallel()
	nf := newNumbersFlow(t)
	ctx := t.Context()

	// A search returns the fiction numbers of the fake.
	found, err := nf.svc.SearchNumbers(ctx, nf.tenant, sms.NumberSearch{Country: "US", AreaCode: fictionArea, Limit: 5})
	if err != nil {
		t.Fatal(err)
	}
	if len(found) != 5 {
		t.Fatalf("SearchNumbers returned %d numbers, want 5", len(found))
	}
	numbers := make([]string, len(found))
	for i, a := range found {
		if !fictionOffer.MatchString(a.Number) || !a.SMS {
			t.Fatalf("SearchNumbers returned %+v, want a fiction number that can send texts", a)
		}
		numbers[i] = a.Number
	}

	// A purchase with a key gives a bought order and a row of sms_numbers. The fake holds the
	// number with the claim tag of the order and the address of UseInboundURL.
	bought := numbers[0]
	o := nf.buyNumber(bought, "setup:1")
	if o.Status != sms.OrderBought || !strings.HasPrefix(o.ProviderID, "PN") || o.Number != bought {
		t.Fatalf("BuyNumber = %+v, want a bought order with a number SID", o)
	}
	if n := nf.count(`SELECT count(*) FROM sms_numbers WHERE tenant_id = $1 AND number = $2`, nf.tenant, bought); n != 1 {
		t.Fatalf("sms_numbers holds %d rows of the bought number, want 1", n)
	}
	tag, inbound := nf.claim(o.ID)
	if inbound != hookURL {
		t.Fatalf("the order has the inbound address %q, want %q", inbound, hookURL)
	}
	got, ok := nf.owned(bought)
	if !ok || got.SID != o.ProviderID || got.Tag != tag || got.InboundURL != hookURL {
		t.Fatalf("the fake holds %+v for the bought number, want the SID %s, the tag %s, and the address %s", got, o.ProviderID, tag, hookURL)
	}
	if nf.purchases() != 1 {
		t.Fatalf("the fake got %d purchase requests, want 1", nf.purchases())
	}

	// A second call with the key returns the order and makes no second purchase request.
	again := nf.buyNumber(bought, "setup:1")
	if again.ID != o.ID || again.Status != sms.OrderBought {
		t.Fatalf("the second call = %+v, want the order %d as bought", again, o.ID)
	}
	if nf.purchases() != 1 {
		t.Fatalf("the second call with the key made a purchase request: %d in total", nf.purchases())
	}

	// A number that the account has already gives a failed order with no purchase request.
	nf.fake.AddNumber(numFree, "")
	owned := nf.buyNumber(numFree, "setup:2")
	if owned.Status != sms.OrderFailed || owned.Code != "already_owned" {
		t.Fatalf("BuyNumber of a number of the account = %+v, want failed with already_owned", owned)
	}
	if nf.purchases() != 1 {
		t.Fatal("the purchase of a number of the account made a purchase request")
	}

	// A purchase with no answer gives an unknown order. The fake bought nothing and offers
	// nothing after it, so the order stays unknown after a settle, with no purchase request.
	nf.buy.armed.Store(true)
	lost := nf.buyNumber(numbers[1], "setup:3")
	if lost.Status != sms.OrderUnknown {
		t.Fatalf("BuyNumber with a failed purchase = %+v, want unknown", lost)
	}
	nf.fake.Offer()
	before := nf.purchases()
	settled := nf.buyNumber(numbers[1], "setup:3")
	if settled.ID != lost.ID || settled.Status != sms.OrderUnknown || settled.Code != "not_found_yet" {
		t.Fatalf("the settle = %+v, want the order %d as unknown with not_found_yet", settled, lost.ID)
	}
	if nf.purchases() != before {
		t.Fatal("the settle made a purchase request")
	}
	if _, ok := nf.owned(numbers[1]); ok {
		t.Fatal("the fake holds the number of the failed purchase")
	}

	// A purchase with no answer, and a vendor that did buy: a settle gives bought.
	nf.fake.Offer(numbers[2])
	nf.buy.armed.Store(true)
	late := nf.buyNumber(numbers[2], "setup:4")
	if late.Status != sms.OrderUnknown {
		t.Fatalf("BuyNumber with a failed purchase = %+v, want unknown", late)
	}
	nf.lateBuy(numbers[2], late.ID)
	before = nf.purchases()
	settled = nf.buyNumber(numbers[2], "setup:4")
	if settled.ID != late.ID || settled.Status != sms.OrderBought || settled.ProviderID == "" {
		t.Fatalf("the settle = %+v, want the order %d as bought", settled, late.ID)
	}
	if nf.purchases() != before {
		t.Fatal("the settle made a purchase request")
	}
	if n := nf.count(`SELECT count(*) FROM sms_numbers WHERE tenant_id = $1 AND number = $2`, nf.tenant, numbers[2]); n != 1 {
		t.Fatalf("sms_numbers holds %d rows of the settled number, want 1", n)
	}

	// An inbound STOP to the bought number reaches the consent ledger of the tenant.
	nf.optIn(person, "f1")
	sid := nf.inbound(person, bought, "STOP")
	if sent := nf.target.deliveries(); len(sent) != 1 || sent[0].url != hookURL {
		t.Fatalf("the fake sent %d replies, want 1 to %s", len(sent), hookURL)
	}
	if n := webhookstest.Run(t, nf.m); n != 1 {
		t.Fatalf("Run = %d, want 1", n)
	}
	if s := nf.status(sid); s != "done" {
		t.Fatalf("the event of the STOP is %s, want done", s)
	}
	list := nf.ledger(person)
	if last := list[len(list)-1]; last.Kind != "stop" || last.Source != "inbound" || last.SourceRef != sid {
		t.Fatalf("ledger = %+v, want a stop row with the source inbound and the reference %s", list, sid)
	}

	// A release removes the number at the fake and the row of sms_numbers.
	if err := nf.svc.ReleaseNumber(ctx, nf.tenant, bought); err != nil {
		t.Fatal(err)
	}
	if _, ok := nf.owned(bought); ok {
		t.Fatal("the fake still holds the released number")
	}
	if n := nf.count(`SELECT count(*) FROM sms_numbers WHERE number = $1`, bought); n != 0 {
		t.Fatalf("sms_numbers holds %d rows of the released number, want 0", n)
	}
	orders, err := nf.svc.NumberOrders(ctx, nf.pool, nf.tenant)
	if err != nil {
		t.Fatal(err)
	}
	if i := slices.IndexFunc(orders, func(x sms.NumberOrder) bool { return x.ID == o.ID }); i < 0 || orders[i].Status != sms.OrderReleased {
		t.Fatalf("the orders are %+v, want the order %d as released", orders, o.ID)
	}
}

// TestNumbersAnswerLost is finding 1 of the review of M5c-2: the vendor bought the
// number, and the answer got lost (a time limit or a 500). The order is unknown after
// one purchase request, and the settle read makes it bought with no second purchase.
func TestNumbersAnswerLost(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		lose int64
		code string
	}{
		{"a time limit", -1, "timeout"},
		{"a 500", http.StatusInternalServerError, "http_500"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			nf := newNumbersFlow(t)
			const number = "+12015550102"
			nf.buy.lose.Store(c.lose)
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			o, err := nf.svc.BuyNumber(ctx, nf.tenant, number, "setup:lost")
			if err != nil {
				t.Fatal(err)
			}
			if o.Status != sms.OrderUnknown || o.Code != c.code {
				t.Fatalf("BuyNumber = %+v, want unknown with the code %s", o, c.code)
			}
			if nf.purchases() != 1 {
				t.Fatalf("the fake got %d purchase requests, want 1", nf.purchases())
			}
			got, ok := nf.owned(number)
			tag, inbound := nf.claim(o.ID)
			if !ok || got.Tag != tag || got.InboundURL != inbound {
				t.Fatalf("the fake holds %+v, %v, want the number with the claim tag and the address of the order", got, ok)
			}
			if n := nf.count(`SELECT count(*) FROM sms_numbers WHERE number = $1`, number); n != 0 {
				t.Fatalf("sms_numbers holds %d rows of the unknown order, want 0", n)
			}
			settled := nf.buyNumber(number, "setup:lost")
			if settled.ID != o.ID || settled.Status != sms.OrderBought || settled.ProviderID != got.SID {
				t.Fatalf("the settle = %+v, want the order %d as bought with %s", settled, o.ID, got.SID)
			}
			if nf.purchases() != 1 {
				t.Fatal("the settle made a purchase request")
			}
			if n := nf.count(`SELECT count(*) FROM sms_numbers WHERE tenant_id = $1 AND number = $2`, nf.tenant, number); n != 1 {
				t.Fatalf("sms_numbers holds %d rows of the settled number, want 1", n)
			}
		})
	}
}
