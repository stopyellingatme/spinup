package audit

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stopyellingatme/spinup/kit/auth"
	"github.com/stopyellingatme/spinup/kit/httpx"
)

// AdminHandler lists events across tenants. Mount it with auth.RequireOperator.
func AdminHandler(pool *pgxpool.Pool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if r.Method == http.MethodHead || r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusOK)
			return
		}
		f, err := adminFilter(r)
		if err != nil {
			adminProblem(w, r, 400, err.Error())
			return
		}
		// ADR 0055 section 5 requires RequireOperator around this cross-tenant read.
		events, err := List(r.Context(), pool, f)
		if err != nil {
			adminProblem(w, r, 503, "The audit list could not be read because a database query failed.\nTry: check the audit migrations and the database connection.")
			return
		}
		var tenantID any
		if f.TenantID != 0 {
			tenantID = f.TenantID
		}
		changes, _ := json.Marshal(map[string]any{"tenant_id": map[string]any{"new": tenantID}})
		u, _ := auth.UserFrom(r.Context())
		e := Event{Action: "admin.audit.listed", Table: "audit_events", RecordID: "*", Changes: changes,
			Actor: Actor{Kind: KindUser, ID: u.ID, Email: u.Email, Role: "operator", Source: SourceAPI, RequestID: httpx.RequestIDFrom(r.Context())}}
		if err := Record(r.Context(), pool, e); err != nil {
			adminProblem(w, r, 503, "The audit list could not be returned because its audit event failed.\nTry: check the audit migrations and the database connection.")
			return
		}
		if events == nil {
			events = []Event{}
		}
		_ = httpx.WriteJSON(w, 200, struct {
			Events []Event `json:"events"`
		}{events})
	})
}

func adminProblem(w http.ResponseWriter, r *http.Request, status int, detail string) {
	httpx.WriteProblem(w, r, httpx.Problem{Status: status, Detail: detail})
}

func adminFilter(r *http.Request) (Filter, error) {
	v := r.URL.Query()
	f := Filter{Table: v.Get("table"), RecordID: v.Get("record_id"), Action: v.Get("action"), ActorEmail: v.Get("actor_email")}
	invalid := errors.New("the audit list parameters are invalid\nTry: use a positive tenant_id and RFC3339 times. Use a limit from 0 to 200 and an offset from 0 to 10000")
	if s := v.Get("tenant_id"); s != "" {
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil || n < 1 {
			return f, invalid
		}
		f.TenantID = n
	}
	for key, dst := range map[string]*int{"limit": &f.Limit, "offset": &f.Offset} {
		if v.Has(key) {
			n, err := strconv.Atoi(v.Get(key))
			if err != nil {
				return f, invalid
			}
			*dst = n
		}
	}
	for key, dst := range map[string]*time.Time{"since": &f.Since, "until": &f.Until} {
		if s := v.Get(key); s != "" {
			t, err := time.Parse(time.RFC3339, s)
			if err != nil {
				return f, invalid
			}
			*dst = t
		}
	}
	if err := f.Validate(); err != nil {
		return f, err
	}
	return f, nil
}
