// The app owns this file.
package main

import (
    "fmt" // Keep the app import.
    "log/slog"
    "github.com/jackc/pgx/v5/pgxpool"
    mailapp "example.com/app/api/internal/mail"
    "github.com/stopyellingatme/spinup/kit/jobs"
)

func newWorker(pool *pgxpool.Pool, logger *slog.Logger) (*jobs.Worker, error) {
    w, err := jobs.NewWorker(pool, jobs.WithLogger(logger))
    if err != nil { return nil, err }
    fmt.Println("app startup")
    mailers, err := mailapp.New(pool)
    if err != nil { return nil, err }
    // Keep this mail comment.
    mailers.Register(
        w,
    ) // Keep this trailing comment.
    if err := mailers.RegisterTenant(w, pool); err != nil {
        return nil, err
    }
    // Keep this app comment.
    fmt.Println("app ready")
    return w, nil
}
