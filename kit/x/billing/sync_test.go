package billing

import (
	"encoding/json"
	"io"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stopyellingatme/spinup/kit/audit"
	"github.com/stopyellingatme/spinup/kit/auth/authtest"
	"github.com/stopyellingatme/spinup/kit/jobs"
	"github.com/stopyellingatme/spinup/kit/x/billing/stripe"
)

// roles returns the account role and the membership roles of the user, so a
// test sees each role write.
func (f *fixture) roles(userID int64) string {
	f.t.Helper()
	var out string
	if err := f.pool.QueryRow(f.t.Context(), `SELECT u.role || '|' || COALESCE(string_agg(m.tenant_id || '=' || m.role, ',' ORDER BY m.tenant_id), '')
FROM users u LEFT JOIN memberships m ON m.user_id = u.id WHERE u.id = $1 GROUP BY u.role`, userID).Scan(&out); err != nil {
		f.t.Fatal(err)
	}
	return out
}

func TestSyncSubscribeAndCancel(t *testing.T) {
	f := newFixture(t, fixtureOptions{})
	uid := f.user("pro@example.com", "")
	roles := f.roles(uid)
	if e := f.entitlement(f.tenant(uid)); e.Plan != "free" || !slices.Equal(e.Features, []string{"basic"}) || e.Status != "" || e.HasCustomer {
		t.Fatalf("before = %+v", e)
	}
	sub := f.subscribe(f.tenant(uid), "pro_monthly")
	f.drain()
	e := f.entitlement(f.tenant(uid))
	if e.Plan != "pro" || e.Status != "active" || !slices.Equal(e.Features, []string{"basic", "export"}) || !e.HasCustomer {
		t.Fatalf("after checkout = %+v", e)
	}
	if want := testStart.Add(30 * 24 * time.Hour); !e.CurrentPeriodEnd.Equal(want) {
		t.Fatalf("CurrentPeriodEnd = %s, want %s", e.CurrentPeriodEnd, want)
	}
	// A plan grants an entitlement to the tenant and no role (ADR 0043 section 12.5).
	if r := f.roles(uid); r != roles {
		t.Fatalf("roles = %q, want %q", r, roles)
	}
	if plan, _, _ := f.keys.PlanOfTenant(t.Context(), f.tenant(uid)); plan != "pro" {
		t.Fatalf("apikeys plan = %q, want pro", plan)
	}
	if n := f.count(`SELECT count(*) FROM billing_events WHERE processed_at IS NOT NULL AND error=''`); n != 2 {
		t.Fatalf("%d processed events, want 2", n)
	}
	var lookup, plan string
	var tenant int64
	var user *int64
	if err := f.pool.QueryRow(t.Context(), `SELECT price_lookup_key, plan, tenant_id, user_id FROM billing_subscriptions WHERE id=$1`, sub).Scan(&lookup, &plan, &tenant, &user); err != nil {
		t.Fatal(err)
	}
	if lookup != "pro_monthly" || plan != "pro" || tenant != f.tenant(uid) || user != nil {
		t.Fatalf("subscription row: %q %q tenant %d user %v", lookup, plan, tenant, user)
	}
	if n := f.count(`SELECT count(*) FROM billing_entitlements WHERE user_id IS NOT NULL`) + f.count(`SELECT count(*) FROM billing_customers WHERE user_id IS NOT NULL`); n != 0 {
		t.Fatalf("the new code wrote %d user_id values", n)
	}
	if err := f.fake.SetStatus(sub, "canceled"); err != nil {
		t.Fatal(err)
	}
	f.drain()
	if e := f.entitlement(f.tenant(uid)); e.Plan != "free" || e.Status != "canceled" || !e.CurrentPeriodEnd.IsZero() {
		t.Fatalf("after cancel = %+v", e)
	}
	if r := f.roles(uid); r != roles {
		t.Fatalf("roles after cancel = %q, want %q", r, roles)
	}
	if plan, _, _ := f.keys.PlanOfTenant(t.Context(), f.tenant(uid)); plan != "free" {
		t.Fatalf("apikeys plan after cancel = %q, want the default free", plan)
	}
}

func TestSyncStatuses(t *testing.T) {
	f := newFixture(t, fixtureOptions{})
	want := map[string]string{"active": "pro", "trialing": "pro", "past_due": "pro", "unpaid": "free", "paused": "free", "canceled": "free"}
	for _, status := range []string{"past_due", "active", "unpaid", "trialing", "paused", "canceled"} {
		uid := f.user(status+"@example.com", "")
		sub := f.subscribe(f.tenant(uid), "pro_yearly")
		if err := f.fake.SetStatus(sub, status); err != nil {
			t.Fatal(err)
		}
		f.drain()
		e := f.entitlement(f.tenant(uid))
		if e.Plan != want[status] {
			t.Errorf("status %s: plan %q, want %q", status, e.Plan, want[status])
		}
		if e.Plan == "pro" && e.Status != status {
			t.Errorf("status %s: entitlement status %q", status, e.Status)
		}
	}
}

