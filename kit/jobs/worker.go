package jobs

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"go.opentelemetry.io/otel/metric"

	"github.com/stopyellingatme/spinup/kit/audit"
)

// hardStopTimeout limits how long [Worker.Stop] waits for cancelled jobs
// after its context ends.
const hardStopTimeout = 5 * time.Second

// Worker works jobs. Run it in its own process (cmd/worker). Call [Register],
// [Worker.Periodic], and [CalendarJob] before [Worker.Start].
type Worker struct {
	pool    *pgxpool.Pool
	cfg     config
	workers *river.Workers
	kinds   []string

	mu           sync.Mutex
	periodic     []*river.PeriodicJob
	client       *river.Client[pgx.Tx]
	started      bool
	queueMetrics metric.Registration

	// tenantSchedules holds the fan-out of each tenant schedule, by the kind
	// of its tenant jobs (see PeriodicTenants).
	tenantSchedules map[string]tenantSchedule
	// afterFanOutCommit is a hook of the tests. The fan-out job runs it after its commit.
	afterFanOutCommit func() error

	// calendars is the schedule list of CalendarJob and CalendarTenants, in
	// the order of the calls.
	calendars []*calendarSchedule
	// calendarTenants holds the fan-out of each schedule of CalendarTenants,
	// by the kind of its tenant jobs.
	calendarTenants map[string]*calendarTenantSchedule
	// noCalendarTimers is a switch of the tests: Start then gives River no
	// calendar schedule, and only InsertDue inserts the jobs of the schedules.
	noCalendarTimers bool
	// inserter is the insert-only River client of InsertDue before Start.
	inserter *river.Client[pgx.Tx]
}

// WithClock sets the clock for calendar schedules and queue metrics. The default is time.Now.
// It is for tests.
//
// The clock changes what the constructors of the schedules and the fan-out of
// [CalendarTenants] read. It does not change when River fires: River uses its
// own clock for its timers and the clock of the database to start a job. So a
// test that runs the jobs uses a clock in the real past.
func WithClock(now func() time.Time) Option {
	return func(c *config) { c.clock = now }
}

// now reads the clock of the worker.
func (w *Worker) now() time.Time {
	if w.cfg.clock != nil {
		return w.cfg.clock()
	}
	return time.Now()
}

// InsertDue does what the leader does at a start, for each calendar schedule of w:
// it builds the job of each schedule with the clock of w and inserts it.
// It returns the number of jobs that it inserted. A skipped duplicate does not count.
// It is for tests, and it works before Start and after Start.
//
// For a schedule of [CalendarTenants] it inserts the fan-out job of the tick.
// A worker runs that job, and the job inserts the tenant jobs.
func (w *Worker) InsertDue(ctx context.Context) (int, error) {
	w.mu.Lock()
	schedules := append([]*calendarSchedule(nil), w.calendars...)
	rc := w.client
	if rc == nil {
		rc = w.inserter
	}
	if rc == nil && len(schedules) > 0 {
		c, err := river.NewClient(riverpgxv5.New(w.pool), w.cfg.river())
		if err != nil {
			w.mu.Unlock()
			return 0, &userError{what: "jobs: insert the due calendar jobs", why: err.Error(), try: "check the jobs options", err: err}
		}
		w.inserter, rc = c, c
	}
	w.mu.Unlock()
	n := 0
	for _, s := range schedules {
		args, opts := s.build()
		if args == nil {
			continue
		}
		res, err := rc.Insert(ctx, args, opts)
		if err != nil {
			return n, insertError(args.Kind(), err)
		}
		if !res.UniqueSkippedAsDuplicate {
			n++
		}
	}
	return n, nil
}

// NewWorker returns a worker on pool. It does not connect until
// [Worker.Start]. The River tables must exist (see [MigrationHook]).
func NewWorker(pool *pgxpool.Pool, opts ...Option) (*Worker, error) {
	if pool == nil {
		return nil, &userError{what: "jobs: create the worker", why: "the database pool is nil", try: "pass the pool from db.Open"}
	}
	cfg := newConfig(opts)
	for name, n := range cfg.queues {
		if name == "" || n < 1 {
			return nil, &userError{
				what: "jobs: create the worker",
				why:  fmt.Sprintf("queue %q has %d workers (want a name and at least 1 worker)", name, n),
				try:  `jobs.WithQueue("default", 10)`,
			}
		}
	}
	return &Worker{pool: pool, cfg: cfg, workers: river.NewWorkers()}, nil
}

