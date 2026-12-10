package tenants

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/stopyellingatme/spinup/kit/audit"
	"github.com/stopyellingatme/spinup/kit/auth"
	"github.com/stopyellingatme/spinup/kit/httpx"
)

// AdminRoutes registers GET /api/admin/tenants with a.RequireOperator.
func (s *Service) AdminRoutes(mux *http.ServeMux, a *auth.Auth) {
	mux.Handle("GET /api/admin/tenants", a.RequireOperator(http.HandlerFunc(s.list)))
	for _, method := range []string{http.MethodPost, http.MethodDelete} {
		mux.Handle(method+" /api/admin/tenants/{id}/delete", sessionOnly(auth.RefuseInEntry(a.RequireOperator(http.HandlerFunc(s.deleteRoute)))))
	}
}

type tenant struct {
	ID          int64      `json:"id"`
	Name        string     `json:"name"`
	State       string     `json:"state"`
	Members     int64      `json:"members"`
	Plan        *string    `json:"plan"`
	CreatedAt   time.Time  `json:"created_at"`
	DeleteAfter *time.Time `json:"delete_after"`
}

type filter struct {
	query, state string
	after        int64
	limit        int
}

func parseFilter(r *http.Request) (filter, error) {
	v := r.URL.Query()
	f := filter{query: v.Get("q"), state: v.Get("state"), limit: 50}
	fail := func() (filter, error) {
		return f, errors.New("the tenant list parameters are invalid\nTry: use q with at most 100 characters. Use a valid state, a nonnegative after, and a limit from 1 to 100")
	}
	if !utf8.ValidString(f.query) || utf8.RuneCountInString(f.query) > 100 {
		return fail()
	}
	switch f.state {
	case "", "active", "marked", "removing":
	default:
		return fail()
	}
	if v.Has("after") {
		n, err := strconv.ParseInt(v.Get("after"), 10, 64)
		if err != nil || n < 0 {
			return fail()
		}
		f.after = n
	}
	if v.Has("limit") {
		n, err := strconv.Atoi(v.Get("limit"))
		if err != nil || n < 1 || n > 100 {
			return fail()
		}
		f.limit = n
	}
	return f, nil
}

func problem(w http.ResponseWriter, r *http.Request, status int, detail string) {
	httpx.WriteProblem(w, r, httpx.Problem{Status: status, Detail: detail})
}

func (s *Service) list(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return
	}
	f, err := parseFilter(r)
	if err != nil {
		problem(w, r, 400, err.Error())
		return
	}
	rows, err := s.read(r, f)
	if err != nil {
		problem(w, r, 503, "The tenant list could not be read because a database query failed.\nTry: check the database connection and the migrations.")
		return
	}
	var next *int64
	if len(rows) > f.limit {
		rows = rows[:f.limit]
		id := rows[len(rows)-1].ID
		next = &id
	}
	if s.plans != nil && len(rows) > 0 {
		ids := make([]int64, len(rows))
		for i, row := range rows {
			ids[i] = row.ID
		}
		plans, err := s.plans(r.Context(), s.pool, ids)
		if err != nil {
			problem(w, r, 503, "The tenant plans could not be read because the plan source failed.\nTry: check the billing migrations and the database connection.")
			return
		}
		for i := range rows {
			if p, ok := plans[rows[i].ID]; ok {
				rows[i].Plan = &p
			}
		}
	}
	if s.audit {
		changes, _ := json.Marshal(map[string]any{"q_chars": map[string]any{"new": utf8.RuneCountInString(f.query)}, "state": map[string]any{"new": f.state}})
		u, _ := auth.UserFrom(r.Context())
		e := audit.Event{Action: "admin.tenants.listed", Table: "tenants", RecordID: "*", Changes: changes,
			Actor: audit.Actor{Kind: audit.KindUser, ID: u.ID, Email: u.Email, Role: "operator", Source: audit.SourceAPI, RequestID: httpx.RequestIDFrom(r.Context())}}
		if err := audit.Record(r.Context(), s.pool, e); err != nil {
			problem(w, r, 503, "The tenant list could not be returned because its audit event failed.\nTry: check the audit migrations and the database connection.")
			return
		}
	}
	_ = httpx.WriteJSON(w, 200, struct {
		Tenants []tenant `json:"tenants"`
		Next    *int64   `json:"next"`
		Entry   bool     `json:"entry"`
	}{rows, next, s.entry})
}

func (s *Service) read(r *http.Request, f filter) ([]tenant, error) {
	where := ` WHERE t.id > $1 AND ($2 = '' OR t.state = $2)`
	args := []any{f.after, f.state}
	if f.query != "" {
		args = append(args, f.query)
		switch {
		case isID(f.query):
			// Compare text so a numeric search cannot overflow a database integer.
			where += ` AND t.id::text = ltrim($3, '0')`
		case strings.Contains(f.query, "@"):
			where += ` AND EXISTS (SELECT 1 FROM memberships m JOIN users u ON u.id=m.user_id WHERE m.tenant_id=t.id AND lower(u.email)=lower($3))`
		default:
			where += ` AND starts_with(lower(t.name),lower($3))`
		}
	}
	args = append(args, f.limit+1)
	// ADR 0055 section 5 permits this cross-tenant query only behind RequireOperator.
	rows, err := s.pool.Query(r.Context(), `SELECT t.id,t.name,t.state,(SELECT count(*) FROM memberships m WHERE m.tenant_id=t.id),t.created_at,t.delete_after FROM tenants t`+where+fmt.Sprintf(` ORDER BY t.id LIMIT $%d`, len(args)), args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (tenant, error) {
		var t tenant
		err := row.Scan(&t.ID, &t.Name, &t.State, &t.Members, &t.CreatedAt, &t.DeleteAfter)
		t.CreatedAt = t.CreatedAt.UTC()
		if t.DeleteAfter != nil {
			d := t.DeleteAfter.UTC()
			t.DeleteAfter = &d
		}
		return t, err
	})
}

func isID(s string) bool {
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return s != ""
}
