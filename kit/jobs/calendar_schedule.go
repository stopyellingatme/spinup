package jobs

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"github.com/riverqueue/river/rivertype"
)

// calendarFanOutKind is the job kind of the kit that runs the fan-out of a
// schedule of [CalendarTenants]. Do not register a job of this kind.
const calendarFanOutKind = "jobs_calendar_fanout"

// fanOutTick is the interval of the tick of a schedule of [CalendarTenants].
// Each zone offset in use is a multiple of 15 minutes (ADR 0051 section 5.2).
const fanOutTick = 15 * time.Minute

// calendarStates is the state list of the unique key of a calendar job. It
// holds each state, so a cancelled or discarded job also stops a second insert
// (ADR 0051 section 4.4).
var calendarStates = []rivertype.JobState{
	rivertype.JobStateAvailable, rivertype.JobStateCancelled, rivertype.JobStateCompleted,
	rivertype.JobStateDiscarded, rivertype.JobStatePending, rivertype.JobStateRetryable,
	rivertype.JobStateRunning, rivertype.JobStateScheduled,
}

// calendarOpts returns the insert options of the job of one occurrence. The
// options of the caller come first. The run time and the unique key come last,
// so RunAt and UniqueByArgs of the caller have no effect (ADR 0051 sections 3.6 and 4.1).
func calendarOpts(occurrence time.Time, opts []InsertOption) *river.InsertOpts {
	o := &river.InsertOpts{}
	for _, opt := range opts {
		opt(o)
	}
	o.ScheduledAt = occurrence
	o.UniqueOpts = river.UniqueOpts{
		ByArgs:   true,
		ByPeriod: time.Minute,
		ByState:  calendarStates,
	}
	return o
}

// calendarSchedule is one schedule of [CalendarJob] or [CalendarTenants].
type calendarSchedule struct {
	// kind is the kind of the jobs of the app that the schedule makes.
	kind string
	// job is the River periodic job of the schedule.
	job *river.PeriodicJob
	// build is the constructor of the periodic job. It returns nil args when
	// no job is due.
	build func() (river.JobArgs, *river.InsertOpts)
}

// calendarTimer is the River schedule of a [Calendar]. River reads it with its
// own clock (ADR 0051 section 7.3).
type calendarTimer struct{ cal Calendar }

func (s calendarTimer) Next(t time.Time) time.Time { return s.cal.Next(t) }

// quarterTimer fires at each quarter of an hour in UTC.
type quarterTimer struct{}

func (quarterTimer) Next(t time.Time) time.Time { return t.Truncate(fanOutTick).Add(fanOutTick) }

// CalendarJob adds a schedule by the calendar: one job of kind T at each occurrence of cal.
// args gets the occurrence and returns the arguments of the job.
// Call it before Worker.Start. It panics after Start, on a zero cal, on a nil args,
// and on a second calendar schedule for the kind T.
//
// The job table gets at most one job for each occurrence, across restarts and
// with more than one worker. At each start of the leader the schedule inserts
// the last occurrence when no job of it exists and it is not older than
// [CatchUpLimit]. After a stop, only that last occurrence runs.
//
// The first start of a new schedule also inserts the last occurrence when it is
// not older than CatchUpLimit. A schedule Daily(8, 0) that starts at 10:00 runs
// one time at 10:00. An app that must not run late compares the occurrence in
// its arguments with the clock and returns.
//
// args runs in the leader, outside a transaction. It does no input or output.
// Put the occurrence into the arguments: the function of the job reads it from
// there, not from the scheduled time of the row, which River changes at each
// new try. Do not put the struct tag river:"unique" on a field of T: the call
// panics, because the key of a calendar job holds the full encoded arguments.
//
// RunAt and UniqueByArgs in opts have no effect: the schedule sets the run
// time and the unique key. Queue, Priority, and MaxAttempts work.
func CalendarJob[T Args](w *Worker, cal Calendar, args func(occurrence time.Time) T, opts ...InsertOption) {
	var zero T
	kind := zero.Kind()
	if cal.form == formNone {
		panic(fmt.Sprintf("jobs: CalendarJob(%q) needs a Calendar from jobs.Hourly, jobs.Daily, or jobs.Weekly", kind))
	}
	if args == nil {
		panic(fmt.Sprintf("jobs: CalendarJob(%q) needs an args function", kind))
	}
	checkUniqueTags("CalendarJob", kind, reflect.TypeFor[T]())
	opts = append([]InsertOption(nil), opts...)
	s := &calendarSchedule{kind: kind}
	s.build = func() (river.JobArgs, *river.InsertOpts) {
		now := w.now()
		occurrence := cal.Prev(now.Add(time.Second))
		if now.Sub(occurrence) > CatchUpLimit {
			return nil, nil
		}
		return args(occurrence), calendarOpts(occurrence, opts)
	}
	s.job = river.NewPeriodicJob(calendarTimer{cal}, s.build, &river.PeriodicJobOpts{ID: "calendar:" + kind, RunOnStart: true})
	w.mu.Lock()
	defer w.mu.Unlock()
	w.addCalendarLocked("CalendarJob", s)
}