func TestSyncRanks(t *testing.T) {
	f := newFixture(t, fixtureOptions{})
	uid := f.user("ranks@example.com", "")
	pro := f.subscribe(f.tenant(uid), "pro_monthly")
	team := f.subscribe(f.tenant(uid), "team_monthly")
	f.drain()
	if e := f.entitlement(f.tenant(uid)); e.Plan != "team" || !slices.Contains(e.Features, "team") {
		t.Fatalf("two subscriptions = %+v, want the higher plan team", e)
	}
	if err := f.fake.SetStatus(team, "unpaid"); err != nil {
		t.Fatal(err)
	}
	f.drain()
	if e := f.entitlement(f.tenant(uid)); e.Plan != "pro" {
		t.Fatalf("after team unpaid = %+v, want pro", e)
	}
	if err := f.fake.SetStatus(pro, "canceled"); err != nil {
		t.Fatal(err)
	}
	f.drain()
	if e := f.entitlement(f.tenant(uid)); e.Plan != "free" {
		t.Fatalf("after both ended = %+v", e)
	}
	if n := f.count(`SELECT count(*) FROM billing_subscriptions WHERE tenant_id=$1`, f.tenant(uid)); n != 2 {
		t.Fatalf("%d subscription rows, want 2", n)
	}
}

// TestSyncGrantsNoRole checks that a plan with a role changes no role of any
// member (ADR 0043 section 12.5). The plans of testConfig set a role.
func TestSyncGrantsNoRole(t *testing.T) {
	f := newFixture(t, fixtureOptions{})
	fx := authtest.TwoTenants(t, f.pool, testRoles())
	for _, role := range []string{"", "staff", "manager", "support"} {
		uid := f.user("role-"+role+"@example.com", role)
		authtest.AddMember(t, f.pool, fx.TenantA, uid, "staff")
		before := f.roles(uid)
		sub := f.subscribe(f.tenant(uid), "team_monthly")
		f.drain()
		if e := f.entitlement(f.tenant(uid)); e.Plan != "team" {
			t.Errorf("role %q: plan %q, want team", role, e.Plan)
		}
		if r := f.roles(uid); r != before {
			t.Errorf("role %q: during the subscription %q, want %q", role, r, before)
		}
		if err := f.fake.SetStatus(sub, "canceled"); err != nil {
			t.Fatal(err)
		}
		f.drain()
		if r := f.roles(uid); r != before {
			t.Errorf("role %q: after the cancel %q, want %q", role, r, before)
		}
	}
	// A subscription of tenant A changes no role of its members.
	before := f.roles(fx.MemberA.ID) + f.roles(fx.AdminA.ID)
	f.subscribe(fx.TenantA, "pro_monthly")
	f.drain()
	if after := f.roles(fx.MemberA.ID) + f.roles(fx.AdminA.ID); after != before {
		t.Errorf("roles of tenant A = %q, want %q", after, before)
	}
}

func TestSyncWithoutAPIKeys(t *testing.T) {
	cfg := Config{DefaultPlan: "free", Plans: []Plan{{Name: "free"}, {Name: "pro", Prices: []string{"pro_monthly"}, Features: []string{"export"}}}}
	f := newFixture(t, fixtureOptions{cfg: &cfg})
	plain, err := New(f.pool, cfg, f.client, WithPublicOrigin(testOrigin), WithClock(f.clock.Now), WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))))
	if err != nil {
		t.Fatal(err)
	}
	f.svc = plain
	uid := f.user("plain@example.com", "")
	f.subscribe(f.tenant(uid), "pro_monthly")
	f.drain()
	if e := f.entitlement(f.tenant(uid)); e.Plan != "pro" {
		t.Fatalf("plan = %+v", e)
	}
	if n := f.count(`SELECT count(*) FROM api_key_plans`); n != 0 {
		t.Fatalf("api_key_plans has %d rows without WithAPIKeys", n)
	}
}

