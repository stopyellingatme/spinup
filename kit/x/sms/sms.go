package sms

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/stopyellingatme/spinup/kit/audit"
	"github.com/stopyellingatme/spinup/kit/x/webhooks"
)

// Message is one text that the app wants to send.
type Message struct {
	// To is the number of the person, in E.164 form. Required.
	To string
	// From is a number of the tenant, in E.164 form. Required (section 7).
	From string
	// Body is the text. Required. 1 to 1600 characters.
	Body string
	// Key is the idempotency key of the app. Required. 1 to 200 bytes. One logical text of a tenant
	// has one key, and each try of a job uses the same key. It must hold no personal data.
	Key string
}

// Outbound is what an adapter gets for one send.
type Outbound struct {
	To, From, Body string
}

// Sender is the send part of one vendor.
type Sender interface {
	// Name is the stable name of the adapter.
	Name() string
	// Send gives one text to the vendor. It sends one request and never a second one.
	// A nil error means that the vendor accepted the text. Each other result is a *SendError.
	Send(ctx context.Context, m Outbound) (providerID string, err error)
	// Redact removes the body of one text at the vendor. A second call for the same text is a success.
	Redact(ctx context.Context, providerID string) error
}

// Outcome says what is known after a send that the vendor did not accept.
type Outcome string

const (
	// Rejected: the vendor answered that it does not take this text. A new try gives the same answer.
	Rejected Outcome = "rejected"
	// OptedOut: the vendor answered that the person stopped texts from this sender.
	OptedOut Outcome = "opted_out"
	// NotSent: the vendor did no work for the request. A new try is safe.
	NotSent Outcome = "not_sent"
	// Unknown: the request left, and no complete answer says what the vendor did.
	Unknown Outcome = "unknown"
)

// SendError is the error of Sender.Send.
type SendError struct {
	// Adapter is the name of the adapter. The service sets it from Sender.Name when it is empty.
	Adapter string
	Outcome Outcome
	// Code is a short code of the vendor or of the adapter. It matches ^[a-z0-9][a-z0-9_]{0,63}$.
	Code string
	// Err is the cause. Its text is never a part of Error, because it can hold a number.
	Err error
}

// Error holds the name of the adapter, the outcome, and the code. It never holds a number,
// a body, or a text of the vendor (3.2).
func (e *SendError) Error() string {
	adapter := e.Adapter
	if adapter == "" {
		adapter = "adapter"
	}
	return "sms: " + adapter + ": " + string(e.Outcome) + ": " + e.Code
}

// Unwrap returns the cause.
func (e *SendError) Unwrap() error { return e.Err }

// Keyword is a consent word in a text of a person.
type Keyword string

// The keywords (6.3).
const (
	KeywordNone  Keyword = ""
	KeywordStop  Keyword = "stop"
	KeywordStart Keyword = "start"
	KeywordHelp  Keyword = "help"
)

// Inbound is one text that a person sent to a number of a tenant.
type Inbound struct {
	// ID is the message ID of the vendor.
	ID string
	// From is the number of the person. To is the number of the tenant.
	From, To string
	Body     string
	// Keyword is set by the adapter only when the vendor names the keyword. The service sets it in each other case (6.3).
	Keyword Keyword
}

// Receiver is the inbound part of one vendor.
type Receiver interface {
	// Source verifies the requests of the vendor (ADR 0044 section 3).
	Source() webhooks.Source
	// EventType is the event type that Source gives to a text of a person.
	EventType() string
	// ParseInbound reads a verified payload.
	ParseInbound(payload []byte) (Inbound, error)
}

// InboundConfirmer checks an inbound text against the record of the vendor.
// A receiver can implement it to require confirmation before resolution and handling.
// Return an error that wraps webhooks.ErrUnresolved for a permanent refusal.
// Each other error permits a retry of the webhook job.
type InboundConfirmer interface {
	ConfirmInbound(ctx context.Context, in Inbound) error
}

// Execer runs a statement. It is audit.Execer: a *pgxpool.Pool, a *pgx.Conn, and a pgx.Tx satisfy it.
type Execer = audit.Execer

// Querier runs a query. It is audit.Querier: a *pgxpool.Pool, a *pgx.Conn, and a pgx.Tx satisfy it.
type Querier = audit.Querier

// VendorStorage states what happens to the body of a text at the vendor after the retention time of the kit.
type VendorStorage string

const (
	// KeepAtVendor: the kit removes nothing at the vendor. The vendor keeps each text by its own rule.
	KeepAtVendor VendorStorage = "keep"
	// RemoveAtVendor: the kit removes the body of each sent text at the vendor when it removes its own copy (8.4).
	RemoveAtVendor VendorStorage = "remove"
)

