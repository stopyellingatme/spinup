// Package retention runs registered rules in batches under a lock for each rule.
// Call Check before Schedule. Where expressions are trusted SQL from the caller.
package retention

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Querier runs queries through a pool, a connection, or a transaction.
type Querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Action specifies how a rule processes an old row.
type Action int

const (
	// Delete deletes the row.
	Delete Action = iota + 1
	// Clear sets Rule.Columns to NULL and keeps the row.
	Clear
	// MarkTenants marks the tenant for removal through WithMarker.
	MarkTenants
)

func (a Action) String() string {
	switch a {
	case Delete:
		return "delete"
	case Clear:
		return "clear"
	case MarkTenants:
		return "mark_tenants"
	default:
		return "func"
	}
}

// Rule describes one retention policy. Use either the table form or Func.
type Rule struct {
	// Name is stable and unique. Its pattern is ^[a-z][a-z0-9_.]{0,63}$.
	Name string
	// Table names a table in the public schema.
	Table string
	// TimeColumn names a timestamptz or date column.
	TimeColumn string
	// Period is at least one hour.
	Period time.Duration
	Action Action
	// Columns names the columns that Clear sets to NULL.
	Columns []string
	// Where is trusted SQL code from the caller, never input from a user.
	// It is enclosed in parentheses and added with AND.
	// Parameters $1, $2, and $3 belong to the retention engine.
	Where string
	// TenantPeriod returns periods that replace the default for the specified tenants.
	// The table must have a bigint column named tenant_id.
	TenantPeriod func(ctx context.Context, q Querier) (map[int64]time.Duration, error)
	// Func processes one batch and returns its count. It must honor ctx and limit.
	// It must use before as its cut and apply its own audit settings for database writes.
	Func func(ctx context.Context, before time.Time, limit int) (int, error)
}

// Option configures a registry.
type Option func(*Registry)

// WithClock sets the clock for cuts and the budget. The default is time.Now.
func WithClock(now func() time.Time) Option { return func(r *Registry) { r.now = now } }

// WithBatch sets the batch size from 100 to 10000. The default is 1000.
func WithBatch(n int) Option { return func(r *Registry) { r.batch = n } }

// WithBudget sets the positive budget for one Run. The default is ten minutes.
// The budget stops new batches. The context can cancel an unfinished batch.
func WithBudget(d time.Duration) Option { return func(r *Registry) { r.budget = d } }

// WithMarker sets the function that marks an active tenant for removal.
// The reason is retention:<rule>. The marker must recheck the state atomically.
// The marker must use its own transaction. It can use the audit actor of ctx.
func WithMarker(m func(ctx context.Context, tenantID int64, reason string) error) Option {
	return func(r *Registry) { r.marker = m }
}

// WithLogger sets the logger. The default is slog.Default.
func WithLogger(l *slog.Logger) Option { return func(r *Registry) { r.logger = l } }

// Registry holds the rules of a program. Options do not change after New.
type Registry struct {
	pool      *pgxpool.Pool
	mu        sync.Mutex
	rules     []Rule
	scheduled bool
	now       func() time.Time
	batch     int
	budget    time.Duration
	marker    func(context.Context, int64, string) error
	logger    *slog.Logger
	metrics   counters
}

// New returns an empty registry. Invalid options panic with a Try line.
func New(pool *pgxpool.Pool, opts ...Option) *Registry {
	r := &Registry{pool: pool, now: time.Now, batch: 1000, budget: 10 * time.Minute, logger: slog.Default()}
	for _, opt := range opts {
		opt(r)
	}
	if r.batch < 100 || r.batch > 10000 || r.budget <= 0 || r.now == nil {
		panic("retention: cannot create a registry because an option is invalid\nTry: use a batch from 100 to 10000, a positive budget, and a clock")
	}
	if r.logger == nil {
		r.logger = slog.Default()
	}
	var err error
	r.metrics, err = newCounters()
	if err != nil {
		panic(failure("metrics", err))
	}
	return r
}

var namePattern = regexp.MustCompile(`^[a-z][a-z0-9_.]{0,63}$`)

