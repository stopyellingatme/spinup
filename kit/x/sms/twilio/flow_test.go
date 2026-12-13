package twilio_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/stopyellingatme/spinup/kit/internal/packsql"
	"github.com/stopyellingatme/spinup/kit/jobs"
	"github.com/stopyellingatme/spinup/kit/testkit"
	"github.com/stopyellingatme/spinup/kit/x/sms"
	"github.com/stopyellingatme/spinup/kit/x/sms/twilio"
	"github.com/stopyellingatme/spinup/kit/x/sms/twilio/twiliofake"
	"github.com/stopyellingatme/spinup/kit/x/webhooks"
	"github.com/stopyellingatme/spinup/kit/x/webhooks/webhookstest"
)

// flowDB returns a pool on a new database with the kit migrations of the packs
// auth, jobs, webhooks, and sms, and the River tables.
func flowDB(t *testing.T) *pgxpool.Pool {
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

// delivery is one reply that the fake sent.
type delivery struct {
	header http.Header
	body   []byte
	url    string
}

// inProcess serves each reply of the fake from h with no socket, and keeps a copy of each request.
type inProcess struct {
	h    http.Handler
	mu   sync.Mutex
	sent []delivery
}

func (p *inProcess) RoundTrip(r *http.Request) (*http.Response, error) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, err
	}
	p.mu.Lock()
	p.sent = append(p.sent, delivery{header: r.Header.Clone(), body: body, url: r.URL.String()})
	p.mu.Unlock()
	r.Body = io.NopCloser(bytes.NewReader(body))
	w := httptest.NewRecorder()
	p.h.ServeHTTP(w, r)
	return w.Result(), nil
}

func (p *inProcess) deliveries() []delivery {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]delivery(nil), p.sent...)
}

// flow is a service of the sms package over the adapter and the fake, with a webhooks module.
type flow struct {
	t      *testing.T
	pool   *pgxpool.Pool
	fake   *twiliofake.Fake
	target *inProcess
	svc    *sms.Service
	m      *webhooks.Module
	tenant int64
}

// newFlow builds the flow. handle can be nil.
func newFlow(t *testing.T, handle sms.HandleInbound, opts ...webhooks.Option) *flow {
	t.Helper()
	return newFlowWithTransport(t, handle, nil, opts...)
}

func newFlowWithTransport(t *testing.T, handle sms.HandleInbound, wrap func(http.RoundTripper) http.RoundTripper, opts ...webhooks.Option) *flow {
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
	transport := fl.fake.Transport()
	if wrap != nil {
		transport = wrap(transport)
	}
	p, err := twilio.New(configDev(), twilio.Env{AccountSID: testSID, AuthToken: testToken}, twilio.WithTransport(transport))
	if err != nil {
		t.Fatal(err)
	}
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	fl.svc, err = sms.New(pool, p, sms.WithVendorStorage(sms.KeepAtVendor), sms.WithClock(clock), sms.WithReceiver(p), sms.WithLogger(quiet))
	if err != nil {
		t.Fatal(err)
	}
	b, err := fl.svc.Binding(handle)
	if err != nil {
		t.Fatal(err)
	}
	jc, err := jobs.New(pool, jobs.WithLogger(quiet))
	if err != nil {
		t.Fatal(err)
	}
	all := append([]webhooks.Option{webhooks.WithJobs(jc), webhooks.WithClock(clock), webhooks.WithLogger(quiet), webhooks.WithOrigin(hookOrigin)}, opts...)
	fl.m, err = webhooks.New(pool, []webhooks.Binding{b}, all...)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.Handle(webhooks.Pattern, fl.m)
	fl.target.h = mux
	// The app gives the number to the tenant before the owner gives the address to the vendor (ADR 0050 section 7.4).
	if err := fl.svc.SetNumber(ctx, pool, fl.tenant, numA); err != nil {
		t.Fatal(err)
	}
	fl.fake.AddNumber(numA, hookURL)
	return fl
}

func (fl *flow) optIn(number, ref string) {
	fl.t.Helper()
	if err := fl.svc.OptIn(fl.t.Context(), fl.pool, fl.tenant, number, "form", ref); err != nil {
		fl.t.Fatal(err)
	}
}

func (fl *flow) send(to, from, key string) (sms.Result, error) {
	return fl.svc.Send(fl.t.Context(), fl.tenant, sms.Message{To: to, From: from, Body: testBody, Key: key})
}

func (fl *flow) inbound(from, to, body string) string {
	fl.t.Helper()
	sid, err := fl.fake.Inbound(fl.t.Context(), twiliofake.InboundInput{From: from, To: to, Body: body})
	if err != nil {
		fl.t.Fatal(err)
	}
	return sid
}

func (fl *flow) ledger(number string) []sms.Entry {
	fl.t.Helper()
	list, err := fl.svc.Ledger(fl.t.Context(), fl.pool, fl.tenant, number)
	if err != nil {
		fl.t.Fatal(err)
	}
	return list
}

func (fl *flow) count(sql string, args ...any) int {
	fl.t.Helper()
	var n int
	if err := fl.pool.QueryRow(fl.t.Context(), sql, args...).Scan(&n); err != nil {
		fl.t.Fatalf("%s: %v", sql, err)
	}
	return n
}

func (fl *flow) status(key string) string {
	fl.t.Helper()
	var s string
	if err := fl.pool.QueryRow(fl.t.Context(), `SELECT status FROM webhook_events WHERE source = 'twilio_sms' AND event_key = $1`, key).Scan(&s); err != nil {
		fl.t.Fatalf("read the event %s: %v", key, err)
	}
	return s
}