// The limits of the module.
const (
	defaultMaxPerDay = 100
	maxMaxPerDay     = 100000
	defaultRetention = 30 * 24 * time.Hour
	maxRetentionDays = 3650
	maxBodyChars     = 1600
	maxKeyBytes      = 200
	maxRefBytes      = 200
	// claimTimeout is the age of a claim after which a sending row is unknown (5.3).
	claimTimeout = 2 * time.Minute
	// redactBatch is the largest number of Redact calls in one run of the prune (8.4).
	redactBatch = 500
	// windowDay is the window of the send limit (5.9).
	windowDay = 24 * time.Hour
)

// The reserved sources of the ledger (6.2).
const (
	sourceInbound  = "inbound"
	sourceProvider = "provider"
)

var (
	numberPattern = regexp.MustCompile(`^\+[1-9][0-9]{6,14}$`)
	sourcePattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)
	codePattern   = regexp.MustCompile(`^[a-z0-9][a-z0-9_]{0,63}$`)
)

var (
	// ErrNotConfigured marks a service with no sender or with no storage policy.
	ErrNotConfigured = errors.New("sms: the sender or the storage policy is not configured")
	// ErrNoConsent marks a send to a number with no valid consent in the tenant.
	ErrNoConsent = errors.New("sms: the tenant has no consent for this number")
	// ErrLimit marks a send over the limit of the tenant.
	ErrLimit = errors.New("sms: the tenant is at its send limit")
	// ErrFrom marks a sender number that is not a number of the tenant.
	ErrFrom = errors.New("sms: the sender number is not a number of the tenant")
	// ErrKeyReuse marks a key that an earlier text to another number used.
	ErrKeyReuse = errors.New("sms: the key belongs to another text")
	// ErrInProgress marks a key whose send runs now in another call.
	ErrInProgress = errors.New("sms: a send with this key runs now")
	// ErrRejected marks a text that the vendor refused.
	ErrRejected = errors.New("sms: the vendor refused the text")
	// ErrNotSent marks a text that did not reach the vendor. A new try is safe.
	ErrNotSent = errors.New("sms: the text did not reach the vendor")
	// ErrUnknownOutcome marks a text with no answer of the vendor. The kit does not send it again.
	ErrUnknownOutcome = errors.New("sms: the result of the send is not known")
)

// tryError adds a detail, a cause, and a Try: line to a sentinel error.
// errors.Is reaches the sentinel, and errors.As reaches the cause. The text of
// the cause is never a part of the text.
type tryError struct {
	err    error
	detail string
	cause  error
	try    string
}

func (e *tryError) Error() string {
	msg := e.err.Error()
	if e.detail != "" {
		msg += " (" + e.detail + ")"
	}
	return msg + ".\nTry: " + e.try
}

func (e *tryError) Unwrap() []error {
	if e.cause == nil {
		return []error{e.err}
	}
	return []error{e.err, e.cause}
}

func withTry(err error, try string) error { return &tryError{err: err, try: try} }

// invalidError is an error of step 1 of Send, or of a check of an argument.
// Its text names the field and never holds the value.
type invalidError struct{ msg string }

func (e *invalidError) Error() string { return e.msg }

func invalid(format string, args ...any) error {
	return &invalidError{msg: fmt.Sprintf(format, args...)}
}

// dbError wraps a database failure. The text of a PostgreSQL error names the
// statement and the constraint, and never a value.
func dbError(action string, err error) error {
	return fmt.Errorf("sms: cannot %s: %w\nTry: check the database connection, and run the kit migrations (spinup db migrate)", action, err)
}

// Final reports whether a new call of Send with the same key and no other change gives the same error.
func Final(err error) bool {
	if err == nil {
		return false
	}
	var ie *invalidError
	if errors.As(err, &ie) {
		return true
	}
	for _, target := range []error{ErrNoConsent, ErrRejected, ErrUnknownOutcome, ErrKeyReuse, ErrFrom} {
		if errors.Is(err, target) {
			return true
		}
	}
	return false
}

// Service is the texts module. Build it with New.
type Service struct {
	pool      *pgxpool.Pool
	sender    Sender
	receiver  Receiver
	storage   VendorStorage
	maxPerDay int
	retention time.Duration
	logger    *slog.Logger
	now       func() time.Time
	// numbers is the number side of the adapter (ADR 0054). It can be nil.
	numbers    NumberProvider
	maxNumbers int
	// inbound is the address of UseInboundURL. It is nil until a call succeeds.
	inbound atomic.Pointer[string]
	// beforeRelease is the function of BeforeRelease (ADR 0054 section 11.6). It is nil until a call sets it.
	beforeRelease atomic.Pointer[releaseHook]
}

