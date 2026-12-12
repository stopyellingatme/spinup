package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"github.com/riverqueue/river/rivertype"

	"github.com/stopyellingatme/spinup/kit/db"
)

// TenantArgs are the arguments of a job that works for one tenant.
//
// The usual arguments have a field TenantID with the JSON name tenant_id, and
// the method Tenant returns it:
//
//	type DigestArgs struct {
//		TenantID int64 `json:"tenant_id"`
//	}
//
//	func (DigestArgs) Kind() string    { return "send_digest" }
//	func (a DigestArgs) Tenant() int64 { return a.TenantID }
type TenantArgs interface {
	Args
	// Tenant returns the tenant ID of the job.
	Tenant() int64
}

// ErrNoTenant marks tenant arguments whose tenant ID is not positive.
var ErrNoTenant = errors.New("jobs: the job arguments hold no tenant")

// fanOutKind is the job kind of the kit that runs a fan-out of a schedule
// (see [PeriodicTenants]). Do not register a job of this kind.
const fanOutKind = "jobs_tenant_fanout"

// fanOutArgs are the arguments of the fan-out job. Target is the kind of the
// tenant jobs that the fan-out inserts.
type fanOutArgs struct {
	Target string `json:"kind"`
}

func (fanOutArgs) Kind() string { return fanOutKind }

// noTenantError returns the error for tenant arguments of kind with the tenant ID id.
func noTenantError(what, kind string, id int64) error {
	return &userError{
		what: fmt.Sprintf("jobs: %s a %q job", what, kind),
		why:  fmt.Sprintf("the tenant ID of the arguments is %d, and a tenant job needs a positive tenant ID", id),
		try:  "set the TenantID field of the job arguments to the ID of the tenant",
		err:  ErrNoTenant,
	}
}

// checkTenant refuses tenant arguments whose tenant ID is not positive (ADR 0047 section 1.3).
func checkTenant(args Args) error {
	ta, ok := args.(TenantArgs)
	if !ok {
		return nil
	}
	if id := ta.Tenant(); id <= 0 {
		return noTenantError("insert", args.Kind(), id)
	}
	return nil
}

// setTenantMetadata runs for each insert path, including the calendar schedules.
func setTenantMetadata(params *rivertype.JobInsertParams) error {
	args, ok := params.Args.(TenantArgs)
	if !ok {
		return nil
	}
	if err := checkTenant(args); err != nil {
		return err
	}
	metadata := map[string]json.RawMessage{}
	if len(params.Metadata) > 0 {
		if err := json.Unmarshal(params.Metadata, &metadata); err != nil {
			return &userError{what: "jobs: set the tenant metadata", why: err.Error(), try: "pass a JSON object as the job metadata", err: err}
		}
	}
	if metadata == nil {
		metadata = map[string]json.RawMessage{}
	}
	metadata["tenant_id"] = json.RawMessage(fmt.Sprintf("%d", args.Tenant()))
	encoded, err := json.Marshal(metadata)
	if err != nil {
		return insertError(args.Kind(), err)
	}
	params.Metadata = encoded
	return nil
}

// TenantOption changes the state check of [RegisterTenant].
type TenantOption func(*tenantConfig)

type tenantConfig struct{ anyState bool }

// AnyTenantState skips the state read before a tenant job runs.
// Use it for the job that removes a tenant.
func AnyTenantState() TenantOption {
	return func(c *tenantConfig) { c.anyState = true }
}

// RegisterTenant is Register for a tenant job. fn gets the tenant ID of the arguments.
// A job with no tenant is cancelled with ErrNoTenant.
// A job of a removing or missing tenant is cancelled with db.ErrTenantNotActive.
// A marked tenant can run jobs. [AnyTenantState] skips the state read.
//
// The context holds the audit actor of [Register] and no tenant.
// Put the tenant predicate with tenantID into each query of fn.
// It panics in the same cases as [Register].
func RegisterTenant[T TenantArgs](w *Worker, fn func(ctx context.Context, tenantID int64, job Job[T]) error, opts ...TenantOption) {
	cfg := tenantConfig{}
	for _, opt := range opts {
		opt(&cfg)
	}
	Register(w, func(ctx context.Context, job Job[T]) error {
		id := job.Args.Tenant()
		if id <= 0 {
			return Cancel(noTenantError("work", job.Args.Kind(), id))
		}
		if !cfg.anyState {
			var state string
			err := w.pool.QueryRow(ctx, `SELECT state FROM tenants WHERE id = $1`, id).Scan(&state)
			if errors.Is(err, pgx.ErrNoRows) || (err == nil && state == "removing") {
				return Cancel(&userError{what: "jobs: run the tenant job", why: fmt.Sprintf("tenant %d is gone or is removing", id), try: "cancel the removal of the tenant first.", err: db.ErrTenantNotActive})
			}
			if err != nil {
				return tenantsError(err)
			}
		}
		return fn(ctx, id, job)
	})
}

