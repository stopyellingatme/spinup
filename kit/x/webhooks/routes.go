package webhooks

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/stopyellingatme/spinup/kit/auth"
	"github.com/stopyellingatme/spinup/kit/httpx"
)

// The page size of the event list (ADR 0044 section 9.1).
const (
	defaultLimit = 50
	maxLimit     = 200
)

var statuses = []string{statusPending, statusDone, statusFailed, statusUnresolved, statusIgnored}

// eventView is one event in the list. It has no payload (9.2), and its error
// fields are the code and the text of 5.5.
type eventView struct {
	ID            int64      `json:"id"`
	Source        string     `json:"source"`
	Type          string     `json:"type"`
	Key           string     `json:"key"`
	TenantID      *int64     `json:"tenant_id"`
	Status        string     `json:"status"`
	Attempts      int        `json:"attempts"`
	LastErrorCode string     `json:"last_error_code"`
	LastError     string     `json:"last_error"`
	HasPayload    bool       `json:"has_payload"`
	ReceivedAt    time.Time  `json:"received_at"`
	ProcessedAt   *time.Time `json:"processed_at"`
}

// filter selects events of the list. A zero field selects each event.
type filter struct {
	status, source     string
	tenantID, beforeID int64
	limit              int
}

// check refuses a filter value outside its rule. The message names the field.
func (f filter) check() error {
	switch {
	case f.status != "" && !slices.Contains(statuses, f.status):
		return fmt.Errorf("the status %q is not one of %v", f.status, statuses)
	case f.source != "" && !namePattern.MatchString(f.source):
		return fmt.Errorf("the source %q does not match %s", f.source, namePattern)
	case f.tenantID < 0:
		return errors.New("the tenant ID is not a positive number")
	case f.beforeID < 0:
		return errors.New("the before ID is not a positive number")
	case f.limit < 1:
		return errors.New("the limit is not a positive number")
	}
	return nil
}

// list returns the events of f, newest first, and the ID for the next page or nil.
func (m *Module) list(ctx context.Context, f filter) ([]eventView, *int64, error) {
	limit := min(f.limit, maxLimit)
	rows, err := m.pool.Query(ctx, `SELECT id, source, event_type, event_key, tenant_id, status, attempts, last_error_code, last_error,
    payload IS NOT NULL, received_at, processed_at
FROM webhook_events
WHERE ($1 = '' OR status = $1) AND ($2 = '' OR source = $2) AND ($3 = 0 OR tenant_id = $3) AND ($4 = 0 OR id < $4)
ORDER BY id DESC LIMIT $5`, f.status, f.source, f.tenantID, f.beforeID, limit+1)
	if err != nil {
		return nil, nil, fmt.Errorf("webhooks: cannot list the events: %w\nTry: check the database connection, and run the kit migrations (spinup db migrate)", err)
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (eventView, error) {
		var e eventView
		err := r.Scan(&e.ID, &e.Source, &e.Type, &e.Key, &e.TenantID, &e.Status, &e.Attempts, &e.LastErrorCode, &e.LastError,
			&e.HasPayload, &e.ReceivedAt, &e.ProcessedAt)
		return e, err
	})
	if err != nil {
		return nil, nil, fmt.Errorf("webhooks: cannot list the events: %w\nTry: check the database connection", err)
	}
	if len(list) <= limit {
		return list, nil, nil
	}
	list = list[:limit]
	next := list[limit-1].ID
	return list, &next, nil
}

// one returns the event with the ID, with its payload when payload is true.
func (m *Module) one(ctx context.Context, id int64, payload bool) (eventView, []byte, error) {
	var e eventView
	var data []byte
	err := m.pool.QueryRow(ctx, `SELECT id, source, event_type, event_key, tenant_id, status, attempts, last_error_code, last_error,
    payload IS NOT NULL, received_at, processed_at, CASE WHEN $2 THEN payload END
FROM webhook_events WHERE id = $1`, id, payload).Scan(&e.ID, &e.Source, &e.Type, &e.Key, &e.TenantID, &e.Status, &e.Attempts,
		&e.LastErrorCode, &e.LastError, &e.HasPayload, &e.ReceivedAt, &e.ProcessedAt, &data)
	if errors.Is(err, pgx.ErrNoRows) {
		return e, nil, fmt.Errorf("webhooks: no event has the ID %d.\nTry: list the events with the command webhooks list", id)
	}
	if err != nil {
		return e, nil, fmt.Errorf("webhooks: cannot read the event %d: %w\nTry: check the database connection", id, err)
	}
	return e, data, nil
}

