// Command worker runs the background jobs of the app.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/jackc/pgx/v5/pgxpool"

	jobsapp "example.com/todo/api/internal/jobs"
	appsms "example.com/todo/api/internal/sms"
	appwebhooks "example.com/todo/api/internal/webhooks"
	"github.com/stopyellingatme/spinup/kit/config"
	"github.com/stopyellingatme/spinup/kit/db"
	"github.com/stopyellingatme/spinup/kit/jobs"
	"github.com/stopyellingatme/spinup/kit/logx"
	"github.com/stopyellingatme/spinup/kit/telemetry"
	"github.com/stopyellingatme/spinup/kit/x/retention"
	kitsms "github.com/stopyellingatme/spinup/kit/x/sms"
	"github.com/stopyellingatme/spinup/kit/x/sms/twilio"
	"github.com/stopyellingatme/spinup/kit/x/tenants"
	kitwebhooks "github.com/stopyellingatme/spinup/kit/x/webhooks"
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
	shutdown, err := telemetry.Setup(ctx, telemetry.Options{ServiceName: "todo-worker", ServiceVersion: version, Environment: cfg.Env})
	if err != nil {
		return err
	}
	defer func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
		defer cancel()
		err = errors.Join(err, shutdown(shutdownCtx))
	}()
	level := slog.LevelInfo
	if err := level.UnmarshalText([]byte(cfg.LogLevel)); err != nil {
		level = slog.LevelInfo
	}
	logger := logx.New(os.Stderr, logx.Options{Level: level})
	if telemetry.Enabled() {
		logger = slog.New(telemetry.SlogHandler(logger.Handler()))
		slog.SetDefault(logger)
	}

	pool, err := db.Open(ctx, cfg.DatabaseURL, db.WithAppName("todo"+"-worker"), db.WithMaxConns(cfg.DatabaseMaxConns))
	if err != nil {
		return err
	}
	defer pool.Close()

	w, err := newWorker(pool, logger, cfg)
	if err != nil {
		return err
	}
	if err := w.Start(ctx); err != nil {
		return err
	}

	<-ctx.Done()
	logger.Info("worker: stopping", "timeout", cfg.ShutdownTimeout.String())
	stopCtx, cancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
	defer cancel()
	return w.Stop(stopCtx)
}

func newWorker(pool *pgxpool.Pool, logger *slog.Logger, cfg config.Base) (*jobs.Worker, error) {
	w, err := jobs.NewWorker(pool, jobs.WithLogger(logger))
	if err != nil {
		return nil, err
	}
	jobsapp.Register(w, jobsapp.Deps{DB: pool})
	// The worker builds the webhooks module from the same bindings as the API
	// (ADR 0044 section 4.7). It runs each event and the hourly upkeep.
	var hooksEnv kitwebhooks.Env
	if err := config.Load(&hooksEnv); err != nil {
		return nil, err
	}
	var hooksWeb struct {
		PublicOrigin string `env:"PUBLIC_ORIGIN" default:"http://localhost:5173"`
	}
	if err := config.Load(&hooksWeb); err != nil {
		return nil, err
	}
	hooksOptions, err := hooksEnv.Options(cfg, hooksWeb.PublicOrigin)
	if err != nil {
		return nil, err
	}
	// A module that adds a vendor source appends its binding to this list (ADR 0050 section 11.3).
	hookBindings := appwebhooks.Bindings()
	// The texts module runs the handler of each reply and the hourly upkeep
	// (ADR 0050). With no credential the worker still starts.
	var twilioEnv twilio.Env
	if err := config.Load(&twilioEnv); err != nil {
		return nil, err
	}
	var smsEnv kitsms.Env
	if err := config.Load(&smsEnv); err != nil {
		return nil, err
	}
	smsOptions, err := smsEnv.Options()
	if err != nil {
		return nil, err
	}
	var smsSender kitsms.Sender
	smsProvider, err := twilio.New(cfg, twilioEnv)
	switch {
	case errors.Is(err, kitsms.ErrNotConfigured):
		logger.Warn("sms: TWILIO_ACCOUNT_SID and TWILIO_AUTH_TOKEN are not set, so no text goes out and no reply arrives. Try: set both variables, then restart the API and the worker. Read https://raw.githubusercontent.com/stopyellingatme/spinup/main/docs/build/texts.md")
	case err != nil:
		return nil, err
	default:
		smsSender = smsProvider
		smsOptions = append(smsOptions, kitsms.WithReceiver(smsProvider))
		// The number side of the adapter lets the worker settle and release the number orders (ADR 0054).
		smsOptions = append(smsOptions, kitsms.WithNumbers(smsProvider))
	}
	smsSvc, err := kitsms.New(pool, smsSender, append(smsOptions, kitsms.WithLogger(logger))...)
	if err != nil {
		return nil, err
	}
	if smsSender != nil {
		// The API adds the same binding (ADR 0044 section 4.7).
		smsBinding, err := smsSvc.Binding(appsms.HandleInbound)
		if err != nil {
			return nil, err
		}
		hookBindings = append(hookBindings, smsBinding)
	}
	smsSvc.Work(w)
	hooks, err := kitwebhooks.New(pool, hookBindings, append(hooksOptions, kitwebhooks.WithLogger(logger))...)
	if err != nil {
		return nil, err
	}
	if smsSender != nil {
		// A bought number sends its replies to the receiver of the texts. The
		// address is the line that webhooks urls prints (ADR 0054 section 9.3).
		smsURL, err := hooks.URL("twilio_sms")
		if err == nil {
			err = smsSvc.UseInboundURL(smsURL)
		}
		if err != nil {
			logger.Warn("sms: the address for the replies to a bought number is not known, so BuyNumber refuses each purchase. Try: set WEBHOOK_ORIGIN to the external origin of the API, then restart the API and the worker. Read https://raw.githubusercontent.com/stopyellingatme/spinup/main/docs/build/texts.md", "error", err)
		}
	}
	hooks.Work(w)
	tenantAdmin, err := tenants.New(pool, tenants.WithLogger(logger))
	if err != nil {
		return nil, err
	}
	tenantAdmin.AddHook(tenants.Hook{Name: "sms.numbers", Order: 400, Run: func(ctx context.Context, tenantID int64) error {
		_, err := smsSvc.ReleaseTenantNumbers(ctx, tenantID)
		return err
	}})
	tenantAdmin.AddHook(tenants.Hook{Name: "sms.vendor", Order: 410, Run: func(ctx context.Context, tenantID int64) error {
		_, err := smsSvc.PurgeTenant(ctx, tenantID)
		return err
	}})
	reg := retention.New(pool, retention.WithMarker(func(ctx context.Context, tenantID int64, reason string) error {
		_, err := tenantAdmin.Mark(ctx, tenantID, reason, reason)
		if errors.Is(err, tenants.ErrNotActive) {
			return nil
		}
		return err
	}))
	tenantAdmin.Retention(reg)
	if err := reg.Check(context.Background()); err != nil {
		return nil, err
	}
	reg.Schedule(w, jobs.Daily(3, 30))
	tenantAdmin.Work(w)
	return w, nil
}
