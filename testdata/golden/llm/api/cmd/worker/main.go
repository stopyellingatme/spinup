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
	appllm "example.com/todo/api/internal/llm"
	"github.com/stopyellingatme/spinup/kit/config"
	"github.com/stopyellingatme/spinup/kit/db"
	"github.com/stopyellingatme/spinup/kit/jobs"
	"github.com/stopyellingatme/spinup/kit/logx"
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
	// The language model client of the app (ADR 0053). Pass llmSvc to the jobs
	// of the app in jobsapp.Deps. With no key the worker still starts, and each
	// model call returns ErrNotConfigured. The daily job llm.prune deletes old use rows.
	llmSvc, err := appllm.New(pool, cfg)
	if err != nil {
		return nil, err
	}
	llmSvc.Work(w)
	jobsapp.Register(w, jobsapp.Deps{DB: pool})
	tenantAdmin, err := tenants.New(pool, tenants.WithLogger(logger))
	if err != nil {
		return nil, err
	}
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
