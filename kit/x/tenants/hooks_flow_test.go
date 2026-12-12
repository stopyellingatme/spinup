package tenants

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/stopyellingatme/spinup/kit/auth"
	"github.com/stopyellingatme/spinup/kit/auth/authtest"
	"github.com/stopyellingatme/spinup/kit/config"
	"github.com/stopyellingatme/spinup/kit/crypt"
	"github.com/stopyellingatme/spinup/kit/db"
	"github.com/stopyellingatme/spinup/kit/internal/packsql"
	"github.com/stopyellingatme/spinup/kit/jobs"
	"github.com/stopyellingatme/spinup/kit/testkit"
	"github.com/stopyellingatme/spinup/kit/x/billing"
	"github.com/stopyellingatme/spinup/kit/x/billing/stripe"
	"github.com/stopyellingatme/spinup/kit/x/billing/stripe/stripefake"
	"github.com/stopyellingatme/spinup/kit/x/connect"
	"github.com/stopyellingatme/spinup/kit/x/connect/oauthfake"
	"github.com/stopyellingatme/spinup/kit/x/retention"
	"github.com/stopyellingatme/spinup/kit/x/sms"
	"github.com/stopyellingatme/spinup/kit/x/sms/twilio"
	"github.com/stopyellingatme/spinup/kit/x/sms/twilio/twiliofake"
	"github.com/stopyellingatme/spinup/kit/x/voice"
	"github.com/stopyellingatme/spinup/kit/x/voice/retell"
	"github.com/stopyellingatme/spinup/kit/x/voice/retell/retellfake"
)

type hookFlow struct {
	pool      *pgxpool.Pool
	fixture   authtest.Fixture
	service   *Service
	billing   *billing.Service
	connect   *connect.Service
	sms       *sms.Service
	voice     *retell.Provider
	stripe    *stripefake.Fake
	oauth     *oauthfake.Fake
	twilio    *twiliofake.Fake
	retell    *retellfake.Fake
	now       time.Time
	customers map[int64]string
	agents    map[int64]voice.AgentRef
	orders    map[int64]sms.NumberOrder
}

