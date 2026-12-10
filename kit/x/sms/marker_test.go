package sms_test

import (
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stopyellingatme/spinup/kit/x/sms"
)

// The markers of TestMarkers. The number is from the range that is reserved for fiction.
const (
	markerNumber = "+15555550199"
	markerDigits = "5555550199"
	markerBody   = "BODY-MARKER-QX7 synthetic"
)

// TestMarkers checks that a number and a body are in no log line and no error
// text, for each result of the tables of ADR 0050 sections 5.3 and 5.4 (3.2, 4.3).
func TestMarkers(t *testing.T) {
	t.Parallel()
	f := newFixture(t, sms.WithVendorStorage(sms.RemoveAtVendor), sms.WithMaxPerDay(20))
	var errs []error
	marked := func(key string) sms.Message {
		return sms.Message{To: markerNumber, From: numA1, Body: markerBody, Key: key}
	}
	send := func(m sms.Message) {
		t.Helper()
		_, err := f.send(f.A, m)
		errs = append(errs, err)
	}
	cause := errors.New("synthetic cause " + markerNumber + " " + markerBody)

	// No consent, then the results of 5.4.
	send(marked("none"))
	f.optIn(f.A, markerNumber, "form-1")
	send(marked("accepted"))
	f.sender.SetNext("", &sms.SendError{Outcome: sms.Rejected, Code: "bad_number", Err: cause})
	send(marked("rejected"))
	f.sender.SetNext("", &sms.SendError{Outcome: sms.NotSent, Code: "dial", Err: cause})
	send(marked("notsent"))
	f.sender.SetNext("", &sms.SendError{Outcome: sms.Unknown, Code: "network", Err: cause})
	send(marked("unknown"))
	f.sender.SetNext("", cause)
	send(marked("plain"))
	f.sender.SetNext("", &sms.SendError{Outcome: sms.OptedOut, Code: "21610", Err: cause})
	send(marked("opted"))
	f.optIn(f.A, markerNumber, "form-2")

	// The results of 5.3.
	for _, key := range []string{"accepted", "rejected", "unknown", "opted"} {
		send(marked(key))
	}
	reuse := marked("accepted")
	reuse.To = person1
	send(reuse)
	exec(t, f.pool, `INSERT INTO sms_messages (tenant_id, idempotency_key, to_number, from_number, body, created_at, claimed_at)
VALUES ($1, 'open', $2, $3, $4, $5, $5), ($1, 'lost', $2, $3, $4, $6, $6)`, f.A, markerNumber, numA1, markerBody, f.clock.Now(), f.clock.Now().Add(-3*time.Minute))
	send(marked("open"))
	send(marked("lost"))

	// The checks and the sender number.
	bad := marked("bad")
	bad.To = markerDigits
	send(bad)
	bad = marked("bad")
	bad.Body = strings.Repeat(markerBody, 100)
	send(bad)
	bad = marked("bad")
	bad.From = numB1
	send(bad)
	errs = append(errs, f.svc.OptIn(t.Context(), f.pool, f.A, markerDigits, "form", "x"))
	errs = append(errs, f.svc.SetNumber(t.Context(), f.pool, f.A, numB1))

	// The options of New and the values of Env.Options with a marker in a value (4.5).
	const markerInt = 5555550199
	for _, env := range []sms.Env{
		{VendorStorage: markerNumber, MaxPerDay: 100, RetentionDays: 30, MaxNumbers: 1},
		{VendorStorage: markerBody, MaxPerDay: 100, RetentionDays: 30, MaxNumbers: 1},
		{MaxPerDay: markerInt, RetentionDays: 30, MaxNumbers: 1},
		{MaxPerDay: -markerInt, RetentionDays: 30, MaxNumbers: 1},
		{MaxPerDay: 100, RetentionDays: markerInt, MaxNumbers: 1},
		{MaxPerDay: 100, RetentionDays: 30, MaxNumbers: markerInt},
	} {
		_, err := env.Options()
		wantTry(t, err)
		errs = append(errs, err)
	}
	retention := -time.Duration(markerInt) * time.Second
	for _, opt := range []sms.Option{
		sms.WithVendorStorage(sms.VendorStorage(markerNumber)),
		sms.WithVendorStorage(sms.VendorStorage(markerBody)),
		sms.WithMaxPerDay(markerInt),
		sms.WithMaxNumbers(markerInt),
		sms.WithRetention(retention),
	} {
		_, err := sms.New(f.pool, f.sender, opt)
		wantTry(t, err)
		if strings.Contains(err.Error(), retention.String()) {
			t.Errorf("the error text repeats the retention: %q", err)
		}
		errs = append(errs, err)
	}
	// The checks of an ID and of a limit with a marker in the value.
	errs = append(errs, f.svc.OptIn(t.Context(), f.pool, -markerInt, person1, "form", "x"))
	errs = append(errs, f.svc.FailNumberOrder(t.Context(), -markerInt, false))
	withNumbers, err := sms.New(f.pool, f.sender, sms.WithNumbers(newNumbersFake()))
	if err != nil {
		t.Fatal(err)
	}
	_, err = withNumbers.SearchNumbers(t.Context(), f.A, sms.NumberSearch{Country: "US", Limit: markerInt})
	wantTry(t, err)
	errs = append(errs, err)

	// A source with a marker in OptIn and OptOut.
	for _, source := range []string{markerNumber, markerDigits, markerBody} {
		errs = append(errs, f.svc.OptIn(t.Context(), f.pool, f.A, person1, source, "x"))
		errs = append(errs, f.svc.OptOut(t.Context(), f.pool, f.A, person1, source, "x"))
	}
	// The app command with a marker in an action, a flag, a value, or an argument.
	tenantA := strconv.FormatInt(f.A, 10)
	for _, args := range [][]string{
		{markerNumber},
		{"consent", "--tenant", tenantA, markerNumber},
		{"consent", "--tenant", tenantA, "--number", person1, markerBody},
		{"consent", "--tenant", tenantA, "--number", markerDigits},
		{"consent", "--tenant", tenantA, "--" + markerDigits},
		{"consent", "--tenant", tenantA, "--number"},
		{"list", "--limit", markerDigits},
		{"list", "--limit", markerNumber},
		{"list", "--status", markerBody},
		{"list", "--tenant", markerBody},
		{"prune", "--before", markerDigits},
	} {
		var out strings.Builder
		err := f.svc.RunCommand(t.Context(), args, &out)
		if err == nil {
			t.Errorf("sms %v passed", args)
			continue
		}
		wantTry(t, err)
		errs = append(errs, err)
		if text := out.String(); strings.Contains(text, markerDigits) || strings.Contains(text, "BODY-MARKER") {
			t.Errorf("sms %v printed a marker: %q", args, text)
		}
	}

	// A reply with a keyword, a late start, and the prune with a failed redact.
	h := f.newHooks(nil)
	h.post(sms.Inbound{ID: "SM-m1", From: markerNumber, To: numA1, Body: "START"})
	f.clock.Add(time.Minute)
	stop := h.post(sms.Inbound{ID: "SM-m2", From: markerNumber, To: numA1, Body: "STOP"})
	h.runOnly(stop)
	h.run()
	f.sender.FailRedact(cause)
	f.clock.Add(time.Hour)
	_, err = f.svc.Prune(t.Context(), f.clock.Now())
	errs = append(errs, err)
	_, err = f.svc.PurgeTenant(t.Context(), f.A)
	errs = append(errs, err)
	errs = append(errs, f.svc.Upkeep(t.Context()))

	count := 0
	for _, err := range errs {
		if err == nil {
			continue
		}
		count++
		if text := err.Error(); strings.Contains(text, markerDigits) || strings.Contains(text, "BODY-MARKER") {
			t.Errorf("the error text holds a marker: %q", text)
		}
	}
	if count < 32 {
		t.Fatalf("the test made %d errors, want at least 32", count)
	}
	logs := f.logs.String()
	if !strings.Contains(logs, "late_start") || !strings.Contains(logs, "outcome=opted_out") {
		t.Fatalf("the log lacks the expected lines:\n%s", logs)
	}
	for line := range strings.SplitSeq(logs, "\n") {
		if strings.Contains(line, markerDigits) || strings.Contains(line, "BODY-MARKER") {
			t.Errorf("the log line holds a marker: %s", line)
		}
	}
}
