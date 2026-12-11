package webhooks

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/stopyellingatme/spinup/kit/app"
	"github.com/stopyellingatme/spinup/kit/httpx"
	"github.com/stopyellingatme/spinup/kit/jobs"
)

// The fixed texts of the error codes (ADR 0044 section 5.5).
const (
	codeMeta       = "meta_error"
	codeResolver   = "resolver_error"
	codeHandler    = "handler_error"
	codePanic      = "panic"
	codeUnresolved = "unresolved"
	codeJobLost    = "job_lost"
)

var fixedTexts = map[string]string{
	codeMeta:       "the source could not read the type or the key",
	codeResolver:   "the resolver failed",
	codeHandler:    "the handler failed",
	codePanic:      "the resolver or the handler panicked",
	codeUnresolved: "the tenant of the event is not known",
	codeJobLost:    "the job of the event is gone",
}

// DecodeJSON reads one JSON value from payload into dst. It accepts unknown fields.
// It refuses a body that is not valid JSON, a duplicate name, and data after the value.
func DecodeJSON(payload []byte, dst any) error {
	if err := jsonv2.Unmarshal(payload, dst); err != nil {
		return fmt.Errorf("webhooks: the payload is not one valid JSON value: %w\nTry: check that the source sends JSON", err)
	}
	return nil
}

// problem writes a problem answer with Cache-Control: no-store (ADR 0044 section 6.4).
func problem(w http.ResponseWriter, r *http.Request, status int, detail string) {
	w.Header().Set("Cache-Control", "no-store")
	httpx.WriteProblem(w, r, httpx.Problem{Status: status, Detail: detail})
}

// publicFailure counts a failed request before it writes the original problem.
func publicFailure(w http.ResponseWriter, r *http.Request, status int, detail string) {
	if app.CountPublicFailure(r) {
		app.WritePublicRateLimited(w, r)
		return
	}
	problem(w, r, status, detail)
}

// causeAttr describes an error for the log with its Go type and, for a
// PostgreSQL error, its SQLSTATE. It never holds the text of the error.
func causeAttr(err error) slog.Attr {
	if err == nil {
		return slog.String("cause_type", "")
	}
	var pg *pgconn.PgError
	if errors.As(err, &pg) {
		return slog.Group("cause", "type", fmt.Sprintf("%T", err), "sqlstate", pg.Code)
	}
	return slog.String("cause_type", fmt.Sprintf("%T", err))
}

// ServeHTTP is the handler of the public route. It follows the steps of ADR
// 0044 section 6.1: find the binding, read the body, verify the signature, read
// the type and the key, then store the event and queue the job in one
// transaction. It answers 204 with no body for each stored event and for each
// copy of a stored event.
func (m *Module) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	name := r.PathValue("source")
	b := m.bindings[name]
	if b == nil {
		publicFailure(w, r, http.StatusNotFound, "No webhook source has this name. Try: check the address that the vendor calls with the command webhooks urls.")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, m.limit(b))
	body, err := ReadBody(r)
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			publicFailure(w, r, http.StatusRequestEntityTooLarge, fmt.Sprintf("The body is over the limit of %d bytes of this source. Try: raise WEBHOOKS_MAX_BODY or the limit of the binding.", m.limit(b)))
			return
		}
		publicFailure(w, r, http.StatusBadRequest, "The body could not be read. Try: send the request again.")
		return
	}
	// The check runs before any database call (ADR 0044 section 3.4).
	if err := b.Source.Verify(Request{Header: r.Header.Clone(), Body: body, Now: m.now(), URL: PublicURL(m.origin, r)}); err != nil {
		m.logger.WarnContext(ctx, "webhooks: refused a request with a signature that is not valid",
			"source", name, "request_id", httpx.RequestIDFrom(ctx))
		publicFailure(w, r, http.StatusBadRequest, "The signature of the request is not valid. Try: check the signing secret of the source.")
		return
	}
	ins := insert{source: name, payload: body, status: statusPending}
	meta, err := b.Source.Meta(body)
	switch {
	case err != nil || !validMeta(meta):
		// The event is real, because the signature is valid. Store it as failed (6.3).
		sum := sha256.Sum256(body)
		ins.key, ins.status, ins.code = "sha256:"+hex.EncodeToString(sum[:]), statusFailed, codeMeta
		m.logger.WarnContext(ctx, "webhooks: "+fixedTexts[codeMeta], "source", name, "code", codeMeta,
			"request_id", httpx.RequestIDFrom(ctx), causeAttr(err))
	case b.handler(meta.Type) == nil:
		ins.key, ins.typ, ins.status = meta.Key, meta.Type, statusIgnored
	default:
		ins.key, ins.typ = meta.Key, meta.Type
	}
	if err := m.store(ctx, ins); err != nil {
		m.logger.ErrorContext(ctx, "webhooks: cannot store an event", "source", name, "request_id", httpx.RequestIDFrom(ctx), causeAttr(err))
		problem(w, r, http.StatusInternalServerError, "The event was not stored. Try: the vendor sends the event again. Check the server logs.")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// validMeta reports whether the type and the key fit the columns of the store.
func validMeta(meta Meta) bool {
	text := func(s string) bool { return utf8.ValidString(s) && !strings.ContainsRune(s, 0) }
	return meta.Key != "" && len(meta.Key) <= maxKeyBytes && len(meta.Type) <= maxTypeBytes && text(meta.Key) && text(meta.Type)
}

// The statuses of an event (ADR 0044 section 5.4).
const (
	statusPending    = "pending"
	statusDone       = "done"
	statusFailed     = "failed"
	statusUnresolved = "unresolved"
	statusIgnored    = "ignored"
)

// insert is one new event row.
type insert struct {
	source, key, typ, status, code string
	payload                        []byte
}

// errNoJobs is the error of a module with no jobs client.
var errNoJobs = errors.New("webhooks: the module has no jobs client.\nTry: pass webhooks.WithJobs to webhooks.New in the API process")

// store inserts the event and, for a new pending row, queues its job in the same
// transaction (ADR 0044 sections 6.2 and 6.5).
func (m *Module) store(ctx context.Context, ins insert) error {
	if ins.status == statusPending && m.jobs == nil {
		return errNoJobs
	}
	now := m.now()
	return pgx.BeginFunc(ctx, m.pool, func(tx pgx.Tx) error {
		var id int64
		err := tx.QueryRow(ctx, `INSERT INTO webhook_events (source, event_key, event_type, payload, status, last_error_code, last_error, received_at, queued_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $8)
ON CONFLICT (source, event_key) DO NOTHING
RETURNING id`, ins.source, ins.key, ins.typ, ins.payload, ins.status, ins.code, fixedTexts[ins.code], now).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			// A copy of a stored event: no row and no job (6.2).
			return nil
		}
		if err != nil {
			return err
		}
		if ins.status != statusPending {
			return nil
		}
		_, err = m.jobs.InsertTx(ctx, tx, processArgs{EventID: id}, jobs.MaxAttempts(m.maxAttempts))
		return err
	})
}
