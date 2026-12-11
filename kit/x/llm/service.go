package llm

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/stopyellingatme/spinup/kit/db"
	"github.com/stopyellingatme/spinup/kit/httpc"
)

const (
	// maxTries is the largest number of tries for one call (ADR 0053 section 5.2).
	maxTries = 3
	// maxRetryAfter is the longest wait that a 429 can ask for (section 5.3).
	maxRetryAfter = 30 * time.Second
	// defaultLimit and maxLimit bound LLM_MAX_TOKENS_PER_DAY (section 7.6).
	defaultLimit = 200000
	maxLimit     = 1000000000
	// The range of LLM_USAGE_RETENTION_DAYS (section 7.8). The lower limit keeps
	// the row of the current day, so a prune cannot reset a limit.
	defaultRetentionDays = 400
	minRetentionDays     = 30
	maxRetentionDays     = 3650
	// writeTimeout bounds each write after the call of the vendor.
	writeTimeout = 10 * time.Second
)

// Env holds the variables of the module. Load it with config.Load.
type Env struct {
	MaxTokensPerDay    int64 `env:"LLM_MAX_TOKENS_PER_DAY" default:"200000"`
	UsageRetentionDays int   `env:"LLM_USAGE_RETENTION_DAYS" default:"400"`
}

// Options checks the values and returns the options for them.
// No value switches the limit off.
func (e Env) Options() ([]Option, error) {
	if e.MaxTokensPerDay < 1 || e.MaxTokensPerDay > maxLimit {
		return nil, fmt.Errorf("llm: LLM_MAX_TOKENS_PER_DAY is outside the range 1 to %d.\nTry: set LLM_MAX_TOKENS_PER_DAY to a number from 1 to %d, or remove it for the default %d", maxLimit, maxLimit, defaultLimit)
	}
	if e.UsageRetentionDays < minRetentionDays || e.UsageRetentionDays > maxRetentionDays {
		return nil, fmt.Errorf("llm: LLM_USAGE_RETENTION_DAYS is outside the range %d to %d.\nTry: set LLM_USAGE_RETENTION_DAYS to a number of days from %d to %d, or remove it for the default %d",
			minRetentionDays, maxRetentionDays, minRetentionDays, maxRetentionDays, defaultRetentionDays)
	}
	limit, days := e.MaxTokensPerDay, e.UsageRetentionDays
	return []Option{
		func(s *Service) { s.limit = limit },
		func(s *Service) { s.retentionDays = days },
	}, nil
}

// Option configures the service.
type Option func(*Service)

// WithLogger sets the logger. The default is slog.Default.
func WithLogger(l *slog.Logger) Option { return func(s *Service) { s.log = l } }

// WithClock sets the clock of the UTC day and of the reservations. The default is time.Now.
func WithClock(now func() time.Time) Option { return func(s *Service) { s.now = now } }

// WithMaxInputBytes replaces the limit of 262,144 bytes for the sum of the request texts.
func WithMaxInputBytes(n int) Option { return func(s *Service) { s.maxInput = n } }

// WithTenantLimit replaces the limit of LLM_MAX_TOKENS_PER_DAY for a tenant.
// A result that is not positive, or an error, refuses the call.
func WithTenantLimit(fn func(ctx context.Context, tenantID int64) (int64, error)) Option {
	return func(s *Service) { s.tenantLimit = fn }
}

// Service runs text completions for tenants, with a use record and a daily
// token limit for each tenant. It is safe for concurrent use.
type Service struct {
	pool          *pgxpool.Pool
	p             Provider
	log           *slog.Logger
	now           func() time.Time
	maxInput      int
	limit         int64
	retentionDays int
	tenantLimit   func(ctx context.Context, tenantID int64) (int64, error)
	backoff       httpc.Backoff
	// wait is the wait between two tries. A test replaces it.
	wait func(ctx context.Context, d time.Duration) error
	// failSettle makes the write of step 4 fail. Only a test sets it.
	failSettle func() error
	// failAdmitCommit makes the commit of an admission fail after the commit is done. Only a test sets it.
	failAdmitCommit func() error
}