// Add registers rules. Invalid rules, duplicate names, and calls after Schedule panic.
// For TenantPeriod and MarkTenants, Add checks an existing table for tenant_id.
// Check reports a missing table and repeats the catalog checks before execution.
func (r *Registry) Add(rules ...Rule) {
	r.mu.Lock()
	defer r.mu.Unlock()
	names := make(map[string]bool, len(r.rules)+len(rules))
	for _, v := range r.rules {
		names[v.Name] = true
	}
	for _, v := range rules {
		why := ""
		switch {
		case r.scheduled:
			why = "Add was called after Schedule"
		case !namePattern.MatchString(v.Name):
			why = "the name does not match ^[a-z][a-z0-9_.]{0,63}$"
		case names[v.Name]:
			why = "the name is already registered"
		case v.Period < time.Hour:
			why = "the period is less than one hour"
		case v.Func != nil && (v.Table != "" || v.TimeColumn != "" || v.Action != 0 || len(v.Columns) > 0 || v.Where != "" || v.TenantPeriod != nil):
			why = "the rule combines Func with the table form"
		case v.Func == nil && (v.Table == "" || v.TimeColumn == "" || v.Action < Delete || v.Action > MarkTenants):
			why = "the table form needs Table, TimeColumn, and a valid Action"
		case v.Action == Clear && len(v.Columns) == 0:
			why = "Clear has no columns"
		case v.Action == MarkTenants && r.marker == nil:
			why = "MarkTenants has no marker"
		}
		if why == "" && (v.TenantPeriod != nil || v.Action == MarkTenants) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			cols, err := r.catalog(ctx, r.pool, v.Table)
			cancel()
			switch {
			case err != nil:
				why = "cannot check tenant_id: " + err.Error()
			case len(cols) > 0 && cols["tenant_id"] == "":
				why = "the table has no tenant_id column"
			}
		}
		if why != "" {
			panic(fmt.Sprintf("retention: cannot add rule %q: %s\nTry: correct the rule before Add and Schedule", v.Name, why))
		}
		names[v.Name] = true
	}
	for _, v := range rules {
		v.Columns = slices.Clone(v.Columns)
		r.rules = append(r.rules, v)
	}
}

func (r *Registry) snapshot() []Rule {
	r.mu.Lock()
	defer r.mu.Unlock()
	rules := slices.Clone(r.rules)
	slices.SortFunc(rules, func(a, b Rule) int {
		if a.Name < b.Name {
			return -1
		}
		if a.Name > b.Name {
			return 1
		}
		return 0
	})
	return rules
}

// Check verifies each table, time column, Clear column, and required tenant column.
// Run repeats these checks before it constructs SQL for a rule.
func (r *Registry) Check(ctx context.Context) error {
	var errs []error
	for _, v := range r.snapshot() {
		if _, err := r.checkRule(ctx, r.pool, v); err != nil {
			errs = append(errs, failure(v.Name, err))
		}
	}
	return errors.Join(errs...)
}

func (r *Registry) catalog(ctx context.Context, q Querier, table string) (map[string]string, error) {
	if r.pool == nil {
		return nil, errors.New("the database pool is nil")
	}
	rows, err := q.Query(ctx, `SELECT a.attname, t.typname FROM pg_catalog.pg_attribute AS a
		JOIN pg_catalog.pg_class AS c ON c.oid = a.attrelid
		JOIN pg_catalog.pg_namespace AS n ON n.oid = c.relnamespace
		JOIN pg_catalog.pg_type AS t ON t.oid = a.atttypid
		WHERE n.nspname = 'public' AND c.relname = $1 AND c.relkind IN ('r', 'p')
		AND a.attnum > 0 AND NOT a.attisdropped`, table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cols := map[string]string{}
	for rows.Next() {
		var name, typ string
		if err := rows.Scan(&name, &typ); err != nil {
			return nil, err
		}
		cols[name] = typ
	}
	return cols, rows.Err()
}

func (r *Registry) checkRule(ctx context.Context, q Querier, v Rule) (bool, error) {
	if v.Func != nil {
		return false, nil
	}
	cols, err := r.catalog(ctx, q, v.Table)
	if err != nil {
		return false, err
	}
	if len(cols) == 0 {
		return false, fmt.Errorf("table public.%q does not exist", v.Table)
	}
	var errs []error
	if typ := cols[v.TimeColumn]; typ != "timestamptz" && typ != "date" {
		errs = append(errs, fmt.Errorf("column %q has type %q, expected timestamptz or date (an empty type means a missing column)", v.TimeColumn, typ))
	}
	for _, col := range v.Columns {
		if cols[col] == "" {
			errs = append(errs, fmt.Errorf("column %q does not exist", col))
		}
	}
	if v.TenantPeriod != nil || v.Action == MarkTenants {
		if cols["tenant_id"] != "int8" {
			errs = append(errs, errors.New("tenant_id must be a bigint column"))
		}
	}
	if v.Action == MarkTenants {
		tenants, err := r.catalog(ctx, q, "tenants")
		if err != nil {
			return false, err
		}
		if tenants["id"] != "int8" || tenants["state"] != "text" {
			errs = append(errs, errors.New("tenants needs the bigint column id and the text column state"))
		}
	}
	return cols[v.TimeColumn] == "date", errors.Join(errs...)
}

func failure(name string, err error) error {
	return fmt.Errorf("retention: rule %q failed: %w\nTry: check the rule, the database schema, and the connection, then retry", name, err)
}
