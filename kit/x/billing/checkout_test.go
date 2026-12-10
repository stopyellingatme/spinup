package billing

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stopyellingatme/spinup/kit/auth"
	"github.com/stopyellingatme/spinup/kit/auth/authtest"
	"github.com/stopyellingatme/spinup/kit/httpx"
	"github.com/stopyellingatme/spinup/kit/x/billing/stripe"
	"github.com/stopyellingatme/spinup/kit/x/billing/stripe/stripefake"
)

// setupStripePrice is the one-time price pro_setup of the fake.
func setupStripePrice(change func(*stripe.Price)) stripe.Price {
	p := stripe.Price{ID: "price_pro_setup", LookupKey: "pro_setup", Currency: "usd", UnitAmount: 5000, Active: true, Type: "one_time", BillingScheme: "per_unit",
		Product: stripe.Product{ID: "prod_setup", Name: "Setup"}}
	if change != nil {
		change(&p)
	}
	return p
}

// setupConfig is testConfig with the setup price pro_setup on the plan pro.
func setupConfig() *Config {
	cfg := testConfig()
	cfg.Plans[1].SetupPrice = "pro_setup"
	return &cfg
}

// tenantsFixture is a fixture with the setup price and the tenants of authtest.TwoTenants.
type tenantsFixture struct {
	*fixture
	fx authtest.Fixture
	h  http.Handler
}

func newTenantsFixture(t *testing.T, fo fixtureOptions) *tenantsFixture {
	t.Helper()
	if fo.cfg == nil {
		fo.cfg = setupConfig()
	}
	if fo.prices == nil {
		fo.prices = []stripe.Price{setupStripePrice(nil)}
	}
	f := newFixture(t, fo)
	mux := http.NewServeMux()
	f.svc.Routes(f.auth)(mux)
	return &tenantsFixture{fixture: f, fx: authtest.TwoTenants(t, f.pool, testRoles()), h: httpx.Chain(mux, f.auth.Middleware())}
}

// checkout sends POST /api/me/billing/checkout for the price as the user.
func (tf *tenantsFixture) checkout(u auth.User, price string) *httptest.ResponseRecorder {
	r := httptest.NewRequestWithContext(tf.t.Context(), "POST", "http://api.test"+SessionPrefix+"/checkout", strings.NewReader(`{"price":"`+price+`"}`))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	authtest.AsUser(tf.h, u).ServeHTTP(w, r)
	return w
}

// sessionRequests returns the create requests of Checkout sessions.
func (f *fixture) sessionRequests() []stripefake.Request {
	var out []stripefake.Request
	for _, r := range f.fake.Requests() {
		if r.Method == http.MethodPost && r.Path == "/v1/checkout/sessions" {
			out = append(out, r)
		}
	}
	return out
}

// lastSession returns the newest create request of a Checkout session.
func (f *fixture) lastSession() stripefake.Request {
	f.t.Helper()
	list := f.sessionRequests()
	if len(list) == 0 {
		f.t.Fatal("no Checkout session request")
	}
	return list[len(list)-1]
}

// sessionOf returns the session ID of the URL of a Checkout answer.
func sessionOf(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	expect(t, w, http.StatusOK)
	url, _ := decode(t, w)["url"].(string)
	if !strings.HasPrefix(url, "https://checkout.stripe.fake/") {
		t.Fatalf("url = %q", url)
	}
	return url[strings.LastIndex(url, "/")+1:]
}

type checkoutRow struct {
	attempt   int64
	digest    string
	sessionID *string
	expiresAt *time.Time
}

func (f *fixture) checkoutRow(tenant int64) checkoutRow {
	f.t.Helper()
	var row checkoutRow
	if err := f.pool.QueryRow(f.t.Context(), `SELECT attempt, request_digest, session_id, expires_at FROM billing_checkout_sessions WHERE tenant_id=$1`, tenant).
		Scan(&row.attempt, &row.digest, &row.sessionID, &row.expiresAt); err != nil {
		f.t.Fatal(err)
	}
	return row
}

func hasSetupItem(r stripefake.Request) bool {
	for key, values := range r.Form {
		if strings.HasPrefix(key, "line_items[") && strings.HasSuffix(key, "][price]") && len(values) == 1 && values[0] == "price_pro_setup" {
			return true
		}
	}
	return false
}

