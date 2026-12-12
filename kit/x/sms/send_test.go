package sms_test

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stopyellingatme/spinup/kit/x/sms"
	"github.com/stopyellingatme/spinup/kit/x/sms/smstest"
)

// TestSendNoConsent checks ADR 0050 section 5.2.
func TestSendNoConsent(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	_, err := f.send(f.A, msg("k1"))
	wantIs(t, err, sms.ErrNoConsent)
	if f.requests() != 0 {
		t.Fatalf("the sender got %d requests, want 0", f.requests())
	}
	if _, ok := f.text(f.A, "k1"); ok {
		t.Fatal("a refused send stored a row")
	}
	f.optIn(f.A, person1, "f1")
	res, err := f.send(f.A, msg("k1"))
	if err != nil || res.Duplicate || res.ID == 0 || res.ProviderID != "msg_1" {
		t.Fatalf("Send after the opt-in = %+v, %v", res, err)
	}
	got := f.sender.Requests()
	if len(got) != 1 || got[0] != (sms.Outbound{To: person1, From: numA1, Body: testBody}) {
		t.Fatalf("requests = %+v", got)
	}
	x, _ := f.text(f.A, "k1")
	if x.Status != "sent" || x.ProviderID != "msg_1" || x.ID != res.ID {
		t.Fatalf("row = %+v", x)
	}
}

// TestSendOnce checks that five calls with one key, three of them at the same time, make one request (5.5).
func TestSendOnce(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.optIn(f.A, person1, "f1")
	f.sender.OnSend(func(sms.Outbound) { time.Sleep(200 * time.Millisecond) })
	type outcome struct {
		res sms.Result
		err error
	}
	var mu sync.Mutex
	var all []outcome
	var wg sync.WaitGroup
	start := make(chan struct{})
	for range 3 {
		wg.Go(func() {
			<-start
			res, err := f.svc.Send(t.Context(), f.A, msg("k1"))
			mu.Lock()
			all = append(all, outcome{res, err})
			mu.Unlock()
		})
	}
	close(start)
	wg.Wait()
	for range 2 {
		res, err := f.send(f.A, msg("k1"))
		all = append(all, outcome{res, err})
	}
	if f.requests() != 1 {
		t.Fatalf("the sender got %d requests, want 1", f.requests())
	}
	first := 0
	for _, o := range all {
		switch {
		case o.err == nil && !o.res.Duplicate:
			first++
		case o.err == nil && o.res.Duplicate, errors.Is(o.err, sms.ErrInProgress):
		default:
			t.Errorf("a call returned %+v, %v", o.res, o.err)
		}
	}
	if first != 1 {
		t.Fatalf("%d calls returned a new result, want 1: %+v", first, all)
	}
}