// Register adds fn as the function that works jobs of the kind T. Call it
// before [Worker.Start]. It panics when the kind is already registered or
// the worker has started, because both are programming errors.
//
// The context of fn holds the audit actor audit.System("job", <kind>) (ADR 0025
// decision 4.9). A write through audit.InTx in the job gets this actor. A write
// through the pool directly is unattributed.
func Register[T Args](w *Worker, fn func(ctx context.Context, job Job[T]) error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	var zero T
	kind := zero.Kind()
	if w.started {
		panic(fmt.Sprintf("jobs: Register(%q) after Start: register every job before Start", kind))
	}
	for _, k := range w.kinds {
		if k == kind {
			panic(fmt.Sprintf("jobs: job kind %q is registered twice", kind))
		}
	}
	w.kinds = append(w.kinds, kind)
	work := func(ctx context.Context, j *river.Job[T]) error {
		return fn(jobContext(ctx, kind), Job[T]{ID: j.ID, Args: j.Args, Attempt: j.Attempt})
	}
	if _, ok := any(zero).(Timeouter); ok {
		river.AddWorker(w.workers, &timeoutWorker[T]{work: work})
		return
	}
	river.AddWorker(w.workers, river.WorkFunc(work))
}

// Timeouter is an optional interface of [Args]. Timeout returns the time limit
// of the jobs of the kind, and it replaces the [WithJobTimeout] default. Zero
// uses the default. A negative value means no limit.
type Timeouter interface {
	Timeout() time.Duration
}

// timeoutWorker is the River worker of a kind whose Args implement [Timeouter].
type timeoutWorker[T Args] struct {
	river.WorkerDefaults[T]
	work func(context.Context, *river.Job[T]) error
}

func (w *timeoutWorker[T]) Work(ctx context.Context, j *river.Job[T]) error {
	return w.work(ctx, j)
}

// Timeout returns the limit of the job for River: zero is the default, and a
// negative value is no limit.
func (w *timeoutWorker[T]) Timeout(j *river.Job[T]) time.Duration {
	t, ok := any(j.Args).(Timeouter)
	if !ok {
		return 0
	}
	d := t.Timeout()
	if d < 0 {
		return -1
	}
	return d
}

// Cancel wraps err so River cancels the job at once and never retries it, even
// when attempts remain. Return it from a job function when the input can never
// succeed. [errors.Is] and [errors.As] still find the cause. A nil err gives a
// generic message.
func Cancel(err error) error {
	if err == nil {
		err = errors.New("jobs: the job was cancelled and will not be retried")
	}
	return river.JobCancel(err)
}

// Snooze runs the job again after d. It does not use a River try.
// Return it from a job function.
func Snooze(d time.Duration) error { return river.JobSnooze(d) }

// Kinds returns the registered job kinds, sorted.
func (w *Worker) Kinds() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	kinds := append([]string(nil), w.kinds...)
	sort.Strings(kinds)
	return kinds
}

// Periodic inserts a job with args every interval while the worker runs.
// Only one worker process (the River leader) inserts periodic jobs, so more
// worker processes do not insert more jobs. Call it before [Worker.Start].
// It panics when the worker has started or every is not positive.
//
// River keeps the schedule in memory. Each worker start begins a new
// interval, so the first job comes one interval after the start. A worker
// that restarts more often than every interval never inserts the job. Use
// [Worker.PeriodicOnStart] for a long interval.
func (w *Worker) Periodic(every time.Duration, args Args) {
	w.addPeriodic("Periodic", every, args, false)
}

// PeriodicOnStart is like [Worker.Periodic], and it also inserts one job
// when the worker starts. After that, the job comes every interval. The
// leader inserts the start job, so a worker that joins a running leader does
// not insert one. Guard the job against a repeat run, because each restart
// of the leader inserts one more job.
func (w *Worker) PeriodicOnStart(every time.Duration, args Args) {
	w.addPeriodic("PeriodicOnStart", every, args, true)
}

func (w *Worker) addPeriodic(name string, every time.Duration, args Args, onStart bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.started {
		panic("jobs: " + name + " after Start: add every periodic job before Start")
	}
	if every <= 0 || args == nil {
		panic(fmt.Sprintf("jobs: %s needs a positive interval and args (got %s, %v)", name, every, args))
	}
	w.periodic = append(w.periodic, river.NewPeriodicJob(
		river.PeriodicInterval(every),
		func() (river.JobArgs, *river.InsertOpts) { return args, nil },
		&river.PeriodicJobOpts{RunOnStart: onStart},
	))
}

