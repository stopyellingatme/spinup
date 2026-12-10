package billing

import (
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stopyellingatme/spinup/kit/auth"
	"github.com/stopyellingatme/spinup/kit/auth/authtest"
	"github.com/stopyellingatme/spinup/kit/httpx"
	"github.com/stopyellingatme/spinup/kit/x/apikeys"
	"github.com/stopyellingatme/spinup/kit/x/billing/stripe"
	"github.com/stopyellingatme/spinup/kit/x/billing/stripe/stripefake"
)

func (f *fixture) requests(path string) int {
	n := 0
	for _, r := range f.fake.Requests() {
		if r.Path == path {
			n++
		}
	}
	return n
}

func TestGetBilling(t *testing.T) {
	f := newFixture(t, fixtureOptions{})
	if w := f.do(call{method: "GET", path: SessionPrefix}); w.Code != http.StatusUnauthorized {
		t.Fatalf("no session: %d", w.Code)
	}
	uid, cookie := f.register("get@example.com")
	w := f.do(call{method: "GET", path: SessionPrefix, cookie: cookie})
	expect(t, w, http.StatusOK)
	if got := w.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q", got)
	}
	body := w.Body.String()
	if !strings.Contains(body, `"plan":"free"`) || !strings.Contains(body, `"features":["basic"]`) || !strings.Contains(body, `"status":""`) ||
		!strings.Contains(body, `"current_period_end":null`) || !strings.Contains(body, `"cancel_at_period_end":false`) || !strings.Contains(body, `"has_customer":false`) ||
		!strings.Contains(body, `"can_manage":true`) {
		t.Fatalf("body = %s", body)
	}
	f.subscribe(f.tenant(uid), "pro_monthly")
	f.drain()
	out := decode(t, f.do(call{method: "GET", path: SessionPrefix, cookie: cookie}))
	if out["plan"] != "pro" || out["status"] != "active" || out["has_customer"] != true || out["current_period_end"] != testStart.Add(30*24*time.Hour).Format(time.RFC3339) {
		t.Fatalf("body = %v", out)
	}
}

func TestCheckout(t *testing.T) {
	f := newFixture(t, fixtureOptions{})
	uid, cookie := f.register("buy@example.com")
	checkout := func(body string) *httptest.ResponseRecorder {
		return f.do(call{method: "POST", path: SessionPrefix + "/checkout", body: body, cookie: cookie})
	}
	expect(t, checkout(`{"price":"gold_monthly"}`), http.StatusBadRequest)
	expect(t, checkout(`{"price":""}`), http.StatusBadRequest)
	expect(t, checkout(`{}`), http.StatusUnprocessableEntity)
	expect(t, checkout(`{"price":"pro_monthly","extra":1}`), http.StatusBadRequest)
	expect(t, checkout(`not json`), http.StatusBadRequest)
	if n := len(f.fake.Requests()); n != 0 {
		t.Fatalf("a rejected checkout made %d Stripe calls", n)
	}
	w := checkout(`{"price":"pro_monthly"}`)
	expect(t, w, http.StatusOK)
	url, _ := decode(t, w)["url"].(string)
	if !strings.HasPrefix(url, "https://checkout.stripe.fake/") {
		t.Fatalf("url = %q", url)
	}
	tenant := strconv.FormatInt(f.tenant(uid), 10)
	var customerReq, sessionReq *stripefake.Request
	for _, r := range f.fake.Requests() {
		switch r.Path {
		case "/v1/customers":
			customerReq = &r
		case "/v1/checkout/sessions":
			sessionReq = &r
		}
	}
	if customerReq == nil || customerReq.Headers.Get("Idempotency-Key") != "customer:tenant:"+tenant || customerReq.Form.Get("metadata[tenant_id]") != tenant ||
		customerReq.Form.Get("metadata[user_id]") != "" || customerReq.Form.Get("email") != "buy@example.com" || customerReq.Form.Get("name") != "buy@example.com" {
		t.Fatalf("customer request = %+v", customerReq)
	}
	form := sessionReq.Form
	if form.Get("client_reference_id") != tenant || form.Get("metadata[tenant_id]") != tenant || form.Get("metadata[user_id]") != "" || form.Get("line_items[0][price]") != "price_pro_m" ||
		form.Get("success_url") != testOrigin+"/settings/billing?session_id={CHECKOUT_SESSION_ID}" || form.Get("cancel_url") != testOrigin+"/pricing" {
		t.Fatalf("session form = %v", form)
	}
	if !f.entitlement(f.tenant(uid)).HasCustomer {
		t.Fatal("the checkout did not store the customer")
	}
	// A second checkout reuses the customer.
	expect(t, checkout(`{"price":"pro_yearly"}`), http.StatusOK)
	if n := f.requests("/v1/customers"); n != 1 {
		t.Fatalf("%d customer creations, want 1", n)
	}
	// A plan of metered prices only is bought through its metered price, with no quantity.
	expect(t, checkout(`{"price":"team_monthly"}`), http.StatusOK)
	// A declared price that Stripe does not have is unavailable.
	expect(t, checkout(`{"price":"pro_gone"}`), http.StatusServiceUnavailable)
	// A live subscription answers 409.
	f.subscribe(f.tenant(uid), "pro_monthly")
	f.drain()
	w = checkout(`{"price":"team_monthly"}`)
	expect(t, w, http.StatusConflict)
	if !strings.Contains(w.Body.String(), "Try: open the billing portal to change the plan.") {
		t.Fatalf("body = %s", w.Body)
	}
}

