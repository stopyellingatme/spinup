package webhooks_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/stopyellingatme/spinup/kit/httpx"
	"github.com/stopyellingatme/spinup/kit/jobs"
	"github.com/stopyellingatme/spinup/kit/x/webhooks"
	"github.com/stopyellingatme/spinup/kit/x/webhooks/webhookstest"
)

func handled(c *calls) webhooks.Handler {
	return func(_ context.Context, _ pgx.Tx, ev webhooks.Event) error { c.add(ev); return nil }
}

// TestRequest follows the steps of ADR 0044 section 6.1.
func TestRequest(t *testing.T) {
	t.Parallel()
	pool := hooksDB(t)
	var c calls
	small := webhooks.Binding{Source: webhookstest.Source("small", testSecret), Resolver: noTenant, MaxBody: 1024,
		Handlers: map[string]webhooks.Handler{"item_created": handled(&c)}}
	f := newFixture(t, pool, webhooks.Binding{Handlers: map[string]webhooks.Handler{"item_created": handled(&c)}})
	m, err := webhooks.New(pool, []webhooks.Binding{small}, webhooks.WithLogger(slog.New(slog.NewTextHandler(f.logs, nil))))
	if err != nil {
		t.Fatal(err)
	}
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("source") == "small" {
			m.ServeHTTP(w, r)
			return
		}
		f.m.ServeHTTP(w, r)
	})
	mux := http.NewServeMux()
	mux.Handle(webhooks.Pattern, h)
	served := httpx.Chain(mux, httpx.RequestID())
	valid := body("item_created", "evt_1", "secret_field", "payload-fragment-1")

	send := func(source string, b []byte, signature string) *httptest.ResponseRecorder {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/webhooks/"+source, bytes.NewReader(b))
		r.Header.Set("X-Test-Signature", signature)
		w := httptest.NewRecorder()
		served.ServeHTTP(w, r)
		return w
	}
	problem := func(t *testing.T, w *httptest.ResponseRecorder, status int) {
		t.Helper()
		if w.Code != status {
			t.Fatalf("status %d, want %d: %s", w.Code, status, w.Body)
		}
		if w.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("Cache-Control = %q, want no-store", w.Header().Get("Cache-Control"))
		}
		var p httpx.Problem
		if err := json.Unmarshal(w.Body.Bytes(), &p); err != nil || !strings.Contains(p.Detail, "Try: ") {
			t.Errorf("the answer is no problem with a Try: line: %s", w.Body)
		}
		if n := count(t, pool, `SELECT count(*) FROM webhook_events`); n != 0 {
			t.Errorf("events = %d, want 0", n)
		}
	}

	t.Run("an unknown source", func(t *testing.T) {
		problem(t, send("other", valid, webhookstest.Sign(testSecret, valid)), http.StatusNotFound)
	})
	t.Run("a body over the limit of the binding", func(t *testing.T) {
		big := body("item_created", "evt_big", "fill", strings.Repeat("x", 1100))
		problem(t, send("small", big, webhookstest.Sign(testSecret, big)), http.StatusRequestEntityTooLarge)
	})
	t.Run("a wrong signature", func(t *testing.T) {
		w := send(testSource, valid, webhookstest.Sign("another-secret", valid))
		problem(t, w, http.StatusBadRequest)
		var p httpx.Problem
		_ = json.Unmarshal(w.Body.Bytes(), &p)
		if !strings.Contains(p.Detail, "\nTry: ") && !strings.Contains(p.Detail, " Try: ") {
			t.Errorf("detail %q has no Try: line", p.Detail)
		}
		id := w.Header().Get("X-Request-ID")
		logs := f.logs.String()
		if id == "" || !strings.Contains(logs, id) {
			t.Errorf("the log has no request ID %q: %s", id, logs)
		}
		if strings.Contains(logs, "payload-fragment-1") || strings.Contains(logs, "item_created") {
			t.Errorf("the log holds a part of the body: %s", logs)
		}
	})
	t.Run("a missing signature", func(t *testing.T) {
		problem(t, send(testSource, valid, ""), http.StatusBadRequest)
	})
	t.Run("a valid event and a second copy", func(t *testing.T) {
		for range 2 {
			w := send(testSource, valid, webhookstest.Sign(testSecret, valid))
			if w.Code != http.StatusNoContent || w.Body.Len() != 0 {
				t.Fatalf("post: %d %q, want 204 with no body", w.Code, w.Body)
			}
			e := onlyEvent(t, pool)
			if e.Status != "pending" || !bytes.Equal(e.Payload, valid) || e.Key != "evt_1" || e.Type != "item_created" || e.Source != testSource || e.TenantID != nil {
				t.Fatalf("event = %+v", e)
			}
			if !e.ReceivedAt.Equal(testStart) || !e.QueuedAt.Equal(testStart) {
				t.Errorf("times = %s %s, want the clock %s", e.ReceivedAt, e.QueuedAt, testStart)
			}
			if n := jobCount(t, pool); n != 1 {
				t.Fatalf("jobs = %d, want 1", n)
			}
		}
		if c.count() != 0 {
			t.Error("the handler ran in the request")
		}
	})
}