// New returns the service. p can be nil: each call then returns ErrNotConfigured.
func New(pool *pgxpool.Pool, p Provider, opts ...Option) (*Service, error) {
	if pool == nil {
		return nil, errors.New("llm: the service was not made, because the database pool is nil.\nTry: pass the pool from db.Open")
	}
	s := &Service{pool: pool, p: p, log: slog.Default(), now: time.Now, limit: defaultLimit, retentionDays: defaultRetentionDays, wait: httpc.Sleep}
	for _, opt := range opts {
		opt(s)
	}
	if s.log == nil {
		s.log = slog.Default()
	}
	if s.now == nil {
		s.now = time.Now
	}
	if s.maxInput < 0 {
		return nil, errors.New("llm: the service was not made, because the input limit of WithMaxInputBytes is negative.\nTry: pass a positive number of bytes, or remove the option for the default 262144")
	}
	return s, nil
}

var (
	errBadTenant  = errors.New("llm: the call was refused, because the tenant ID is not positive.\nTry: pass the ID of a row of tenants")
	errBadPurpose = errors.New("llm: the call was refused, because the purpose does not match ^[a-z][a-z0-9_]{0,31}$.\nTry: name the use in lower case, for example summary")
	errBadLimit   = errors.New("llm: the call was refused, because the function of WithTenantLimit returned a limit that is not positive.\nTry: return a positive number of tokens for each tenant")
)

// limitError is an error of the function of WithTenantLimit. Its text holds no
// text of that error, because the function can quote a value of the app.
type limitError struct{ err error }

func (e *limitError) Error() string {
	return "llm: the call was refused, because the function of WithTenantLimit returned an error.\nTry: check the function of WithTenantLimit and the store that it reads"
}
func (e *limitError) Unwrap() error { return e.err }

// neverError marks a request whose reserve is more than the limit of the tenant.
type neverError struct{ reserve, limit int64 }

func (e *neverError) Error() string {
	return fmt.Sprintf("llm: the request can never pass with this limit, because its reserve of %d tokens is more than the daily limit of %d tokens of the tenant.\n"+
		"Try: lower MaxOutputTokens or the request texts, or raise LLM_MAX_TOKENS_PER_DAY or the limit of WithTenantLimit", e.reserve, e.limit)
}
func (e *neverError) Unwrap() error { return ErrDailyLimit }

// reserveOf returns the reserve of one try (ADR 0053 section 7.6): the bytes of
// each text on the wire, 16 for each message, 64, and MaxOutputTokens.
func reserveOf(req Request) int64 {
	n := int64(len(req.System)) + 64 + int64(req.MaxOutputTokens)
	data := false
	for _, m := range req.Messages {
		n += 16
		for _, p := range m.Parts {
			if p.Data {
				data = true
				n += int64(len(RenderData(p.Label, p.Text)))
			} else {
				n += int64(len(p.Text))
			}
		}
	}
	if data {
		n += int64(len(DataRule))
	}
	return n
}