func TestCheckoutOptions(t *testing.T) {
	cfg := testConfig()
	cfg.TrialDays, cfg.AutomaticTax, cfg.AllowPromotionCodes = 14, true, true
	f := newFixture(t, fixtureOptions{cfg: &cfg})
	_, cookie := f.register("trial@example.com")
	expect(t, f.do(call{method: "POST", path: SessionPrefix + "/checkout", body: `{"price":"pro_monthly"}`, cookie: cookie}), http.StatusOK)
	for _, r := range f.fake.Requests() {
		if r.Path == "/v1/checkout/sessions" {
			if r.Form.Get("subscription_data[trial_period_days]") != "14" || r.Form.Get("automatic_tax[enabled]") != "true" || r.Form.Get("allow_promotion_codes") != "true" {
				t.Fatalf("form = %v", r.Form)
			}
			return
		}
	}
	t.Fatal("no checkout request")
}

func TestPortal(t *testing.T) {
	f := newFixture(t, fixtureOptions{})
	uid, cookie := f.register("portal@example.com")
	w := f.do(call{method: "POST", path: SessionPrefix + "/portal", body: `{}`, cookie: cookie})
	expect(t, w, http.StatusConflict)
	f.customer(f.tenant(uid))
	w = f.do(call{method: "POST", path: SessionPrefix + "/portal", body: `{}`, cookie: cookie})
	expect(t, w, http.StatusOK)
	if url, _ := decode(t, w)["url"].(string); !strings.HasPrefix(url, "https://billing.stripe.fake/") {
		t.Fatalf("url = %q", url)
	}
	for _, r := range f.fake.Requests() {
		if r.Path == "/v1/billing_portal/sessions" && r.Form.Get("return_url") != testOrigin+"/settings/billing" {
			t.Fatalf("return_url = %q", r.Form.Get("return_url"))
		}
	}
	expect(t, f.do(call{method: "POST", path: SessionPrefix + "/portal", body: `{"x":1}`, cookie: cookie}), http.StatusBadRequest)
}