// TestCheckoutSetupItem checks the item rule of ADR 0052 section 8.1.
func TestCheckoutSetupItem(t *testing.T) {
	tf := newTenantsFixture(t, fixtureOptions{})
	fx := tf.fx

	// A tenant with no subscription row gets the one-time item with the quantity 1.
	sessionOf(t, tf.checkout(fx.AdminA, "pro_monthly"))
	req := tf.lastSession()
	form := req.Form
	if form.Get("line_items[0][price]") != "price_pro_m" || form.Get("line_items[1][price]") != "price_pro_setup" || form.Get("line_items[1][quantity]") != "1" {
		t.Fatalf("form = %v", form)
	}
	if form.Get("metadata[setup_price]") != "pro_setup" || form.Get("metadata[tenant_id]") != strconv.FormatInt(fx.TenantA, 10) {
		t.Fatalf("metadata = %v", form)
	}
	if got := req.Headers.Get("Idempotency-Key"); got != "checkout:"+strconv.FormatInt(fx.TenantA, 10)+":1" {
		t.Fatalf("Idempotency-Key = %q", got)
	}
	if got, want := form.Get("expires_at"), strconv.FormatInt(testStart.Add(time.Hour).Unix(), 10); got != want {
		t.Fatalf("expires_at = %s, want %s", got, want)
	}

	// A tenant with a cancelled subscription row is not a new tenant.
	customer := tf.customer(fx.TenantB)
	if _, err := tf.pool.Exec(t.Context(), `INSERT INTO billing_subscriptions (id, tenant_id, customer_id, status, plan, price_lookup_key) VALUES ('sub_old', $1, $2, 'canceled', 'pro', 'pro_monthly')`, fx.TenantB, customer); err != nil {
		t.Fatal(err)
	}
	sessionOf(t, tf.checkout(fx.AdminB, "pro_monthly"))
	if req := tf.lastSession(); hasSetupItem(req) || req.Form.Get("metadata[setup_price]") != "" {
		t.Fatalf("a tenant with a cancelled subscription got the item: %v", req.Form)
	}

	// A tenant that paid the item and has no subscription row gets no item (section 8.1).
	paid := auth.User{Email: "paid@example.test", Role: "manager"}
	paid.ID = tf.user(paid.Email, paid.Role)
	paid.TenantID = tf.tenant(paid.ID)
	if _, err := tf.pool.Exec(t.Context(), `INSERT INTO billing_checkout_sessions (tenant_id, setup_paid_at, setup_paid_session) VALUES ($1, now(), 'cs_test_paid')`, paid.TenantID); err != nil {
		t.Fatal(err)
	}
	sessionOf(t, tf.checkout(paid, "pro_monthly"))
	if req := tf.lastSession(); hasSetupItem(req) || req.Form.Get("metadata[setup_price]") != "" {
		t.Fatalf("a tenant that paid the item got it again: %v", req.Form)
	}

	// A plan with no setup_price sends no one-time item.
	other := auth.User{Email: "team@example.test", Role: "manager"}
	other.ID = tf.user(other.Email, other.Role)
	other.TenantID = tf.tenant(other.ID)
	sessionOf(t, tf.checkout(other, "team_monthly"))
	if req := tf.lastSession(); hasSetupItem(req) || req.Form.Get("metadata[setup_price]") != "" || req.Form.Has("line_items[1][quantity]") {
		t.Fatalf("a plan with no setup price got an item: %v", req.Form)
	}
}

// TestCheckoutSetupPriceRefusals checks each refusal of ADR 0052 section 8.3.
func TestCheckoutSetupPriceRefusals(t *testing.T) {
	for name, prices := range map[string][]stripe.Price{
		"not active": {setupStripePrice(func(p *stripe.Price) { p.Active = false })},
		"recurring": {setupStripePrice(func(p *stripe.Price) {
			p.Type, p.Recurring = "recurring", &stripe.Recurring{Interval: "month", IntervalCount: 1, UsageType: "licensed"}
		})},
		"another currency": {setupStripePrice(func(p *stripe.Price) { p.Currency = "eur" })},
		"missing":          {},
	} {
		t.Run(name, func(t *testing.T) {
			tf := newTenantsFixture(t, fixtureOptions{prices: prices})
			w := tf.checkout(tf.fx.AdminA, "pro_monthly")
			expect(t, w, http.StatusServiceUnavailable)
			if !strings.Contains(w.Body.String(), "one-time price of the plan") {
				t.Fatalf("body = %s", w.Body)
			}
			if n := len(tf.sessionRequests()); n != 0 {
				t.Fatalf("%d session requests, want 0", n)
			}
			if !strings.Contains(tf.logs.String(), "lookup_key=pro_setup") {
				t.Fatalf("no log line names the setup price: %s", tf.logs)
			}
		})
	}
}