// Complete runs one completion for a tenant. purpose names the use, for example "summary".
// It matches ^[a-z][a-z0-9_]{0,31}$.
//
// Before each try, Complete reserves the largest token count of the try against
// the limit of the tenant for the UTC day, under a lock of the tenant, and the
// answer replaces the reserve with the real numbers. So the count of a day is
// never above the limit plus the number by which the real tokens of the tries
// were above their reserves (ADR 0053 section 7.10). A try whose answer did not
// arrive can still be billed by the vendor. Its reserve stays in the record as
// uncertain tokens and counts against the limit (section 5.5).
//
// Complete returns ErrNotConfigured when no provider exists.
// It returns ErrDailyLimit when the tenant reaches its limit.
// It wraps db.ErrTenantNotActive when the tenant is inactive or gone.
// A failed vendor call returns an *Error.
// The record and the log hold no text of the request or the answer.
func (s *Service) Complete(ctx context.Context, tenantID int64, purpose string, req Request) (Response, error) {
	// Step 1: the checks, the reserve, and the limit.
	if s.p == nil {
		return Response{}, ErrNotConfigured
	}
	if tenantID <= 0 {
		return Response{}, errBadTenant
	}
	if !labelPattern.MatchString(purpose) {
		return Response{}, errBadPurpose
	}
	if err := req.Validate(s.maxInput); err != nil {
		return Response{}, err
	}
	reserve := reserveOf(req)
	limit := s.limit
	if s.tenantLimit != nil {
		var err error
		if limit, err = s.tenantLimit(ctx, tenantID); err != nil {
			return Response{}, &limitError{err}
		}
		if limit <= 0 {
			return Response{}, errBadLimit
		}
	}
	if reserve > limit {
		return Response{}, &neverError{reserve: reserve, limit: limit}
	}
	c := &call{s: s, tenant: tenantID, purpose: purpose, provider: s.p.Name(), model: s.p.Model(), reserve: reserve, limit: limit, start: time.Now()}
	return c.run(ctx, req)
}

// call is the state of one call of Complete.
type call struct {
	s                        *Service
	tenant                   int64
	purpose, provider, model string
	reserve, limit           int64
	start                    time.Time
	// day is the UTC day of the last admission.
	day string
}

func (c *call) run(ctx context.Context, req Request) (Response, error) {
	var res *reservation
	var last *Error
	for try := 1; ; try++ {
		if res == nil {
			// Step 2: the admission.
			r, err := c.s.admit(ctx, c)
			if err != nil {
				if last == nil {
					return Response{}, err
				}
				if errors.Is(err, db.ErrTenantNotActive) {
					_, _ = c.fail(ctx, nil, last)
					return Response{}, err
				}
				// Step 5: other admission failures return the error of the last try.
				return c.fail(ctx, nil, last)
			}
			res, c.day = r, r.day
		} else if err := c.s.readmit(ctx, c.tenant); err != nil {
			_, _ = c.fail(ctx, res, last)
			return Response{}, err
		}
		// Step 3: one try. No lock and no transaction is open here.
		resp, err := c.try(ctx, res, req)
		if err == nil {
			// Step 4: a complete answer.
			return c.succeed(ctx, res, resp), nil
		}
		e, plain := asError(err, c.provider)
		last = e
		if e.Uncertain {
			// Step 5: charge the reserve. The next try gets a new admission.
			c.settle(ctx, res, c.model, usageDelta{uncertain: c.reserve}, "the charge of an uncertain try")
			res = nil
		}
		wait, again := c.next(try, e, plain)
		if !again {
			return c.fail(ctx, res, e)
		}
		// Step 6: a try that is not uncertain keeps its reservation.
		if err := c.s.wait(ctx, wait); err != nil {
			return c.fail(ctx, res, e)
		}
	}
}

// try calls the provider once. A panic of the provider settles the
// reservation first: it charges the reserve as uncertain tokens and adds one
// failure. Then the panic goes on to the caller.
func (c *call) try(ctx context.Context, res *reservation, req Request) (Response, error) {
	defer func() {
		if v := recover(); v != nil {
			c.settle(ctx, res, c.model, usageDelta{failures: 1, uncertain: c.reserve}, "the charge of a try that panicked")
			// The log line holds no panic value, because the value can quote the request.
			c.s.log.Error("llm: the provider panicked. The reserve of the try counts as uncertain tokens. Try: check the provider",
				slog.Int64("tenant_id", c.tenant), slog.String("provider", c.provider), slog.String("purpose", c.purpose))
			panic(v)
		}
	}()
	return c.s.p.Complete(ctx, req)
}