func TestSyncRoute(t *testing.T) {
	f := newFixture(t, fixtureOptions{})
	uid, cookie := f.register("sync@example.com")
	other, otherCookie := f.register("other@example.com")
	syncCall := func(cookie, id string) *httptest.ResponseRecorder {
		return f.do(call{method: "POST", path: SessionPrefix + "/sync", body: `{"session_id":"` + id + `"}`, cookie: cookie})
	}
	// No customer yet, an unknown session, and a malformed ID answer 404.
	expect(t, syncCall(cookie, "cs_test_404"), http.StatusNotFound)
	f.customer(f.tenant(uid))
	expect(t, syncCall(cookie, "cs_test_404"), http.StatusNotFound)
	expect(t, syncCall(cookie, "pi_123"), http.StatusNotFound)
	w := f.do(call{method: "POST", path: SessionPrefix + "/checkout", body: `{"price":"pro_monthly"}`, cookie: cookie})
	expect(t, w, http.StatusOK)
	url, _ := decode(t, w)["url"].(string)
	session := url[strings.LastIndex(url, "/")+1:]
	// The webhook is down, so only the success page sync applies the plan.
	if _, err := f.fake.CompleteCheckout(session); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(t.Context(), `DELETE FROM river_job`); err != nil {
		t.Fatal(err)
	}
	// Another user's session is not found, with or without a customer.
	expect(t, syncCall(otherCookie, session), http.StatusNotFound)
	f.customer(f.tenant(other))
	expect(t, syncCall(otherCookie, session), http.StatusNotFound)
	w = syncCall(cookie, session)
	expect(t, w, http.StatusOK)
	if out := decode(t, w); out["plan"] != "pro" || out["status"] != "active" || out["has_customer"] != true {
		t.Fatalf("body = %v", out)
	}
	if e := f.entitlement(f.tenant(other)); e.Plan != "free" {
		t.Fatalf("the other user got %q", e.Plan)
	}
	expect(t, f.do(call{method: "POST", path: SessionPrefix + "/sync", body: `{}`, cookie: cookie}), http.StatusUnprocessableEntity)
}

// TestRoutesTenants checks the guards of the session routes for the members of
// two tenants (ADR 0043 section 12.3).
func TestRoutesTenants(t *testing.T) {
	f := newFixture(t, fixtureOptions{})
	fx := authtest.TwoTenants(t, f.pool, testRoles())
	mux := http.NewServeMux()
	f.svc.Routes(f.auth)(mux)
	h := httpx.Chain(mux, f.auth.Middleware())
	as := func(u auth.User, method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequestWithContext(t.Context(), method, "http://api.test"+path, strings.NewReader(body))
		if body != "" {
			r.Header.Set("Content-Type", "application/json")
		}
		w := httptest.NewRecorder()
		authtest.AsUser(h, u).ServeHTTP(w, r)
		return w
	}
	// Each member reads the plan of the active tenant. Only the admin role can manage it.
	for _, tc := range []struct {
		u      auth.User
		manage bool
	}{{fx.AdminA, true}, {fx.MemberA, false}, {fx.AdminB, true}} {
		w := as(tc.u, "GET", SessionPrefix, "")
		expect(t, w, http.StatusOK)
		if out := decode(t, w); out["plan"] != "free" || out["can_manage"] != tc.manage {
			t.Errorf("%s: %v, want can_manage %t", tc.u.Email, out, tc.manage)
		}
	}
	// A user with no active tenant gets 401.
	expect(t, as(auth.User{ID: fx.AdminA.ID}, "GET", SessionPrefix, ""), http.StatusUnauthorized)
	// A member without the admin role cannot start a Checkout, open the portal, or sync.
	for _, c := range []struct{ path, body string }{
		{"/checkout", `{"price":"pro_monthly"}`}, {"/portal", `{}`}, {"/sync", `{"session_id":"cs_test_1"}`},
	} {
		w := as(fx.MemberA, "POST", SessionPrefix+c.path, c.body)
		expect(t, w, http.StatusForbidden)
		if !strings.Contains(w.Body.String(), `role \"manager\"`) {
			t.Errorf("%s: body = %s", c.path, w.Body)
		}
	}
	if n := len(f.fake.Requests()); n != 0 {
		t.Fatalf("a refused request made %d Stripe calls", n)
	}
	// The admin of tenant A buys the plan for tenant A.
	w := as(fx.AdminA, "POST", SessionPrefix+"/checkout", `{"price":"pro_monthly"}`)
	expect(t, w, http.StatusOK)
	tenant := strconv.FormatInt(fx.TenantA, 10)
	for _, r := range f.fake.Requests() {
		switch r.Path {
		case "/v1/customers":
			if r.Form.Get("name") != "Tenant A" || r.Form.Get("email") != fx.AdminA.Email || r.Headers.Get("Idempotency-Key") != "customer:tenant:"+tenant {
				t.Errorf("customer request = %+v", r)
			}
		case "/v1/checkout/sessions":
			if r.Form.Get("client_reference_id") != tenant || r.Form.Get("metadata[tenant_id]") != tenant {
				t.Errorf("session form = %v", r.Form)
			}
		}
	}
	url, _ := decode(t, w)["url"].(string)
	session := url[strings.LastIndex(url, "/")+1:]
	if _, err := f.fake.CompleteCheckout(session); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(t.Context(), `DELETE FROM river_job`); err != nil {
		t.Fatal(err)
	}
	// The admin of tenant B cannot apply the session of tenant A.
	expect(t, as(fx.AdminB, "POST", SessionPrefix+"/sync", `{"session_id":"`+session+`"}`), http.StatusNotFound)
	w = as(fx.AdminA, "POST", SessionPrefix+"/sync", `{"session_id":"`+session+`"}`)
	expect(t, w, http.StatusOK)
	if out := decode(t, w); out["plan"] != "pro" || out["can_manage"] != true {
		t.Fatalf("sync = %v", out)
	}
	for _, tc := range []struct {
		u    auth.User
		plan string
	}{{fx.AdminA, "pro"}, {fx.MemberA, "pro"}, {fx.AdminB, "free"}} {
		if out := decode(t, as(tc.u, "GET", SessionPrefix, "")); out["plan"] != tc.plan {
			t.Errorf("%s: plan %v, want %s", tc.u.Email, out["plan"], tc.plan)
		}
	}
	// The portal of the tenant opens for its admin only.
	expect(t, as(fx.AdminA, "POST", SessionPrefix+"/portal", `{}`), http.StatusOK)
	expect(t, as(fx.AdminB, "POST", SessionPrefix+"/portal", `{}`), http.StatusConflict)
}