// TestCheckoutOneOpenSession checks two requests of one tenant at one time for
// the same price (ADR 0052 section 8.7, finding 1 of the review).
func TestCheckoutOneOpenSession(t *testing.T) {
	tf := newTenantsFixture(t, fixtureOptions{})
	fx := tf.fx
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	tf.svc.checkoutHook = func(stage string) error {
		if stage == "committed" {
			once.Do(func() { close(entered); <-release })
		}
		return nil
	}
	answers := make([]*httptest.ResponseRecorder, 2)
	var wg sync.WaitGroup
	wg.Go(func() { answers[0] = tf.checkout(fx.AdminA, "pro_monthly") })
	<-entered
	wg.Go(func() { answers[1] = tf.checkout(fx.AdminA, "pro_monthly") })
	// The second request waits for the lock of the first one.
	deadline := time.Now().Add(5 * time.Second)
	for tf.count(`SELECT count(*) FROM pg_locks WHERE locktype = 'advisory'
AND database = (SELECT oid FROM pg_database WHERE datname = current_database())
AND classid::bigint = ((hashtext('billing-checkout:tenant:' || $1::bigint)::bigint >> 32) & 4294967295)
AND objid::bigint = (hashtext('billing-checkout:tenant:' || $1::bigint)::bigint & 4294967295) AND objsubid = 1 AND NOT granted`, fx.TenantA) == 0 {
		if time.Now().After(deadline) {
			close(release)
			t.Fatal("the second request does not wait for the lock")
		}
		time.Sleep(10 * time.Millisecond)
	}
	close(release)
	wg.Wait()
	first, second := sessionOf(t, answers[0]), sessionOf(t, answers[1])
	if first != second || answers[0].Body.String() != answers[1].Body.String() {
		t.Fatalf("two answers: %s and %s", answers[0].Body, answers[1].Body)
	}
	if n := len(tf.sessionRequests()); n != 1 {
		t.Fatalf("the fake got %d session requests, want 1", n)
	}
	row := tf.checkoutRow(fx.TenantA)
	if row.attempt != 1 || row.sessionID == nil || *row.sessionID != first || row.expiresAt == nil || !row.expiresAt.Equal(testStart.Add(time.Hour)) {
		t.Fatalf("row = %+v", row)
	}
	req := tf.lastSession()
	if req.Headers.Get("Idempotency-Key") != "checkout:"+strconv.FormatInt(fx.TenantA, 10)+":1" || req.Form.Get("expires_at") != strconv.FormatInt(testStart.Add(time.Hour).Unix(), 10) {
		t.Fatalf("request = %+v", req)
	}
	// The table and the log hold no URL of a session.
	if n := tf.count(`SELECT count(*) FROM billing_checkout_sessions c WHERE row_to_json(c)::text LIKE '%://%'`); n != 0 {
		t.Fatal("billing_checkout_sessions holds a URL")
	}
	if strings.Contains(tf.logs.String(), "checkout.stripe.fake") || strings.Contains(tf.logs.String(), "://checkout") {
		t.Fatalf("a log line holds the URL: %s", tf.logs)
	}
}

// TestCheckoutAnotherPriceEndsTheFirstSession checks the expire step of ADR 0052 section 8.7.
func TestCheckoutAnotherPriceEndsTheFirstSession(t *testing.T) {
	tf := newTenantsFixture(t, fixtureOptions{})
	fx := tf.fx
	first := sessionOf(t, tf.checkout(fx.AdminA, "pro_monthly"))
	second := sessionOf(t, tf.checkout(fx.AdminA, "pro_yearly"))
	if first == second {
		t.Fatal("another price got the same session")
	}
	old, err := tf.client.GetCheckoutSession(t.Context(), first)
	if err != nil {
		t.Fatal(err)
	}
	if old.Status != "expired" || old.URL != "" {
		t.Fatalf("the first session = %+v, want expired with no URL", old)
	}
	if _, err := tf.fake.CompleteCheckout(first); err == nil {
		t.Fatal("CompleteCheckout of the expired session did not fail")
	}
	now, err := tf.client.GetCheckoutSession(t.Context(), second)
	if err != nil {
		t.Fatal(err)
	}
	if now.Status != "open" {
		t.Fatalf("the second session has the status %s", now.Status)
	}
	req := tf.lastSession()
	if req.Headers.Get("Idempotency-Key") != "checkout:"+strconv.FormatInt(fx.TenantA, 10)+":2" || req.Form.Get("line_items[0][price]") != "price_pro_y" {
		t.Fatalf("request = %+v", req)
	}
	if row := tf.checkoutRow(fx.TenantA); row.attempt != 2 || row.sessionID == nil || *row.sessionID != second {
		t.Fatalf("row = %+v", row)
	}
	// The same price again gets the open session.
	if again := sessionOf(t, tf.checkout(fx.AdminA, "pro_yearly")); again != second {
		t.Fatalf("the same price got %s, want %s", again, second)
	}
	if n := len(tf.sessionRequests()); n != 2 {
		t.Fatalf("%d session requests, want 2", n)
	}
}

