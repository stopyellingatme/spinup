package modules

import "github.com/stopyellingatme/spinup/internal/render"

// ConnectNextSteps returns the steps after spinup module add connect (ADR 0049 section 11.5).
// The review branch already holds the wiring of api/cmd/api/main.go when the merge is clean, so
// the steps start with a review, not with a paste. Only the API main.go gets wiring.
func ConnectNextSteps() string {
	return `Next: after the merge, check api/cmd/api/main.go, and add only what is missing. A clean merge already holds each line below one time.
 Repair the wiring by hand only after a conflict, or when your app keeps its wiring in another file.
Next: api/cmd/api/main.go imports:
 appconnect "<module>/api/internal/connect"
 kitconnect "github.com/stopyellingatme/spinup/kit/x/connect"
 "github.com/stopyellingatme/spinup/kit/crypt"
 "errors"
 "log/slog"
Next: api/cmd/api/main.go loads the data keys and builds the service after authn and web.PublicOrigin exist:
 var cryptEnv crypt.Env
 if err := config.Load(&cryptEnv); err != nil { return err }
 keys, err := crypt.Load(cfg, cryptEnv)
 if errors.Is(err, crypt.ErrNoKeys) {
  slog.Warn("crypt: DATA_KEYS is not set, so no secret can be sealed and the connect routes answer 503. Try: set DATA_KEYS (openssl rand -base64 32 prints a key), then restart the API.")
 } else if err != nil {
  return err
 }
 connectProviders, err := appconnect.Providers(cfg)
 if err != nil { return err }
 connectSvc, err := kitconnect.New(pool, keys, connectProviders,
  kitconnect.WithPublicOrigin(web.PublicOrigin),
  kitconnect.WithRoles(roles.Set),
  kitconnect.WithLogger(slog.Default()),
  // With the audit module, also pass kitconnect.WithAudit(),
 )
 if err != nil { return err }
Next: app.New in api/cmd/api/main.go has these options. The routes mount inside the session middleware, never with app.WithPublicRoute:
 app.WithRoutes(connectSvc.Routes(authn)),
 app.WithCommand("crypt", crypt.Command(keys, connectSvc.Rotator())),
Next: with the apikeys module, the call of apikeys.WithSessionOnly in api/cmd/api/main.go holds kitconnect.SessionPrefix, so an API key cannot reach the connect routes.
Next: set DATA_KEYS outside dev with spinup secrets. openssl rand -base64 32 prints a key. Dev uses a public dev key.
Next: run spinup db migrate. It applies the kit migration 00020_connect.sql.
Next: run spinup doctor and read the connect-wired check. It warns until Providers holds a provider.
Next: declare your providers in Providers in api/internal/connect/connect.go.
Next: read ` + render.DocsBase + `build/connected-accounts.md
`
}