// Option changes the service.
type Option func(*Service)

// WithReceiver sets the inbound part. Binding needs it.
func WithReceiver(r Receiver) Option { return func(s *Service) { s.receiver = r } }

// WithVendorStorage sets the storage policy. Send needs it: with no policy it returns ErrNotConfigured (8.3).
func WithVendorStorage(v VendorStorage) Option { return func(s *Service) { s.storage = v } }

// WithMaxPerDay sets the send limit of each tenant for 24 hours. The default is 100. The range is 1 to 100000.
func WithMaxPerDay(n int) Option { return func(s *Service) { s.maxPerDay = n } }

// WithRetention sets the age at which the worker removes the body and the number of a finished text (8.2).
// The default is 30 days. Zero keeps them.
func WithRetention(d time.Duration) Option { return func(s *Service) { s.retention = d } }

// WithLogger sets the logger. The default is slog.Default().
func WithLogger(l *slog.Logger) Option { return func(s *Service) { s.logger = l } }

// WithClock sets the clock. Tests use it.
func WithClock(now func() time.Time) Option { return func(s *Service) { s.now = now } }

// minPoolConns is the smallest pool that the service takes.
const minPoolConns = 2

// New returns the service. sender can be nil: then Send returns ErrNotConfigured, and each other function works.
//
// The pool must allow at least two connections. The resolver and the handler of
// the binding commit the key of a reply and the ledger row of a keyword on the
// pool, while the event holds one connection (7.5, 6.4). They take the second
// connection with the context of the event. When the pool has no free
// connection until that context ends, the try fails, and the retry of the
// webhooks module runs it again.
func New(pool *pgxpool.Pool, sender Sender, opts ...Option) (*Service, error) {
	if pool == nil {
		return nil, errors.New("sms: the database pool is nil.\nTry: pass the pool from db.Open to sms.New")
	}
	if pool.Config().MaxConns < minPoolConns {
		return nil, fmt.Errorf("sms: the database pool allows fewer than %d connections, and the binding takes a second connection while the event holds one.\nTry: set DATABASE_MAX_CONNS to %d or more, or remove pool_max_conns from DATABASE_URL", minPoolConns, minPoolConns)
	}
	s := &Service{pool: pool, sender: sender, maxPerDay: defaultMaxPerDay, retention: defaultRetention,
		logger: slog.Default(), now: time.Now, maxNumbers: defaultMaxNumbers}
	for _, opt := range opts {
		opt(s)
	}
	if s.logger == nil {
		s.logger = slog.Default()
	}
	if s.now == nil {
		s.now = time.Now
	}
	switch {
	case s.maxPerDay < 1 || s.maxPerDay > maxMaxPerDay:
		return nil, fmt.Errorf("sms: the send limit of WithMaxPerDay is outside the range 1 to %d.\nTry: pass a value from 1 to %d to WithMaxPerDay (SMS_MAX_PER_DAY)", maxMaxPerDay, maxMaxPerDay)
	case s.maxNumbers < 1 || s.maxNumbers > maxMaxNumbers:
		return nil, fmt.Errorf("sms: the maximum of live number orders of WithMaxNumbers is outside the range 1 to %d.\nTry: pass a value from 1 to %d to WithMaxNumbers (SMS_MAX_NUMBERS)", maxMaxNumbers, maxMaxNumbers)
	case s.retention < 0:
		return nil, errors.New("sms: the retention of WithRetention is negative.\nTry: pass zero or a positive retention to WithRetention (SMS_RETENTION_DAYS)")
	case s.storage != "" && s.storage != KeepAtVendor && s.storage != RemoveAtVendor:
		return nil, errors.New("sms: the storage policy of WithVendorStorage is not known.\nTry: pass sms.KeepAtVendor or sms.RemoveAtVendor to WithVendorStorage (SMS_VENDOR_STORAGE=keep or remove)")
	}
	return s, nil
}

// Env holds the variables of the module. Load it with config.Load.
type Env struct {
	VendorStorage string `env:"SMS_VENDOR_STORAGE"`
	MaxPerDay     int    `env:"SMS_MAX_PER_DAY" default:"100"`
	RetentionDays int    `env:"SMS_RETENTION_DAYS" default:"30"`
	// MaxNumbers is the maximum number of live number orders of one tenant (ADR 0054 section 9.2).
	MaxNumbers int `env:"SMS_MAX_NUMBERS" default:"1"`
}