// TestSyncRouteRefusesAUserReference checks a Checkout that started before the
// move and returns after it: its reference is a user ID, so the return check
// fails. The webhook still applies its subscription (ADR 0043 section 12.3).
func TestSyncRouteRefusesAUserReference(t *testing.T) {
	f := newFixture(t, fixtureOptions{})
	uid, cookie := f.register("before@example.com")
	tenant := f.tenant(uid)
	customer := f.customer(tenant)
	session, err := f.client.CreateCheckoutSession(t.Context(), stripe.CheckoutParams{Customer: customer, Price: "price_pro_m", ClientReferenceID: strconv.FormatInt(uid, 10),
		SuccessURL: testOrigin + "/settings/billing", CancelURL: testOrigin + "/pricing", Metadata: map[string]string{"user_id": strconv.FormatInt(uid, 10)}}, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.fake.CompleteCheckout(session.ID); err != nil {
		t.Fatal(err)
	}
	expect(t, f.do(call{method: "POST", path: SessionPrefix + "/sync", body: `{"session_id":"` + session.ID + `"}`, cookie: cookie}), http.StatusNotFound)
	f.drain()
	if e := f.entitlement(tenant); e.Plan != "pro" {
		t.Fatalf("after the webhook: %+v, want pro", e)
	}
}

// TestSyncRouteNeedsTheTenantMetadata checks that the return check reads the
// metadata tenant_id of the Checkout, not only its reference (ADR 0043 section
// 12.3). A Checkout from before the move has a user ID as its reference. When
// that user ID equals the tenant ID, the reference alone passes.
func TestSyncRouteNeedsTheTenantMetadata(t *testing.T) {
	f := newFixture(t, fixtureOptions{})
	uid, cookie := f.register("equal@example.com")
	tenant := f.tenant(uid)
	customer := f.customer(tenant)
	ref := strconv.FormatInt(tenant, 10)
	syncCall := func(id string) *httptest.ResponseRecorder {
		return f.do(call{method: "POST", path: SessionPrefix + "/sync", body: `{"session_id":"` + id + `"}`, cookie: cookie})
	}
	missing := syncCall("cs_test_404")
	expect(t, missing, http.StatusNotFound)
	for _, tc := range []struct {
		name     string
		metadata map[string]string
	}{
		{"an old Checkout with the user metadata", map[string]string{"user_id": ref}},
		{"no metadata", nil},
		{"another tenant", map[string]string{"tenant_id": strconv.FormatInt(tenant+1, 10)}},
	} {
		session, err := f.client.CreateCheckoutSession(t.Context(), stripe.CheckoutParams{Customer: customer, Price: "price_pro_m", ClientReferenceID: ref,
			SuccessURL: testOrigin + "/settings/billing", CancelURL: testOrigin + "/pricing", Metadata: tc.metadata}, "")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.fake.CompleteCheckout(session.ID); err != nil {
			t.Fatal(err)
		}
		w := syncCall(session.ID)
		expect(t, w, http.StatusNotFound)
		if got, want := problemDetail(t, w), problemDetail(t, missing); got != want {
			t.Errorf("%s: detail %q, want %q", tc.name, got, want)
		}
	}
	// A Checkout of the route sets the metadata, so its return passes.
	w := f.do(call{method: "POST", path: SessionPrefix + "/checkout", body: `{"price":"pro_monthly"}`, cookie: cookie})
	expect(t, w, http.StatusOK)
	url, _ := decode(t, w)["url"].(string)
	session := url[strings.LastIndex(url, "/")+1:]
	if _, err := f.fake.CompleteCheckout(session); err != nil {
		t.Fatal(err)
	}
	w = syncCall(session)
	expect(t, w, http.StatusOK)
	if out := decode(t, w); out["plan"] != "pro" {
		t.Fatalf("sync of a new Checkout = %v", out)
	}
}

// problemDetail returns the detail of the problem body of w.
func problemDetail(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	detail, _ := decode(t, w)["detail"].(string)
	return detail
}

func TestSessionRoutesRejectAPIKeys(t *testing.T) {
	for _, sessionOnly := range []bool{false, true} {
		f := newFixture(t, fixtureOptions{sessionOnly: sessionOnly})
		uid, _ := f.register("key" + strconv.FormatBool(sessionOnly) + "@example.com")
		_, token, err := f.keys.Create(t.Context(), uid, apikeysInput())
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range []call{
			{method: "GET", path: SessionPrefix},
			{method: "POST", path: SessionPrefix + "/checkout", body: `{"price":"pro_monthly"}`},
			{method: "POST", path: SessionPrefix + "/portal", body: `{}`},
			{method: "POST", path: SessionPrefix + "/sync", body: `{"session_id":"cs_test_1"}`},
		} {
			c.bearer = token
			w := f.do(c)
			if w.Code != http.StatusForbidden {
				t.Errorf("sessionOnly=%t %s %s: %d %s", sessionOnly, c.method, c.path, w.Code, w.Body)
			}
		}
		if n := len(f.fake.Requests()); n != 0 {
			t.Errorf("an API key request made %d Stripe calls", n)
		}
	}
	// The API key answer comes before the role check.
	f := newFixture(t, fixtureOptions{})
	fx := authtest.TwoTenants(t, f.pool, testRoles())
	_, token, err := f.keys.Create(t.Context(), fx.MemberA.ID, apikeys.CreateInput{TenantID: fx.TenantA, Name: "member", Scope: apikeys.ScopeWrite})
	if err != nil {
		t.Fatal(err)
	}
	w := f.do(call{method: "POST", path: SessionPrefix + "/checkout", body: `{"price":"pro_monthly"}`, bearer: token})
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "An API key cannot call the billing routes") {
		t.Errorf("member key: %d %s", w.Code, w.Body)
	}
}

