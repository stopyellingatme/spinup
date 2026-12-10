package sms_test

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/stopyellingatme/spinup/kit/jobs"
	"github.com/stopyellingatme/spinup/kit/x/sms"
)

// insertSending inserts a sending row of tenant A with the claim time.
func (f *fixture) insertSending(key string, claimed time.Time) {
	f.t.Helper()
	exec(f.t, f.pool, `INSERT INTO sms_messages (tenant_id, idempotency_key, to_number, from_number, body, created_at, claimed_at)
VALUES ($1, $2, $3, $4, 'Synthetic', $5, $5)`, f.A, key, person1, numA1, claimed)
}

// threeTexts sends a sent, a failed, and an unknown text in tenant A.
func (f *fixture) threeTexts() {
	f.t.Helper()
	f.optIn(f.A, person1, "f1")
	if _, err := f.send(f.A, msg("sent")); err != nil {
		f.t.Fatal(err)
	}
	f.sender.SetNext("", &sms.SendError{Outcome: sms.Rejected, Code: "bad"})
	if _, err := f.send(f.A, msg("failed")); !errors.Is(err, sms.ErrRejected) {
		f.t.Fatal(err)
	}
	f.sender.SetNext("", &sms.SendError{Outcome: sms.Unknown, Code: "network"})
	if _, err := f.send(f.A, msg("unknown")); !errors.Is(err, sms.ErrUnknownOutcome) {
		f.t.Fatal(err)
	}
}

// TestPrune checks ADR 0050 sections 8.2 and 8.4.
func TestPrune(t *testing.T) {
	t.Parallel()
	t.Run("keep", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		f.threeTexts()
		f.clock.Add(time.Hour)
		f.insertSending("open", f.clock.Now())
		n, err := f.svc.Prune(t.Context(), f.clock.Now())
		if err != nil || n != 3 {
			t.Fatalf("Prune = %d, %v, want 3", n, err)
		}
		for _, key := range []string{"sent", "failed", "unknown"} {
			x, ok := f.text(f.A, key)
			if !ok || x.Body != nil || x.To != nil || x.PrunedAt == nil || x.Redacted != nil {
				t.Errorf("%s = %+v, want a pruned row", key, x)
			}
		}
		if x, _ := f.text(f.A, "open"); x.Body == nil || x.To == nil || x.PrunedAt != nil {
			t.Errorf("the sending row was pruned: %+v", x)
		}
		if n := f.count(`SELECT count(*) FROM sms_messages`); n != 4 {
			t.Errorf("the table holds %d rows, want 4", n)
		}
		if len(f.sender.Redacted()) != 0 {
			t.Error("KeepAtVendor called Redact")
		}
		// A second run prunes nothing.
		if n, err := f.svc.Prune(t.Context(), f.clock.Now()); err != nil || n != 0 {
			t.Fatalf("the second Prune = %d, %v, want 0", n, err)
		}
	})
	t.Run("remove", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, sms.WithVendorStorage(sms.RemoveAtVendor))
		f.threeTexts()
		// A text after the cutoff is not pruned.
		f.clock.Add(time.Hour)
		cutoff := f.clock.Now()
		f.clock.Add(time.Minute)
		if _, err := f.send(f.A, msg("later")); err != nil {
			t.Fatal(err)
		}
		f.sender.FailRedact(errors.New("synthetic redact failure"))
		if n, err := f.svc.Prune(t.Context(), cutoff); err != nil || n != 3 {
			t.Fatalf("Prune = %d, %v, want 3", n, err)
		}
		if x, _ := f.text(f.A, "sent"); x.Redacted != nil {
			t.Fatal("a failed Redact set vendor_redacted_at")
		}
		f.sender.FailRedact(nil)
		if n, err := f.svc.Prune(t.Context(), cutoff); err != nil || n != 0 {
			t.Fatalf("the second Prune = %d, %v, want 0", n, err)
		}
		if got := f.sender.Redacted(); len(got) != 1 || got[0] != "msg_1" {
			t.Fatalf("Redacted = %v, want the provider ID of the sent text", got)
		}
		if x, _ := f.text(f.A, "sent"); x.Redacted == nil {
			t.Fatal("a successful Redact did not set vendor_redacted_at")
		}
		if x, _ := f.text(f.A, "later"); x.Body == nil || x.Redacted != nil {
			t.Fatalf("the later text = %+v, want no prune", x)
		}
		if _, err := f.svc.Prune(t.Context(), cutoff); err != nil || len(f.sender.Redacted()) != 1 {
			t.Fatalf("a third Prune called Redact again: %v", f.sender.Redacted())
		}
	})
	t.Run("at most 500 calls", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, sms.WithVendorStorage(sms.RemoveAtVendor))
		exec(t, f.pool, `INSERT INTO sms_messages (tenant_id, idempotency_key, from_number, status, provider_id, created_at, claimed_at, finished_at)
SELECT $1, 'k' || i, $2, 'sent', 'msg_' || i, $3, $3, $3 FROM generate_series(1, 501) AS i`, f.A, numA1, testStart)
		f.clock.Add(time.Hour)
		if n, err := f.svc.Prune(t.Context(), f.clock.Now()); err != nil || n != 501 {
			t.Fatalf("Prune = %d, %v, want 501", n, err)
		}
		if n := len(f.sender.Redacted()); n != 500 {
			t.Fatalf("one run made %d Redact calls, want 500", n)
		}
		if _, err := f.svc.Prune(t.Context(), f.clock.Now()); err != nil {
			t.Fatal(err)
		}
		if n := len(f.sender.Redacted()); n != 501 {
			t.Fatalf("two runs made %d Redact calls, want 501", n)
		}
	})
}

