package sms_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/stopyellingatme/spinup/kit/x/sms"
)

// TestConsentRules checks ADR 0050 sections 6.1 and 6.2.
func TestConsentRules(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := t.Context()
	if st := f.state(f.A, person1); st.Allowed || st.Kind != "" {
		t.Fatalf("a number with no row: %+v", st)
	}
	f.optIn(f.A, person1, "f1")
	if st := f.state(f.A, person1); !st.Allowed || st.Kind != "opt_in" || !st.At.Equal(testStart) {
		t.Fatalf("after the opt-in: %+v", st)
	}
	// Consent in tenant A does not open tenant B.
	if st := f.state(f.B, person1); st.Allowed {
		t.Fatal("consent in tenant A opened tenant B")
	}
	m := msg("b1")
	m.From = numB1
	_, err := f.send(f.B, m)
	wantIs(t, err, sms.ErrNoConsent)

	f.optOut(f.A, person1, "c1")
	_, err = f.send(f.A, msg("k1"))
	wantIs(t, err, sms.ErrNoConsent)
	exec(t, f.pool, `INSERT INTO sms_consent (tenant_id, number, kind, source, source_ref) VALUES ($1, $2, 'start', 'inbound', 'm1')`, f.A, person1)
	if _, err := f.send(f.A, msg("k1")); err != nil {
		t.Fatalf("after a start: %v", err)
	}
	exec(t, f.pool, `INSERT INTO sms_consent (tenant_id, number, kind, source, source_ref) VALUES ($1, $2, 'help', 'inbound', 'm2')`, f.A, person1)
	if st := f.state(f.A, person1); !st.Allowed || st.Kind != "start" {
		t.Fatalf("a help row changed the state: %+v", st)
	}
	if f.requests() != 1 {
		t.Fatalf("the sender got %d requests, want 1", f.requests())
	}

	for name, call := range map[string]func() error{
		"OptIn with an empty reference":   func() error { return f.svc.OptIn(ctx, f.pool, f.A, person2, "form", "") },
		"OptIn with the source inbound":   func() error { return f.svc.OptIn(ctx, f.pool, f.A, person2, "inbound", "x") },
		"OptIn with the source provider":  func() error { return f.svc.OptIn(ctx, f.pool, f.A, person2, "provider", "x") },
		"OptOut with the source inbound":  func() error { return f.svc.OptOut(ctx, f.pool, f.A, person2, "inbound", "x") },
		"OptOut with the source provider": func() error { return f.svc.OptOut(ctx, f.pool, f.A, person2, "provider", "x") },
		"OptIn with a bad source":         func() error { return f.svc.OptIn(ctx, f.pool, f.A, person2, "Form", "x") },
		"OptIn with a bad number":         func() error { return f.svc.OptIn(ctx, f.pool, f.A, "5555550101", "form", "x") },
		"OptIn with no tenant":            func() error { return f.svc.OptIn(ctx, f.pool, 0, person2, "form", "x") },
	} {
		err := call()
		if err == nil {
			t.Errorf("%s passed", name)
			continue
		}
		wantTry(t, err)
	}
	if n := f.count(`SELECT count(*) FROM sms_consent WHERE number = $1`, person2); n != 0 {
		t.Fatalf("a refused call wrote %d rows", n)
	}

	// An opt-in in a transaction that rolls back leaves no row.
	tx, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.svc.OptIn(ctx, tx, f.A, person2, "call", "call-9"); err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if n := f.count(`SELECT count(*) FROM sms_consent WHERE number = $1`, person2); n != 0 {
		t.Fatal("a rolled back opt-in left a row")
	}

	list := f.ledger(f.A, person1)
	kinds := []string{}
	for i, e := range list {
		kinds = append(kinds, e.Kind)
		if i > 0 && e.ID <= list[i-1].ID {
			t.Fatalf("the ledger is not oldest first: %+v", list)
		}
	}
	if len(kinds) != 4 || kinds[0] != "opt_in" || kinds[1] != "stop" || kinds[2] != "start" || kinds[3] != "help" {
		t.Fatalf("ledger kinds = %v", kinds)
	}
	if e := list[0]; e.Source != "form" || e.SourceRef != "f1" || !e.At.Equal(testStart) {
		t.Fatalf("first entry = %+v", e)
	}
}