// failingMeta is a source whose Meta always fails with a text that must not leak.
type failingMeta struct{ webhooks.Source }

func (failingMeta) Meta([]byte) (webhooks.Meta, error) {
	return webhooks.Meta{}, errors.New("meta failed near meta-secret-marker")
}

func TestMetaErrorStoresFailedEvent(t *testing.T) {
	t.Parallel()
	pool := hooksDB(t)
	f := newFixture(t, pool, webhooks.Binding{Source: failingMeta{webhookstest.Source(testSource, testSecret)}, Default: handled(&calls{})})
	b := []byte(`{"not":"readable"}`)
	f.postOK(b)
	sum := sha256.Sum256(b)
	e := onlyEvent(t, pool)
	if e.Key != "sha256:"+hex.EncodeToString(sum[:]) || e.Type != "" || e.Status != "failed" || e.Code != "meta_error" ||
		e.Text != "the source could not read the type or the key" || !bytes.Equal(e.Payload, b) {
		t.Fatalf("event = %+v", e)
	}
	if strings.Contains(f.logs.String(), "meta-secret-marker") {
		t.Errorf("the log holds the error text of Meta: %s", f.logs)
	}
	if n := jobCount(t, pool); n != 0 {
		t.Errorf("jobs = %d, want 0", n)
	}
	// A second copy changes nothing.
	f.postOK(b)
	if len(rows(t, pool)) != 1 {
		t.Error("a second copy made a row")
	}
}

func TestMetaOutsideTheLimitsIsMetaError(t *testing.T) {
	t.Parallel()
	pool := hooksDB(t)
	f := newFixture(t, pool, webhooks.Binding{Default: handled(&calls{})})
	f.postOK(body(strings.Repeat("t", 101), "evt_long_type"))
	f.postOK(body("item_created", strings.Repeat("k", 201)))
	f.postOK([]byte(`{"type":"item_created"}`))
	for _, e := range rows(t, pool) {
		if e.Status != "failed" || e.Code != "meta_error" || !strings.HasPrefix(e.Key, "sha256:") {
			t.Errorf("event = %+v, want a meta_error", e)
		}
	}
	if n := jobCount(t, pool); n != 0 {
		t.Errorf("jobs = %d, want 0", n)
	}
}

func TestTypeWithNoHandler(t *testing.T) {
	t.Parallel()
	t.Run("no Default", func(t *testing.T) {
		t.Parallel()
		pool := hooksDB(t)
		f := newFixture(t, pool, webhooks.Binding{Handlers: map[string]webhooks.Handler{"item_created": handled(&calls{})}})
		f.postOK(body("item_archived", "evt_1"))
		if e := onlyEvent(t, pool); e.Status != "ignored" || e.Payload == nil {
			t.Fatalf("event = %+v, want ignored with its payload", e)
		}
		if n := jobCount(t, pool); n != 0 {
			t.Errorf("jobs = %d, want 0", n)
		}
	})
	t.Run("a Default", func(t *testing.T) {
		t.Parallel()
		pool := hooksDB(t)
		var c calls
		f := newFixture(t, pool, webhooks.Binding{Default: handled(&c)})
		f.postOK(body("item_archived", "evt_1"))
		if e := onlyEvent(t, pool); e.Status != "pending" {
			t.Fatalf("event = %+v, want pending", e)
		}
		if n := jobCount(t, pool); n != 1 {
			t.Errorf("jobs = %d, want 1", n)
		}
		if f.run() != 1 || c.count() != 1 || c.event().Type != "item_archived" {
			t.Errorf("Default calls = %d, event %+v", c.count(), c.event())
		}
	})
}

func TestJobInsertFailureLeavesNoEvent(t *testing.T) {
	t.Parallel()
	pool := hooksDB(t)
	jc, err := jobs.New(pool, jobs.WithMaxPayloadBytes(1), jobs.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))))
	if err != nil {
		t.Fatal(err)
	}
	f := newFixture(t, pool, webhooks.Binding{Default: handled(&calls{})}, webhooks.WithJobs(jc))
	w := f.post(body("item_created", "evt_1"))
	if w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), "Try: ") {
		t.Fatalf("post: %d %s, want 500 with a Try: line", w.Code, w.Body)
	}
	if n := count(t, pool, `SELECT count(*) FROM webhook_events`); n != 0 {
		t.Errorf("events = %d, want 0", n)
	}
	if n := jobCount(t, pool); n != 0 {
		t.Errorf("jobs = %d, want 0", n)
	}
}