func newHookFlow(t *testing.T, transport func(http.RoundTripper) http.RoundTripper) *hookFlow {
	t.Helper()
	if os.Getenv("DATABASE_URL") == "" {
		t.Skip()
	}
	p := testkit.DBWithMigrations(t, fstest.MapFS{}, testkit.WithKitMigrations(packsql.Kit(t, "auth", "audit", "apikeys", "flags", "billing", "connect", "webhooks", "sms", "live", "llm")))
	if err := jobs.MigrationHook(jobs.WithMigrateOutput(io.Discard)).AfterUp(t.Context(), testkit.URL(t, p)); err != nil {
		t.Fatal(err)
	}
	f := &hookFlow{pool: p, fixture: authtest.TwoTenants(t, p, auth.DefaultRoles()), now: clockStart, customers: map[int64]string{}, agents: map[int64]voice.AgentRef{}, orders: map[int64]sms.NumberOrder{}}
	sqlExec(t, p, `UPDATE users SET email=replace(email,'example.test','example.com')`)
	f.fixture.AdminA.Email = "admin-a@example.com"
	f.fixture.AdminB.Email = "admin-b@example.com"
	t.Setenv("TENANT_DELETE_LIST", filepath.Join(t.TempDir(), "tenants.jsonl"))
	f.service = service(t, p, WithAudit(), WithClock(func() time.Time { return f.now }))
	f.stripe = stripefake.New(stripefake.Options{Secret: "synthetic-signature"})
	client, err := stripe.New("sk_test_synthetic", stripe.WithBaseURL("https://billing.example.com"), stripe.WithRetries(0), stripe.WithHTTPClient(&http.Client{Transport: f.stripe.Transport()}))
	if err != nil {
		t.Fatal(err)
	}
	f.billing, err = billing.New(p, billing.Config{DefaultPlan: "basic", Plans: []billing.Plan{{Name: "basic"}}}, client, billing.WithPublicOrigin("https://app.example.com"))
	if err != nil {
		t.Fatal(err)
	}
	f.oauth = oauthfake.New(oauthfake.Options{})
	f.oauth.AddAccount("account-a", "a@example.com")
	f.oauth.AddAccount("account-b", "b@example.com")
	provider, err := connect.NewGeneric(config.Base{Env: "dev"}, connect.GenericOptions{Name: "calendar", Env: connect.ProviderEnv{ClientID: connect.DevClientID, ClientSecret: connect.DevClientSecret}, AuthorizeURL: "https://oauth.example.com/authorize", TokenURL: "https://oauth.example.com/token", RevokeURL: "https://oauth.example.com/revoke", IdentityURL: "https://oauth.example.com/userinfo", IdentityID: "sub", IdentityLabel: "email", Scopes: []string{"read"}, ClientAuth: connect.AuthBasic, Transport: f.oauth.Transport()})
	if err != nil {
		t.Fatal(err)
	}
	keys, err := crypt.Load(config.Base{Env: "dev"}, crypt.Env{})
	if err != nil {
		t.Fatal(err)
	}
	f.connect, err = connect.New(p, keys, []connect.Provider{provider}, connect.WithPublicOrigin("https://app.example.com"))
	if err != nil {
		t.Fatal(err)
	}
	f.twilio = twiliofake.New(twiliofake.Options{})
	rt := f.twilio.Transport()
	if transport != nil {
		rt = transport(rt)
	}
	texts, err := twilio.New(config.Base{Env: "dev"}, twilio.Env{AccountSID: twilio.DevAccountSID, AuthToken: twilio.DevAuthToken}, twilio.WithTransport(rt))
	if err != nil {
		t.Fatal(err)
	}
	f.sms, err = sms.New(p, texts, sms.WithNumbers(texts), sms.WithVendorStorage(sms.RemoveAtVendor))
	if err != nil {
		t.Fatal(err)
	}
	if err = f.sms.UseInboundURL("https://hooks.example.com/webhooks/twilio_sms"); err != nil {
		t.Fatal(err)
	}
	f.retell = retellfake.New(retellfake.Options{Key: "synthetic-key"})
	f.voice, err = retell.New(config.Base{Env: "dev"}, retell.Env{APIKey: "synthetic-key"}, retell.WithTransport(f.retell.Transport()))
	if err != nil {
		t.Fatal(err)
	}
	a, err := auth.New(p)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close(context.Background()) })
	mux := http.NewServeMux()
	f.connect.Routes(a)(mux)
	sqlExec(t, p, `CREATE TABLE flow_agents(tenant_id bigint PRIMARY KEY REFERENCES tenants ON DELETE CASCADE,ref jsonb NOT NULL)`)
	for i, u := range []auth.User{f.fixture.AdminA, f.fixture.AdminB} {
		id := u.TenantID
		customer, err := client.CreateCustomer(t.Context(), stripe.CustomerParams{Email: u.Email}, fmt.Sprintf("customer-%d", id))
		if err != nil {
			t.Fatal(err)
		}
		f.customers[id] = customer.ID
		sqlExec(t, p, `INSERT INTO billing_customers(tenant_id,customer_id) VALUES($1,$2)`, id, customer.ID)
		start := request(t, authtest.AsUser(mux, u), "POST", "/api/connect/calendar/start", "")
		if start.Code != 200 {
			t.Fatalf("start: %d %s", start.Code, start.Body)
		}
		var body struct {
			URL string `json:"url"`
		}
		if err = json.Unmarshal(start.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		redirect, err := f.oauth.Approve(body.URL, []string{"account-a", "account-b"}[i])
		if err != nil {
			t.Fatal(err)
		}
		loc, err := url.Parse(redirect)
		if err != nil {
			t.Fatal(err)
		}
		callback := request(t, authtest.AsUser(mux, u), "GET", loc.RequestURI(), "")
		if callback.Code != 303 || !strings.Contains(callback.Header().Get("Location"), "connected=calendar") {
			t.Fatalf("callback: %d %s", callback.Code, callback.Body)
		}
		ref, err := f.voice.PutAgent(t.Context(), voice.AgentRef{}, voice.AgentSpec{Name: "Synthetic agent", Instructions: "Answer briefly.", Greeting: "Hello.", Voice: "test-voice-a", EventsURL: "https://hooks.example.com/webhooks/retell", Storage: voice.Storage{Mode: voice.StoreContent, Days: 3}})
		if err != nil {
			t.Fatal(err)
		}
		f.agents[id] = ref
		raw, err := json.Marshal(ref)
		if err != nil {
			t.Fatal(err)
		}
		sqlExec(t, p, `INSERT INTO flow_agents VALUES($1,$2)`, id, raw)
		order, err := f.sms.BuyNumber(t.Context(), id, []string{"+15555550100", "+15555550101"}[i], "synthetic-order")
		if err != nil {
			t.Fatal(err)
		}
		f.orders[id] = order
		if err = f.sms.OptIn(t.Context(), p, id, "+15555550123", "form", "synthetic-consent"); err != nil {
			t.Fatal(err)
		}
		if _, err = f.sms.Send(t.Context(), id, sms.Message{To: "+15555550123", From: order.Number, Body: "Synthetic message", Key: "synthetic-text"}); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

func (f *hookFlow) addHooks(t *testing.T) {
	t.Helper()
	f.service.AddHook(Hook{Name: "billing.customer", Order: 100, Run: f.billing.RemoveTenant})
	f.service.AddHook(Hook{Name: "connect.accounts", Order: 200, Run: func(ctx context.Context, id int64) error { _, err := f.connect.RemoveTenantStrict(ctx, id); return err }})
	f.service.AddHook(Hook{Name: "voice.agent", Order: 300, Run: func(ctx context.Context, id int64) error {
		var ref voice.AgentRef
		if err := f.pool.QueryRow(ctx, `SELECT ref FROM flow_agents WHERE tenant_id=$1`, id).Scan(&ref); err != nil {
			return err
		}
		return f.voice.DeleteAgent(ctx, ref)
	}})
	f.service.AddHook(Hook{Name: "sms.numbers", Order: 400, Run: func(ctx context.Context, id int64) error { _, err := f.sms.ReleaseTenantNumbers(ctx, id); return err }})
	f.service.AddHook(Hook{Name: "sms.vendor", Order: 410, Run: func(ctx context.Context, id int64) error { _, err := f.sms.PurgeTenant(ctx, id); return err }})
}

func TestHooksFlowEachFake(t *testing.T) {
	f := newHookFlow(t, nil)
	f.addHooks(t)
	kept := testkit.SnapshotTenant(t, f.pool, f.fixture.TenantB)
	var messageA string
	if err := f.pool.QueryRow(t.Context(), `SELECT provider_id FROM sms_messages WHERE tenant_id=$1`, f.fixture.TenantA).Scan(&messageA); err != nil {
		t.Fatal(err)
	}
	dueTenant(t, f.service, f.fixture.TenantA)
	f.now = f.now.Add(5 * time.Minute)
	if err := f.service.remove(t.Context(), f.fixture.TenantA, 0); err != nil {
		t.Fatal(err)
	}
	testkit.AssertTenantRemoved(t, f.pool, f.fixture.TenantA, kept)
	deletes := map[string]int{}
	for _, r := range f.stripe.Requests() {
		if r.Method == http.MethodDelete {
			deletes[r.Path]++
		}
	}
	if len(deletes) != 1 || deletes["/v1/customers/"+f.customers[f.fixture.TenantA]] != 1 {
		t.Fatalf("billing calls: %v", deletes)
	}
	if got := f.oauth.Revoked(); len(got) != 1 || got[0] != "account-a" || f.oauth.Calls("/revoke") != 1 {
		t.Fatalf("revoke calls: %v", got)
	}
	deletes = map[string]int{}
	for _, r := range f.retell.Requests() {
		if r.Method == http.MethodDelete {
			deletes[r.Path]++
		}
	}
	ref := f.agents[f.fixture.TenantA]
	if len(deletes) != 2 || deletes["/delete-agent/"+ref.ID] != 1 || deletes["/delete-retell-llm/"+ref.Parts[retell.PartLLM]] != 1 {
		t.Fatalf("voice calls: %v", deletes)
	}
	if _, ok := f.retell.Agent(f.agents[f.fixture.TenantB].ID); !ok {
		t.Fatal("tenant B lost its agent")
	}
	var releases, redacts int
	for _, r := range f.twilio.Requests() {
		if r.Method == http.MethodDelete {
			releases++
			if !strings.Contains(r.Path, f.orders[f.fixture.TenantA].ProviderID) {
				t.Fatal("another tenant lost a number")
			}
		}
		if r.Method == http.MethodPost && strings.Contains(r.Path, "/Messages/") {
			redacts++
			if !strings.Contains(r.Path, messageA) {
				t.Fatal("another tenant lost its text")
			}
		}
	}
	if releases != 1 || redacts != 1 || len(f.twilio.Owned()) != 1 || f.twilio.Owned()[0].Number != f.orders[f.fixture.TenantB].Number {
		t.Fatalf("texts: releases=%d redacts=%d", releases, redacts)
	}
}

func TestHooksFlowStrictRetry(t *testing.T) {
	f := newHookFlow(t, nil)
	f.addHooks(t)
	f.oauth.FailNext("/revoke", 500, "synthetic_failure")
	kept := testkit.SnapshotTenant(t, f.pool, f.fixture.TenantB)
	dueTenant(t, f.service, f.fixture.TenantA)
	f.now = f.now.Add(5 * time.Minute)
	if err := f.service.remove(t.Context(), f.fixture.TenantA, 0); err == nil {
		t.Fatal("the failed revoke did not stop removal")
	}
	if number(t, f.pool, `SELECT count(*) FROM connect_connections WHERE tenant_id=$1 AND access_token IS NOT NULL AND refresh_token IS NOT NULL`, f.fixture.TenantA) != 1 {
		t.Fatal("the revoke failure lost its sealed tokens")
	}
	if err := f.service.remove(t.Context(), f.fixture.TenantA, 0); err != nil {
		t.Fatal(err)
	}
	if f.oauth.Calls("/revoke") != 2 || len(f.oauth.Revoked()) != 1 {
		t.Fatal("the retry did not revoke")
	}
	testkit.AssertTenantRemoved(t, f.pool, f.fixture.TenantA, kept)
}

type purchaseGate struct {
	next             http.RoundTripper
	started, release chan struct{}
	once             sync.Once
	enabled          bool
}

func (g *purchaseGate) RoundTrip(r *http.Request) (*http.Response, error) {
	if g.enabled && r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/IncomingPhoneNumbers.json") {
		g.once.Do(func() { close(g.started) })
		select {
		case <-g.release:
		case <-r.Context().Done():
			return nil, r.Context().Err()
		}
	}
	return g.next.RoundTrip(r)
}

func TestHooksFlowAdmittedPurchaseDrains(t *testing.T) {
	gate := &purchaseGate{started: make(chan struct{}), release: make(chan struct{})}
	f := newHookFlow(t, func(next http.RoundTripper) http.RoundTripper { gate.next = next; return gate })
	f.addHooks(t)
	// Use a separate service with a larger cap and the same fake.
	adapter, err := twilio.New(config.Base{Env: "dev"}, twilio.Env{AccountSID: twilio.DevAccountSID, AuthToken: twilio.DevAuthToken}, twilio.WithTransport(gate))
	if err != nil {
		t.Fatal(err)
	}
	texts, err := sms.New(f.pool, adapter, sms.WithNumbers(adapter), sms.WithMaxNumbers(3))
	if err != nil {
		t.Fatal(err)
	}
	if err = texts.UseInboundURL("https://hooks.example.com/webhooks/twilio_sms"); err != nil {
		t.Fatal(err)
	}
	f.twilio.Offer("+15555550102")
	kept := testkit.SnapshotTenant(t, f.pool, f.fixture.TenantB)
	gate.enabled = true
	var release sync.Once
	defer release.Do(func() { close(gate.release) })
	w, err := jobs.NewWorker(f.pool, jobs.WithQueue("purchases", 1), jobs.WithPollInterval(20*time.Millisecond), jobs.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))))
	if err != nil {
		t.Fatal(err)
	}
	jobs.RegisterTenant(w, func(ctx context.Context, id int64, _ jobs.Job[blockArgs]) error {
		_, err := texts.BuyNumber(ctx, id, "+15555550102", "admitted-purchase")
		return err
	})
	if err = w.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = w.Stop(ctx)
	})
	c, err := jobs.New(f.pool)
	if err != nil {
		t.Fatal(err)
	}
	running, err := c.Insert(t.Context(), blockArgs{f.fixture.TenantA}, jobs.Queue("purchases"))
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-gate.started:
	case <-time.After(10 * time.Second):
		t.Fatal("the purchase did not reach the fake")
	}
	dueTenant(t, f.service, f.fixture.TenantA)
	if number(t, f.pool, `SELECT count(*) FROM tenants WHERE id=$1 AND state='removing'`, f.fixture.TenantA) != 1 {
		t.Fatal("the due scan did not change the state")
	}
	if _, err = texts.BuyNumber(t.Context(), f.fixture.TenantA, "+15555550103", "refused-purchase"); !errors.Is(err, db.ErrTenantNotActive) {
		t.Fatalf("second purchase: %v", err)
	}
	f.now = f.now.Add(5 * time.Minute)
	var snooze *river.JobSnoozeError
	if err = f.service.remove(t.Context(), f.fixture.TenantA, 0); !errors.As(err, &snooze) {
		t.Fatalf("running purchase did not snooze removal: %v", err)
	}
	release.Do(func() { close(gate.release) })
	waitState(t, f.pool, running, "completed")
	var bought string
	if err := f.pool.QueryRow(t.Context(), `SELECT provider_id FROM sms_number_orders WHERE tenant_id=$1 AND status='bought' AND number='+15555550102'`, f.fixture.TenantA).Scan(&bought); err != nil {
		t.Fatal(err)
	}
	if err = f.service.remove(t.Context(), f.fixture.TenantA, 0); err != nil {
		t.Fatal(err)
	}
	testkit.AssertTenantRemoved(t, f.pool, f.fixture.TenantA, kept)
	releases := 0
	for _, r := range f.twilio.Requests() {
		if r.Method == http.MethodDelete && strings.Contains(r.Path, bought) {
			releases++
		}
	}
	if releases != 1 {
		t.Fatalf("the admitted number got %d release calls", releases)
	}
	for _, owned := range f.twilio.Owned() {
		if owned.Number == "+15555550102" {
			t.Fatal("the hook did not release the admitted number")
		}
	}
}

func TestHooksFlowRetentionKitRules(t *testing.T) {
	p, _ := lifecycleDB(t)
	s := service(t, p)
	reg := retention.New(p, retention.WithClock(func() time.Time { return clockStart }))
	s.Retention(reg)
	sqlExec(t, p, `INSERT INTO tenant_exports(tenant_id,requested_by,state,created_at) SELECT id,'command:test','failed',$1 FROM tenants ORDER BY id LIMIT 1`, clockStart.Add(-8*24*time.Hour))
	if err := reg.Check(t.Context()); err != nil {
		t.Fatal(err)
	}
	w, err := jobs.NewWorker(p)
	if err != nil {
		t.Fatal(err)
	}
	reg.Schedule(w, jobs.Daily(3, 30))
	s.Work(w)
	counts, err := reg.Run(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if counts["tenants.exports"] != 1 {
		t.Fatalf("export rule counts: %v", counts)
	}
	for _, name := range []string{"tenants.audit_files", "tenants.export_artifacts"} {
		if _, ok := counts[name]; !ok {
			t.Fatalf("missing rule %s", name)
		}
	}
}