// Options checks the values and returns the options for them. An empty storage value gives no option.
// An error names the variable and never repeats its value (ADR 0050 section 4.5).
func (e Env) Options() ([]Option, error) {
	if e.MaxPerDay < 1 || e.MaxPerDay > maxMaxPerDay {
		return nil, fmt.Errorf("sms: SMS_MAX_PER_DAY is outside the range 1 to %d.\nTry: set SMS_MAX_PER_DAY to a number from 1 to %d, or remove it for the default 100", maxMaxPerDay, maxMaxPerDay)
	}
	if e.RetentionDays < 0 || e.RetentionDays > maxRetentionDays {
		return nil, fmt.Errorf("sms: SMS_RETENTION_DAYS is outside the range 0 to %d.\nTry: set SMS_RETENTION_DAYS to a number of days from 0 to %d, or remove it for the default 30", maxRetentionDays, maxRetentionDays)
	}
	if e.MaxNumbers < 1 || e.MaxNumbers > maxMaxNumbers {
		return nil, fmt.Errorf("sms: SMS_MAX_NUMBERS is outside the range 1 to %d.\nTry: set SMS_MAX_NUMBERS to a number from 1 to %d, or remove it for the default 1", maxMaxNumbers, maxMaxNumbers)
	}
	opts := []Option{WithMaxPerDay(e.MaxPerDay), WithRetention(time.Duration(e.RetentionDays) * 24 * time.Hour), WithMaxNumbers(e.MaxNumbers)}
	switch v := strings.TrimSpace(e.VendorStorage); v {
	case "":
	case string(KeepAtVendor), string(RemoveAtVendor):
		opts = append(opts, WithVendorStorage(VendorStorage(v)))
	default:
		return nil, errors.New("sms: SMS_VENDOR_STORAGE is not keep or remove.\nTry: set SMS_VENDOR_STORAGE to keep (the vendor keeps each text by its own rule) or remove (the kit removes each body at the vendor after the retention)")
	}
	return opts, nil
}

// checkNumber refuses a number that is not in E.164 form (3.3). The error names the field, not the value.
func checkNumber(field, number string) error {
	if !numberPattern.MatchString(number) {
		return invalid("sms: the %s is not a number in E.164 form.\nTry: pass a plus sign and 7 to 15 digits with no zero as the first digit, for example +15555550123", field)
	}
	return nil
}

// checkTenant refuses a tenant ID that is not positive.
func checkTenant(tenantID int64) error {
	if tenantID <= 0 {
		return invalid("sms: the tenant ID is not a positive number.\nTry: pass the ID of the active tenant (auth.User.TenantID)")
	}
	return nil
}

// checkText refuses a text that PostgreSQL cannot store.
func checkText(s string) bool { return utf8.ValidString(s) && !strings.ContainsRune(s, 0) }

// checkMessage is step 1 of Send (3.3 and 5.1).
func checkMessage(tenantID int64, m Message) error {
	if err := checkTenant(tenantID); err != nil {
		return err
	}
	if err := checkNumber("recipient number (Message.To)", m.To); err != nil {
		return err
	}
	if err := checkNumber("sender number (Message.From)", m.From); err != nil {
		return err
	}
	if n := utf8.RuneCountInString(m.Body); n < 1 || n > maxBodyChars || !checkText(m.Body) {
		return invalid("sms: the body has %d characters or holds a byte that is not valid text, and a body has 1 to %d characters of valid UTF-8.\nTry: pass a shorter body, or split the text into two messages with two keys", n, maxBodyChars)
	}
	if n := len(m.Key); n < 1 || n > maxKeyBytes || !checkText(m.Key) {
		return invalid("sms: the key has %d bytes or holds a byte that is not valid text, and a key has 1 to %d bytes of valid UTF-8.\nTry: build the key from the IDs of the app, for example \"visit-<id>-reminder\", with no personal data", n, maxKeyBytes)
	}
	return nil
}

// checkSource refuses a source outside the pattern and a reserved source (6.2).
func checkSource(source string) error {
	if !sourcePattern.MatchString(source) {
		return invalid("sms: the source does not match %s.\nTry: name the source with lower-case letters, digits, and '_', for example call or form", sourcePattern)
	}
	if source == sourceInbound || source == sourceProvider {
		return invalid("sms: the source is %s or %s, and these sources are reserved for the kit.\nTry: name the source of the app, for example call or form", sourceInbound, sourceProvider)
	}
	return nil
}