// TestUpkeep checks ADR 0050 section 8.5.
func TestUpkeep(t *testing.T) {
	t.Parallel()
	t.Run("retention", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, sms.WithRetention(48*time.Hour))
		f.optIn(f.A, person1, "f1")
		if _, err := f.send(f.A, msg("old")); err != nil {
			t.Fatal(err)
		}
		f.clock.Add(48 * time.Hour)
		if _, err := f.send(f.A, msg("new")); err != nil {
			t.Fatal(err)
		}
		f.insertSending("lost", f.clock.Now().Add(-sms.ClaimTimeout))
		f.insertSending("open", f.clock.Now().Add(-time.Minute))
		f.clock.Add(time.Second)
		if err := f.svc.Upkeep(t.Context()); err != nil {
			t.Fatal(err)
		}
		if x, _ := f.text(f.A, "lost"); x.Status != "unknown" || x.Code != "lost" {
			t.Errorf("the lost claim = %+v, want unknown with the code lost", x)
		}
		if x, _ := f.text(f.A, "open"); x.Status != "sending" {
			t.Errorf("the open claim = %+v, want sending", x)
		}
		if x, _ := f.text(f.A, "old"); x.PrunedAt == nil {
			t.Errorf("the old text = %+v, want a prune", x)
		}
		if x, _ := f.text(f.A, "new"); x.PrunedAt != nil {
			t.Errorf("the new text = %+v, want no prune", x)
		}
	})
	t.Run("no retention", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, sms.WithRetention(0))
		f.optIn(f.A, person1, "f1")
		if _, err := f.send(f.A, msg("old")); err != nil {
			t.Fatal(err)
		}
		f.insertSending("lost", f.clock.Now())
		f.clock.Add(365 * 24 * time.Hour)
		if err := f.svc.Upkeep(t.Context()); err != nil {
			t.Fatal(err)
		}
		if n := f.count(`SELECT count(*) FROM sms_messages WHERE pruned_at IS NOT NULL`); n != 0 {
			t.Fatalf("WithRetention(0) pruned %d texts", n)
		}
		if x, _ := f.text(f.A, "lost"); x.Status != "unknown" {
			t.Fatalf("the lost claim = %+v, want unknown", x)
		}
	})
	t.Run("work", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		w, err := jobs.NewWorker(f.pool)
		if err != nil {
			t.Fatal(err)
		}
		var every time.Duration
		var args jobs.Args
		f.svc.WorkWith(w, func(d time.Duration, a jobs.Args) { every, args = d, a })
		if !slices.Contains(w.Kinds(), sms.KindUpkeep) {
			t.Fatalf("kinds = %v, want %s", w.Kinds(), sms.KindUpkeep)
		}
		if every != time.Hour || args == nil || args.Kind() != sms.KindUpkeep {
			t.Fatalf("periodic = %s %v, want one hour and the upkeep job", every, args)
		}
		w2, err := jobs.NewWorker(f.pool)
		if err != nil {
			t.Fatal(err)
		}
		f.svc.Work(w2)
		if !slices.Contains(w2.Kinds(), sms.KindUpkeep) {
			t.Fatalf("Work: kinds = %v", w2.Kinds())
		}
	})
}

// TestPurgeTenant checks ADR 0050 section 8.10.
func TestPurgeTenant(t *testing.T) {
	t.Parallel()
	for _, storage := range []sms.VendorStorage{sms.RemoveAtVendor, sms.KeepAtVendor} {
		t.Run(string(storage), func(t *testing.T) {
			t.Parallel()
			f := newFixture(t, sms.WithVendorStorage(storage))
			f.optIn(f.A, person1, "f1")
			f.optIn(f.B, person1, "f1")
			for _, key := range []string{"a1", "a2"} {
				if _, err := f.send(f.A, msg(key)); err != nil {
					t.Fatal(err)
				}
			}
			m := msg("b1")
			m.From = numB1
			if _, err := f.send(f.B, m); err != nil {
				t.Fatal(err)
			}
			// A text with no provider ID needs no call.
			f.sender.SetNext("", &sms.SendError{Outcome: sms.Rejected, Code: "bad"})
			_, _ = f.send(f.A, msg("a3"))
			n, err := f.svc.PurgeTenant(t.Context(), f.A)
			if err != nil {
				t.Fatal(err)
			}
			got := f.sender.Redacted()
			if storage == sms.KeepAtVendor {
				if n != 0 || len(got) != 0 {
					t.Fatalf("KeepAtVendor: %d, %v, want 0 and no call", n, got)
				}
				return
			}
			if n != 2 || len(got) != 2 || got[0] != "msg_1" || got[1] != "msg_2" {
				t.Fatalf("PurgeTenant = %d, Redacted = %v, want the two texts of tenant A", n, got)
			}
			if n, err := f.svc.PurgeTenant(t.Context(), f.A); err != nil || n != 0 {
				t.Fatalf("a second PurgeTenant = %d, %v, want 0", n, err)
			}
		})
	}
}
