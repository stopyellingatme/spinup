package apikeys

import (
	"errors"
	"fmt"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/stopyellingatme/spinup/kit/auth"
	"github.com/stopyellingatme/spinup/kit/httpx"
)

type planJSON struct {
	Name      string `json:"name"`
	PerMinute int    `json:"per_minute"`
	PerDay    int    `json:"per_day"`
}

func planView(name string, p Plan) planJSON { return planJSON{name, p.PerMinute, p.PerDay} }

// Routes registers the session-only key routes and the admin routes. Each route
// under /api/admin/ needs an operator (auth.Auth.RequireOperator). The store
// takes the declared roles of a.
func (s *Store) Routes(a *auth.Auth) func(*http.ServeMux) {
	s.setRoles(a.Roles())
	return func(m *http.ServeMux) {
		register := func(pattern string, guard func(http.Handler) http.Handler, h http.HandlerFunc) {
			m.Handle(pattern, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Cache-Control", "no-store")
				guard(h).ServeHTTP(w, r)
			}))
		}
		member := func(next http.Handler) http.Handler { return a.RequireUser(auth.RefuseInEntry(next)) }
		register("GET /api/me/keys", member, s.getKeys)
		register("POST /api/me/keys", member, s.createKey)
		register("DELETE /api/me/keys/{id}", member, s.revokeOwn)
		admin := a.RequireOperator
		register("GET /api/admin/apikeys", admin, s.getAccounts)
		register("PUT /api/admin/apikeys/tenants/{id}/plan", admin, s.setPlanRoute)
		register("DELETE /api/admin/apikeys/keys/{id}", admin, func(w http.ResponseWriter, r *http.Request) { s.revokeRoute(w, r, 0, 0) })
	}
}

// member returns the user of a session route with an active tenant. With no
// tenant it answers 401 and returns false.
func (s *Store) member(w http.ResponseWriter, r *http.Request) (auth.User, bool) {
	u, ok := auth.UserFrom(r.Context())
	if !ok || u.TenantID == 0 {
		problem(w, r, http.StatusUnauthorized, "The session has no active tenant. Try: sign in again.")
		return auth.User{}, false
	}
	return u, true
}

// keyView is one key of GET /api/me/keys. Mine is true for a key of the caller.
type keyView struct {
	Key
	Mine bool `json:"mine"`
}

// assignable returns the declared roles that a member with role can give a
// key, the highest first.
func assignable(roles auth.Roles, role string) []string {
	out := []string{}
	if roles.AtMost(roles.Admin, role) {
		out = append(out, roles.Admin)
	}
	for _, name := range roles.Names {
		if name != roles.Admin && roles.AtMost(name, role) {
			out = append(out, name)
		}
	}
	return out
}