// TestSendExistingRow checks each row of the table of ADR 0050 section 5.3.
func TestSendExistingRow(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.optIn(f.A, person1, "f1")
	now := testStart
	insert := func(key, to, status, code, provider string, claimed time.Time) int64 {
		t.Helper()
		var id int64
		err := f.pool.QueryRow(t.Context(), `INSERT INTO sms_messages (tenant_id, idempotency_key, to_number, from_number, body, status, error_code, provider_id, created_at, claimed_at, finished_at)
VALUES ($1, $2, $3, $4, 'Synthetic', $5, $6, $7, $8, $8, CASE WHEN $5 <> 'sending' THEN $8::timestamptz END) RETURNING id`,
			f.A, key, to, numA1, status, code, provider, claimed).Scan(&id)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	reuse := insert("reuse", person2, "sent", "", "msg_x", now)
	sent := insert("sent", person1, "sent", "", "msg_sent", now)
	insert("rejected", person1, "failed", "bad_number", "", now)
	insert("opted", person1, "failed", "opted_out", "", now)
	insert("unknown", person1, "unknown", "network", "", now)
	insert("fresh", person1, "sending", "", "", now.Add(-time.Minute))
	lost := insert("lost", person1, "sending", "", "", now.Add(-2*time.Minute))

	_, err := f.send(f.A, msg("reuse"))
	wantIs(t, err, sms.ErrKeyReuse)
	res, err := f.send(f.A, msg("sent"))
	if err != nil || !res.Duplicate || res.ID != sent || res.ProviderID != "msg_sent" {
		t.Fatalf("sent: %+v, %v", res, err)
	}
	_, err = f.send(f.A, msg("rejected"))
	wantIs(t, err, sms.ErrRejected)
	_, err = f.send(f.A, msg("opted"))
	wantIs(t, err, sms.ErrNoConsent)
	_, err = f.send(f.A, msg("unknown"))
	wantIs(t, err, sms.ErrUnknownOutcome)
	_, err = f.send(f.A, msg("fresh"))
	wantIs(t, err, sms.ErrInProgress)
	_, err = f.send(f.A, msg("lost"))
	wantIs(t, err, sms.ErrUnknownOutcome)
	x, _ := f.text(f.A, "lost")
	if x.ID != lost || x.Status != "unknown" || x.Code != "lost" {
		t.Fatalf("the old claim = %+v, want unknown with the code lost", x)
	}
	_, err = f.send(f.A, msg("lost"))
	wantIs(t, err, sms.ErrUnknownOutcome)
	if f.requests() != 0 {
		t.Fatalf("the sender got %d requests, want 0", f.requests())
	}
	if x, _ := f.text(f.A, "reuse"); x.ID != reuse || x.Status != "sent" {
		t.Fatalf("the row of the reused key changed: %+v", x)
	}
}

// TestSendResult checks each row of the table of ADR 0050 section 5.4.
func TestSendResult(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.optIn(f.A, person1, "f1")
	cause := errors.New("synthetic cause")

	f.sender.SetNext("", &sms.SendError{Outcome: sms.Rejected, Code: "bad_number", Err: cause})
	_, err := f.send(f.A, msg("rejected"))
	wantIs(t, err, sms.ErrRejected)
	var se *sms.SendError
	if !errors.As(err, &se) || se.Code != "bad_number" || se.Adapter != smstest.Name || !errors.Is(err, cause) {
		t.Fatalf("the error %v does not reach the send error and its cause", err)
	}
	if x, _ := f.text(f.A, "rejected"); x.Status != "failed" || x.Code != "bad_number" {
		t.Fatalf("rejected row = %+v", x)
	}

	f.sender.SetNext("", &sms.SendError{Outcome: sms.OptedOut, Code: "21610"})
	_, err = f.send(f.A, msg("opted"))
	wantIs(t, err, sms.ErrNoConsent)
	if x, _ := f.text(f.A, "opted"); x.Status != "failed" || x.Code != "opted_out" {
		t.Fatalf("opted-out row = %+v", x)
	}
	list := f.ledger(f.A, person1)
	if last := list[len(list)-1]; last.Kind != "stop" || last.Source != "provider" || last.SourceRef != "21610" {
		t.Fatalf("last ledger row = %+v, want the stop of the provider", last)
	}
	if st := f.state(f.A, person1); st.Allowed {
		t.Fatal("the opt-out of the vendor did not close the number")
	}
	f.optIn(f.A, person1, "f2")

	f.sender.SetNext("", &sms.SendError{Outcome: sms.NotSent, Code: "dial"})
	_, err = f.send(f.A, msg("notsent"))
	wantIs(t, err, sms.ErrNotSent)
	if _, ok := f.text(f.A, "notsent"); ok {
		t.Fatal("NotSent kept the row")
	}
	res, err := f.send(f.A, msg("notsent"))
	if err != nil || res.Duplicate {
		t.Fatalf("the next call after NotSent = %+v, %v, want a send", res, err)
	}

	f.sender.SetNext("", &sms.SendError{Outcome: sms.Unknown, Code: "network"})
	_, err = f.send(f.A, msg("unknown"))
	wantIs(t, err, sms.ErrUnknownOutcome)
	if x, _ := f.text(f.A, "unknown"); x.Status != "unknown" || x.Code != "network" {
		t.Fatalf("unknown row = %+v", x)
	}
	before := f.requests()
	_, err = f.send(f.A, msg("unknown"))
	wantIs(t, err, sms.ErrUnknownOutcome)
	if f.requests() != before {
		t.Fatal("a call with the key of an unknown text made a request")
	}

	// An error that is not a *SendError is an unknown result.
	f.sender.SetNext("", errors.New("synthetic adapter failure"))
	_, err = f.send(f.A, msg("plain"))
	wantIs(t, err, sms.ErrUnknownOutcome)
	if x, _ := f.text(f.A, "plain"); x.Status != "unknown" || x.Code != "adapter_error" {
		t.Fatalf("plain error row = %+v", x)
	}
	if f.requests() != 6 {
		t.Fatalf("the sender got %d requests, want 6", f.requests())
	}
}

// TestKeyOutlivesThePrune checks ADR 0050 section 5.6.
func TestKeyOutlivesThePrune(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.optIn(f.A, person1, "f1")
	first, err := f.send(f.A, msg("k1"))
	if err != nil {
		t.Fatal(err)
	}
	f.clock.Add(time.Hour)
	if n, err := f.svc.Prune(t.Context(), f.clock.Now()); err != nil || n != 1 {
		t.Fatalf("Prune = %d, %v, want 1", n, err)
	}
	res, err := f.send(f.A, msg("k1"))
	if err != nil || !res.Duplicate || res.ID != first.ID || res.ProviderID != first.ProviderID {
		t.Fatalf("Send after the prune = %+v, %v", res, err)
	}
	if f.requests() != 1 {
		t.Fatalf("the sender got %d requests, want 1", f.requests())
	}
	x, _ := f.text(f.A, "k1")
	if x.Body != nil || x.To != nil || x.PrunedAt == nil || x.TenantID != f.A || x.Key != "k1" || x.Status != "sent" || x.ProviderID != first.ProviderID {
		t.Fatalf("pruned row = %+v", x)
	}
}

// TestSendChecks checks step 1 of Send (3.3 and 5.1). No check makes a query: the pool never connects.
func TestSendChecks(t *testing.T) {
	t.Parallel()
	sender := smstest.NewSender()
	svc, err := sms.New(lazyPool(t), sender, sms.WithVendorStorage(sms.KeepAtVendor))
	if err != nil {
		t.Fatal(err)
	}
	ok := msg("k1")
	cases := map[string]sms.Message{}
	m := ok
	m.To = "15555550100"
	cases["a recipient number with no plus sign"] = m
	m = ok
	m.From = "+1555"
	cases["a sender number that is too short"] = m
	m = ok
	m.Body = ""
	cases["an empty body"] = m
	m = ok
	m.Body = strings.Repeat("é", 1601)
	cases["a body of 1601 characters"] = m
	m = ok
	m.Key = ""
	cases["an empty key"] = m
	m = ok
	m.Key = strings.Repeat("k", 201)
	cases["a key of 201 bytes"] = m
	for name, m := range cases {
		_, err := svc.Send(t.Context(), 1001, m)
		wantTry(t, err)
		if !sms.Final(err) || strings.Contains(err.Error(), "connect") {
			t.Errorf("%s: error %v, want a final error of the check", name, err)
		}
	}
	_, err = svc.Send(t.Context(), 0, ok)
	wantTry(t, err)
	if len(sender.Requests()) != 0 {
		t.Fatal("a refused message made a request")
	}
	// A body of 1600 characters and a key of 200 bytes pass the check, so the
	// next step runs: the pool fails to connect.
	m = ok
	m.Body = strings.Repeat("é", 1600)
	m.Key = strings.Repeat("k", 200)
	if _, err := svc.Send(t.Context(), 1001, m); err == nil || sms.Final(err) {
		t.Fatalf("Send at the limits = %v, want an error of the database", err)
	}
}

// TestSendNotConfigured checks ADR 0050 sections 4 and 8.3.
func TestSendNotConfigured(t *testing.T) {
	t.Parallel()
	pool := lazyPool(t)
	svc, err := sms.New(pool, nil, sms.WithVendorStorage(sms.KeepAtVendor))
	if err != nil {
		t.Fatal(err)
	}
	_, err = svc.Send(t.Context(), 1001, msg("k1"))
	wantIs(t, err, sms.ErrNotConfigured)
	sender := smstest.NewSender()
	svc, err = sms.New(pool, sender)
	if err != nil {
		t.Fatal(err)
	}
	_, err = svc.Send(t.Context(), 1001, msg("k1"))
	wantIs(t, err, sms.ErrNotConfigured)
	if !strings.Contains(err.Error(), "SMS_VENDOR_STORAGE") {
		t.Fatalf("error %q does not name SMS_VENDOR_STORAGE", err)
	}
	if len(sender.Requests()) != 0 {
		t.Fatal("a service with no policy made a request")
	}
}

// TestNewChecksOptions checks the ranges of the options.
func TestNewChecksOptions(t *testing.T) {
	t.Parallel()
	pool := lazyPool(t)
	for name, opt := range map[string]sms.Option{
		"a limit of 0":       sms.WithMaxPerDay(0),
		"a limit of 100001":  sms.WithMaxPerDay(100001),
		"a negative age":     sms.WithRetention(-time.Hour),
		"an unknown storage": sms.WithVendorStorage("forever"),
	} {
		_, err := sms.New(pool, nil, opt)
		if err == nil {
			t.Errorf("%s: New passed", name)
			continue
		}
		wantTry(t, err)
	}
	_, err := sms.New(nil, nil)
	wantTry(t, err)
}

// TestSendFrom checks ADR 0050 section 7.2.
func TestSendFrom(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.optIn(f.A, person1, "f1")
	for _, from := range []string{numB1, numFree} {
		m := msg("k-" + from)
		m.From = from
		_, err := f.send(f.A, m)
		wantIs(t, err, sms.ErrFrom)
	}
	if f.requests() != 0 {
		t.Fatalf("the sender got %d requests, want 0", f.requests())
	}
	err := f.svc.SetNumber(t.Context(), f.pool, f.A, numB1)
	wantTry(t, err)
	// A second call for a number that the tenant holds keeps the row and its start.
	var before time.Time
	if err := f.pool.QueryRow(t.Context(), `SELECT created_at FROM sms_numbers WHERE number = $1`, numA1).Scan(&before); err != nil {
		t.Fatal(err)
	}
	f.clock.Add(time.Hour)
	f.setNumber(f.A, numA1)
	var after time.Time
	if err := f.pool.QueryRow(t.Context(), `SELECT created_at FROM sms_numbers WHERE number = $1`, numA1).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if !after.Equal(before) {
		t.Fatalf("SetNumber moved the start from %s to %s", before, after)
	}
	list, err := f.svc.Numbers(t.Context(), f.pool, f.A)
	if err != nil || len(list) != 2 || list[0] != numA1 || list[1] != numA2 {
		t.Fatalf("Numbers = %v, %v", list, err)
	}
	if err := f.svc.RemoveNumber(t.Context(), f.pool, f.A, numA2); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.RemoveNumber(t.Context(), f.pool, f.A, numB1); err != nil {
		t.Fatal(err)
	}
	if n := f.count(`SELECT count(*) FROM sms_numbers WHERE number = $1`, numB1); n != 1 {
		t.Fatal("RemoveNumber in tenant A removed a number of tenant B")
	}
	m := msg("k-removed")
	m.From = numA2
	_, err = f.send(f.A, m)
	wantIs(t, err, sms.ErrFrom)
}

// TestSendLimit checks ADR 0050 section 5.9.
func TestSendLimit(t *testing.T) {
	t.Parallel()
	f := newFixture(t, sms.WithMaxPerDay(3))
	f.optIn(f.A, person1, "f1")
	f.optIn(f.B, person1, "f1")
	if _, err := f.send(f.A, msg("k1")); err != nil {
		t.Fatal(err)
	}
	f.sender.SetNext("", &sms.SendError{Outcome: sms.Rejected, Code: "bad"})
	if _, err := f.send(f.A, msg("k2")); !errors.Is(err, sms.ErrRejected) {
		t.Fatal(err)
	}
	f.clock.Add(time.Hour)
	for _, key := range []string{"k3", "k4"} {
		if _, err := f.send(f.A, msg(key)); err != nil {
			t.Fatalf("%s: %v", key, err)
		}
	}
	before := f.requests()
	_, err := f.send(f.A, msg("k5"))
	wantIs(t, err, sms.ErrLimit)
	if f.requests() != before {
		t.Fatal("a send over the limit made a request")
	}
	if _, ok := f.text(f.A, "k5"); ok {
		t.Fatal("a send over the limit stored a row")
	}
	// The limit of tenant A does not count the texts of tenant B.
	m := msg("k1")
	m.From = numB1
	if _, err := f.send(f.B, m); err != nil {
		t.Fatalf("tenant B: %v", err)
	}
	// After 24 hours on the clock, k1 does not count. k3 and k4 still count.
	f.clock.Add(23*time.Hour + time.Second)
	if _, err := f.send(f.A, msg("k6")); err != nil {
		t.Fatalf("after 24 hours: %v", err)
	}
	_, err = f.send(f.A, msg("k7"))
	wantIs(t, err, sms.ErrLimit)
}

// TestFinal checks ADR 0050 section 5.7.
func TestFinal(t *testing.T) {
	t.Parallel()
	for err, want := range map[error]bool{
		sms.ErrNoConsent:      true,
		sms.ErrRejected:       true,
		sms.ErrUnknownOutcome: true,
		sms.ErrKeyReuse:       true,
		sms.ErrFrom:           true,
		sms.ErrNotSent:        false,
		sms.ErrInProgress:     false,
		sms.ErrLimit:          false,
		sms.ErrNotConfigured:  false,
		errors.New("other"):   false,
		nil:                   false,
	} {
		if got := sms.Final(err); got != want {
			t.Errorf("Final(%v) = %v, want %v", err, got, want)
		}
	}
}