// addCalendarLocked adds s to the schedule list of w. The caller holds w.mu.
func (w *Worker) addCalendarLocked(name string, s *calendarSchedule) {
	if w.started {
		panic(fmt.Sprintf("jobs: %s(%q) after Start: add every calendar schedule before Start", name, s.kind))
	}
	for _, c := range w.calendars {
		if c.kind == s.kind {
			panic(fmt.Sprintf("jobs: job kind %q has two calendar schedules", s.kind))
		}
	}
	w.calendars = append(w.calendars, s)
}

// checkUniqueTags panics when a field of t, at any depth, has the struct tag
// river:"unique" (ADR 0051 section 4.9). With such a tag River builds the key
// from the tagged fields only, and two occurrences or two tenants can share it.
func checkUniqueTags(name, kind string, t reflect.Type) {
	if field, ok := uniqueTagField(t, "", map[reflect.Type]bool{}); ok {
		panic(fmt.Sprintf("jobs: %s(%q): the field %s of the arguments has the struct tag river:\"unique\". "+
			"The key of a calendar job must hold the full encoded arguments. Remove the tag", name, kind, field))
	}
}

// uniqueTagField returns the path of the first field with the tag river:"unique".
// It follows each struct field, each embedded struct, each pointer, and the
// element type of each slice, array, and map. It visits each type one time.
func uniqueTagField(t reflect.Type, path string, seen map[reflect.Type]bool) (string, bool) {
	if t == nil || seen[t] {
		return "", false
	}
	seen[t] = true
	switch t.Kind() {
	case reflect.Pointer, reflect.Slice, reflect.Array, reflect.Map:
		return uniqueTagField(t.Elem(), path, seen)
	case reflect.Struct:
		for i := range t.NumField() {
			f := t.Field(i)
			name := f.Name
			if path != "" {
				name = path + "." + f.Name
			}
			if hasUniqueTag(f.Tag) {
				return name, true
			}
			if found, ok := uniqueTagField(f.Type, name, seen); ok {
				return found, true
			}
		}
	}
	return "", false
}

func hasUniqueTag(tag reflect.StructTag) bool {
	value, ok := tag.Lookup("river")
	if !ok {
		return false
	}
	for part := range strings.SplitSeq(value, ",") {
		if strings.TrimSpace(part) == "unique" {
			return true
		}
	}
	return false
}

// TenantZone is one tenant of a calendar fan-out with the IANA name of its time zone.
type TenantZone struct {
	TenantID int64
	Zone     string
}

// TenantZoneSource returns the tenants of a calendar fan-out, in ascending order of the tenant ID.
//
// The source runs in the transaction of the fan-out job. Its SQL lists
// tenants and has no tenant predicate, so mark the statement with the line
// -- spinup:tenant-scope resolver: <reason>.
type TenantZoneSource func(ctx context.Context, tx pgx.Tx) ([]TenantZone, error)

