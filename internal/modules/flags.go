package modules

// FlagsNextSteps returns the manual wiring steps for an existing app with flags. The browser
// reads the flags in the root load, so the web steps are checks of that load and the admin link
// (ADR 0039, section 10.7).
func FlagsNextSteps() string {
	return flagsGoSteps + flagsWebSteps + flagsTailSteps
}

const flagsGoSteps = `Next: declare a flag in spinup.toml, for example:
 [flags.new_checkout]
 description = "The new checkout flow"
 public = true
Next: run spinup g flags to write api/internal/flags/flags.gen.go and web/src/lib/flags.gen.ts.
Next: in api/cmd/api/main.go, import:
 appflags "<module>/api/internal/flags"
 "github.com/stopyellingatme/spinup/kit/x/flags"
Next: before app.New, read FLAGS_REFRESH, build flags.New(flags.WithDeclared(appflags.Set)),
 flags.NewStore(pool, flagsProvider, roles.Set), and call flagStore.Start(ctx, refresh). See docs/build/flags.md.
Next: add these options to app.New(...), after app.WithMiddleware(authn.Middleware()):
 app.WithMiddleware(flagsProvider.Middleware()),
 app.WithRoutes(flagStore.Routes(authn)),
 app.WithCommand("flags", flagStore.Command()),
 app.WithReadiness("flags", flagStore.Ready),
 app.WithShutdown(flagStore.Close),
`

const flagsWebSteps = `Next: check web/src/lib/session.svelte.ts: the browser root load reads GET /api/flags next to the session.
 The file is managed, so the module branch updates it. Do not add a server hook.
 Check that web/src/routes/+layout.svelte passes the Feature flags link (/admin/flags) to UserMenu for an operator (data.user.operator).
 Only an operator opens /admin/flags.
 The layout is a scaffold: review its merge on the module branch. See docs/build/flags.md.
`

const flagsTailSteps = `Next: run spinup db migrate up before starting the new binary.
Next: run spinup doctor and inspect the flags-drift and flags-wired checks.
`
