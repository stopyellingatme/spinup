package auth

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/stopyellingatme/spinup/kit/httpx"
)

// MarkedTenantWritePaths lists the lifecycle paths that permit writes while a tenant is marked.
// Lifecycle route registration must use these paths. Treat this list as read-only.
var MarkedTenantWritePaths = []string{"/api/tenant/delete", "/api/tenant/exports"}

const inviteMarkedDetail = "This team is marked for removal. Try: ask an admin of the team to cancel the removal, then open the link again."

// tenantStateMiddleware checks the tenant before the entry rule and the app handler.
func (a *Auth) tenantStateMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tenant, ok := TenantFrom(r.Context())
		// Invitation acceptance switches tenants and locks the target before it checks its state.
		control := r.Method == http.MethodPost && (r.URL.Path == "/api/auth/logout" || r.URL.Path == "/api/session/tenant" || r.URL.Path == pathInviteAccept)
		if !ok || control || r.Method == http.MethodGet || r.Method == http.MethodHead || r.Method == http.MethodOptions {
			next.ServeHTTP(w, r)
			return
		}
		var state string
		var after *time.Time
		if viaBearer(r.Context()) {
			err := a.pool.QueryRow(r.Context(), `SELECT state, delete_after FROM tenants WHERE id=$1`, tenant).Scan(&state, &after)
			if errors.Is(err, pgx.ErrNoRows) || (err == nil && state == "removing") {
				invalidBearer(w, r)
				return
			}
			if err != nil {
				a.internalError(w, r, "read the tenant state", schemaHint(err))
				return
			}
		} else if l := lookupFrom(r.Context()); l != nil {
			state, after = l.tenantState, l.deleteAfter
		}
		if state == "marked" && !slices.Contains(MarkedTenantWritePaths, r.URL.Path) {
			if l := lookupFrom(r.Context()); l != nil {
				l.readOnly = true
			}
			noStore(w)
			date := ""
			if after != nil {
				date = after.UTC().Format(time.DateOnly)
			}
			httpx.WriteProblem(w, r, httpx.Problem{Status: http.StatusForbidden, Type: "urn:auth:tenant_marked", Detail: fmt.Sprintf("This tenant is marked for removal on %s. Try: cancel the removal in the settings, or export the data.", date)})
			return
		}
		next.ServeHTTP(w, r)
	})
}
