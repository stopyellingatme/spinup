package webhooks

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/stopyellingatme/spinup/kit/jobs"
	"github.com/stopyellingatme/spinup/kit/x/webhooks/internal/runhook"
)

// Pattern is the pattern of the public route.
const Pattern = "POST /api/webhooks/{source}"

// The limits of the module (ADR 0044 sections 7.5 and 12).
const (
	defaultMaxBody     = 1 << 20
	minMaxBody         = 1024
	maxMaxBody         = 16 << 20
	defaultMaxAttempts = 8
	maxMaxAttempts     = 10
	maxTypeBytes       = 100
	maxKeyBytes        = 200
	maxTextBytes       = 200
)

var (
	namePattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)
	codePattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)
)

// Request is one vendor request after the body limit.
type Request struct {
	// Header holds the request headers.
	Header http.Header
	// Body holds the raw body bytes, exactly as they arrived.
	Body []byte
	// Now is the time of the check. Tests set it.
	Now time.Time
	// URL is the public address of the request, as the vendor called it: the external origin,
	// the path, and the query. It is empty in a module with no origin.
	URL string
}

// Meta names one event.
type Meta struct {
	// Type is the event name of the vendor, for example "call_ended". At most 100 bytes.
	Type string
	// Key is unique for one event of the source. At most 200 bytes.
	Key string
}

// Source is the vendor part of one webhook endpoint.
type Source interface {
	// Name is the path segment of the route and the value of the column source.
	// It matches ^[a-z][a-z0-9_]{0,31}$.
	Name() string
	// Verify checks the signature of the request. It returns ErrSignature when the check fails.
	// It makes no database call and no network call.
	Verify(req Request) error
	// Meta reads the event type and the event key from a verified body.
	Meta(body []byte) (Meta, error)
}

// ErrSignature marks a request whose signature is missing, wrong, or too old.
var ErrSignature = errors.New("webhooks: the signature is not valid")

// Event is one stored event.
type Event struct {
	ID     int64
	Source string
	Type   string
	Key    string
	// TenantID is 0 in the resolver, and 0 for an event that belongs to no tenant.
	TenantID int64
	// Payload is the raw body.
	Payload    []byte
	ReceivedAt time.Time
	// Attempt is the number of this try. The first try is 1.
	Attempt int
}

// Resolver finds the tenant of one event from its payload. It reads with tx.
// It returns 0 and no error for an event that belongs to no tenant.
// It returns ErrUnresolved when the event names an object that the app does not know.
//
// A resolver query finds a tenant by a vendor ID, so it has no tenant
// predicate. In the sqlc files of the app that statement carries the
// annotation "-- spinup:tenant-scope resolver: <reason>" (ADR 0043 section 8.3,
// ADR 0044 section 4.4).
type Resolver func(ctx context.Context, tx pgx.Tx, ev Event) (tenantID int64, err error)

// Handler works one event. It writes with tx. The commit of tx also marks the event as done.
// Return ErrUnresolved to refuse an event permanently and cancel its job.
// A handler query carries the tenant predicate with ev.TenantID. Events of one
// source can arrive out of order, so write with an upsert, and never overwrite a
// later state with an earlier one.
type Handler func(ctx context.Context, tx pgx.Tx, ev Event) error

// ErrUnresolved marks an event whose tenant the app cannot find.
var ErrUnresolved = errors.New("webhooks: the tenant of the event is not known")

// Fail returns an error with a code and a text that the module stores with the event and writes to the log (5.5).
// code matches ^[a-z][a-z0-9_]{0,63}$. text is cut to 200 bytes.
// The author of the resolver or the handler promises that neither holds a secret or a part of the payload.
// The text of cause is never stored and never logged. errors.Is and errors.As reach cause.
func Fail(code, text string, cause error) error {
	return &failError{code: code, text: cut(text, maxTextBytes), cause: cause}
}

// failError is the error of Fail. Its text holds the code and the text, never the cause.
type failError struct {
	code, text string
	cause      error
}

func (e *failError) Error() string { return "webhooks: " + e.code + ": " + e.text }

func (e *failError) Unwrap() error { return e.cause }

// cut returns s cut to at most n bytes on a rune boundary.
func cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	s = s[:n]
	for len(s) > 0 && !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s
}

// Binding joins one source with the code of the app.
type Binding struct {
	// Source is required.
	Source Source
	// Resolver is required.
	Resolver Resolver
	// Handlers maps an event type to its handler.
	Handlers map[string]Handler
	// Default handles a type with no entry in Handlers. It can be nil.
	Default Handler
	// MaxBody is the body limit of the source in bytes. Zero means the limit of the module.
	MaxBody int64
}

// handler returns the handler of the event type, or nil.
func (b *Binding) handler(typ string) Handler {
	if h, ok := b.Handlers[typ]; ok && h != nil {
		return h
	}
	return b.Default
}

// Module is the webhooks module: the public route, the jobs, the admin routes,
// and the app command. Build it with New.
type Module struct {
	pool        *pgxpool.Pool
	bindings    map[string]*Binding
	names       []string
	jobs        *jobs.Client
	origin      string
	maxBody     int64
	maxAttempts int
	retention   time.Duration
	logger      *slog.Logger
	now         func() time.Time
}