func TestPlansRoute(t *testing.T) {
	f := newFixture(t, fixtureOptions{})
	f.fake.FailNext("/v1/prices", 500, "false")
	w := f.do(call{method: "GET", path: "/api/billing/plans"})
	expect(t, w, http.StatusServiceUnavailable)
	w = f.do(call{method: "GET", path: "/api/billing/plans"})
	expect(t, w, http.StatusOK)
	if got := w.Header().Get("Cache-Control"); got != "public, max-age=300" {
		t.Fatalf("Cache-Control = %q", got)
	}
	want := `{"plans":[{"name":"free","features":["basic"],"prices":[]},` +
		`{"name":"pro","features":["basic","export"],"prices":[{"lookup_key":"pro_monthly","currency":"usd","unit_amount":1000,"interval":"month","interval_count":1,"usage_type":"licensed","product_name":"Pro"},` +
		`{"lookup_key":"pro_yearly","currency":"usd","unit_amount":10000,"interval":"year","interval_count":1,"usage_type":"licensed","product_name":"Pro"}]},` +
		`{"name":"team","features":["basic","export","team"],"prices":[{"lookup_key":"team_monthly","currency":"usd","unit_amount":5000,"interval":"month","interval_count":1,"usage_type":"metered","product_name":"Team"}]}]}`
	if got := strings.TrimSpace(w.Body.String()); got != want {
		t.Fatalf("body =\n%s\nwant\n%s", got, want)
	}
	if n := strings.Count(f.logs.String(), "pro_gone"); n != 1 {
		t.Fatalf("the missing lookup key was logged %d times, want once", n)
	}
	// The cache serves 5 minutes, with one Stripe call for concurrent misses.
	calls := f.requests("/v1/prices")
	f.do(call{method: "GET", path: "/api/billing/plans"})
	if n := f.requests("/v1/prices"); n != calls {
		t.Fatalf("a cached answer called Stripe %d times", n-calls)
	}
	if n := strings.Count(f.logs.String(), "pro_gone"); n != 1 {
		t.Fatalf("the missing lookup key was logged %d times, want once", n)
	}
	f.clock.Add(5 * time.Minute)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() { f.do(call{method: "GET", path: "/api/billing/plans"}) })
	}
	wg.Wait()
	if n := f.requests("/v1/prices"); n != calls+1 {
		t.Fatalf("concurrent misses made %d Stripe calls, want 1", n-calls)
	}
	// Stripe fails after the TTL: the route keeps the old prices.
	f.clock.Add(5 * time.Minute)
	f.fake.FailNext("/v1/prices", 500, "false")
	expect(t, f.do(call{method: "GET", path: "/api/billing/plans"}), http.StatusOK)
}

