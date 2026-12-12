package queue

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stopyellingatme/spinup/kit/auth"
	"github.com/stopyellingatme/spinup/kit/auth/authtest"
	"github.com/stopyellingatme/spinup/kit/internal/packsql"
	"github.com/stopyellingatme/spinup/kit/jobs"
	"github.com/stopyellingatme/spinup/kit/mail"
	"github.com/stopyellingatme/spinup/kit/testkit"
)

func fixture(t *testing.T) (*pgxpool.Pool, authtest.Fixture, *Queue) {
	t.Helper()
	if os.Getenv("DATABASE_URL") == "" {
		t.Skip()
	}
	p := testkit.DBWithMigrations(t, fstest.MapFS{}, testkit.WithKitMigrations(packsql.Kit(t, "auth", "mail")))
	if err := jobs.MigrationHook(jobs.WithMigrateOutput(io.Discard)).AfterUp(t.Context(), testkit.URL(t, p)); err != nil {
		t.Fatal(err)
	}
	f := authtest.TwoTenants(t, p, auth.DefaultRoles())
	q, err := New(p)
	if err != nil {
		t.Fatal(err)
	}
	return p, f, q
}

func message() mail.Message {
	return mail.Message{From: "sender@example.test", To: "recipient@example.test", Subject: "Synthetic subject", Text: "Synthetic private text", HTML: "<p>Synthetic private text</p>"}
}

