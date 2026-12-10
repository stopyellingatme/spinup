package flags

import (
	"net/http"

	"github.com/stopyellingatme/spinup/kit/auth"
	"github.com/stopyellingatme/spinup/kit/httpx"
)

// Middleware installs one snapshot and the subject from kit auth in each request.
// The subject holds the user, the active tenant, the role, and the operator mark
// (ADR 0043 section 10.1). Register it after the auth middleware.
func (f *Flags) Middleware() httpx.Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			snap := f.Snapshot()
			subject := Subject{Anonymous: true}
			if u, ok := auth.UserFrom(r.Context()); ok {
				subject = Subject{UserID: u.ID, TenantID: u.TenantID, Role: u.Role, Operator: u.Operator}
			}
			next.ServeHTTP(w, r.WithContext(f.scope(r.Context(), snap, subject)))
		})
	}
}