// Routes returns the admin routes (section 9). Each route needs an operator
// (auth.Auth.RequireOperator). No route returns a payload (9.2).
//
//	GET  /api/admin/webhooks               the events, newest first
//	POST /api/admin/webhooks/{id}/replay   a replay of one event
func (m *Module) Routes(a *auth.Auth) func(*http.ServeMux) {
	return func(mux *http.ServeMux) {
		admin := func(pattern string, h http.HandlerFunc) {
			mux.Handle(pattern, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Cache-Control", "no-store")
				a.RequireOperator(h).ServeHTTP(w, r)
			}))
		}
		admin("GET /api/admin/webhooks", m.listRoute)
		admin("POST /api/admin/webhooks/{id}/replay", m.replayRoute)
	}
}

func (m *Module) listRoute(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f := filter{status: q.Get("status"), source: q.Get("source"), limit: defaultLimit}
	number := func(name string) (int64, bool) {
		v := q.Get(name)
		if v == "" {
			return 0, true
		}
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 1 {
			problem(w, r, http.StatusBadRequest, fmt.Sprintf("The query value %s=%q is not a positive number. Try: pass a positive whole number.", name, v))
			return 0, false
		}
		return n, true
	}
	var ok bool
	if f.tenantID, ok = number("tenant_id"); !ok {
		return
	}
	if f.beforeID, ok = number("before_id"); !ok {
		return
	}
	if q.Get("limit") != "" {
		n, ok := number("limit")
		if !ok {
			return
		}
		f.limit = int(min(n, maxLimit))
	}
	if err := f.check(); err != nil {
		problem(w, r, http.StatusBadRequest, "The filter is not valid: "+err.Error()+". Try: pass a known status and a valid source name.")
		return
	}
	list, next, err := m.list(r.Context(), f)
	if err != nil {
		m.routeError(w, r, err)
		return
	}
	_ = httpx.WriteJSON(w, http.StatusOK, struct {
		Events       []eventView `json:"events"`
		NextBeforeID *int64      `json:"next_before_id"`
	}{list, next})
}

func (m *Module) replayRoute(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 1 {
		problem(w, r, http.StatusNotFound, "No event has this ID. Try: use an ID from GET /api/admin/webhooks.")
		return
	}
	var in struct {
		Force bool `json:"force"`
	}
	if r.ContentLength != 0 {
		r.Body = http.MaxBytesReader(w, r.Body, 1024)
		if err := httpx.DecodeJSON(r, &in); err != nil {
			p := httpx.ProblemFrom(err)
			problem(w, r, p.Status, p.Detail+" Try: send the body {\"force\": false} or {\"force\": true}.")
			return
		}
	}
	err = m.Replay(r.Context(), id, in.Force)
	var re *replayError
	switch {
	case err == nil:
		w.WriteHeader(http.StatusNoContent)
	case errors.As(err, &re):
		problem(w, r, re.status, detail(re.msg))
	default:
		m.routeError(w, r, err)
	}
}

func (m *Module) routeError(w http.ResponseWriter, r *http.Request, err error) {
	m.logger.ErrorContext(r.Context(), "webhooks: an admin route failed", "request_id", httpx.RequestIDFrom(r.Context()), causeAttr(err))
	problem(w, r, http.StatusInternalServerError, "The request failed. Try: retry later. Check the server logs.")
}

// detail turns an error text with a Try: line into one problem detail.
func detail(msg string) string {
	text, try, _ := strings.Cut(strings.TrimPrefix(msg, "webhooks: "), "\nTry: ")
	if text != "" {
		text = strings.ToUpper(text[:1]) + text[1:]
	}
	if try == "" {
		return text
	}
	return text + " Try: " + try + "."
}