func TestSyncEventOrder(t *testing.T) {
	f := newFixture(t, fixtureOptions{})
	for _, reverse := range []bool{false, true} {
		uid := f.user("order-"+strconv.FormatBool(reverse)+"@example.com", "")
		sub := f.subscribe(f.tenant(uid), "pro_monthly")
		if err := f.fake.SetStatus(sub, "canceled"); err != nil {
			t.Fatal(err)
		}
		list := f.queuedSyncs()
		if len(list) != 3 {
			t.Fatalf("%d queued syncs, want 3", len(list))
		}
		if reverse {
			slices.Reverse(list)
		}
		f.work(list)
		if e := f.entitlement(f.tenant(uid)); e.Plan != "free" || e.Status != "canceled" {
			t.Errorf("reverse=%t: %+v, want free and canceled", reverse, e)
		}
		// Each sync reads the final state from Stripe, so the plan never changed.
		if n := f.count(`SELECT count(*) FROM billing_entitlements WHERE tenant_id=$1 AND plan<>'free'`, f.tenant(uid)); n != 0 {
			t.Errorf("reverse=%t: the plan changed", reverse)
		}
		if n := f.count(`SELECT count(*) FROM billing_events WHERE customer_id=$1 AND processed_at IS NOT NULL`, list[0].args.CustomerID); n != 3 {
			t.Errorf("reverse=%t: %d processed events, want 3", reverse, n)
		}
	}
}

func TestSyncUnknownCustomer(t *testing.T) {
	f := newFixture(t, fixtureOptions{})
	body := eventBody(t, "evt_unknown", "invoice.paid", "cus_nobody")
	expect(t, f.post(body, signed(body)), 200)
	f.drain()
	var errText string
	if err := f.pool.QueryRow(t.Context(), `SELECT error FROM billing_events WHERE event_id='evt_unknown' AND processed_at IS NOT NULL`).Scan(&errText); err != nil {
		t.Fatal(err)
	}
	if errText != "unknown customer" {
		t.Fatalf("error = %q", errText)
	}
	if err := f.svc.Sync(t.Context(), "cus_nobody"); err == nil || !strings.Contains(err.Error(), "Try:") {
		t.Fatalf("Sync of an unknown customer = %v", err)
	}
	if !strings.Contains(f.logs.String(), "level=WARN") {
		t.Errorf("no warning: %s", f.logs)
	}
}

func TestSyncStripeError(t *testing.T) {
	f := newFixture(t, fixtureOptions{})
	uid := f.user("fail@example.com", "")
	f.subscribe(f.tenant(uid), "pro_monthly")
	list := f.queuedSyncs()
	f.fake.FailNext("/v1/subscriptions", 500, "false")
	err := f.svc.sync(t.Context(), list[0].args.CustomerID, list[0].args.EventID)
	if err == nil || !strings.Contains(err.Error(), "Try:") || strings.Contains(err.Error(), "sk_test_billing") {
		t.Fatalf("sync error = %v", err)
	}
	var errText string
	if err := f.pool.QueryRow(t.Context(), `SELECT error FROM billing_events WHERE event_id=$1 AND processed_at IS NULL`, list[0].args.EventID).Scan(&errText); err != nil || errText == "" {
		t.Fatalf("event error %q, %v", errText, err)
	}
	if e := f.entitlement(f.tenant(uid)); e.Plan != "free" {
		t.Fatalf("a failed sync changed the plan: %+v", e)
	}
	f.work(list)
	if e := f.entitlement(f.tenant(uid)); e.Plan != "pro" {
		t.Fatalf("the retry did not apply: %+v", e)
	}
}

func TestSyncAudit(t *testing.T) {
	f := newFixture(t, fixtureOptions{audit: true})
	uid := f.user("audit@example.com", "")
	userChanges := f.count(`SELECT count(*) FROM audit_events WHERE table_name='users'`)
	sub := f.subscribe(f.tenant(uid), "pro_monthly")
	f.drain()
	if err := f.fake.SetStatus(sub, "canceled"); err != nil {
		t.Fatal(err)
	}
	f.drain()
	events, err := audit.List(t.Context(), f.pool, audit.Filter{Table: "billing_entitlements", Action: "billing.plan_changed"})
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 2 {
		t.Fatalf("%d plan_changed events, want 2: %+v", len(events), events)
	}
	latest := events[0]
	var changes map[string]map[string]any
	if err := json.Unmarshal(latest.Changes, &changes); err != nil {
		t.Fatal(err)
	}
	tenant := f.tenant(uid)
	if latest.RecordID != strconv.FormatInt(tenant, 10) || latest.TenantID != tenant || latest.Actor.Kind != audit.KindSystem || changes["plan"]["old"] != "pro" || changes["plan"]["new"] != "free" {
		t.Fatalf("event = %+v, changes %v", latest, changes)
	}
	if n := f.count(`SELECT count(*) FROM audit_events WHERE table_name IN ('billing_customers','billing_subscriptions','billing_entitlements','api_key_plans') AND action <> 'billing.plan_changed'`); n == 0 {
		t.Fatal("the triggers wrote no row changes")
	}
	if n := f.count(`SELECT count(*) FROM audit_events WHERE table_name IN ('billing_events','billing_usage_reports')`); n != 0 {
		t.Fatalf("%d audit rows for the unaudited tables", n)
	}
	if n := f.count(`SELECT count(*) FROM audit_events WHERE table_name='billing_entitlements' AND actor_kind <> 'system'`); n != 0 {
		t.Fatalf("%d entitlement changes without the system actor", n)
	}
	// Each row change of the billing tables has the tenant of its row.
	if n := f.count(`SELECT count(*) FROM audit_events WHERE table_name IN ('billing_customers','billing_subscriptions','billing_entitlements') AND tenant_id IS DISTINCT FROM $1`, tenant); n != 0 {
		t.Fatalf("%d billing audit rows without the tenant %d", n, tenant)
	}
	if n := f.count(`SELECT count(*) FROM audit_events WHERE table_name='users'`); n != userChanges {
		t.Fatalf("the sync wrote %d changes of users", n-userChanges)
	}
	// A repeated sync with no change writes no audit row.
	before := f.count(`SELECT count(*) FROM audit_events`)
	if err := f.svc.Sync(t.Context(), f.customer(f.tenant(uid))); err != nil {
		t.Fatal(err)
	}
	if after := f.count(`SELECT count(*) FROM audit_events`); after != before {
		t.Fatalf("a sync with no change wrote %d audit rows", after-before)
	}
}

