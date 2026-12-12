package connect

import (
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"

	"github.com/stopyellingatme/spinup/kit/auth"
	"github.com/stopyellingatme/spinup/kit/httpx"
	"github.com/stopyellingatme/spinup/kit/x/apikeys"
)

// noKeyDetail is the detail of each route of a service with no data key (ADR 0049 section 5.2).
const noKeyDetail = "Connected accounts are off, because no data key is set. Try: set DATA_KEYS (openssl rand -base64 32 prints a key), then start the app again."

func problem(w http.ResponseWriter, r *http.Request, status int, detail string) {
	httpx.WriteProblem(w, r, httpx.Problem{Status: status, Detail: detail})
}

// Routes returns the routes of ADR 0049 section 6. Mount them inside the session
// middleware. Each route needs the admin role of the active tenant. Each answer has
// Cache-Control: no-store.
func (s *Service) Routes(a *auth.Auth) func(*http.ServeMux) {
	admin := s.roles.Admin
	if admin == "" {
		admin = a.Roles().Admin
	}
	guard := a.RequireRole(admin)
	return func(m *http.ServeMux) {
		route := func(pattern string, h http.HandlerFunc, refuseEntry bool) {
			inner := guard(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if s.keys == nil {
					problem(w, r, http.StatusServiceUnavailable, noKeyDetail)
					return
				}
				u, _ := auth.UserFrom(r.Context())
				if u.TenantID == 0 {
					problem(w, r, http.StatusUnauthorized, "The session has no active tenant. Try: sign in again.")
					return
				}
				h(w, r.WithContext(withUserActor(r.Context(), u, httpx.RequestIDFrom(r.Context()))))
			}))
			if refuseEntry {
				inner = auth.RefuseInEntry(inner)
			}
			m.Handle(pattern, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Cache-Control", "no-store")
				if _, ok := apikeys.KeyFrom(r.Context()); ok {
					problem(w, r, http.StatusForbidden, "An API key cannot manage connected accounts. Try: sign in with a browser session.")
					return
				}
				inner.ServeHTTP(w, r)
			}))
		}
		route("GET "+SessionPrefix+"connections", s.listRoute, false)
		route("POST "+SessionPrefix+"{provider}/start", s.startRoute, true)
		route("DELETE "+SessionPrefix+"connections/{id}", s.deleteRoute, true)
		m.Handle("GET "+SessionPrefix+"{provider}/callback", auth.RefuseInEntry(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			s.callbackRoute(w, r, admin)
		})))
	}
}

func (s *Service) listRoute(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r.Context())
	list, err := s.List(r.Context(), u.TenantID)
	if err != nil {
		s.internal(w, r, "list the connections", err)
		return
	}
	providers := append([]string{}, s.names...)
	_ = httpx.WriteJSON(w, http.StatusOK, struct {
		Providers   []string     `json:"providers"`
		Connections []Connection `json:"connections"`
	}{providers, list})
}

func (s *Service) startRoute(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r.Context())
	p, ok := s.providers[r.PathValue("provider")]
	if !ok {
		problem(w, r, http.StatusNotFound, "The app has no such provider. Try: pick a provider from the list of the connections page.")
		return
	}
	if s.origin == "" {
		s.logger.ErrorContext(r.Context(), "connect: the public origin is not set, so the flow has no redirect URL. Try: pass connect.WithPublicOrigin(PUBLIC_ORIGIN).")
		problem(w, r, http.StatusServiceUnavailable, "Connected accounts have no public origin. Try: set PUBLIC_ORIGIN, then start the app again.")
		return
	}
	authURL, err := s.start(r.Context(), u, p)
	if err != nil {
		s.internal(w, r, "start the flow", err)
		return
	}
	_ = httpx.WriteJSON(w, http.StatusOK, struct {
		URL string `json:"url"`
	}{authURL})
}

func (s *Service) deleteRoute(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r.Context())
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		problem(w, r, http.StatusNotFound, "The tenant has no such connection. Try: use an ID from the list of connections.")
		return
	}
	res, err := s.Remove(r.Context(), u.TenantID, id)
	if errors.Is(err, ErrNotFound) {
		problem(w, r, http.StatusNotFound, "The tenant has no such connection. Try: use an ID from the list of connections.")
		return
	}
	if err != nil {
		s.internal(w, r, "remove the connection", err)
		return
	}
	_ = httpx.WriteJSON(w, http.StatusOK, res)
}

func (s *Service) internal(w http.ResponseWriter, r *http.Request, action string, err error) {
	s.logger.ErrorContext(r.Context(), "connect: cannot "+action, "error", err, "request_id", httpx.RequestIDFrom(r.Context()))
	problem(w, r, http.StatusInternalServerError, "The request failed. Try: retry later. Check the server logs.")
}

// callbackRoute is the callback of ADR 0049 section 6.5. It is a navigation of a browser,
// so it answers with a redirect and never with JSON.
func (s *Service) callbackRoute(w http.ResponseWriter, r *http.Request, admin string) {
	if s.keys == nil {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, noKeyDetail+"\n")
		return
	}
	provider := r.PathValue("provider")
	// Step 1: a session user with the admin role in the active tenant, with no API key.
	u, ok := auth.UserFrom(r.Context())
	_, withKey := apikeys.KeyFrom(r.Context())
	if !ok || withKey || u.TenantID == 0 || !u.HasRole(admin) {
		s.finish(w, r, provider, fail(codeSession, errors.New("the request has no session of an admin of the active tenant")))
		return
	}
	ctx := withUserActor(r.Context(), u, httpx.RequestIDFrom(r.Context()))
	s.finish(w, r.WithContext(ctx), provider, s.callback(ctx, u, provider, r.URL.Query()))
}

// finish redirects to the return path with connected=<provider> or connect_error=<code> (6.7).
// The redirect never carries a text of the provider.
func (s *Service) finish(w http.ResponseWriter, r *http.Request, provider string, fe *flowError) {
	q := url.Values{}
	if fe == nil {
		q.Set("connected", provider)
	} else {
		q.Set("connect_error", fe.code)
		s.logger.WarnContext(r.Context(), "connect: the flow failed", "code", fe.code, "error", fe.err, "request_id", httpx.RequestIDFrom(r.Context()))
	}
	w.Header().Set("Location", s.origin+s.returnPath+"?"+q.Encode())
	w.WriteHeader(http.StatusSeeOther)
}
