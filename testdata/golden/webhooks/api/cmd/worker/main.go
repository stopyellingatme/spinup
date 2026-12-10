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
	appwebhooks "example.com/todo/api/internal/webhooks"
	"github.com/stopyellingatme/spinup/kit/config"
	"github.com/stopyellingatme/spinup/kit/db"
	"github.com/stopyellingatme/spinup/kit/jobs"
	"github.com/stopyellingatme/spinup/kit/logx"
	"github.com/stopyellingatme/spinup/kit/telemetry"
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
	hooks, err := kitwebhooks.New(pool, hookBindings, append(hooksOptions, kitwebhooks.WithLogger(logger))...)
	if err != nil {
		return nil, err
	}
	hooks.Work(w)
	return w, nil
}