// TenantSource returns the IDs of the tenants of a fan-out, in ascending order.
type TenantSource func(ctx context.Context, tx pgx.Tx) ([]int64, error)

// AllTenants is the TenantSource of each active row of the kit table tenants.
// The auth module makes the table.
func AllTenants(ctx context.Context, tx pgx.Tx) ([]int64, error) {
	rows, err := tx.Query(ctx, `SELECT id FROM tenants WHERE state = 'active' ORDER BY id`)
	if err != nil {
		return nil, tenantsError(err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return nil, tenantsError(err)
	}
	return ids, nil
}

func tenantsError(err error) error {
	if isUndefinedTable(err) {
		return &userError{
			what: "jobs: read the tenants",
			why:  "the table tenants does not exist, and the auth module makes it",
			try:  "add the auth module with spinup module add auth, or pass a TenantSource of your own",
			err:  err,
		}
	}
	return &userError{what: "jobs: read the tenants", why: err.Error(), try: "check that the kit migrations of the auth module ran", err: err}
}

// FanOutTx inserts one job for each tenant of source, in tx. It returns the number of jobs that it inserted.
// A job that UniqueByArgs skipped does not count.
//
// The read of source and each insert run in tx: after the commit all jobs exist,
// or none. When source fails, FanOutTx inserts nothing and returns the error of source.
//
// Do not pass [UniqueByArgs] when args returns the same value for a tenant at
// each call. River also holds a completed job as a match for 24 hours, so the
// option then stops each later fan-out inside those 24 hours. To get at most one
// job for each tenant and each period, put the period into the arguments, for
// example the date, and then pass UniqueByArgs.
func (c *Client) FanOutTx(ctx context.Context, tx pgx.Tx, source TenantSource, args func(tenantID int64) TenantArgs, opts ...InsertOption) (int, error) {
	if tx == nil || source == nil || args == nil {
		return 0, &userError{what: "jobs: fan out the jobs", why: "the transaction, the source, or the args function is nil", try: "pass a pgx.Tx, a TenantSource such as jobs.AllTenants, and an args function"}
	}
	ids, err := source(ctx, tx)
	if err != nil {
		return 0, err
	}
	if len(ids) == 0 {
		return 0, nil
	}
	inserts := make([]tenantInsert, 0, len(ids))
	for _, id := range ids {
		a := args(id)
		if a == nil {
			return 0, &userError{what: "jobs: fan out the jobs", why: fmt.Sprintf("the args function returned nil for the tenant %d", id), try: "return a job args value for each tenant"}
		}
		inserts = append(inserts, tenantInsert{args: a, opts: insertOpts(opts)})
	}
	return c.insertTenantJobs(ctx, tx, inserts)
}

// tenantInsert is one tenant job of a fan-out with its insert options.
type tenantInsert struct {
	args TenantArgs
	opts *river.InsertOpts
}

// insertTenantJobs is the insert code of each fan-out: [Client.FanOutTx] and
// the fan-out of [CalendarTenants]. It refuses each job whose tenant ID is not
// positive (ADR 0047 section 1.3), inserts the jobs in tx, and returns the
// number of jobs that it inserted. A skipped duplicate does not count.
func (c *Client) insertTenantJobs(ctx context.Context, tx pgx.Tx, inserts []tenantInsert) (int, error) {
	if len(inserts) == 0 {
		return 0, nil
	}
	params := make([]river.InsertManyParams, 0, len(inserts))
	kind := ""
	for _, in := range inserts {
		kind = in.args.Kind()
		if err := checkTenant(in.args); err != nil {
			return 0, err
		}
		params = append(params, river.InsertManyParams{Args: in.args, InsertOpts: in.opts})
	}
	res, err := c.river.InsertManyTx(ctx, tx, params)
	if err != nil {
		return 0, insertError(kind, err)
	}
	n := 0
	for _, r := range res {
		if !r.UniqueSkippedAsDuplicate {
			n++
		}
	}
	return n, nil
}

// tenantSchedule is the fan-out of one schedule of [PeriodicTenants].
type tenantSchedule struct {
	source TenantSource
	args   func(tenantID int64) TenantArgs
	opts   []InsertOption
}

// PeriodicTenants adds a schedule that fans out at each interval: one job of kind T for each tenant of source.
// Call it before Worker.Start. It follows the rules of Worker.Periodic.
//
// At each interval the leader inserts one job of the kind jobs_tenant_fanout.
// That job reads source and inserts the tenant jobs with [Client.FanOutTx], and
// it completes in the same transaction. A failing source fails the fan-out job,
// River tries it again, and no tenant job exists. Register the function of T with
// [RegisterTenant]. A second schedule for the kind T panics.
//
// Do not pass [UniqueByArgs] when args returns the same value for a tenant at
// each interval. River also holds a completed job as a match for 24 hours, so
// the option then stops each later interval inside those 24 hours. To get at most
// one job for each tenant and each period, put the period into the arguments, for
// example the date, and then pass UniqueByArgs.
func PeriodicTenants[T TenantArgs](w *Worker, every time.Duration, source TenantSource, args func(tenantID int64) T, opts ...InsertOption) {
	addTenantSchedule(w, "PeriodicTenants", every, source, args, opts, false)
}

// PeriodicTenantsOnStart is PeriodicTenants, and it also fans out one time when the worker starts.
// It follows the rules of Worker.PeriodicOnStart.
//
// Each start of the leader fans out again, so the function of T must be safe to
// run twice. The rule of [PeriodicTenants] for [UniqueByArgs] applies.
func PeriodicTenantsOnStart[T TenantArgs](w *Worker, every time.Duration, source TenantSource, args func(tenantID int64) T, opts ...InsertOption) {
	addTenantSchedule(w, "PeriodicTenantsOnStart", every, source, args, opts, true)
}

func addTenantSchedule[T TenantArgs](w *Worker, name string, every time.Duration, source TenantSource, args func(tenantID int64) T, opts []InsertOption, onStart bool) {
	var zero T
	kind := zero.Kind()
	if source == nil || args == nil {
		panic(fmt.Sprintf("jobs: %s(%q) needs a source and an args function", name, kind))
	}
	w.mu.Lock()
	if w.started {
		w.mu.Unlock()
		panic(fmt.Sprintf("jobs: %s(%q) after Start: add every periodic job before Start", name, kind))
	}
	if _, dup := w.tenantSchedules[kind]; dup {
		w.mu.Unlock()
		panic(fmt.Sprintf("jobs: job kind %q has two tenant schedules", kind))
	}
	first := w.tenantSchedules == nil
	if first {
		for _, k := range w.kinds {
			if k == fanOutKind {
				w.mu.Unlock()
				panic(fmt.Sprintf("jobs: job kind %q is registered twice", fanOutKind))
			}
		}
		w.tenantSchedules = map[string]tenantSchedule{}
		w.kinds = append(w.kinds, fanOutKind)
		river.AddWorker(w.workers, &fanOutWorker{w: w})
	}
	w.tenantSchedules[kind] = tenantSchedule{
		source: source,
		args:   func(id int64) TenantArgs { return args(id) },
		opts:   append([]InsertOption(nil), opts...),
	}
	w.mu.Unlock()
	w.addPeriodic(name, every, fanOutArgs{Target: kind}, onStart)
}

// fanOutWorker is the River worker of the kind jobs_tenant_fanout. It works on
// the *river.Job, so it can complete the job in its transaction (ADR 0047 section 3.2).
type fanOutWorker struct {
	river.WorkerDefaults[fanOutArgs]
	w *Worker
}

func (f *fanOutWorker) Work(ctx context.Context, job *river.Job[fanOutArgs]) error {
	ctx = jobContext(ctx, fanOutKind)
	w := f.w
	w.mu.Lock()
	sched, ok := w.tenantSchedules[job.Args.Target]
	client := &Client{river: w.client}
	after := w.afterFanOutCommit
	w.mu.Unlock()
	if !ok {
		return Cancel(&userError{
			what: "jobs: fan out the jobs",
			why:  fmt.Sprintf("the worker has no tenant schedule for the kind %q", job.Args.Target),
			try:  "add the schedule with jobs.PeriodicTenants, or delete the old fan-out job",
		})
	}
	tx, err := w.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("jobs: fan out the %q jobs: begin: %w", job.Args.Target, err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	n, err := client.FanOutTx(ctx, tx, sched.source, sched.args, sched.opts...)
	if err != nil {
		return err
	}
	if _, err := river.JobCompleteTx[*riverpgxv5.Driver](ctx, tx, job); err != nil {
		return fmt.Errorf("jobs: fan out the %q jobs: complete the fan-out job: %w", job.Args.Target, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("jobs: fan out the %q jobs: commit: %w", job.Args.Target, err)
	}
	w.cfg.logger.DebugContext(ctx, "jobs: fan-out done", "kind", job.Args.Target, "jobs", n)
	if after != nil {
		return after()
	}
	return nil
}
