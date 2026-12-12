package retell_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/stopyellingatme/spinup/kit/config"
	"github.com/stopyellingatme/spinup/kit/internal/packsql"
	"github.com/stopyellingatme/spinup/kit/jobs"
	"github.com/stopyellingatme/spinup/kit/testkit"
	"github.com/stopyellingatme/spinup/kit/x/sms"
	"github.com/stopyellingatme/spinup/kit/x/sms/twilio"
	"github.com/stopyellingatme/spinup/kit/x/sms/twilio/twiliofake"
	"github.com/stopyellingatme/spinup/kit/x/voice"
	"github.com/stopyellingatme/spinup/kit/x/voice/retell"
	"github.com/stopyellingatme/spinup/kit/x/voice/retell/retellfake"
	"github.com/stopyellingatme/spinup/kit/x/webhooks"
	"github.com/stopyellingatme/spinup/kit/x/webhooks/webhookstest"
)

// The values of the hand-over flow. Each number is from the range that is
// reserved for fiction, and each credential is a test value.
const (
	handoverSID    = "ACtest0000000000000000000000000002"
	handoverToken  = "test-auth-token-two"
	handoverTrunk  = "TK0123456789abcdef0123456789abcdef"
	handoverOrigin = "https://hooks.example.test"
	// handoverNumber is in the default offer of twiliofake for the area code 201.
	handoverNumber = "+12015550100"
	handoverPerson = "+15555550123"
)

// handoverDB returns a pool on a new database with the kit migrations of the
// packs auth, jobs, webhooks, and sms, and the River tables.
func handoverDB(t *testing.T) *pgxpool.Pool {
	t.Helper()
	if os.Getenv("DATABASE_URL") == "" {
		t.Skip("DATABASE_URL is empty")
	}
	pool := testkit.DBWithMigrations(t, fstest.MapFS{}, testkit.WithKitMigrations(packsql.Kit(t, "auth", "jobs", "webhooks", "sms")))
	hook := jobs.MigrationHook(jobs.WithMigrateOutput(io.Discard))
	if err := hook.AfterUp(t.Context(), testkit.URL(t, pool)); err != nil {
		t.Fatal(err)
	}
	return pool
}

// steps records the order of the vendor calls of the release.
type steps struct {
	mu   sync.Mutex
	list []string
}

func (s *steps) add(step string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.list = append(s.list, step)
}

func (s *steps) get() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.list)
}