// AllTenantsIn returns the source of each row of the kit table tenants, each with the zone name zone.
// The auth module makes the table.
func AllTenantsIn(zone string) TenantZoneSource {
	return func(ctx context.Context, tx pgx.Tx) ([]TenantZone, error) {
		ids, err := AllTenants(ctx, tx)
		if err != nil {
			return nil, err
		}
		out := make([]TenantZone, len(ids))
		for i, id := range ids {
			out[i] = TenantZone{TenantID: id, Zone: zone}
		}
		return out, nil
	}
}

// calendarFanOutArgs are the arguments of the fan-out job of a schedule of
// [CalendarTenants]. Target is the kind of the tenant jobs. To is the end of
// the window of the fan-out, in RFC 3339 and UTC.
type calendarFanOutArgs struct {
	Target string `json:"kind"`
	To     string `json:"to"`
}

func (calendarFanOutArgs) Kind() string { return calendarFanOutKind }

// calendarTenantSchedule is the fan-out of one schedule of [CalendarTenants].
type calendarTenantSchedule struct {
	cal    Calendar
	source TenantZoneSource
	args   func(tenantID int64, occurrence time.Time) TenantArgs
	// check is the check of ADR 0051 section 4.10 for the type T.
	check func(args TenantArgs, tenantID int64) error
	opts  []InsertOption
}

// CalendarTenants adds a schedule by the calendar for each tenant of source: one job of kind T
// at each occurrence of cal in the zone of the tenant.
// cal has no zone. It panics on a cal with a zone, and in each case in which CalendarJob panics.
//
// At each quarter of an hour in UTC the leader inserts one job of the kit kind
// jobs_calendar_fanout. That job reads source in one transaction and inserts,
// for each tenant, the last due occurrence and the occurrence of the next
// quarter of an hour, then completes in the same transaction. A tenant gets at
// most one job for each occurrence. The rules of [CalendarJob] for the
// catch-up, for the options, and for the struct tag river:"unique" apply.
//
// A tenant whose zone name time.LoadLocation refuses, whose zone name is empty,
// or whose zone name is "Local" gets no job. The fan-out logs a warning with
// the tenant ID and the kind, and it goes on with the other tenants.
// A tenant that source returns for the first time after its occurrence gets
// no late job for that occurrence.
//
// args runs in the transaction of the fan-out. It does no input or output.
// The encoded arguments must hold the tenant: the fan-out decodes them and
// fails when Tenant() of the result is not the tenant of the insert. Register
// the function of T with [RegisterTenant].
func CalendarTenants[T TenantArgs](w *Worker, cal Calendar, source TenantZoneSource, args func(tenantID int64, occurrence time.Time) T, opts ...InsertOption) {
	var zero T
	kind := zero.Kind()
	if cal.form == formNone {
		panic(fmt.Sprintf("jobs: CalendarTenants(%q) needs a Calendar from jobs.Hourly, jobs.Daily, or jobs.Weekly", kind))
	}
	if cal.loc != nil {
		panic(fmt.Sprintf("jobs: CalendarTenants(%q) got a Calendar with a zone. Each tenant has its own zone, so remove the call of In", kind))
	}
	if source == nil || args == nil {
		panic(fmt.Sprintf("jobs: CalendarTenants(%q) needs a source and an args function", kind))
	}
	checkUniqueTags("CalendarTenants", kind, reflect.TypeFor[T]())
	opts = append([]InsertOption(nil), opts...)
	sched := &calendarTenantSchedule{
		cal:    cal,
		source: source,
		args:   func(id int64, occurrence time.Time) TenantArgs { return args(id, occurrence) },
		check:  checkEncodedTenant[T],
		opts:   opts,
	}
	s := &calendarSchedule{kind: kind}
	s.build = func() (river.JobArgs, *river.InsertOpts) {
		tick := w.now().Add(time.Second).Truncate(fanOutTick).UTC()
		to := tick.Add(fanOutTick).Format(time.RFC3339)
		return calendarFanOutArgs{Target: kind, To: to}, calendarOpts(tick, nil)
	}
	s.job = river.NewPeriodicJob(quarterTimer{}, s.build, &river.PeriodicJobOpts{ID: "calendar_tenants:" + kind, RunOnStart: true})

	w.mu.Lock()
	defer w.mu.Unlock()
	w.addCalendarLocked("CalendarTenants", s)
	if w.calendarTenants == nil {
		for _, k := range w.kinds {
			if k == calendarFanOutKind {
				panic(fmt.Sprintf("jobs: job kind %q is registered twice", calendarFanOutKind))
			}
		}
		w.calendarTenants = map[string]*calendarTenantSchedule{}
		w.kinds = append(w.kinds, calendarFanOutKind)
		river.AddWorker(w.workers, &calendarFanOutWorker{w: w})
	}
	w.calendarTenants[kind] = sched
}