// TestCheckoutCompleteBeforeSync checks a request while the first session is
// complete and no sync ran (ADR 0052 section 8.7, step 4).
func TestCheckoutCompleteBeforeSync(t *testing.T) {
	tf := newTenantsFixture(t, fixtureOptions{})
	fx := tf.fx
	first := sessionOf(t, tf.checkout(fx.AdminA, "pro_monthly"))
	if _, err := tf.fake.CompleteCheckout(first); err != nil {
		t.Fatal(err)
	}
	for _, price := range []string{"pro_monthly", "pro_yearly"} {
		w := tf.checkout(fx.AdminA, price)
		expect(t, w, http.StatusConflict)
		if !strings.Contains(w.Body.String(), "Try: open the billing page.") {
			t.Fatalf("body = %s", w.Body)
		}
	}
	if n := len(tf.sessionRequests()); n != 1 {
		t.Fatalf("the fake got %d session requests, want 1", n)
	}
	// After the sync, the guard of ADR 0032 answers.
	tf.drain()
	w := tf.checkout(fx.AdminA, "pro_yearly")
	expect(t, w, http.StatusConflict)
	if !strings.Contains(w.Body.String(), "Try: open the billing portal to change the plan.") {
		t.Fatalf("body = %s", w.Body)
	}
}