// TestHandoverFlow is the flow test of ADR 0054 section 11.11 with PostgreSQL,
// the real texts service, both real adapters, and both fakes through their
// transports: a purchase, RouteCalls, ImportNumber, BindNumber, a call to the
// number, a STOP to the number, and a release that forgets the number at the
// voice vendor first.
func TestHandoverFlow(t *testing.T) {
	t.Parallel()
	pool := handoverDB(t)
	ctx := t.Context()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	var tenant int64
	if err := pool.QueryRow(ctx, `INSERT INTO tenants (name) VALUES ('Tenant A') RETURNING id`).Scan(&tenant); err != nil {
		t.Fatal(err)
	}

	// Both fakes send their events and replies to the webhook route of the module in the same process.
	target := &inProcess{}
	order := &steps{}

	// The texts side. A wrapper of the transport records the release of the number at the texts vendor.
	tw := twiliofake.New(twiliofake.Options{AccountSID: handoverSID, AuthToken: handoverToken, Now: clock, Client: &http.Client{Transport: target}})
	twTransport := roundTrip(func(r *http.Request) (*http.Response, error) {
		res, err := tw.Transport().RoundTrip(r)
		if err == nil && r.Method == http.MethodDelete && strings.Contains(r.URL.Path, "/IncomingPhoneNumbers/") && res.StatusCode == http.StatusNoContent {
			order.add("texts vendor released the number")
		}
		return res, err
	})
	tp, err := twilio.New(config.Base{Env: "dev"}, twilio.Env{AccountSID: handoverSID, AuthToken: handoverToken, TrunkSID: handoverTrunk},
		twilio.WithTransport(twTransport))
	if err != nil {
		t.Fatal(err)
	}
	svc, err := sms.New(pool, tp, sms.WithVendorStorage(sms.KeepAtVendor), sms.WithClock(clock), sms.WithReceiver(tp),
		sms.WithNumbers(tp), sms.WithLogger(quiet))
	if err != nil {
		t.Fatal(err)
	}
	textsBinding, err := svc.Binding(nil)
	if err != nil {
		t.Fatal(err)
	}

	// The voice side.
	rf := retellfake.New(retellfake.Options{Key: testKey, Now: clock, Client: &http.Client{Transport: target}})
	rp, err := retell.New(config.Base{Env: "dev"}, retell.Env{APIKey: testKey, SIPTerminationURI: "trunk-one.example.test",
		SIPUsername: "trunk-user-test", SIPPassword: "test-trunk-password"}, retell.WithTransport(rf.Transport()), retell.WithClock(clock))
	if err != nil {
		t.Fatal(err)
	}
	agents := map[string]int64{}
	var agentsMu sync.Mutex
	resolve := func(_ context.Context, _ pgx.Tx, agentID string) (int64, error) {
		agentsMu.Lock()
		defer agentsMu.Unlock()
		if id, ok := agents[agentID]; ok {
			return id, nil
		}
		return 0, webhooks.ErrUnresolved
	}
	var callsMu sync.Mutex
	var calls []seen
	handle := func(_ context.Context, _ pgx.Tx, tenantID int64, ev voice.Event) error {
		callsMu.Lock()
		defer callsMu.Unlock()
		calls = append(calls, seen{tenantID, ev})
		return nil
	}

	// One webhooks module serves both sources.
	jc, err := jobs.New(pool, jobs.WithLogger(quiet))
	if err != nil {
		t.Fatal(err)
	}
	m, err := webhooks.New(pool, []webhooks.Binding{textsBinding, voice.Binding(rp, resolve, handle)}, webhooks.WithJobs(jc),
		webhooks.WithClock(clock), webhooks.WithLogger(quiet), webhooks.WithOrigin(handoverOrigin))
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.Handle(webhooks.Pattern, m)
	target.h = mux
	textsURL, err := m.URL(twilio.SourceName)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.UseInboundURL(textsURL); err != nil {
		t.Fatal(err)
	}
	voiceURL, err := m.URL(retell.Name)
	if err != nil {
		t.Fatal(err)
	}

	// A purchase gives a bought order.
	o, err := svc.BuyNumber(ctx, tenant, handoverNumber, "setup:1")
	if err != nil {
		t.Fatal(err)
	}
	if o.Status != sms.OrderBought {
		t.Fatalf("BuyNumber = %+v, want a bought order", o)
	}

	// Step 1: RouteCalls gives the number the trunk at the texts vendor.
	if err := svc.RouteCalls(ctx, tenant, handoverNumber); err != nil {
		t.Fatal(err)
	}
	if got, ok := tw.Trunk(handoverNumber); !ok || got != handoverTrunk {
		t.Fatalf("the texts fake has the trunk %q, %v, want %s", got, ok, handoverTrunk)
	}

	// Steps 2 and 3: ImportNumber and BindNumber give the number the agent of the tenant at the voice vendor.
	s := spec(voice.StoreContent, 30)
	s.EventsURL = voiceURL
	ref, err := rp.PutAgent(ctx, voice.AgentRef{}, s)
	if err != nil {
		t.Fatal(err)
	}
	agentsMu.Lock()
	agents[ref.ID] = tenant
	agentsMu.Unlock()
	if err := rp.ImportNumber(ctx, handoverNumber); err != nil {
		t.Fatal(err)
	}
	if err := rp.BindNumber(ctx, handoverNumber, ref); err != nil {
		t.Fatal(err)
	}
	// Each step is safe to do again.
	if err := svc.RouteCalls(ctx, tenant, handoverNumber); err != nil {
		t.Fatal(err)
	}
	if err := rp.ImportNumber(ctx, handoverNumber); err != nil {
		t.Fatal(err)
	}
	if term, user, hasPassword, ok := rf.Imported(handoverNumber); !ok || term != "trunk-one.example.test" || user != "trunk-user-test" || !hasPassword {
		t.Fatalf("Imported = %q, %q, %v, %v", term, user, hasPassword, ok)
	}
	agentID, ok := rf.Number(handoverNumber)
	if !ok || agentID != ref.ID {
		t.Fatalf("the voice fake binds the number to %q, %v, want %s", agentID, ok, ref.ID)
	}

	// A synthetic call to the number reaches the handler with the tenant of the agent.
	callID, err := rf.Call(ctx, retellfake.CallInput{AgentID: agentID, From: handoverPerson, To: handoverNumber,
		Transcript: "Agent: Hello.\nUser: Hi.", Summary: "A short call.", Duration: 20 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if n := webhookstest.Run(t, m); n != 3 {
		t.Fatalf("Run = %d, want the 3 events of the call", n)
	}
	callsMu.Lock()
	got := slices.Clone(calls)
	callsMu.Unlock()
	if len(got) != 3 {
		t.Fatalf("the handler saw %d events, want 3", len(got))
	}
	for _, c := range got {
		if c.tenant != tenant || c.ev.Call.ID != callID || c.ev.Call.To != handoverNumber || c.ev.Call.From != handoverPerson {
			t.Fatalf("the handler saw %+v, want the tenant %d and the call %s to %s", c, tenant, callID, handoverNumber)
		}
	}

	// An inbound STOP to the number still reaches the consent ledger of the tenant.
	if err := svc.OptIn(ctx, pool, tenant, handoverPerson, "form", "f1"); err != nil {
		t.Fatal(err)
	}
	sid, err := tw.Inbound(ctx, twiliofake.InboundInput{From: handoverPerson, To: handoverNumber, Body: "STOP"})
	if err != nil {
		t.Fatal(err)
	}
	if n := webhookstest.Run(t, m); n != 1 {
		t.Fatalf("Run = %d, want the 1 reply", n)
	}
	list, err := svc.Ledger(ctx, pool, tenant, handoverPerson)
	if err != nil {
		t.Fatal(err)
	}
	if last := list[len(list)-1]; last.Kind != "stop" || last.Source != "inbound" || last.SourceRef != sid {
		t.Fatalf("ledger = %+v, want a stop row with the source inbound and the reference %s", list, sid)
	}

	// With no function of BeforeRelease the release is refused, and both fakes keep the number.
	if err := svc.ReleaseNumber(ctx, tenant, handoverNumber); err == nil || !strings.Contains(err.Error(), "BeforeRelease") {
		t.Fatalf("ReleaseNumber with no function = %v, want a refusal that names BeforeRelease", err)
	}
	if _, ok := rf.Number(handoverNumber); !ok {
		t.Fatal("the refused release removed the number at the voice fake")
	}

	// The release runs ForgetNumber first: the voice vendor loses the number, then the texts vendor.
	svc.BeforeRelease(func(ctx context.Context, tenantID int64, number string) error {
		if tenantID != tenant || number != handoverNumber {
			return errors.New("the function got another tenant or number")
		}
		if err := rp.ForgetNumber(ctx, number); err != nil {
			return err
		}
		order.add("voice vendor forgot the number")
		return nil
	})
	if err := svc.ReleaseNumber(ctx, tenant, handoverNumber); err != nil {
		t.Fatal(err)
	}
	if got := order.get(); !slices.Equal(got, []string{"voice vendor forgot the number", "texts vendor released the number"}) {
		t.Fatalf("the steps of the release = %v", got)
	}
	if _, _, _, ok := rf.Imported(handoverNumber); ok {
		t.Fatal("the voice fake still has the number")
	}
	if _, ok := rf.Number(handoverNumber); ok {
		t.Fatal("the voice fake still binds the number")
	}
	if i := slices.IndexFunc(tw.Owned(), func(n twiliofake.OwnedNumber) bool { return n.Number == handoverNumber }); i >= 0 {
		t.Fatal("the texts fake still has the number")
	}
	orders, err := svc.NumberOrders(ctx, pool, tenant)
	if err != nil {
		t.Fatal(err)
	}
	if i := slices.IndexFunc(orders, func(x sms.NumberOrder) bool { return x.ID == o.ID }); i < 0 || orders[i].Status != sms.OrderReleased {
		t.Fatalf("the orders are %+v, want the order %d as released", orders, o.ID)
	}
}