// checkEncodedTenant encodes args as River does, decodes the result into a new
// T, and compares its tenant with tenantID (ADR 0051 section 4.10). So the
// unique key of the job holds the tenant, and the worker reads that tenant.
func checkEncodedTenant[T TenantArgs](args TenantArgs, tenantID int64) error {
	kind := args.Kind()
	fail := func(why string, err error) error {
		return &userError{
			what: fmt.Sprintf("jobs: fan out the %q jobs of a calendar schedule", kind),
			why:  why,
			try:  "give the tenant field of the arguments a JSON name, such as `json:\"tenant_id\"`, and do not use `json:\"-\"`",
			err:  err,
		}
	}
	encoded, err := json.Marshal(args)
	if err != nil {
		return fail("the arguments do not encode as JSON: "+err.Error(), err)
	}
	var decoded T
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		return fail("the encoded arguments do not decode: "+err.Error(), err)
	}
	if got := decoded.Tenant(); got != tenantID {
		return fail(fmt.Sprintf("the encoded arguments hold the tenant %d, and the job is for the tenant %d. "+
			"The unique key of a calendar job must hold the tenant", got, tenantID), nil)
	}
	return nil
}

// calendarFanOutWorker is the River worker of the kind jobs_calendar_fanout.
// It works on the *river.Job, so it can complete the job in its transaction.
type calendarFanOutWorker struct {
	river.WorkerDefaults[calendarFanOutArgs]
	w *Worker
}

