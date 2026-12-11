package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	appapikeys "example.com/todo/api/internal/apikeys"
	appbilling "example.com/todo/api/internal/billing"
	"github.com/stopyellingatme/spinup/kit/x/apikeys"
	kitbilling "github.com/stopyellingatme/spinup/kit/x/billing"
	"github.com/stopyellingatme/spinup/kit/x/billing/stripe"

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
	var apikeysEnv struct {
		Flush time.Duration `env:"APIKEYS_FLUSH" default:"5s"`
	}
	if err := config.Load(&apikeysEnv); err != nil {
		return err
	}
	keyStore, err := apikeys.NewStore(pool, appapikeys.Config,
		apikeys.WithSessionOnly("/api/admin/tenants", "/api/admin/entry/", "/api/tenant/delete", "/api/tenant/exports", kitbilling.SessionPrefix),
	)
	if err != nil {
		return err
	}
	if err := keyStore.Start(ctx, apikeysEnv.Flush); err != nil {
		return err
	}
	authn, err := auth.New(pool,
		auth.WithRoles(roles.Set),
		auth.WithBearer(keyStore),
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
	// Without STRIPE_SECRET_KEY the app still starts (and migrates). Then the
	// billing routes that need Stripe answer 503 (ADR 0032).
	var billingEnv struct {
		SecretKey     string `env:"STRIPE_SECRET_KEY"`
		WebhookSecret string `env:"STRIPE_WEBHOOK_SECRET"`
		APIBase       string `env:"STRIPE_API_BASE"`
	}
	if err := config.Load(&billingEnv); err != nil {
		return err
	}
	var stripeClient *stripe.Client
	if billingEnv.SecretKey != "" {
		var stripeOptions []stripe.Option
		if billingEnv.APIBase != "" {
			stripeOptions = append(stripeOptions, stripe.WithBaseURL(billingEnv.APIBase))
		}
		stripeClient, err = stripe.New(billingEnv.SecretKey, stripeOptions...)
		if err != nil {
			return err
		}
	} else {
		slog.Warn("billing: STRIPE_SECRET_KEY is not set, so the billing routes answer 503. Try: set STRIPE_SECRET_KEY and STRIPE_WEBHOOK_SECRET, then restart the API and the worker.")
	}
	jobsClient, err := jobs.New(pool)
	if err != nil {
		return err
	}
	billingSvc, err := kitbilling.New(pool, appbilling.Config, stripeClient,
		kitbilling.WithJobs(jobsClient),
		kitbilling.WithPublicOrigin(web.PublicOrigin),
		kitbilling.WithWebhookSecrets(billingEnv.WebhookSecret),
		kitbilling.WithLogger(slog.Default()),
		kitbilling.WithAPIKeys(keyStore),
	)
	if err != nil {
		return err
	}
	// The handlers of the app for billing events (ADR 0052 part 4). The worker calls it too.
	appbilling.Hooks(billingSvc)
	tenantAdmin, err := tenants.New(pool,
		tenants.WithMarkCheck(func(ctx context.Context, q tenants.Querier, tenantID int64) error {
			return billingSvc.DeleteCheck(ctx, q, tenantID)
		}),
		tenants.WithPlans(func(ctx context.Context, q tenants.Querier, ids []int64) (map[int64]string, error) {
			return billingSvc.TenantPlans(ctx, q, ids)
		}),
	)
	if err != nil {
		return err
	}
	tenantAdmin.AddHook(tenants.Hook{Name: "billing.customer", Order: 100, Run: billingSvc.RemoveTenant})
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
		app.WithMiddleware(keyStore.Middleware()),
		app.WithRoutes(authn.Routes),
		app.WithCommand("user", auth.UserCommand(authn)),
		app.WithRoutes(tenantRoutes),
		app.WithRoutes(tenantAdmin.Routes(authn)),
		app.WithRoutes(func(mux *http.ServeMux) { tenantAdmin.AdminRoutes(mux, authn) }),
		app.WithCommand("tenants", tenantAdmin.Command()),
		app.WithCommand("retention", reg.Command()),
		app.WithRoutes(keyStore.Routes(authn)),
		app.WithCommand("apikeys", keyStore.Command()),
		app.WithReadiness("apikeys", keyStore.Ready),
		app.WithRoutes(billingSvc.Routes(authn)),
		app.WithCommand("billing", billingSvc.Command()),
		app.WithReadiness("db", pool.Ping),
		app.WithCommand("migrate", db.MigrateCommand(migrations.FS, db.WithDatabaseURL(cfg.DatabaseURL), db.WithKitMigrations(kitmigrations.FS), db.WithHook(jobs.MigrationHook()))),
		app.WithCommand("jobs-migrate", jobs.MigrateCommand(jobs.WithMigrateDatabaseURL(cfg.DatabaseURL))),
		app.WithShutdown(func(context.Context) error { pool.Close(); return nil }),
		app.WithShutdown(authn.Close),
		app.WithShutdown(keyStore.Close),
	)
	return a.Run(ctx, os.Args[1:])
}