func TestPlansRouteChunksLookupKeys(t *testing.T) {
	var plans []Plan
	plans = append(plans, Plan{Name: "free"})
	for i := range 3 {
		var prices []string
		for j := range 5 {
			prices = append(prices, "p"+strconv.Itoa(i)+"_"+strconv.Itoa(j))
		}
		plans = append(plans, Plan{Name: "plan" + strconv.Itoa(i), Prices: prices})
	}
	cfg := Config{DefaultPlan: "free", Plans: plans}
	f := newFixture(t, fixtureOptions{cfg: &cfg})
	expect(t, f.do(call{method: "GET", path: "/api/billing/plans"}), http.StatusOK)
	var sizes []int
	for _, r := range f.fake.Requests() {
		if r.Path == "/v1/prices" {
			sizes = append(sizes, len(r.Form["lookup_keys[]"]))
		}
	}
	if len(sizes) != 2 || sizes[0] != 10 || sizes[1] != 5 {
		t.Fatalf("lookup key batches = %v, want [10 5]", sizes)
	}
}

// TestNotConfigured covers a service with no Stripe client (STRIPE_SECRET_KEY
// is not set): the app starts, GET /api/me/billing works from the database,
// and the routes that need Stripe answer 503.
func TestNotConfigured(t *testing.T) {
	f := newFixture(t, fixtureOptions{noClient: true})
	_, cookie := f.register("plain@example.com")
	expect(t, f.do(call{method: "GET", path: SessionPrefix, cookie: cookie}), http.StatusOK)
	for _, c := range []call{
		{method: "POST", path: SessionPrefix + "/checkout", body: `{"price":"pro_monthly"}`, cookie: cookie},
		{method: "POST", path: SessionPrefix + "/portal", body: `{}`, cookie: cookie},
		{method: "POST", path: SessionPrefix + "/sync", body: `{"session_id":"cs_test_1"}`, cookie: cookie},
		{method: "GET", path: "/api/billing/plans"},
	} {
		w := f.do(c)
		expect(t, w, http.StatusServiceUnavailable)
		if !strings.Contains(w.Body.String(), "STRIPE_SECRET_KEY") {
			t.Errorf("%s %s: body = %s", c.method, c.path, w.Body.String())
		}
	}
	if err := f.svc.Sync(t.Context(), "cus_none"); !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("Sync = %v", err)
	}
}