func decodeBody(w http.ResponseWriter, r *http.Request, dst any, required, known []string) bool {
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "application/json" {
		problem(w, r, 415, "The request body must be application/json. Try: send JSON.")
		return false
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	if err := httpx.CheckJSONBody(r, httpx.BodyRules{Required: required, Known: known}); err != nil {
		httpx.WriteProblem(w, r, httpx.ProblemFrom(err))
		return false
	}
	if err := httpx.DecodeJSON(r, dst); err != nil {
		httpx.WriteProblem(w, r, httpx.ProblemFrom(err))
		return false
	}
	return true
}
func (s *Store) localToday(tenantID int64) int64 {
	s.quotaMu.Lock()
	defer s.quotaMu.Unlock()
	if d := s.days[tenantDay{tenantID, utcDay(s.now())}]; d != nil {
		return d.local
	}
	return 0
}

// getKeys answers the plan, the quota use, and the keys of the active tenant.
// A member sees the keys that the member made. A member with the admin role
// sees each key of the tenant (ADR 0043 section 9.5).
func (s *Store) getKeys(w http.ResponseWriter, r *http.Request) {
	u, ok := s.member(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	roles := s.roleSet()
	name, p, err := s.PlanOfTenant(ctx, u.TenantID)
	if err != nil {
		s.routeError(w, r, err)
		return
	}
	maker := u.ID
	if u.Role == roles.Admin {
		maker = 0
	}
	keys, err := s.List(ctx, u.TenantID, maker)
	if err != nil {
		s.routeError(w, r, err)
		return
	}
	views := make([]keyView, 0, len(keys))
	visible := make(map[int64]bool, len(keys))
	for _, k := range keys {
		views = append(views, keyView{Key: k, Mine: k.UserID == u.ID})
		visible[k.ID] = true
	}
	s.flushMu.Lock()
	usage, err := s.Usage(ctx, u.TenantID, 30)
	if err != nil {
		s.flushMu.Unlock()
		s.routeError(w, r, err)
		return
	}
	// The quota counts for the tenant, so today counts each key of the tenant.
	// The usage list shows only the keys that the caller can see.
	shown := []UsageDay{}
	var today int64
	day := utcDay(s.now()).Format("2006-01-02")
	for _, v := range usage {
		if v.Day == day {
			today += v.Count
		}
		if visible[v.KeyID] {
			shown = append(shown, v)
		}
	}
	today += s.localToday(u.TenantID)
	s.flushMu.Unlock()
	_ = httpx.WriteJSON(w, 200, struct {
		Plan       planJSON   `json:"plan"`
		MaxKeys    int        `json:"max_keys"`
		Today      int64      `json:"today"`
		Keys       []keyView  `json:"keys"`
		Usage      []UsageDay `json:"usage"`
		Assignable []string   `json:"assignable_roles"`
	}{planView(name, p), s.cfg.MaxKeys, today, views, shown, assignable(roles, u.Role)})
}

func (s *Store) createKey(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name  string `json:"name"`
		Scope Scope  `json:"scope"`
		Days  int    `json:"expires_in_days"`
		Role  string `json:"role"`
	}
	if !decodeBody(w, r, &in, []string{"name", "scope"}, []string{"name", "scope", "expires_in_days", "role"}) {
		return
	}
	u, ok := s.member(w, r)
	if !ok {
		return
	}
	roles := s.roleSet()
	var fields []httpx.FieldError
	if validateCreate(CreateInput{Name: in.Name, Scope: ScopeRead}) != nil {
		fields = append(fields, httpx.FieldError{Field: "name", Message: "Use 1 to 64 characters without a line break."})
	}
	if !in.Scope.Valid() {
		fields = append(fields, httpx.FieldError{Field: "scope", Message: "Use read or write."})
	}
	if in.Days < 0 || in.Days > 365 {
		fields = append(fields, httpx.FieldError{Field: "expires_in_days", Message: "Use 0 to 365 days."})
	}
	if in.Role != "" && !roles.Valid(in.Role) {
		fields = append(fields, httpx.FieldError{Field: "role", Message: "Use a declared role: " + strings.Join(roles.Names, ", ") + "."})
	}
	if len(fields) > 0 {
		httpx.WriteProblem(w, r, httpx.Problem{Status: 422, Detail: "The request has invalid fields. Try: correct the fields.", Errors: fields})
		return
	}
	if in.Role != "" && !roles.AtMost(in.Role, u.Role) {
		roleTooHigh(w, r, in.Role)
		return
	}
	k, token, err := s.Create(r.Context(), u.ID, CreateInput{TenantID: u.TenantID, Role: in.Role, Name: in.Name, Scope: in.Scope, ExpiresIn: time.Duration(in.Days) * 24 * time.Hour})
	if errors.Is(err, ErrRoleTooHigh) {
		roleTooHigh(w, r, in.Role)
		return
	}
	if err != nil {
		s.routeError(w, r, err)
		return
	}
	_ = httpx.WriteJSON(w, 201, struct {
		Key   keyView `json:"key"`
		Token string  `json:"token"`
	}{keyView{Key: k, Mine: true}, token})
}

func roleTooHigh(w http.ResponseWriter, r *http.Request, role string) {
	problem(w, r, 422, fmt.Sprintf("The role %s is higher than your role. Try: pick your role or a lower one.", role))
}

// revokeOwn revokes a key of the active tenant. The maker revokes an own key.
// A member with the admin role revokes each key of the tenant.
func (s *Store) revokeOwn(w http.ResponseWriter, r *http.Request) {
	u, ok := s.member(w, r)
	if !ok {
		return
	}
	maker := u.ID
	if u.Role == s.roleSet().Admin {
		maker = 0
	}
	s.revokeRoute(w, r, u.TenantID, maker)
}

func (s *Store) revokeRoute(w http.ResponseWriter, r *http.Request, tenantID, makerID int64) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		s.routeError(w, r, ErrKeyNotFound)
		return
	}
	if err = s.Revoke(r.Context(), tenantID, makerID, id); err != nil {
		s.routeError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
func (s *Store) getAccounts(w http.ResponseWriter, r *http.Request) {
	accounts, err := s.Accounts(r.Context())
	if err != nil {
		s.routeError(w, r, err)
		return
	}
	plans := []planJSON{}
	for _, name := range s.cfg.PlanNames() {
		plans = append(plans, planView(name, s.cfg.Plans[name]))
	}
	_ = httpx.WriteJSON(w, 200, struct {
		Default  string     `json:"default_plan"`
		Plans    []planJSON `json:"plans"`
		Accounts []Account  `json:"accounts"`
	}{s.cfg.DefaultPlan, plans, accounts})
}
func (s *Store) setPlanRoute(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Plan string `json:"plan"`
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		s.routeError(w, r, ErrTenantNotFound)
		return
	}
	if !decodeBody(w, r, &in, []string{"plan"}, []string{"plan"}) {
		return
	}
	if err := s.SetPlan(r.Context(), id, in.Plan); err != nil {
		s.routeError(w, r, err)
		return
	}
	a, err := s.account(r.Context(), id)
	if err != nil {
		s.routeError(w, r, err)
		return
	}
	_ = httpx.WriteJSON(w, 200, a)
}
func (s *Store) routeError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, ErrTooManyKeys):
		problem(w, r, 422, fmt.Sprintf("This tenant has the maximum of %d keys. Try: revoke a key first.", s.cfg.MaxKeys))
	case errors.Is(err, ErrUnknownPlan):
		httpx.WriteProblem(w, r, httpx.Problem{Status: 422, Detail: "The plan is not declared. Try: select a declared plan.", Errors: []httpx.FieldError{{Field: "plan", Message: "Select a declared plan."}}})
	case errors.Is(err, ErrKeyNotFound), errors.Is(err, ErrUserNotFound), errors.Is(err, ErrTenantNotFound):
		problem(w, r, 404, "The requested item was not found. Try: check the ID.")
	case errors.Is(err, ErrNotMember):
		problem(w, r, 403, "You are not a member of this tenant. Try: switch to a tenant where you are a member.")
	case errors.Is(err, ErrUnknownRole):
		httpx.WriteProblem(w, r, httpx.Problem{Status: 422, Detail: "The role is not declared. Try: select a declared role.", Errors: []httpx.FieldError{{Field: "role", Message: "Select a declared role."}}})
	default:
		s.logger.ErrorContext(r.Context(), "apikeys: route failed", "error", err)
		problem(w, r, 500, "The request failed. Try: check the server logs.")
	}
}