// Start starts working jobs in the background and returns. A worker with no
// registered job logs a warning and processes no jobs. Cancelling ctx does not
// stop the worker: call [Worker.Stop].
func (w *Worker) Start(ctx context.Context) (startErr error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.started {
		return &userError{what: "jobs: start the worker", why: "the worker has already started", try: "call Start once"}
	}
	w.started = true
	reg, err := w.observeQueues()
	if err != nil {
		return &userError{what: "jobs: register queue metrics", why: err.Error(), try: "check the OpenTelemetry meter provider", err: err}
	}
	w.queueMetrics = reg
	defer func() {
		if startErr != nil && reg != nil {
			_ = reg.Unregister()
			w.queueMetrics = nil
		}
	}()
	if len(w.kinds) == 0 {
		w.cfg.logger.WarnContext(ctx, "jobs: no job is registered, the worker processes no jobs", "try", "spinup g job <name>")
		return nil
	}
	rc := w.cfg.river()
	rc.Workers = w.workers
	rc.PeriodicJobs = append([]*river.PeriodicJob(nil), w.periodic...)
	if !w.noCalendarTimers {
		for _, s := range w.calendars {
			rc.PeriodicJobs = append(rc.PeriodicJobs, s.job)
		}
	}
	rc.Queues = map[string]river.QueueConfig{}
	for name, n := range w.cfg.queues {
		rc.Queues[name] = river.QueueConfig{MaxWorkers: n}
	}
	if len(rc.Queues) == 0 {
		rc.Queues[DefaultQueue] = river.QueueConfig{MaxWorkers: DefaultQueueWorkers}
	}
	client, err := river.NewClient(riverpgxv5.New(w.pool), rc)
	if err != nil {
		return &userError{what: "jobs: start the worker", why: err.Error(), try: "check the jobs options", err: err}
	}
	// Only Stop ends the worker, so a cancelled ctx never cuts a job short.
	if err := client.Start(context.WithoutCancel(ctx)); err != nil {
		try := "check DATABASE_URL and that PostgreSQL runs"
		if isUndefinedTable(err) {
			try = "run the River migrations: go run ./cmd/api migrate up"
		}
		return &userError{what: "jobs: start the worker", why: err.Error(), try: try, err: err}
	}
	w.client = client
	w.cfg.logger.InfoContext(ctx, "jobs: worker started", "kinds", w.kinds, "periodic", len(w.periodic), "calendar", len(w.calendars))
	return nil
}

// Stop stops the worker gracefully. It stops taking new jobs and waits for
// the running jobs until ctx ends. Then it cancels the jobs that still run
// and returns ctx's error. Stop on a worker that did not start does nothing.
func (w *Worker) Stop(ctx context.Context) error {
	w.mu.Lock()
	client := w.client
	w.mu.Unlock()
	defer w.stopQueueMetrics()
	if client == nil {
		return nil
	}
	err := client.Stop(ctx)
	if err == nil {
		w.cfg.logger.InfoContext(ctx, "jobs: worker stopped")
		return nil
	}
	if !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, context.Canceled) {
		return fmt.Errorf("jobs: stop the worker: %w", err)
	}
	hard, cancel := context.WithTimeout(context.WithoutCancel(ctx), hardStopTimeout)
	defer cancel()
	_ = client.StopAndCancel(hard)
	return &userError{
		what: "jobs: stop the worker",
		why:  "running jobs did not finish in time and were cancelled",
		try:  "give Stop a longer timeout, or make long jobs check ctx.Done()",
		err:  err,
	}
}

func (w *Worker) stopQueueMetrics() {
	w.mu.Lock()
	reg := w.queueMetrics
	w.queueMetrics = nil
	w.mu.Unlock()
	if reg != nil {
		_ = reg.Unregister()
	}
}

// jobContext returns the context of a job of kind: it holds the system actor of
// the audit trail. kit/audit does not import kit/jobs, so this import makes no
// cycle. The actor is only a context value: a job without the audit module
// does not use it.
func jobContext(ctx context.Context, kind string) context.Context {
	return audit.WithActor(ctx, audit.System(audit.SourceJob, kind))
}