func execSQL(t *testing.T, p *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	if _, err := p.Exec(t.Context(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

func count(t *testing.T, p *pgxpool.Pool, sql string, args ...any) int {
	t.Helper()
	var n int
	if err := p.QueryRow(t.Context(), sql, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func safeError(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("expected an error")
	}
	text := err.Error()
	if !strings.Contains(text, "because") || !strings.Contains(text, "\nTry: ") {
		t.Fatalf("unsafe error form: %s", text)
	}
	for _, private := range []string{message().To, message().Subject, message().Text, message().HTML, "private-marker"} {
		if strings.Contains(text, private) {
			t.Fatalf("error contains message data: %s", text)
		}
	}
}

func enqueue(t *testing.T, q *Queue, tenant int64, key string) {
	t.Helper()
	if err := q.Enqueue(t.Context(), tenant, key, message()); err != nil {
		t.Fatal(err)
	}
}

func TestConcurrentSubmissionAndDurableKey(t *testing.T) {
	p, f, q := fixture(t)
	const submissions = 24
	var wg sync.WaitGroup
	errs := make(chan error, submissions)
	for range submissions {
		wg.Go(func() { errs <- q.Enqueue(t.Context(), f.TenantA, "period/2026-12-07", message()) })
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if n := count(t, p, `SELECT count(*) FROM mail_submissions`); n != 1 {
		t.Fatalf("ledger entries=%d", n)
	}
	if n := count(t, p, `SELECT count(*) FROM river_job`); n != 1 {
		t.Fatalf("jobs=%d", n)
	}
	var id int64
	var hash []byte
	if err := p.QueryRow(t.Context(), `SELECT job_id,message_sha256 FROM mail_submissions`).Scan(&id, &hash); err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(message())
	want := sha256.Sum256(data)
	if string(hash) != string(want[:]) {
		t.Fatal("message hash differs")
	}
	var args sendArgs
	var encoded, metadata []byte
	var kind, queue string
	var attempts int
	if err := p.QueryRow(t.Context(), `SELECT kind,queue,max_attempts,args,metadata FROM river_job WHERE id=$1`, id).Scan(&kind, &queue, &attempts, &encoded, &metadata); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(encoded, &args); err != nil {
		t.Fatal(err)
	}
	var meta struct {
		Tenant int64 `json:"tenant_id"`
	}
	if err := json.Unmarshal(metadata, &meta); err != nil {
		t.Fatal(err)
	}
	if kind != "mail.send_tenant" || queue != "mail" || attempts != 10 || args.Tenant() != f.TenantA || meta.Tenant != f.TenantA || args.Message != message() {
		t.Fatalf("job contract: %s %s %d %+v %s", kind, queue, attempts, args, metadata)
	}
	changed := message()
	changed.Text = "Other synthetic text"
	err := q.Enqueue(t.Context(), f.TenantA, "period/2026-12-07", changed)
	safeError(t, err)
	if err.Error() != "mail: cannot queue the message because the submission key already identifies another message\nTry: reuse the original message, or use a key for a different submission." {
		t.Fatal(err)
	}
	enqueue(t, q, f.TenantB, "period/2026-12-07")
	enqueue(t, q, f.TenantA, "period/2026-12-14")
	execSQL(t, p, `UPDATE river_job SET state='completed',finalized_at=now() WHERE id=$1`, id)
	execSQL(t, p, `DELETE FROM river_job WHERE id=$1`, id)
	other, err := New(p)
	if err != nil {
		t.Fatal(err)
	}
	enqueue(t, other, f.TenantA, "period/2026-12-07")
	if n := count(t, p, `SELECT count(*) FROM river_job`); n != 2 {
		t.Fatalf("jobs after cleanup and repeat=%d", n)
	}
	if n := count(t, p, `SELECT count(*) FROM mail_submissions`); n != 3 {
		t.Fatalf("durable entries=%d", n)
	}
	var ledger string
	if err := p.QueryRow(t.Context(), `SELECT json_agg(s)::text FROM mail_submissions s`).Scan(&ledger); err != nil {
		t.Fatal(err)
	}
	for _, private := range []string{message().To, message().Subject, message().Text, message().HTML} {
		if strings.Contains(ledger, private) {
			t.Fatal("ledger contains message data")
		}
	}
	t.Log("24 concurrent submissions: 1 ledger entry and 1 job. Cleanup preserves the submission key.")
}

func TestAtomicSubmission(t *testing.T) {
	for _, stage := range []string{"job", "ledger_id"} {
		t.Run(stage, func(t *testing.T) {
			p, f, q := fixture(t)
			execSQL(t, p, `CREATE FUNCTION reject_mail() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'private-marker'; END $$`)
			if stage == "job" {
				execSQL(t, p, `CREATE TRIGGER reject_mail BEFORE INSERT ON river_job FOR EACH ROW EXECUTE FUNCTION reject_mail()`)
			} else {
				execSQL(t, p, `CREATE TRIGGER reject_mail BEFORE UPDATE ON mail_submissions FOR EACH ROW EXECUTE FUNCTION reject_mail()`)
			}
			safeError(t, q.Enqueue(t.Context(), f.TenantA, "atomic", message()))
			if count(t, p, `SELECT count(*) FROM mail_submissions`) != 0 || count(t, p, `SELECT count(*) FROM river_job`) != 0 {
				t.Fatal("partial submission survived rollback")
			}
			if stage == "job" {
				execSQL(t, p, `DROP TRIGGER reject_mail ON river_job`)
			} else {
				execSQL(t, p, `DROP TRIGGER reject_mail ON mail_submissions`)
			}
			enqueue(t, q, f.TenantA, "atomic")
		})
	}
}

func TestValidationAndTenantStates(t *testing.T) {
	if _, err := New(nil); err == nil {
		t.Fatal("nil pool accepted")
	} else {
		safeError(t, err)
	}
	p, f, q := fixture(t)
	for _, key := range []string{"", "/prefix", "has space", "private-marker@example.test", strings.Repeat("a", 201), "é", "a\n"} {
		safeError(t, q.Enqueue(t.Context(), f.TenantA, key, message()))
	}
	bad := []mail.Message{message(), message(), message(), message(), message()}
	bad[0].To = "private-marker"
	bad[1].From = "private-marker\r\n"
	bad[2].Subject = "private-marker\n"
	bad[3].Text = " "
	bad[4].Subject = " "
	for _, m := range bad {
		safeError(t, q.Enqueue(t.Context(), f.TenantA, "invalid", m))
	}
	for _, id := range []int64{0, -1, 99999999} {
		safeError(t, q.Enqueue(t.Context(), id, "missing", message()))
	}
	execSQL(t, p, `UPDATE tenants SET state='removing',delete_after=now(),removing_at=now() WHERE id=$1`, f.TenantA)
	safeError(t, q.Enqueue(t.Context(), f.TenantA, "removing", message()))
	if count(t, p, `SELECT count(*) FROM mail_submissions`) != 0 || count(t, p, `SELECT count(*) FROM river_job`) != 0 {
		t.Fatal("invalid submission persisted")
	}
	execSQL(t, p, `UPDATE tenants SET state='marked',delete_after=now() WHERE id=$1`, f.TenantB)
	enqueue(t, q, f.TenantB, strings.Repeat("a", 200))
	enqueue(t, q, f.TenantB, "A0._:/-z")
}

type transportFunc func(context.Context, mail.Message) error

func (f transportFunc) Send(ctx context.Context, m mail.Message) error { return f(ctx, m) }

func worker(t *testing.T, p *pgxpool.Pool) *jobs.Worker {
	t.Helper()
	w, err := jobs.NewWorker(p, jobs.WithQueue("mail", 4), jobs.WithPollInterval(20*time.Millisecond), jobs.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))))
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func start(t *testing.T, w *jobs.Worker) {
	t.Helper()
	if err := w.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { stop(t, w) })
}
func stop(t *testing.T, w *jobs.Worker) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := w.Stop(ctx); err != nil {
		t.Error(err)
	}
}
func await(t *testing.T, ready func() bool) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for !ready() {
		if time.Now().After(deadline) {
			t.Fatal("condition did not become true")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestReceiptSurvivesRetryAndRestart(t *testing.T) {
	p, f, q := fixture(t)
	capture := &mail.Capture{}
	w := worker(t, p)
	jobs.RegisterTenant(w, func(ctx context.Context, id int64, j jobs.Job[sendArgs]) error {
		if err := q.deliver(ctx, id, j.Args, capture); err != nil {
			return err
		}
		return errors.New("synthetic failure after receipt commit")
	})
	enqueue(t, q, f.TenantA, "receipt")
	start(t, w)
	await(t, func() bool {
		return count(t, p, `SELECT count(*) FROM river_job WHERE state IN ('available','retryable','scheduled') AND attempt=1`) == 1
	})
	if count(t, p, `SELECT count(*) FROM mail_submissions WHERE sent_at IS NOT NULL`) != 1 || len(capture.Messages()) != 1 {
		t.Fatal("receipt missing before River retry")
	}
	stop(t, w)
	q2, err := New(p)
	if err != nil {
		t.Fatal(err)
	}
	w2 := worker(t, p)
	q2.Register(w2, capture)
	execSQL(t, p, `UPDATE river_job SET scheduled_at=now()`)
	start(t, w2)
	await(t, func() bool {
		return count(t, p, `SELECT count(*) FROM river_job WHERE state='completed' AND attempt=2`) == 1
	})
	if len(capture.Messages()) != 1 {
		t.Fatal("retry sent a second message")
	}
	t.Log("The receipt survives a failed River attempt and a new queue instance. Two attempts produce one send.")
}

func TestTransportFailureAndMissingLedger(t *testing.T) {
	p, f, q := fixture(t)
	enqueue(t, q, f.TenantA, "retry")
	args := sendArgs{TenantID: f.TenantA, Key: "retry", Message: message()}
	failure := transportFunc(func(context.Context, mail.Message) error {
		return errors.New("private-marker " + message().To + " " + message().Text)
	})
	safeError(t, q.deliver(t.Context(), f.TenantA, args, failure))
	if count(t, p, `SELECT count(*) FROM mail_submissions WHERE sent_at IS NOT NULL`) != 0 {
		t.Fatal("failed send recorded a receipt")
	}
	capture := &mail.Capture{}
	if err := q.deliver(t.Context(), f.TenantA, args, capture); err != nil {
		t.Fatal(err)
	}
	if len(capture.Messages()) != 1 {
		t.Fatal("retry did not deliver")
	}
	execSQL(t, p, `DELETE FROM mail_submissions`)
	w := worker(t, p)
	q.Register(w, capture)
	start(t, w)
	await(t, func() bool { return count(t, p, `SELECT count(*) FROM river_job WHERE state='cancelled'`) == 1 })
	var failures string
	if err := p.QueryRow(t.Context(), `SELECT errors::text FROM river_job`).Scan(&failures); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(failures, "Try:") || strings.Contains(failures, message().To) || strings.Contains(failures, message().Text) {
		t.Fatalf("unsafe failure: %s", failures)
	}
	if len(capture.Messages()) != 1 {
		t.Fatal("missing ledger reached transport")
	}
}

func TestConcurrentDelivery(t *testing.T) {
	_, f, q := fixture(t)
	enqueue(t, q, f.TenantA, "concurrent")
	capture := &mail.Capture{}
	args := sendArgs{TenantID: f.TenantA, Key: "concurrent", Message: message()}
	var wg sync.WaitGroup
	errs := make(chan error, 12)
	for range 12 {
		wg.Go(func() { errs <- q.deliver(t.Context(), f.TenantA, args, capture) })
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(capture.Messages()) != 1 {
		t.Fatalf("sends=%d", len(capture.Messages()))
	}
}

func TestReceiptCommitFailure(t *testing.T) {
	p, f, q := fixture(t)
	enqueue(t, q, f.TenantA, "commit")
	execSQL(t, p, `CREATE FUNCTION reject_receipt() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'private-marker'; END $$`)
	execSQL(t, p, `CREATE CONSTRAINT TRIGGER reject_receipt AFTER UPDATE ON mail_submissions DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION reject_receipt()`)
	capture := &mail.Capture{}
	args := sendArgs{TenantID: f.TenantA, Key: "commit", Message: message()}
	safeError(t, q.deliver(t.Context(), f.TenantA, args, capture))
	if count(t, p, `SELECT count(*) FROM mail_submissions WHERE sent_at IS NOT NULL`) != 0 || len(capture.Messages()) != 1 {
		t.Fatal("commit failure did not roll back the receipt")
	}
	execSQL(t, p, `DROP TRIGGER reject_receipt ON mail_submissions`)
	if err := q.deliver(t.Context(), f.TenantA, args, capture); err != nil {
		t.Fatal(err)
	}
	if len(capture.Messages()) != 2 {
		t.Fatal("expected another send after a receipt commit failure")
	}
}

func TestRegisteredDeliveryAndRegistrationRules(t *testing.T) {
	p, f, q := fixture(t)
	enqueue(t, q, f.TenantA, "active")
	execSQL(t, p, `UPDATE tenants SET state='marked',delete_after=now() WHERE id=$1`, f.TenantB)
	enqueue(t, q, f.TenantB, "marked")
	capture := &mail.Capture{}
	w := worker(t, p)
	mustPanic := func(fn func()) {
		t.Helper()
		defer func() {
			if recover() == nil {
				t.Error("registration did not panic")
			}
		}()
		fn()
	}
	mustPanic(func() { q.Register(w, nil) })
	q.Register(w, capture)
	mustPanic(func() { q.Register(w, capture) })
	start(t, w)
	mustPanic(func() { q.Register(w, capture) })
	await(t, func() bool { return count(t, p, `SELECT count(*) FROM river_job WHERE state='completed'`) == 2 })
	if count(t, p, `SELECT count(*) FROM mail_submissions WHERE sent_at IS NOT NULL`) != 2 || len(capture.Messages()) != 2 {
		t.Fatal("registered delivery did not commit receipts")
	}
}

func TestLostTransportAnswerCanRepeatSend(t *testing.T) {
	_, f, q := fixture(t)
	enqueue(t, q, f.TenantA, "lost-answer")
	capture := &mail.Capture{}
	lostAnswer := transportFunc(func(ctx context.Context, m mail.Message) error {
		if err := capture.Send(ctx, m); err != nil {
			return err
		}
		return errors.New("private-marker: accepted but the answer was lost")
	})
	args := sendArgs{TenantID: f.TenantA, Key: "lost-answer", Message: message()}
	safeError(t, q.deliver(t.Context(), f.TenantA, args, lostAnswer))
	if err := q.deliver(t.Context(), f.TenantA, args, capture); err != nil {
		t.Fatal(err)
	}
	if len(capture.Messages()) != 2 {
		t.Fatal("expected another send after the lost answer")
	}
}
