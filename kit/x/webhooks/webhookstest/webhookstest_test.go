package webhookstest_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/stopyellingatme/spinup/kit/internal/packsql"
	"github.com/stopyellingatme/spinup/kit/jobs"
	"github.com/stopyellingatme/spinup/kit/testkit"
	"github.com/stopyellingatme/spinup/kit/x/webhooks"
	"github.com/stopyellingatme/spinup/kit/x/webhooks/webhookstest"
)

func TestSignAndSource(t *testing.T) {
	t.Parallel()
	src := webhookstest.Source("test", "secret-a")
	if src.Name() != "test" {
		t.Errorf("Name = %q", src.Name())
	}
	body := []byte(`{"type":"item_created","id":"evt_1","added":true}`)
	header := http.Header{}
	header.Set("X-Test-Signature", webhookstest.Sign("secret-a", body))
	now := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	if err := src.Verify(webhooks.Request{Header: header, Body: body, Now: now}); err != nil {
		t.Fatalf("Verify of a signed body: %v", err)
	}
	for name, h := range map[string]string{
		"another secret": webhookstest.Sign("secret-b", body),
		"another body":   webhookstest.Sign("secret-a", []byte(`{}`)),
		"no signature":   "",
	} {
		header.Set("X-Test-Signature", h)
		if err := src.Verify(webhooks.Request{Header: header, Body: body, Now: now}); !errors.Is(err, webhooks.ErrSignature) {
			t.Errorf("%s: Verify = %v, want ErrSignature", name, err)
		}
	}
	meta, err := src.Meta(body)
	if err != nil || meta != (webhooks.Meta{Type: "item_created", Key: "evt_1"}) {
		t.Errorf("Meta = %+v, %v", meta, err)
	}
	for _, b := range []string{`{"type":"a"}`, `not json`, `{"id":"x","id":"y"}`} {
		if _, err := src.Meta([]byte(b)); err == nil {
			t.Errorf("Meta(%s) passed", b)
		}
	}
}

func TestPostAndRun(t *testing.T) {
	t.Parallel()
	if os.Getenv("DATABASE_URL") == "" {
		t.Skip("DATABASE_URL is empty")
	}
	pool := testkit.DBWithMigrations(t, fstest.MapFS{}, testkit.WithKitMigrations(packsql.Kit(t, "auth", "jobs", "webhooks")))
	if err := jobs.MigrationHook(jobs.WithMigrateOutput(io.Discard)).AfterUp(t.Context(), testkit.URL(t, pool)); err != nil {
		t.Fatal(err)
	}
	jc, err := jobs.New(pool, jobs.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))))
	if err != nil {
		t.Fatal(err)
	}
	var handled int
	m, err := webhooks.New(pool, []webhooks.Binding{{
		Source:   webhookstest.Source("test", "secret-a"),
		Resolver: func(context.Context, pgx.Tx, webhooks.Event) (int64, error) { return 0, nil },
		Default:  func(context.Context, pgx.Tx, webhooks.Event) error { handled++; return nil },
	}}, webhooks.WithJobs(jc), webhooks.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))))
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"evt_1", "evt_2", "evt_1"} {
		w := webhookstest.Post(t, m, "test", "secret-a", []byte(`{"type":"item_created","id":"`+id+`"}`))
		if w.Code != http.StatusNoContent {
			t.Fatalf("Post: %d %s", w.Code, w.Body)
		}
	}
	if w := webhookstest.Post(t, m, "test", "secret-b", []byte(`{"type":"item_created","id":"evt_3"}`)); w.Code != http.StatusBadRequest {
		t.Fatalf("Post with another secret: %d", w.Code)
	}
	if n := webhookstest.Run(t, m); n != 2 || handled != 2 {
		t.Fatalf("Run = %d, handled %d, want 2", n, handled)
	}
	if n := webhookstest.Run(t, m); n != 0 {
		t.Fatalf("a second Run = %d, want 0", n)
	}
}

func TestRunOnly(t *testing.T) {
	t.Parallel()
	if os.Getenv("DATABASE_URL") == "" {
		t.Skip("DATABASE_URL is empty")
	}
	pool := testkit.DBWithMigrations(t, fstest.MapFS{}, testkit.WithKitMigrations(packsql.Kit(t, "auth", "jobs", "webhooks")))
	if err := jobs.MigrationHook(jobs.WithMigrateOutput(io.Discard)).AfterUp(t.Context(), testkit.URL(t, pool)); err != nil {
		t.Fatal(err)
	}
	jc, err := jobs.New(pool, jobs.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))))
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	m, err := webhooks.New(pool, []webhooks.Binding{{
		Source:   webhookstest.Source("test", "secret-a"),
		Resolver: func(context.Context, pgx.Tx, webhooks.Event) (int64, error) { return 0, nil },
		Default:  func(_ context.Context, _ pgx.Tx, ev webhooks.Event) error { keys = append(keys, ev.Key); return nil },
	}}, webhooks.WithJobs(jc), webhooks.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))))
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"evt_1", "evt_2", "evt_3"} {
		if w := webhookstest.Post(t, m, "test", "secret-a", []byte(`{"type":"item_created","id":"`+id+`"}`)); w.Code != http.StatusNoContent {
			t.Fatalf("Post: %d %s", w.Code, w.Body)
		}
	}
	var second int64
	if err := pool.QueryRow(t.Context(), `SELECT id FROM webhook_events WHERE event_key = 'evt_2'`).Scan(&second); err != nil {
		t.Fatal(err)
	}
	if !webhookstest.RunOnly(t, m, second) {
		t.Fatal("RunOnly of a pending event = false")
	}
	if len(keys) != 1 || keys[0] != "evt_2" {
		t.Fatalf("handled %v, want [evt_2]", keys)
	}
	var pending int
	if err := pool.QueryRow(t.Context(), `SELECT count(*) FROM webhook_events WHERE status = 'pending'`).Scan(&pending); err != nil {
		t.Fatal(err)
	}
	if pending != 2 {
		t.Fatalf("pending events = %d, want 2", pending)
	}
	if webhookstest.RunOnly(t, m, second) {
		t.Fatal("RunOnly of a done event = true")
	}
	if webhookstest.RunOnly(t, m, second+1000) {
		t.Fatal("RunOnly of a missing event = true")
	}
	if n := webhookstest.Run(t, m); n != 2 || len(keys) != 3 {
		t.Fatalf("Run = %d, handled %v", n, keys)
	}
}