// TestOneReferenceOneAct checks the reference rule of ADR 0050 section 6.2.
func TestOneReferenceOneAct(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.optIn(f.A, person1, "call-1")
	f.optIn(f.A, person1, "call-1")
	if n := len(f.ledger(f.A, person1)); n != 1 {
		t.Fatalf("two calls with one reference made %d rows, want 1", n)
	}
	f.optOut(f.A, person1, "c1")
	f.optIn(f.A, person1, "call-1")
	if n := len(f.ledger(f.A, person1)); n != 2 {
		t.Fatalf("a copy of the opt-in after the stop added a row: %d rows", n)
	}
	if st := f.state(f.A, person1); st.Allowed {
		t.Fatal("a copy of the opt-in after the stop opened the number")
	}
	_, err := f.send(f.A, msg("k1"))
	wantIs(t, err, sms.ErrNoConsent)
	if f.requests() != 0 {
		t.Fatal("a send after the stop made a request")
	}
	f.optIn(f.A, person1, "call-2")
	if st := f.state(f.A, person1); !st.Allowed {
		t.Fatal("a new reference did not open the number")
	}
	// The same reference for another number, and in another tenant, makes its own row.
	f.optIn(f.A, person2, "call-1")
	f.optIn(f.B, person1, "call-1")
	if len(f.ledger(f.A, person2)) != 1 || len(f.ledger(f.B, person1)) != 1 {
		t.Fatal("the reference of another number or tenant made no row")
	}
	// OptOut always appends.
	f.optOut(f.A, person3, "c9")
	f.optOut(f.A, person3, "c9")
	if n := len(f.ledger(f.A, person3)); n != 2 {
		t.Fatalf("two OptOut calls with one reference made %d rows, want 2", n)
	}
}

// TestKeywords checks the table of ADR 0050 section 6.3.
func TestKeywords(t *testing.T) {
	t.Parallel()
	words := map[sms.Keyword][]string{
		sms.KeywordStop:  {"STOP", "STOPALL", "UNSUBSCRIBE", "CANCEL", "END", "QUIT", "REVOKE", "OPTOUT"},
		sms.KeywordStart: {"START", "UNSTOP"},
		sms.KeywordHelp:  {"HELP", "INFO"},
	}
	for want, list := range words {
		for _, w := range list {
			for _, body := range []string{w, strings.ToLower(w), "  " + w + " \t\n", " " + strings.ToLower(w) + " "} {
				if got := sms.KeywordOf(body); got != want {
					t.Errorf("KeywordOf(%q) = %q, want %q", body, got, want)
				}
			}
		}
	}
	for _, body := range []string{"stop please", "yes", "YES", "", "   ", "st op", "unstop now", "Please stop"} {
		if got := sms.KeywordOf(body); got != sms.KeywordNone {
			t.Errorf("KeywordOf(%q) = %q, want no keyword", body, got)
		}
	}
	if got := sms.KeywordFor(sms.Inbound{Body: "STOP", Keyword: sms.KeywordStart}); got != sms.KeywordStart {
		t.Errorf("the keyword of the receiver lost: %q", got)
	}
	if got := sms.KeywordFor(sms.Inbound{Body: "hello", Keyword: sms.KeywordStop}); got != sms.KeywordStop {
		t.Errorf("the keyword of the receiver lost: %q", got)
	}
	if got := sms.KeywordFor(sms.Inbound{Body: "stop", Keyword: "other"}); got != sms.KeywordStop {
		t.Errorf("an unknown keyword of the receiver won: %q", got)
	}
}

// TestConsentChecksArguments checks the arguments of Consent and Ledger.
func TestConsentChecksArguments(t *testing.T) {
	t.Parallel()
	svc, err := sms.New(lazyPool(t), nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	_, err = svc.Consent(ctx, nil, 1001, "+1")
	wantTry(t, err)
	_, err = svc.Ledger(ctx, nil, 0, person1)
	wantTry(t, err)
	_, err = svc.Numbers(ctx, nil, -1)
	wantTry(t, err)
	err = svc.SetNumber(ctx, nil, 1001, "bad")
	wantTry(t, err)
	err = svc.RemoveNumber(ctx, nil, 1001, "bad")
	wantTry(t, err)
	if errors.Is(err, sms.ErrNoConsent) {
		t.Fatal("an argument error is a consent error")
	}
}
