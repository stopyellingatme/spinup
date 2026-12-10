package tenants

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/stopyellingatme/spinup/kit/audit"
	"github.com/stopyellingatme/spinup/kit/auth"
	"github.com/stopyellingatme/spinup/kit/httpx"
	"github.com/stopyellingatme/spinup/kit/x/apikeys"
)

// Routes registers the tenant routes. Mount them inside auth middleware.
func (s *Service) Routes(a *auth.Auth) func(*http.ServeMux) {
	return func(m *http.ServeMux) {
		for _, route := range []string{"POST /api/tenant/exports", "GET /api/tenant/exports", "GET /api/tenant/exports/{id}/download"} {
			m.Handle(route, sessionOnly(auth.RefuseInEntry(a.RequireRole(a.Roles().Admin)(http.HandlerFunc(s.exportRoute)))))
		}
		for _, method := range []string{http.MethodPost, http.MethodDelete} {
			m.Handle(method+" /api/tenant/delete", sessionOnly(auth.RefuseInEntry(a.RequireRole(a.Roles().Admin)(http.HandlerFunc(s.deleteRoute)))))
		}
	}
}

func sessionOnly(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		_, key := apikeys.KeyFrom(r.Context())
		scheme, _, _ := strings.Cut(r.Header.Get("Authorization"), " ")
		if key || strings.EqualFold(scheme, "Bearer") {
			problem(w, r, http.StatusForbidden, "An API key cannot manage tenant data.\nTry: sign in with a browser session.")
			return
		}
		h.ServeHTTP(w, r)
	})
}

func (s *Service) deleteRoute(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r.Context())
	id, by := u.TenantID, fmt.Sprintf("user:%d", u.ID)
	admin := r.PathValue("id") != ""
	if admin {
		var err error
		id, err = strconv.ParseInt(r.PathValue("id"), 10, 64)
		if err != nil || id <= 0 {
			problem(w, r, 400, "The tenant ID is invalid.\nTry: use a positive tenant ID.")
			return
		}
		by = fmt.Sprintf("operator:%d", u.ID)
	}
	if id <= 0 {
		problem(w, r, 401, "The session has no active tenant.\nTry: sign in again.")
		return
	}
	ctx := audit.WithActor(r.Context(), audit.Actor{Kind: audit.KindUser, ID: u.ID, Email: u.Email, Role: u.Role, Source: audit.SourceAPI, RequestID: httpx.RequestIDFrom(r.Context())})
	if r.Method == http.MethodDelete {
		if err := s.Cancel(ctx, id, by, "Cancelled through the removal route"); err != nil {
			s.routeError(w, r, err)
			return
		}
		_ = httpx.WriteJSON(w, 200, map[string]string{"state": "active"})
		return
	}
	var body struct {
		Name   string `json:"name"`
		Reason string `json:"reason"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 8192)
	if err := httpx.DecodeJSON(r, &body); err != nil {
		problem(w, r, 400, "The removal request has invalid JSON.\nTry: send the required fields as JSON.")
		return
	}
	if !validReason(body.Reason) {
		s.fieldError(w, r, "reason", reasonError().Error())
		return
	}
	after, err := s.mark(ctx, id, by, body.Reason, s.wait, body.Name, !admin)
	if err != nil {
		s.routeError(w, r, err)
		return
	}
	_ = httpx.WriteJSON(w, 200, map[string]any{"state": "marked", "delete_after": after})
}

func (s *Service) fieldError(w http.ResponseWriter, r *http.Request, field, detail string) {
	httpx.WriteProblem(w, r, httpx.Problem{Status: 422, Detail: detail, Errors: []httpx.FieldError{{Field: field, Message: detail}}})
}

func (s *Service) routeError(w http.ResponseWriter, r *http.Request, err error) {
	var name nameError
	var check *checkError
	switch {
	case errors.As(err, &name):
		s.fieldError(w, r, "name", err.Error())
	case errors.Is(err, ErrNotActive), errors.Is(err, ErrNotMarked), errors.As(err, &check):
		problem(w, r, 409, err.Error())
	default:
		problem(w, r, 503, err.Error())
	}
}