func (f *calendarFanOutWorker) Work(ctx context.Context, job *river.Job[calendarFanOutArgs]) error {
	ctx = jobContext(ctx, calendarFanOutKind)
	w := f.w
	target := job.Args.Target
	w.mu.Lock()
	sched, ok := w.calendarTenants[target]
	client := &Client{river: w.client}
	after := w.afterFanOutCommit
	w.mu.Unlock()
	if !ok {
		return Cancel(&userError{
			what: "jobs: fan out the jobs of a calendar schedule",
			why:  fmt.Sprintf("the worker has no calendar schedule for the kind %q", target),
			try:  "add the schedule with jobs.CalendarTenants, or delete the old fan-out job",
		})
	}
	to, err := time.Parse(time.RFC3339, job.Args.To)
	if err != nil {
		return Cancel(&userError{
			what: fmt.Sprintf("jobs: fan out the %q jobs of a calendar schedule", target),
			why:  fmt.Sprintf("the argument to %q is not an RFC 3339 time", job.Args.To),
			try:  "delete the fan-out job. The next tick inserts a new one",
			err:  err,
		})
	}
	// The time of the run. It is not the tick, and it is not to (ADR 0051 section 5.3).
	now := w.now()

	tx, err := w.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("jobs: fan out the %q jobs: begin: %w", target, err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	lower, err := lowerLimit(ctx, client.river, tx, target)
	if err != nil {
		return err
	}
	zones, err := sched.source(ctx, tx)
	if err != nil {
		return err
	}
	inserts, err := sched.plan(ctx, w, target, zones, now, to, lower)
	if err != nil {
		return err
	}
	n, err := client.insertTenantJobs(ctx, tx, inserts)
	if err != nil {
		return err
	}
	if _, err := river.JobCompleteTx[*riverpgxv5.Driver](ctx, tx, job); err != nil {
		return fmt.Errorf("jobs: fan out the %q jobs: complete the fan-out job: %w", target, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("jobs: fan out the %q jobs: commit: %w", target, err)
	}
	w.cfg.logger.DebugContext(ctx, "jobs: calendar fan-out done", "kind", target, "jobs", n)
	if after != nil {
		return after()
	}
	return nil
}

// lowerLimit returns the to value of the newest completed fan-out job of the
// kind target, or the zero time when no such job exists (ADR 0051 section 6.2).
// It reads with the public list function of River, in tx.
func lowerLimit(ctx context.Context, rc *river.Client[pgx.Tx], tx pgx.Tx, target string) (time.Time, error) {
	params := river.NewJobListParams().
		Kinds(calendarFanOutKind).
		States(rivertype.JobStateCompleted).
		Where("args->>'kind' = @target", river.NamedArgs{"target": target}).
		OrderBy(river.JobListOrderByID, river.SortOrderDesc).
		First(1)
	res, err := rc.JobListTx(ctx, tx, params)
	if err != nil {
		return time.Time{}, fmt.Errorf("jobs: fan out the %q jobs: read the last completed fan-out job: %w", target, err)
	}
	if len(res.Jobs) == 0 {
		return time.Time{}, nil
	}
	var last calendarFanOutArgs
	if err := json.Unmarshal(res.Jobs[0].EncodedArgs, &last); err != nil {
		// An older lower limit only makes the window larger (ADR 0051 section 6.3).
		return time.Time{}, nil //nolint:nilerr // the zero time is a safe lower limit
	}
	at, err := time.Parse(time.RFC3339, last.To)
	if err != nil {
		return time.Time{}, nil //nolint:nilerr // the zero time is a safe lower limit
	}
	return at, nil
}

// plan returns the tenant jobs of one fan-out (ADR 0051 section 5.3, steps 3
// to 5). For each tenant it keeps the last due occurrence when it is after
// lower and not older than CatchUpLimit, and the occurrence of the window when
// it is after now.
func (s *calendarTenantSchedule) plan(ctx context.Context, w *Worker, target string, zones []TenantZone, now, to, lower time.Time) ([]tenantInsert, error) {
	locations := map[string]*time.Location{}
	// River 0.49.0 fails a batch that holds two rows with one unique key
	// (SQLSTATE 21000), so a tenant that the source repeats gets each
	// occurrence one time.
	type pair struct {
		tenant     int64
		occurrence time.Time
	}
	planned := map[pair]bool{}
	var out []tenantInsert
	for _, tz := range zones {
		loc, ok := locations[tz.Zone]
		if !ok {
			loc = loadTenantZone(tz.Zone)
			locations[tz.Zone] = loc
		}
		if loc == nil {
			// The zone text is input of a person, so it stays out of the log.
			w.cfg.logger.WarnContext(ctx, "jobs: skip a tenant of a calendar schedule: the time zone name of the tenant is not valid",
				"tenant_id", tz.TenantID, "kind", target, "try", "store an IANA time zone name for the tenant")
			continue
		}
		cal := s.cal.In(loc)
		var keep []time.Time
		if due := cal.Prev(now); due.After(lower) && now.Sub(due) <= CatchUpLimit {
			keep = append(keep, due)
		}
		if ahead := cal.Prev(to); ahead.After(now) {
			keep = append(keep, ahead)
		}
		for _, occurrence := range keep {
			if planned[pair{tz.TenantID, occurrence}] {
				continue
			}
			planned[pair{tz.TenantID, occurrence}] = true
			a := s.args(tz.TenantID, occurrence)
			if a == nil {
				return nil, &userError{
					what: fmt.Sprintf("jobs: fan out the %q jobs of a calendar schedule", target),
					why:  fmt.Sprintf("the args function returned nil for the tenant %d", tz.TenantID),
					try:  "return a job args value for each tenant",
				}
			}
			if err := s.check(a, tz.TenantID); err != nil {
				return nil, err
			}
			out = append(out, tenantInsert{args: a, opts: calendarOpts(occurrence, s.opts)})
		}
	}
	return out, nil
}

// loadTenantZone returns the zone of name, or nil for an empty name, for the
// name Local, and for a name that time.LoadLocation refuses (ADR 0051 section 5.6).
func loadTenantZone(name string) *time.Location {
	if name == "" || name == "Local" {
		return nil
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		return nil
	}
	return loc
}