// meteredFixture returns a fixture whose pro plan has a meter and a metered price.
func meteredFixture(t *testing.T) *fixture {
	t.Helper()
	cfg := testConfig()
	cfg.Plans[1].Prices = []string{"pro_monthly", "pro_yearly", "pro_overage"}
	return newFixture(t, fixtureOptions{cfg: &cfg})
}

// checkoutItems returns the line item prices of the last Checkout session request.
func (f *fixture) checkoutItems() (prices []string, quantities []string) {
	var form url.Values
	for _, r := range f.fake.Requests() {
		if r.Path == "/v1/checkout/sessions" {
			form = r.Form
		}
	}
	for i := 0; form.Has("line_items[" + strconv.Itoa(i) + "][price]"); i++ {
		prices = append(prices, form.Get("line_items["+strconv.Itoa(i)+"][price]"))
		quantities = append(quantities, form.Get("line_items["+strconv.Itoa(i)+"][quantity]"))
	}
	return prices, quantities
}

func TestCheckoutRejectsMeteredPriceOfLicensedPlan(t *testing.T) {
	f := meteredFixture(t)
	_, cookie := f.register("metered-alone@example.com")
	w := f.do(call{method: "POST", path: SessionPrefix + "/checkout", body: `{"price":"pro_overage"}`, cookie: cookie})
	expect(t, w, http.StatusBadRequest)
	if !strings.Contains(w.Body.String(), "Try: select a licensed price of the plan") {
		t.Fatalf("body = %s", w.Body)
	}
	if n := f.requests("/v1/checkout/sessions"); n != 0 {
		t.Fatalf("%d Checkout sessions, want 0", n)
	}
}