// TestFlow is the flow of ADR 0050 section 15.4 with the fake and PostgreSQL.
func TestFlow(t *testing.T) {
	t.Parallel()
	fl := newFlow(t, nil)
	fl.optIn(person, "f1")

	// An opt-in and a send give one text at the fake.
	res, err := fl.send(person, numA, "k1")
	if err != nil {
		t.Fatal(err)
	}
	if msgs := fl.fake.Messages(); len(msgs) != 1 || msgs[0].SID != res.ProviderID || msgs[0].To != person {
		t.Fatalf("the fake holds %+v, want the one text %s", msgs, res.ProviderID)
	}

	// The fake sends a signed STOP, and the job writes one stop row.
	sid := fl.inbound(person, numA, "STOP")
	sent := fl.target.deliveries()
	if len(sent) != 1 || sent[0].url != hookURL {
		t.Fatalf("the fake sent %d replies, want 1 to %s", len(sent), hookURL)
	}
	if n := webhookstest.Run(t, fl.m); n != 1 {
		t.Fatalf("Run = %d, want 1", n)
	}
	if s := fl.status(sid); s != "done" {
		t.Fatalf("the event of the STOP is %s, want done", s)
	}
	list := fl.ledger(person)
	last := list[len(list)-1]
	if len(list) != 2 || last.Kind != "stop" || last.Source != "inbound" || last.SourceRef != sid {
		t.Fatalf("ledger = %+v, want one stop row with the source inbound and the reference %s", list, sid)
	}
	if !fl.fake.Blocked(numA, person) {
		t.Fatal("the fake did not block the person")
	}

	// The next send makes no request at the fake.
	before := len(fl.fake.Requests())
	_, err = fl.send(person, numA, "k2")
	if !errors.Is(err, sms.ErrNoConsent) {
		t.Fatalf("Send after the STOP = %v, want sms.ErrNoConsent", err)
	}
	if len(fl.fake.Requests()) != before {
		t.Fatal("the send after the STOP made a request at the fake")
	}

	// A second copy of the reply makes no second row.
	r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, sent[0].url, bytes.NewReader(sent[0].body))
	r.Header = sent[0].header.Clone()
	w := httptest.NewRecorder()
	fl.target.h.ServeHTTP(w, r)
	if w.Code != http.StatusNoContent {
		t.Fatalf("the copy got %d %s, want 204", w.Code, w.Body)
	}
	webhookstest.Run(t, fl.m)
	if n := fl.count(`SELECT count(*) FROM sms_consent WHERE kind = 'stop'`); n != 1 {
		t.Fatalf("the ledger holds %d stop rows after the copy, want 1", n)
	}

	// A reply to a number of no tenant ends as unresolved.
	fl.fake.AddNumber(numFree, hookURL)
	free := fl.inbound(person2, numFree, "Synthetic question")
	webhookstest.Run(t, fl.m)
	if s := fl.status(free); s != "unresolved" {
		t.Fatalf("a reply to a number of no tenant is %s, want unresolved", s)
	}

	// A person that only the fake blocked: a STOP to a number with no inbound address.
	if err := fl.svc.SetNumber(t.Context(), fl.pool, fl.tenant, numA2); err != nil {
		t.Fatal(err)
	}
	fl.fake.AddNumber(numA2, "")
	fl.optIn(person3, "f3")
	fl.inbound(person3, numA2, "STOP")
	if len(fl.target.deliveries()) != 2 {
		t.Fatalf("the fake sent %d replies, want 2: a number with no address gets none", len(fl.target.deliveries()))
	}
	before = len(fl.fake.Requests())
	_, err = fl.send(person3, numA2, "k3")
	if !errors.Is(err, sms.ErrNoConsent) {
		t.Fatalf("Send to a person that the vendor blocked = %v, want sms.ErrNoConsent", err)
	}
	if n := len(fl.fake.Requests()) - before; n != 1 {
		t.Fatalf("the send made %d requests at the fake, want 1", n)
	}
	list = fl.ledger(person3)
	last = list[len(list)-1]
	if last.Kind != "stop" || last.Source != "provider" || last.SourceRef != "21610" {
		t.Fatalf("ledger = %+v, want a stop row with the source provider and the reference 21610", list)
	}
}

// TestFlowHandleFails checks ADR 0050 section 6.4 with the fake: the stop row of a
// signed STOP holds when handle fails, and the next send makes no request.
func TestFlowHandleFails(t *testing.T) {
	t.Parallel()
	fl := newFlow(t, func(context.Context, pgx.Tx, int64, sms.Inbound) error {
		return errors.New("synthetic handle failure")
	}, webhooks.WithMaxAttempts(1))
	fl.optIn(person, "f1")
	sid := fl.inbound(person, numA, "STOP")
	webhookstest.Run(t, fl.m)
	if s := fl.status(sid); s != "failed" {
		t.Fatalf("the event is %s, want failed", s)
	}
	list := fl.ledger(person)
	if last := list[len(list)-1]; last.Kind != "stop" || last.Source != "inbound" || last.SourceRef != sid {
		t.Fatalf("ledger = %+v, want the stop row of the reply", list)
	}
	before := len(fl.fake.Requests())
	if _, err := fl.send(person, numA, "k1"); !errors.Is(err, sms.ErrNoConsent) {
		t.Fatalf("Send = %v, want sms.ErrNoConsent", err)
	}
	if len(fl.fake.Requests()) != before {
		t.Fatal("the send made a request at the fake")
	}
}
