package flags

import (
	"errors"
	"fmt"
	"mime"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/stopyellingatme/spinup/kit/auth"
	"github.com/stopyellingatme/spinup/kit/httpx"
)

// Routes registers the public flag route and the admin routes. Each route under
// /api/admin/ needs an operator (auth.Auth.RequireOperator). The routes need both
// middlewares. The admin routes set the rule, the user overrides, and the tenant
// overrides of a flag (ADR 0043 section 10.4).
func (s *Store) Routes(a *auth.Auth) func(*http.ServeMux) {
	return func(mux *http.ServeMux) {
		roles := a.Roles()
		guard := a.RequireOperator
		mux.HandleFunc("GET /api/flags", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			declared := s.flags.Declared()
			values := make(map[string]bool)
			for _, key := range declared.Keys() {
				if declared[key].Public {
					values[key] = Evaluate(r.Context(), key).Value
				}
			}
			_ = httpx.WriteJSON(w, http.StatusOK, struct {
				Flags map[string]bool `json:"flags"`
			}{values})
		})
		admin := func(pattern string, h http.HandlerFunc) {
			mux.Handle(pattern, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Cache-Control", "no-store")
				guard(h).ServeHTTP(w, r)
			}))
		}
		admin("GET /api/admin/flags", func(w http.ResponseWriter, r *http.Request) {
			entries, err := s.List(r.Context(), time.Now())
			if err != nil {
				s.routeError(w, r, err, nil)
				return
			}
			_ = httpx.WriteJSON(w, http.StatusOK, struct {
				Flags     []Entry  `json:"flags"`
				Roles     []string `json:"roles"`
				AdminRole string   `json:"admin_role"`
			}{entries, roles.Names, roles.Admin})
		})
		admin("PUT /api/admin/flags/{key}", func(w http.ResponseWriter, r *http.Request) {
			var in struct {
				Enabled    bool     `json:"enabled"`
				Roles      []string `json:"roles"`
				Percentage int      `json:"percentage"`
				Operators  *bool    `json:"operators"`
			}
			// operators is optional: a body without it keeps the stored operator rule.
			if !decodeFlagBody(w, r, &in, []string{"enabled", "roles", "percentage"}, "operators") {
				return
			}
			rule := Rule{Enabled: in.Enabled, Roles: in.Roles, Percentage: in.Percentage}
			if in.Operators != nil {
				rule.Operators = *in.Operators
			}
			err := s.setRule(r.Context(), r.PathValue("key"), rule, in.Operators != nil)
			if err != nil {
				s.routeError(w, r, err, in.Roles)
				return
			}
			s.writeEntry(w, r)
		})
		admin("PUT /api/admin/flags/{key}/users/{email}", func(w http.ResponseWriter, r *http.Request) {
			var in struct {
				Enabled bool `json:"enabled"`
			}
			if !decodeFlagBody(w, r, &in, []string{"enabled"}) {
				return
			}
			if err := s.SetUser(r.Context(), r.PathValue("key"), r.PathValue("email"), in.Enabled); err != nil {
				s.routeError(w, r, err, nil)
				return
			}
			s.writeEntry(w, r)
		})
		admin("DELETE /api/admin/flags/{key}/users/{email}", func(w http.ResponseWriter, r *http.Request) {
			err := s.ClearUser(r.Context(), r.PathValue("key"), r.PathValue("email"))
			if err != nil && !errors.Is(err, ErrUserNotFound) {
				s.routeError(w, r, err, nil)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		})
		admin("PUT /api/admin/flags/{key}/tenants/{id}", func(w http.ResponseWriter, r *http.Request) {
			var in struct {
				Enabled bool `json:"enabled"`
			}
			if !decodeFlagBody(w, r, &in, []string{"enabled"}) {
				return
			}
			if err := s.SetTenant(r.Context(), r.PathValue("key"), tenantPathID(r), in.Enabled); err != nil {
				s.routeError(w, r, err, nil)
				return
			}
			s.writeEntry(w, r)
		})
		admin("DELETE /api/admin/flags/{key}/tenants/{id}", func(w http.ResponseWriter, r *http.Request) {
			if err := s.ClearTenant(r.Context(), r.PathValue("key"), tenantPathID(r)); err != nil {
				s.routeError(w, r, err, nil)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		})
	}
}

// tenantPathID returns the tenant ID of the path. A value that is not a
// positive number gives 0, which no tenant has.
func tenantPathID(r *http.Request) int64 {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		return 0
	}
	return id
}

// decodeFlagBody decodes a JSON body with the required fields and the optional fields.
func decodeFlagBody(w http.ResponseWriter, r *http.Request, dst any, fields []string, optional ...string) bool {
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "application/json" {
		httpx.WriteProblem(w, r, httpx.Problem{Status: http.StatusUnsupportedMediaType, Detail: "The request body must be application/json."})
		return false
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	if err := httpx.CheckJSONBody(r, httpx.BodyRules{Required: fields, Known: append(slices.Clone(fields), optional...)}); err != nil {
		httpx.WriteProblem(w, r, httpx.ProblemFrom(err))
		return false
	}
	if err := httpx.DecodeJSON(r, dst); err != nil {
		httpx.WriteProblem(w, r, httpx.ProblemFrom(err))
		return false
	}
	return true
}

func (s *Store) writeEntry(w http.ResponseWriter, r *http.Request) {
	entries, err := s.List(r.Context(), time.Now())
	if err != nil {
		s.routeError(w, r, err, nil)
		return
	}
	for _, entry := range entries {
		if entry.Key == r.PathValue("key") {
			_ = httpx.WriteJSON(w, http.StatusOK, entry)
			return
		}
	}
	s.routeError(w, r, ErrUnknownKey, nil)
}

func (s *Store) routeError(w http.ResponseWriter, r *http.Request, err error, roles []string) {
	p := httpx.Problem{Status: http.StatusUnprocessableEntity, Detail: "The request has invalid fields."}
	switch {
	case errors.Is(err, ErrUnknownKey):
		key := r.PathValue("key")
		p = httpx.Problem{Status: http.StatusNotFound, Detail: fmt.Sprintf("The flag %q is not declared. Try: add [flags.%s] to spinup.toml and run spinup g flags.", key, key)}
	case errors.Is(err, ErrUnknownRole):
		names := slices.Clone(s.roles.Names)
		for _, role := range roles {
			if !s.roles.Valid(role) {
				p.Errors = []httpx.FieldError{{Field: "roles", Message: fmt.Sprintf("The role %q is not declared. Use one of: %s.", role, strings.Join(names, ", "))}}
				break
			}
		}
	case errors.Is(err, ErrPercentage):
		p.Errors = []httpx.FieldError{{Field: "percentage", Message: "Use a whole number from 0 to 100."}}
	case errors.Is(err, ErrUserNotFound):
		p.Errors = []httpx.FieldError{{Field: "email", Message: "No account has this email address."}}
	case errors.Is(err, ErrTenantNotFound):
		id := r.PathValue("id")
		p = httpx.Problem{Status: http.StatusNotFound, Detail: fmt.Sprintf("The tenant %q does not exist. Try: use the ID of an existing tenant.", id)}
	default:
		s.logger.ErrorContext(r.Context(), "flags: route failed", "error", err, "request_id", httpx.RequestIDFrom(r.Context()))
		p = httpx.Problem{Status: http.StatusInternalServerError}
	}
	httpx.WriteProblem(w, r, p)
}
