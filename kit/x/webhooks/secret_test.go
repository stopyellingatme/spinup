package webhooks_test

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/stopyellingatme/spinup/kit/jobs"
	"github.com/stopyellingatme/spinup/kit/x/webhooks"
)

// TestNoSecretInErrors follows ADR 0044 section 14.4: the text of a handler
// error and a panic value reach no row, no answer, no output, and no log.
func TestNoSecretInErrors(t *testing.T) {
	t.Parallel()
	pool := hooksDB(t)
	const marker = "secret-marker-7f3a"
	const fragment = "payload-fragment-9c2e"
	text := marker + " near " + fragment
	workerLogs := &lockedBuffer{}
	f := newFixture(t, pool, webhooks.Binding{Handlers: map[string]webhooks.Handler{
		"returns": func(context.Context, pgx.Tx, webhooks.Event) error { return errors.New(text) },
		"panics":  func(context.Context, pgx.Tx, webhooks.Event) error { panic(text) },
	}}, webhooks.WithMaxAttempts(1))
	a := newAdmin(t, pool, f)
	w, err := jobs.NewWorker(pool, jobs.WithLogger(slog.New(slog.NewTextHandler(workerLogs, &slog.HandlerOptions{Level: slog.LevelDebug}))),
		jobs.WithPollInterval(50*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	f.m.Work(w)
	if err := w.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = w.Stop(ctx)
	})
	f.postOK(body("returns", "evt_1", "field", fragment))
	f.postOK(body("panics", "evt_2", "field", fragment))

	deadline := time.Now().Add(20 * time.Second)
	for count(t, pool, `SELECT count(*) FROM river_job WHERE kind = $1 AND state = 'discarded'`, webhooks.KindProcess) < 2 {
		if time.Now().After(deadline) {
			t.Fatalf("the jobs did not end: %s", workerLogs)
		}
		time.Sleep(50 * time.Millisecond)
	}

	list := rows(t, pool)
	codes := map[string]string{"evt_1": "handler_error", "evt_2": "panic"}
	for _, e := range list {
		if e.Status != "failed" || e.Code != codes[e.Key] || strings.Contains(e.Text, marker) {
			t.Errorf("event = %+v", e)
		}
		var raw string
		if err := pool.QueryRow(t.Context(), `SELECT coalesce(array_to_json(errors)::text, '') FROM river_job WHERE kind = $1 AND args->>'event_id' = $2`,
			webhooks.KindProcess, itoa(e.ID)).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(raw, marker) || strings.Contains(raw, fragment) {
			t.Errorf("the job row holds the secret: %s", raw)
		}
		var jobErrors []struct {
			Error string `json:"error"`
		}
		if err := json.Unmarshal([]byte(raw), &jobErrors); err != nil || len(jobErrors) != 1 {
			t.Fatalf("job errors = %s (%v)", raw, err)
		}
		if want := "webhooks: event " + itoa(e.ID) + ": " + codes[e.Key]; jobErrors[0].Error != want {
			t.Errorf("job error = %q, want %q", jobErrors[0].Error, want)
		}
		out, err := f.command("show", itoa(e.ID))
		if err != nil || strings.Contains(out, marker) {
			t.Errorf("show = %q, %v", out, err)
		}
	}
	out, err := f.command("list")
	if err != nil || strings.Contains(out, marker) {
		t.Errorf("list = %q, %v", out, err)
	}
	answer := a.do(a.operator, http.MethodGet, "/api/admin/webhooks", "")
	if answer.Code != http.StatusOK || strings.Contains(answer.Body.String(), marker) {
		t.Errorf("admin list = %d %s", answer.Code, answer.Body)
	}
	for name, logs := range map[string]string{"module": f.logs.String(), "worker": workerLogs.String()} {
		if strings.Contains(logs, marker) || strings.Contains(logs, fragment) {
			t.Errorf("the %s log holds the secret: %s", name, logs)
		}
	}
	if !strings.Contains(f.logs.String(), "handler_error") || !strings.Contains(f.logs.String(), "panic") {
		t.Errorf("the module log has no codes: %s", f.logs)
	}
}
