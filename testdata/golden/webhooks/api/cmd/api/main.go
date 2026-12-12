package main

import (
	"context"
	"errors"
	appwebhooks "example.com/todo/api/internal/webhooks"
	"fmt"
	kitwebhooks "github.com/stopyellingatme/spinup/kit/x/webhooks"
	"net/http"
	"os"
	"os/signal"
	"syscall"

	kitmigrations "example.com/todo/api/db/kit"
	"example.com/todo/api/db/migrations"
	"example.com/todo/api/internal/roles"
	"example.com/todo/api/internal/routes"
	"example.com/todo/api/internal/webdist"
	"example.com/todo/api/openapi"
	"github.com/stopyellingatme/spinup/kit/app"
	"github.com/stopyellingatme/spinup/kit/auth"
	"github.com/stopyellingatme/spinup/kit/config"
	"github.com/stopyellingatme/spinup/kit/db"
	"github.com/stopyellingatme/spinup/kit/jobs"
	"github.com/stopyellingatme/spinup/kit/telemetry"
	"github.com/stopyellingatme/spinup/kit/x/retention"
	"github.com/stopyellingatme/spinup/kit/x/tenants"
)

var version = "dev"

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() (err error) {
	var cfg config.Base
	if err := config.Load(&cfg); err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	shutdown, err := telemetry.Setup(ctx, telemetry.Options{ServiceName: "todo-api", ServiceVersion: version, Environment: cfg.Env})
	if err != nil {
		return err
	}
	defer func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
		defer cancel()
		err = errors.Join(err, shutdown(shutdownCtx))
	}()
	pool, err := db.Open(ctx, cfg.DatabaseURL, db.WithMaxConns(cfg.DatabaseMaxConns))
	if err != nil {
		return err
	}
	// The web app posts its form actions from PUBLIC_ORIGIN, so the CSRF check trusts it.
	var web struct {
		PublicOrigin string `env:"PUBLIC_ORIGIN" default:"http://localhost:5173"`
	}
	if err := config.Load(&web); err != nil {
		return err
	}
	authn, err := auth.New(pool,
		auth.WithRoles(roles.Set),
		auth.WithRegistration(auth.RegistrationMode(os.Getenv("AUTH_REGISTRATION"))),
		auth.WithSecureCookie(cfg.Env != "dev"),
		auth.WithTrustedOrigins(web.PublicOrigin),
	)
	if err != nil {
		return err
	}
	tenantRoutes, err := teamRoutes(authn)
	if err != nil {
		return err
	}
	// The webhooks module verifies each vendor request, stores the event one
	// time, and queues its job (ADR 0044). The worker runs the bindings.
	var hooksEnv kitwebhooks.Env
	if err := config.Load(&hooksEnv); err != nil {
		return err
	}
	// Only the server and the command webhooks need the external origin of the vendors.
	// A migration and each other command run with no valid origin (ADR 0044 section 8).
	hooksOptions, err := hooksEnv.Options(cfg, web.PublicOrigin)
	if err != nil && (len(os.Args) < 2 || os.Args[1] == "webhooks") {
		return err
	}
	jobsClient, err := jobs.New(pool)
	if err != nil {
		return err
	}
	// A module that adds a vendor source appends its binding to this list (ADR 0050 section 11.3).
	hookBindings := appwebhooks.Bindings()
	hooks, err := kitwebhooks.New(pool, hookBindings, append(hooksOptions, kitwebhooks.WithJobs(jobsClient))...)
	if err != nil {
		return err
	}
	tenantAdmin, err := tenants.New(pool)
	if err != nil {
		return err
	}
	reg := retention.New(pool, retention.WithMarker(func(ctx context.Context, tenantID int64, reason string) error {
		_, err := tenantAdmin.Mark(ctx, tenantID, reason, reason)
		if errors.Is(err, tenants.ErrNotActive) {
			return nil
		}
		return err
	}))
	tenantAdmin.Retention(reg)
	a := app.New(
		app.WithName("todo"),
		app.WithVersion(version),
		app.WithConfig(cfg),
		app.WithAPIDocs(openapi.FS),
		app.WithSPA(webdist.FS),
		app.WithRoutes(func(mux *http.ServeMux) { routes.Register(mux, routes.Deps{DB: pool}) }),
		app.WithMiddleware(authn.Middleware()),
		app.WithRoutes(authn.Routes),
		app.WithCommand("user", auth.UserCommand(authn)),
		app.WithRoutes(tenantRoutes),
		app.WithRoutes(tenantAdmin.Routes(authn)),
		app.WithRoutes(func(mux *http.ServeMux) { tenantAdmin.AdminRoutes(mux, authn) }),
		app.WithCommand("tenants", tenantAdmin.Command()),
		app.WithCommand("retention", reg.Command()),
		// A vendor route has no session and no API key check. The module checks the signature.
		app.WithPublicRoute(kitwebhooks.Pattern, hooks, app.PublicMaxBody(hooks.MaxBody()), app.PublicRateLimit("webhook")),
		app.WithRoutes(hooks.Routes(authn)),
		app.WithCommand("webhooks", hooks.Command()),
		app.WithReadiness("db", pool.Ping),
		app.WithCommand("migrate", db.MigrateCommand(migrations.FS, db.WithDatabaseURL(cfg.DatabaseURL), db.WithKitMigrations(kitmigrations.FS), db.WithHook(jobs.MigrationHook()))),
		app.WithCommand("jobs-migrate", jobs.MigrateCommand(jobs.WithMigrateDatabaseURL(cfg.DatabaseURL))),
		app.WithShutdown(func(context.Context) error { pool.Close(); return nil }),
		app.WithShutdown(authn.Close),
	)
	return a.Run(ctx, os.Args[1:])
}