func TestRegister(t *testing.T) {
	f := newFixture(t, fixtureOptions{})
	w, err := jobs.NewWorker(f.pool, jobs.WithPollInterval(50*time.Millisecond), jobs.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))))
	if err != nil {
		t.Fatal(err)
	}
	f.svc.Register(w)
	if got := w.Kinds(); !slices.Equal(got, []string{"billing.report_usage", "billing.sync_customer"}) {
		t.Fatalf("kinds = %v", got)
	}
	uid := f.user("worker@example.com", "")
	f.subscribe(f.tenant(uid), "pro_monthly")
	if err := w.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = w.Stop(t.Context()) })
	deadline := time.Now().Add(20 * time.Second)
	for f.entitlement(f.tenant(uid)).Plan != "pro" {
		if time.Now().After(deadline) {
			t.Fatal("the worker did not run the sync job")
		}
		time.Sleep(50 * time.Millisecond)
	}
	// Without a meter or without WithAPIKeys, only the sync job is registered.
	plain, err := New(f.pool, Config{DefaultPlan: "free", Plans: []Plan{{Name: "free"}}}, f.client, WithPublicOrigin(testOrigin))
	if err != nil {
		t.Fatal(err)
	}
	w2, _ := jobs.NewWorker(f.pool)
	plain.Register(w2)
	if got := w2.Kinds(); !slices.Equal(got, []string{"billing.sync_customer"}) {
		t.Fatalf("kinds = %v", got)
	}
	noKeys, err := New(f.pool, testConfig(), f.client, WithPublicOrigin(testOrigin), WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))))
	if err != nil {
		t.Fatal(err)
	}
	w3, _ := jobs.NewWorker(f.pool)
	noKeys.Register(w3)
	if got := w3.Kinds(); !slices.Equal(got, []string{"billing.sync_customer"}) {
		t.Fatalf("kinds = %v", got)
	}
}

// TestSyncCustomerFromBeforeTheMove checks a customer with the metadata user_id
// and a row that the migration moved to the personal tenant. The webhook and the
// sync find the tenant through the customer ID (ADR 0043 section 12.2).
func TestSyncCustomerFromBeforeTheMove(t *testing.T) {
	f := newFixture(t, fixtureOptions{})
	uid := f.user("old@example.com", "")
	tenant := f.tenant(uid)
	user := strconv.FormatInt(uid, 10)
	c, err := f.client.CreateCustomer(t.Context(), stripe.CustomerParams{Email: "old@example.com", Metadata: map[string]string{"user_id": user}}, "customer:"+user)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(t.Context(), `INSERT INTO billing_customers(tenant_id,user_id,customer_id) VALUES($1,$2,$3)`, tenant, uid, c.ID); err != nil {
		t.Fatal(err)
	}
	session, err := f.client.CreateCheckoutSession(t.Context(), stripe.CheckoutParams{Customer: c.ID, Price: "price_pro_m", ClientReferenceID: user,
		SuccessURL: testOrigin + "/settings/billing", CancelURL: testOrigin + "/pricing", Metadata: map[string]string{"user_id": user}}, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.fake.CompleteCheckout(session.ID); err != nil {
		t.Fatal(err)
	}
	f.drain()
	if e := f.entitlement(tenant); e.Plan != "pro" || !e.HasCustomer {
		t.Fatalf("entitlement = %+v, want pro", e)
	}
	if plan, _, _ := f.keys.PlanOfTenant(t.Context(), tenant); plan != "pro" {
		t.Fatalf("apikeys plan = %q, want pro", plan)
	}
}