// TestCheckoutAttemptWithNoAnswer checks rule 8.8 of ADR 0052: a stop after the
// commit of step 5, before and after the create request.
func TestCheckoutAttemptWithNoAnswer(t *testing.T) {
	for _, stage := range []string{"committed", "created"} {
		t.Run(stage, func(t *testing.T) {
			tf := newTenantsFixture(t, fixtureOptions{})
			fx := tf.fx
			tenant := strconv.FormatInt(fx.TenantA, 10)
			stop := true
			tf.svc.checkoutHook = func(s string) error {
				if s == stage && stop {
					return errors.New("the test stops the route")
				}
				return nil
			}
			expect(t, tf.checkout(fx.AdminA, "pro_monthly"), http.StatusInternalServerError)
			stop = false
			row := tf.checkoutRow(fx.TenantA)
			if row.attempt != 1 || row.sessionID != nil || row.expiresAt == nil {
				t.Fatalf("row after the stop = %+v", row)
			}
			// Another digest gets 409 while the attempt can still be open.
			tf.clock.Add(59 * time.Minute)
			before := len(tf.sessionRequests())
			w := tf.checkout(fx.AdminA, "pro_yearly")
			expect(t, w, http.StatusConflict)
			if !strings.Contains(w.Body.String(), "select the first price again") || !strings.Contains(w.Body.String(), testStart.Add(time.Hour).Format(time.RFC3339)) {
				t.Fatalf("body = %s", w.Body)
			}
			if n := len(tf.sessionRequests()); n != before {
				t.Fatalf("a refused request sent %d session requests", n-before)
			}
			tf.clock.Add(-59 * time.Minute)
			// The same digest sends the create request again with the key of the attempt.
			session := sessionOf(t, tf.checkout(fx.AdminA, "pro_monthly"))
			sessions := map[string]bool{}
			for _, r := range tf.sessionRequests() {
				if r.Headers.Get("Idempotency-Key") != "checkout:"+tenant+":1" || r.Form.Get("expires_at") != strconv.FormatInt(testStart.Add(time.Hour).Unix(), 10) {
					t.Fatalf("request = %+v", r)
				}
				sessions[r.Headers.Get("Idempotency-Key")] = true
			}
			if row := tf.checkoutRow(fx.TenantA); row.attempt != 1 || row.sessionID == nil || *row.sessionID != session {
				t.Fatalf("row = %+v", row)
			}
			if again := sessionOf(t, tf.checkout(fx.AdminA, "pro_monthly")); again != session {
				t.Fatalf("the same price got %s, want %s", again, session)
			}
			// The fake holds one session: each create request used the one key, and
			// the fake answers a known key with its first answer.
			if len(sessions) != 1 {
				t.Fatalf("keys = %v", sessions)
			}
			if _, err := tf.client.GetCheckoutSession(t.Context(), session); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// TestCheckoutAttemptExpires checks that a new attempt starts after the end
// time of an attempt with no known answer (ADR 0052 section 8.8).
func TestCheckoutAttemptExpires(t *testing.T) {
	tf := newTenantsFixture(t, fixtureOptions{})
	fx := tf.fx
	tf.svc.checkoutHook = func(s string) error {
		if s == "created" {
			return errors.New("the test stops the route")
		}
		return nil
	}
	expect(t, tf.checkout(fx.AdminA, "pro_monthly"), http.StatusInternalServerError)
	tf.svc.checkoutHook = nil
	expect(t, tf.checkout(fx.AdminA, "pro_yearly"), http.StatusConflict)
	tf.clock.Add(time.Hour + time.Second)
	session := sessionOf(t, tf.checkout(fx.AdminA, "pro_yearly"))
	req := tf.lastSession()
	if req.Headers.Get("Idempotency-Key") != "checkout:"+strconv.FormatInt(fx.TenantA, 10)+":2" || req.Form.Get("line_items[0][price]") != "price_pro_y" {
		t.Fatalf("request = %+v", req)
	}
	if row := tf.checkoutRow(fx.TenantA); row.attempt != 2 || row.sessionID == nil || *row.sessionID != session {
		t.Fatalf("row = %+v", row)
	}
}

// TestCheckoutLockHeld checks the wait for the lock of ADR 0052 section 8.7, step 1.
func TestCheckoutLockHeld(t *testing.T) {
	tf := newTenantsFixture(t, fixtureOptions{})
	fx := tf.fx
	tf.svc.checkoutWait = 100 * time.Millisecond
	// Read the prices first, so that the catalog is in the cache.
	if _, err := tf.svc.catalog(t.Context()); err != nil {
		t.Fatal(err)
	}
	conn, err := tf.pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	if _, err := conn.Exec(t.Context(), `SELECT pg_advisory_lock(hashtext('billing-checkout:tenant:' || $1::bigint))`, fx.TenantA); err != nil {
		t.Fatal(err)
	}
	before := len(tf.fake.Requests())
	start := time.Now()
	w := tf.checkout(fx.AdminA, "pro_monthly")
	expect(t, w, http.StatusConflict)
	if !strings.Contains(w.Body.String(), "Try: wait some seconds, then send the request again.") {
		t.Fatalf("body = %s", w.Body)
	}
	if took := time.Since(start); took < 100*time.Millisecond {
		t.Fatalf("the route waited %s, want the wait of the lock", took)
	}
	if n := len(tf.fake.Requests()); n != before {
		t.Fatalf("the route sent %d requests to the vendor", n-before)
	}
	// Another tenant has its own lock.
	sessionOf(t, tf.checkout(fx.AdminB, "pro_monthly"))
	if _, err := conn.Exec(t.Context(), `SELECT pg_advisory_unlock(hashtext('billing-checkout:tenant:' || $1::bigint))`, fx.TenantA); err != nil {
		t.Fatal(err)
	}
	sessionOf(t, tf.checkout(fx.AdminA, "pro_monthly"))
	if _, err := conn.Exec(t.Context(), `SELECT pg_advisory_lock(hashtext('other:test'))`); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = conn.Exec(t.Context(), `SELECT pg_advisory_unlock(hashtext('other:test'))`) }()
	// The route releases its lock.
	if n := tf.count(`SELECT count(*) FROM pg_locks WHERE locktype = 'advisory'
AND database = (SELECT oid FROM pg_database WHERE datname = current_database())
AND classid::bigint = ((hashtext('billing-checkout:tenant:' || $1::bigint)::bigint >> 32) & 4294967295)
AND objid::bigint = (hashtext('billing-checkout:tenant:' || $1::bigint)::bigint & 4294967295) AND objsubid = 1`, fx.TenantA); n != 0 {
		t.Fatalf("%d advisory locks stay", n)
	}
}
