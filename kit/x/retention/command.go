package retention

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/stopyellingatme/spinup/kit/jobs"
)

type runArgs struct {
	At time.Time `json:"at"`
}

func (runArgs) Kind() string           { return "retention.run" }
func (runArgs) Timeout() time.Duration { return time.Hour }

// Schedule registers retention.run and its calendar schedule. Call it before Worker.Start.
// Add panics after this call. The job has a time limit of one hour.
func (r *Registry) Schedule(w *jobs.Worker, cal jobs.Calendar) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.scheduled {
		panic("retention: cannot schedule retention.run twice\nTry: call Schedule once before Worker.Start")
	}
	jobs.Register(w, func(ctx context.Context, _ jobs.Job[runArgs]) error {
		_, err := r.Run(ctx)
		return err
	})
	jobs.CalendarJob(w, cal, func(at time.Time) runArgs { return runArgs{At: at} })
	r.scheduled = true
}

// Command returns the app command retention with the actions list and run.
// Register it with app.WithCommand("retention", r.Command()).
func (r *Registry) Command() func(ctx context.Context, args []string) error {
	return func(ctx context.Context, args []string) error { return r.command(ctx, args, os.Stdout) }
}

func (r *Registry) command(ctx context.Context, args []string, out io.Writer) error {
	if len(args) != 1 || (args[0] != "list" && args[0] != "run") {
		return errors.New("retention: cannot run the command because it needs one action\nTry: retention list | retention run")
	}
	if args[0] == "list" {
		return r.list(ctx, out)
	}
	counts, runErr := r.Run(ctx)
	for _, v := range r.snapshot() {
		if _, err := fmt.Fprintf(out, "%s\t%d\n", v.Name, counts[v.Name]); err != nil {
			return errors.Join(runErr, outputError(err))
		}
	}
	return runErr
}

func (r *Registry) list(ctx context.Context, out io.Writer) error {
	if r.pool == nil {
		return failure("list", errors.New("the database pool is nil"))
	}
	rules := r.snapshot()
	names := map[string]bool{}
	var buf strings.Builder
	w := tabwriter.NewWriter(&buf, 0, 4, 2, ' ', 0)
	_, _ = fmt.Fprintln(w, "RULE\tTABLE\tTIME COLUMN\tPERIOD\tACTION")
	for _, v := range rules {
		names[v.Table] = true
		_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", v.Name, v.Table, v.TimeColumn, v.Period, v.Action)
	}
	_ = w.Flush()
	buf.WriteString("\nTables with tenant data and no retention rule\n")
	rows, err := r.pool.Query(ctx, `SELECT c.relname FROM pg_catalog.pg_class AS c
		JOIN pg_catalog.pg_namespace AS n ON n.oid = c.relnamespace
		JOIN pg_catalog.pg_attribute AS a ON a.attrelid = c.oid
		WHERE n.nspname = 'public' AND c.relkind IN ('r', 'p')
		AND a.attname = 'tenant_id' AND a.attnum > 0 AND NOT a.attisdropped ORDER BY c.relname`)
	if err != nil {
		return failure("list", err)
	}
	defer rows.Close()
	for rows.Next() {
		var table string
		if err := rows.Scan(&table); err != nil {
			return failure("list", err)
		}
		if !names[table] {
			fmt.Fprintln(&buf, table)
		}
	}
	if err := rows.Err(); err != nil {
		return failure("list", err)
	}
	if _, err := io.WriteString(out, buf.String()); err != nil {
		return outputError(err)
	}
	return nil
}

func outputError(err error) error {
	return fmt.Errorf("retention: cannot write the command output: %w\nTry: check standard output, then retry", err)
}
