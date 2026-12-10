// Package live registers the live data feeds of the app (ADR 0033).
//
// Add your own feeds in this package. A feed file has the marker `// spinup:live-feed <feed> register<Name>Feed`.
//
// The feed of a tenant table uses kitlive.TenantKey with the active tenant of
// the user, and a shared feed uses kitlive.SharedKey (ADR 0043 section 11.1).
// One feed name has one scope. Do not use kitlive.OwnedKey and
// kitlive.TenantKey with the same feed name.
package live

import (
	"net/http"

	"github.com/jackc/pgx/v5/pgxpool"
	kitlive "github.com/stopyellingatme/spinup/kit/x/live"
)

// Deps holds what the feed routes need.
type Deps struct{ DB *pgxpool.Pool }

// Routes returns the routes of every feed. Pass it to app.WithRoutes.
func Routes(h *kitlive.Hub, d Deps) func(*http.ServeMux) {
	return func(mux *http.ServeMux) { registerGenerated(mux, h, d) }
}