// asError returns the *Error of a try. An error of another type is of the kind
// network with Uncertain true, and plain reports it (ADR 0053 section 6.3).
func asError(err error, provider string) (*Error, bool) {
	var e *Error
	if errors.As(err, &e) {
		return e, false
	}
	return &Error{Provider: provider, Kind: KindNetwork, Uncertain: true}, true
}

// next returns the wait before a new try, and false when no new try follows (ADR 0053 sections 5.2 and 5.3).
func (c *call) next(try int, e *Error, plain bool) (time.Duration, bool) {
	if try >= maxTries || plain {
		return 0, false
	}
	switch e.Kind {
	case KindNetwork, KindRateLimit, KindOverloaded:
	default:
		return 0, false
	}
	if e.RetryAfter > 0 {
		if e.RetryAfter > maxRetryAfter {
			return 0, false
		}
		return e.RetryAfter, true
	}
	return c.s.backoff.Wait(try), true
}

// succeed writes the real numbers of an answer (step 4). A failed write does
// not lose the answer: the reservation stays and counts (ADR 0053 section 7.2).
func (c *call) succeed(ctx context.Context, res *reservation, resp Response) Response {
	var err error
	if c.s.failSettle != nil {
		err = c.s.failSettle()
	}
	if err == nil {
		err = c.s.settle(ctx, c, res, resp.Model, usageDelta{requests: 1, input: resp.InputTokens, output: resp.OutputTokens})
	}
	if err != nil {
		c.s.log.Error("llm: the use record of an answer was not written. The reservation stays and counts for the day. Try: check the database",
			slog.Int64("tenant_id", c.tenant), slog.Int64("input_tokens", resp.InputTokens), slog.Int64("output_tokens", resp.OutputTokens), slog.String("error", err.Error()))
	}
	c.logCall(slog.LevelInfo, resp.Model, nil, resp)
	return resp
}

// fail ends a call with an error (steps 6 and 7): it deletes a reservation that
// stays and adds one failure.
func (c *call) fail(ctx context.Context, res *reservation, e *Error) (Response, error) {
	c.settle(ctx, res, c.model, usageDelta{failures: 1}, "the failure of a call")
	c.logCall(slog.LevelWarn, c.model, e, Response{})
	return Response{}, e
}

// settle writes a delta and logs a failed write. what names the write in the log.
func (c *call) settle(ctx context.Context, res *reservation, model string, d usageDelta, what string) {
	if err := c.s.settle(ctx, c, res, model, d); err != nil {
		c.s.log.Error("llm: the use record was not written: "+what+". Try: check the database",
			slog.Int64("tenant_id", c.tenant), slog.Int64("uncertain_tokens", d.uncertain), slog.Int64("failures", d.failures), slog.String("error", err.Error()))
	}
}

// logCall writes the one log line of a call with the fields of ADR 0053 section 8.2.
func (c *call) logCall(level slog.Level, model string, e *Error, resp Response) {
	var kind, requestID string
	var status int
	if e != nil {
		kind, status, requestID = string(e.Kind), e.Status, e.RequestID
	} else {
		requestID = resp.RequestID
	}
	c.s.log.LogAttrs(context.Background(), level, "llm: call",
		slog.Int64("tenant_id", c.tenant),
		slog.String("purpose", c.purpose),
		slog.String("provider", c.provider),
		slog.String("model", model),
		slog.String("kind", kind),
		slog.Int("status", status),
		slog.String("request_id", requestID),
		slog.Int64("input_tokens", resp.InputTokens),
		slog.Int64("output_tokens", resp.OutputTokens),
		slog.String("stop", string(resp.Stop)),
		slog.Duration("duration", time.Since(c.start)),
	)
}

// writeContext keeps the values of ctx and drops its cancel, so a call that the
// caller cancelled still writes its record.
func writeContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), writeTimeout)
}