// Option changes the module.
type Option func(*Module)

// WithJobs sets the client that queues the work. The API process needs it.
func WithJobs(c *jobs.Client) Option { return func(m *Module) { m.jobs = c } }

// WithOrigin sets the external origin (section 8). The command urls needs it.
func WithOrigin(origin string) Option { return func(m *Module) { m.origin = origin } }

// WithMaxBody sets the body limit of each binding with no limit of its own. The default is 1 MiB.
// The range is 1024 to 16777216. New fails for a value outside it.
func WithMaxBody(n int64) Option { return func(m *Module) { m.maxBody = n } }

// WithMaxAttempts sets the number of tries of one event. The default is 8. The range is 1 to 10 (7.5).
func WithMaxAttempts(n int) Option { return func(m *Module) { m.maxAttempts = n } }

// WithRetention sets the age at which the worker removes the payload of a finished event (5.8). Zero keeps each payload.
func WithRetention(d time.Duration) Option { return func(m *Module) { m.retention = d } }

// WithLogger sets the logger of the module. The default is slog.Default().
func WithLogger(l *slog.Logger) Option { return func(m *Module) { m.logger = l } }

// WithClock sets the clock. Tests use it.
func WithClock(now func() time.Time) Option { return func(m *Module) { m.now = now } }

// New checks the bindings and returns the module. It fails for a source name that is used twice,
// for a name that does not match the pattern, and for a binding with no source or no resolver.
func New(pool *pgxpool.Pool, bindings []Binding, opts ...Option) (*Module, error) {
	if pool == nil {
		return nil, errors.New("webhooks: the database pool is nil.\nTry: pass the pool from db.Open to webhooks.New")
	}
	m := &Module{pool: pool, bindings: map[string]*Binding{}, maxBody: defaultMaxBody, maxAttempts: defaultMaxAttempts,
		logger: slog.Default(), now: time.Now}
	for _, opt := range opts {
		opt(m)
	}
	if m.logger == nil {
		m.logger = slog.Default()
	}
	if m.now == nil {
		m.now = time.Now
	}
	switch {
	case m.maxBody < minMaxBody || m.maxBody > maxMaxBody:
		return nil, fmt.Errorf("webhooks: the body limit %d is outside the range %d to %d.\nTry: pass a value from %d to %d to WithMaxBody (WEBHOOKS_MAX_BODY)",
			m.maxBody, minMaxBody, maxMaxBody, minMaxBody, maxMaxBody)
	case m.maxAttempts < 1 || m.maxAttempts > maxMaxAttempts:
		return nil, fmt.Errorf("webhooks: the number of tries %d is outside the range 1 to 10.\nTry: pass a value from 1 to 10 to WithMaxAttempts", m.maxAttempts)
	case m.retention < 0:
		return nil, fmt.Errorf("webhooks: the retention %s is negative.\nTry: pass zero or a positive retention to WithRetention", m.retention)
	}
	for i := range bindings {
		b := bindings[i]
		if b.Source == nil {
			return nil, fmt.Errorf("webhooks: binding %d has no source.\nTry: set Binding.Source to the source of a vendor adapter", i)
		}
		name := b.Source.Name()
		switch {
		case !namePattern.MatchString(name):
			return nil, fmt.Errorf("webhooks: the source name %q does not match the pattern %s.\nTry: use a name of lower-case letters, digits, and '_' that starts with a letter, at most 32 bytes", name, namePattern)
		case m.bindings[name] != nil:
			return nil, fmt.Errorf("webhooks: the source name %q is used by two bindings.\nTry: give each binding its own source", name)
		case b.Resolver == nil:
			return nil, fmt.Errorf("webhooks: the binding of the source %q has no resolver.\nTry: set Binding.Resolver. A source with no tenant uses a resolver that returns 0", name)
		case b.MaxBody < 0 || b.MaxBody > maxMaxBody:
			return nil, fmt.Errorf("webhooks: the binding of the source %q has the MaxBody %d, outside the range 0 to %d.\nTry: set Binding.MaxBody to zero for the limit of the module, or to a positive limit", name, b.MaxBody, maxMaxBody)
		}
		m.bindings[name] = &b
		m.names = append(m.names, name)
	}
	slices.Sort(m.names)
	return m, nil
}

// limit returns the body limit of the binding.
func (m *Module) limit(b *Binding) int64 {
	if b.MaxBody > 0 {
		return b.MaxBody
	}
	return m.maxBody
}

// MaxBody returns the largest body limit of the bindings. With no binding it
// returns the limit of the module.
func (m *Module) MaxBody() int64 {
	if len(m.bindings) == 0 {
		return m.maxBody
	}
	var n int64
	for _, b := range m.bindings {
		n = max(n, m.limit(b))
	}
	return n
}

// ReadBody reads the whole request body. It returns *http.MaxBytesError for a body over the limit of the route.
func ReadBody(r *http.Request) ([]byte, error) {
	if r.Body == nil {
		return nil, nil
	}
	return io.ReadAll(r.Body)
}

func init() {
	runhook.Pending = func(ctx context.Context, m any) (int, error) { return m.(*Module).runPending(ctx) }
	runhook.One = func(ctx context.Context, m any, id int64) (bool, error) { return m.(*Module).runOne(ctx, id) }
}
