package main

import (
	"context"
	"errors"
	appconnect "example.com/todo/api/internal/connect"
	"fmt"
	"github.com/stopyellingatme/spinup/kit/crypt"
	kitconnect "github.com/stopyellingatme/spinup/kit/x/connect"
	"log/slog"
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
	"github.com/stopyellingatme/spinup/kit/telemetry"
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
	// The connect module keeps the tokens of outside accounts, sealed with the
	// data keys (ADR 0049). With no key outside dev the app still starts, and the
	// connect routes answer 503 (ADR 0048 section 6.2).
	var cryptEnv crypt.Env
	if err := config.Load(&cryptEnv); err != nil {
		return err
	}
	keys, err := crypt.Load(cfg, cryptEnv)
	if errors.Is(err, crypt.ErrNoKeys) {
		slog.Warn("crypt: DATA_KEYS is not set, so no secret can be sealed and the connect routes answer 503. Try: set DATA_KEYS with spinup secrets (openssl rand -base64 32 prints a key), then restart the API.")
	} else if err != nil {
		return err
	}
	// Declare the providers in api/internal/connect/connect.go.
	connectProviders, err := appconnect.Providers(cfg)
	if err != nil {
		return err
	}
	connectSvc, err := kitconnect.New(pool, keys, connectProviders,
		kitconnect.WithPublicOrigin(web.PublicOrigin),
		kitconnect.WithRoles(roles.Set),
		kitconnect.WithLogger(slog.Default()),
	)
	if err != nil {
		return err
	}
	tenantAdmin, err := tenants.New(pool)
	if err != nil {
		return err
	}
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
		app.WithRoutes(func(mux *http.ServeMux) {
			// With no worker, expose only the operator list.
			tenantMux := http.NewServeMux()
			tenantAdmin.AdminRoutes(tenantMux, authn)
			mux.Handle("GET /api/admin/tenants", tenantMux)
		}),
		// The connect routes need a session. Never mount them with app.WithPublicRoute.
		app.WithRoutes(connectSvc.Routes(authn)),
		app.WithCommand("crypt", crypt.Command(keys, connectSvc.Rotator())),
		app.WithReadiness("db", pool.Ping),
		app.WithCommand("migrate", db.MigrateCommand(migrations.FS, db.WithDatabaseURL(cfg.DatabaseURL), db.WithKitMigrations(kitmigrations.FS))),
		app.WithShutdown(func(context.Context) error { pool.Close(); return nil }),
		app.WithShutdown(authn.Close),
	)
	return a.Run(ctx, os.Args[1:])
}
