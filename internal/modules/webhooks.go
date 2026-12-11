package modules

import "github.com/stopyellingatme/spinup/internal/render"

// WebhooksNextSteps returns the steps after spinup module add webhooks (ADR 0044 section 11.5).
// The review branch already holds the wiring of the two main.go files when the merge is clean, so
// the steps start with a review, not with a paste.
func WebhooksNextSteps() string {
	return `Next: after the merge, check api/cmd/api/main.go and api/cmd/worker/main.go, and add only what is missing. A clean merge already holds each line below one time.
 Repair the wiring by hand only after a conflict, or when your app keeps its wiring in another file.
Next: api/cmd/api/main.go imports:
 appwebhooks "<module>/api/internal/webhooks"
 kitwebhooks "github.com/stopyellingatme/spinup/kit/x/webhooks"
 "github.com/stopyellingatme/spinup/kit/config"
 "github.com/stopyellingatme/spinup/kit/jobs"
Next: api/cmd/api/main.go builds the module after authn and web.PublicOrigin exist:
 var hooksEnv kitwebhooks.Env
 if err := config.Load(&hooksEnv); err != nil { return err }
 hooksOptions, err := hooksEnv.Options(cfg, web.PublicOrigin)
 // Only the server start and the app command webhooks need a valid origin.
 if err != nil && (len(os.Args) < 2 || os.Args[1] == "webhooks") { return err }
 // With the billing module, use the jobs client of billing and leave out the next two lines.
 jobsClient, err := jobs.New(pool)
 if err != nil { return err }
 hookBindings := appwebhooks.Bindings()
 hooks, err := kitwebhooks.New(pool, hookBindings, append(hooksOptions, kitwebhooks.WithJobs(jobsClient))...)
 if err != nil { return err }
Next: app.New in api/cmd/api/main.go has these options. The vendor route mounts only with app.WithPublicRoute:
 app.WithPublicRoute(kitwebhooks.Pattern, hooks, app.PublicMaxBody(hooks.MaxBody()), app.PublicRateLimit("webhook")),
 app.WithRoutes(hooks.Routes(authn)),
 app.WithCommand("webhooks", hooks.Command()),
Next: api/cmd/worker/main.go imports the same two packages, passes cfg to newWorker, and adds this code before newWorker returns w:
 var hooksEnv kitwebhooks.Env
 if err := config.Load(&hooksEnv); err != nil { return nil, err }
 var hooksWeb struct {
  PublicOrigin string ` + "`" + `env:"PUBLIC_ORIGIN" default:"http://localhost:5173"` + "`" + `
 }
 if err := config.Load(&hooksWeb); err != nil { return nil, err }
 hooksOptions, err := hooksEnv.Options(cfg, hooksWeb.PublicOrigin)
 if err != nil { return nil, err }
 hookBindings := appwebhooks.Bindings()
 hooks, err := kitwebhooks.New(pool, hookBindings, append(hooksOptions, kitwebhooks.WithLogger(logger))...)
 if err != nil { return nil, err }
 hooks.Work(w)
Next: run spinup db migrate. It applies the kit migration 00019_webhook_events.sql.
Next: run spinup doctor and read the webhooks-wired check. It warns until Bindings holds a binding.
Next: add the bindings of your vendor sources to Bindings in api/internal/webhooks/webhooks.go.
Next: read ` + render.DocsBase + `build/webhooks.md
`
}