func TestCheckoutCarriesTheMeteredPrice(t *testing.T) {
	f := meteredFixture(t)
	uid, cookie := f.register("both@example.com")
	w := f.do(call{method: "POST", path: SessionPrefix + "/checkout", body: `{"price":"pro_monthly"}`, cookie: cookie})
	expect(t, w, http.StatusOK)
	prices, quantities := f.checkoutItems()
	if !slices.Equal(prices, []string{"price_pro_m", "price_pro_o"}) || !slices.Equal(quantities, []string{"1", ""}) {
		t.Fatalf("items = %v, quantities = %v", prices, quantities)
	}
	url, _ := decode(t, w)["url"].(string)
	subID, err := f.fake.CompleteCheckout(url[strings.LastIndex(url, "/")+1:])
	if err != nil {
		t.Fatal(err)
	}
	subs, err := f.client.ListSubscriptions(t.Context(), f.customer(f.tenant(uid)))
	if err != nil {
		t.Fatal(err)
	}
	if len(subs) != 1 || subs[0].ID != subID || len(subs[0].Items) != 2 || subs[0].Items[0].Price.LookupKey != "pro_monthly" || subs[0].Items[1].Price.LookupKey != "pro_overage" {
		t.Fatalf("subscriptions = %+v", subs)
	}
	f.drain()
	if e := f.entitlement(f.tenant(uid)); e.Plan != "pro" || e.Status != "active" {
		t.Fatalf("entitlement = %+v, want the pro plan", e)
	}
	var lookupKey string
	if err := f.pool.QueryRow(t.Context(), `SELECT price_lookup_key FROM billing_subscriptions WHERE id=$1`, subID).Scan(&lookupKey); err != nil || lookupKey != "pro_monthly" {
		t.Fatalf("stored lookup key = %q, %v: the licensed item decides", lookupKey, err)
	}
	// The usage pass still sends meter events for the plan.
	k, _, err := f.keys.Create(t.Context(), uid, apikeysInput())
	if err != nil {
		t.Fatal(err)
	}
	f.addUsage(k.ID, testStart, 5)
	if err := f.svc.ReportUsage(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := f.fake.MeterEvents(); len(got) != 1 || got[0].Value != 5 || got[0].EventName != "api_calls" {
		t.Fatalf("meter events = %+v", got)
	}
}

func TestCheckoutRefusesALicensedPriceWithAnotherMeteredCycle(t *testing.T) {
	f := meteredFixture(t)
	_, cookie := f.register("yearly@example.com")
	// pro_yearly is yearly and pro_overage is monthly: Stripe refuses mixed intervals.
	w := f.do(call{method: "POST", path: SessionPrefix + "/checkout", body: `{"price":"pro_yearly"}`, cookie: cookie})
	expect(t, w, http.StatusServiceUnavailable)
	if !strings.Contains(w.Body.String(), "another billing interval") || !strings.Contains(w.Body.String(), "Try:") {
		t.Fatalf("body = %s", w.Body)
	}
	if n := f.requests("/v1/checkout/sessions"); n != 0 {
		t.Fatalf("%d Checkout sessions, want 0", n)
	}
}

func TestCheckoutDoesNotBuyAMeteredPriceWhenTheLicensedPriceIsMissing(t *testing.T) {
	cfg := testConfig()
	// pro_gone is declared but Stripe has no active price for it.
	cfg.Plans[1].Prices = []string{"pro_gone", "pro_overage"}
	f := newFixture(t, fixtureOptions{cfg: &cfg})
	_, cookie := f.register("catalog@example.com")
	w := f.do(call{method: "POST", path: SessionPrefix + "/checkout", body: `{"price":"pro_overage"}`, cookie: cookie})
	expect(t, w, http.StatusServiceUnavailable)
	if n := f.requests("/v1/checkout/sessions"); n != 0 {
		t.Fatalf("%d Checkout sessions, want 0", n)
	}
}

func TestCheckoutBuysAPureUsagePlanThroughItsMeteredPrice(t *testing.T) {
	f := meteredFixture(t)
	_, cookie := f.register("usage@example.com")
	w := f.do(call{method: "POST", path: SessionPrefix + "/checkout", body: `{"price":"team_monthly"}`, cookie: cookie})
	expect(t, w, http.StatusOK)
	prices, quantities := f.checkoutItems()
	if !slices.Equal(prices, []string{"price_team_m"}) || !slices.Equal(quantities, []string{""}) {
		t.Fatalf("items = %v, quantities = %v", prices, quantities)
	}
}

func TestSyncMapsAMeteredItemOrderToThePlan(t *testing.T) {
	f := meteredFixture(t)
	item := func(key, id string, usage string) stripe.SubscriptionItem {
		return stripe.SubscriptionItem{Price: stripe.Price{ID: id, LookupKey: key, Recurring: &stripe.Recurring{UsageType: usage}}}
	}
	// The metered item comes first, and the licensed item still decides.
	row := f.svc.rowOf(stripe.Subscription{ID: "sub_1", Status: "active", Items: []stripe.SubscriptionItem{item("pro_overage", "p1", "metered"), item("pro_monthly", "p2", "licensed")}})
	if row.plan != "pro" || row.lookupKey != "pro_monthly" {
		t.Fatalf("row = %+v", row)
	}
	// A plan of metered prices only maps through its metered item.
	row = f.svc.rowOf(stripe.Subscription{ID: "sub_2", Status: "active", Items: []stripe.SubscriptionItem{item("team_monthly", "p3", "metered")}})
	if row.plan != "team" || row.lookupKey != "team_monthly" {
		t.Fatalf("row = %+v", row)
	}
}

func TestManagedPaymentsProblem(t *testing.T) {
	s := &Service{logger: slog.Default()}
	w := httptest.NewRecorder()
	s.stripeFailed(w, httptest.NewRequestWithContext(t.Context(), "POST", "/", nil), "create the Checkout session", &stripe.Error{Status: http.StatusBadRequest, Message: "Managed Payments requires a tax code"})
	if w.Code != http.StatusBadGateway || !strings.Contains(w.Body.String(), "Managed Payments") || !strings.Contains(w.Body.String(), "Try:") || !strings.Contains(w.Body.String(), "tax code") {
		t.Fatalf("response: %d %s", w.Code, w.Body.String())
	}
}

func TestWithManagedPayments(t *testing.T) {
	var o options
	WithManagedPayments()(&o)
	if !o.managedPayments {
		t.Fatal("Managed Payments option was not applied")
	}
}
