# ADR 0050: Texts, the consent ledger, and two helpers for public routes

Status: accepted (owner, 2026-12-12).
Date: 2026-12-10
Extends: ADR 0043 (tenancy), ADR 0044 (signed webhooks), ADR 0045 (the outbound HTTP client), ADR 0046 (the fake rules and fakes in dev), ADR 0047 (tenant jobs)
Related: ADR 0049 (the shared provenance type of a fake)

## Context

An app that confirms something to a person by text must send the text one time, must have the consent of that person, and must stop when the person says stop.
The kit has no code for texts today.

The owner fixed these decisions before this ADR. They are not open here.

- The kit holds a neutral interface and one adapter. The first adapter is for Twilio. The app sends through that vendor directly.
- A send with no valid consent makes no request to the vendor.
- The consent ledger is append-only. Each row holds the time, the source, the tenant, and a source reference.
- The app gives an idempotency key for each logical text. A retry of a job must not send a second text.
- Each tenant has a send limit.
- The replies of a person arrive through the webhooks module of ADR 0044.
- The vendor has a fake in the kit, with the provenance rule of ADR 0046.

A study of the code and of ADR 0044 on 2026-12-10 found these facts.

- `webhooks.Request` holds the headers, the raw body, and the time. ADR 0044 section 3.2 says that a later ADR adds a field for a vendor that signs the public URL. This is that ADR.
- ADR 0044 lists the form decoder and the public URL of a request as not done, and it says that both land with the first vendor that needs them.
- The prune of the webhooks module removes a payload and keeps the row with its key (ADR 0044 section 5.8). A source with no time in its signature depends on that.
- A job can run again after a failure, for hours. `UniqueByArgs` of `kit/jobs` stops a second job with the same arguments, and it does not stop a second run of one job.
- On PostgreSQL 18.6 a row trigger can tell a direct `DELETE` from a delete that a foreign key cascade makes: `pg_trigger_depth()` is 1 for the first and more than 1 for the second. Verified on 2026-12-10 with a test table on the test server of the run.

The vendor facts in this ADR come from the public pages of the vendor, read on 2026-12-10. No account was made and no vendor API was called. Section 10.5 lists each fact with its page. A fact with the status "not verified" is a guess, and the design stays open to it.

## Decisions

### 1. Promise and limits

1.1 The packages. The interface, the ledger, and the store are new: `kit/x/sms/`. The adapter is new: `kit/x/sms/twilio/`. The fake is new: `kit/x/sms/twilio/twiliofake/`. A sender for tests is new: `kit/x/sms/smstest/`. The pack is new: `internal/templates/packs/sms/`. The two helpers of section 2 go into the package `webhooks` of ADR 0044.

1.2 The promise for one logical text, named by a tenant and a key: the kit gives it to the vendor at most one time. When the answer of the vendor arrives, the kit knows the result, and a later call with the same key returns that result with no request. When no answer arrives, the kit marks the text as unknown and never sends it again under that key (section 5).

1.3 The kit cannot promise more than 1.2. The vendor documents no idempotency value for a send (not verified, section 10.6). So a request whose answer was lost was sent or was not sent, and no call of the kit can tell which. Reason for the choice: a second text to a person who did get the first one is the worse error. A text that is missing is visible to an operator, and the app can decide to send it again under a new key.

1.4 `sent` means that the vendor accepted the text. It does not mean that the phone got it. Section "Not done" gives the reason.

1.5 The package `sms` imports no adapter, and no exported name of it holds a vendor word. A test states both rules. Reason: ADR 0046 section 1.3.

1.6 The package covers a text with words. It covers no picture, no group text, and no short code setup.

### 2. Two helpers for public routes

2.1 `webhooks.Request` gets one field.

```go
	// URL is the public address of the request, as the vendor called it: the external origin,
	// the path, and the query. It is empty in a module with no origin.
	URL string
```

2.2 The package `webhooks` gets two functions.

```go
// PublicURL returns the address that a vendor called for r: origin, then the escaped path of r,
// then "?" and the raw query when the query is not empty. origin is the external origin of section 8.
// It does not decode a part, and it does not encode a part again.
func PublicURL(origin string, r *http.Request) string

// DecodeForm reads a body of the type application/x-www-form-urlencoded.
// It refuses a body that does not parse and a body with more than 1000 pairs.
// It keeps each value of a name that is present more than one time, in the order of the body.
func DecodeForm(body []byte) (url.Values, error)
```

2.3 The handler of the webhooks module sets `Request.URL` to `PublicURL(origin, r)` before `Source.Verify` (step 3 of ADR 0044 section 6.1). No source that exists reads the field, so no source changes.

2.4 The address comes from the configured origin, and never from a header of the request such as `Host` or `X-Forwarded-Host`. Reason: the vendor signs the address that the owner gave it. Behind a proxy or a tunnel the API sees a local address, and a caller can set a forwarding header to any value. With the configured origin, a request that the vendor signed for the external address passes when the app sees `localhost`, and a header of a caller changes nothing.

2.5 A source that needs the address refuses each request when `Request.URL` is empty. The API always has an origin: `webhooks.Env.Options` gives one or fails the start (ADR 0044 section 12).

2.6 `DecodeForm` is for a verified body and for the check of a signature. It does not read the body of the request: the caller has the raw bytes from `ReadBody`, and the signature covers those bytes.

### 3. The interfaces

```go
package sms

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
	// Name is the stable name of the adapter, for example "twilio".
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
	Outcome Outcome
	// Code is a short code of the vendor or of the adapter. It matches ^[a-z0-9][a-z0-9_]{0,63}$.
	Code string
}

// Keyword is a consent word in a text of a person.
type Keyword string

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
```

3.1 `Sender` and `Receiver` are two interfaces. Reason: a test of a send needs no source, and a later vendor can cover one direction only.

3.2 `SendError.Error` holds the name of the adapter, the outcome, and the code. It never holds a number, a body, or a text of the vendor. `errors.Is` and `errors.As` reach the cause. Reason: an error text goes to the log and to the row of a failed job, and a number is personal data.

3.3 A number in each type is in E.164 form: `+`, then 7 to 15 digits, with no zero as the first digit. The service refuses another form before any other step.

### 4. The service

```go
// VendorStorage states what happens to the body of a text at the vendor after the retention time of the kit.
type VendorStorage string

const (
	// KeepAtVendor: the kit removes nothing at the vendor. The vendor keeps each text by its own rule.
	KeepAtVendor VendorStorage = "keep"
	// RemoveAtVendor: the kit removes the body of each sent text at the vendor when it removes its own copy (8.4).
	RemoveAtVendor VendorStorage = "remove"
)

// New returns the service. sender can be nil: then Send returns ErrNotConfigured, and each other function works.
func New(pool *pgxpool.Pool, sender Sender, opts ...Option) (*Service, error)

type Option func(*Service)

// WithReceiver sets the inbound part. Binding needs it.
func WithReceiver(r Receiver) Option
// WithVendorStorage sets the storage policy. Send needs it: with no policy it returns ErrNotConfigured (8.3).
func WithVendorStorage(v VendorStorage) Option
// WithMaxPerDay sets the send limit of each tenant for 24 hours. The default is 100. The range is 1 to 100000.
func WithMaxPerDay(n int) Option
// WithRetention sets the age at which the worker removes the body and the number of a finished text (8.2).
// The default is 30 days. Zero keeps them.
func WithRetention(d time.Duration) Option
func WithLogger(l *slog.Logger) Option
// WithClock sets the clock. Tests use it.
func WithClock(now func() time.Time) Option

// Result is a text that the vendor accepted.
type Result struct {
	// ID is the ID of the row in sms_messages.
	ID int64
	// ProviderID is the message ID of the vendor.
	ProviderID string
	// Duplicate is true when an earlier call with the same key sent the text.
	Duplicate bool
}

// Send sends one text of a tenant by the rules of section 5.
func (s *Service) Send(ctx context.Context, tenantID int64, m Message) (Result, error)
// Final reports whether a new call of Send with the same key and no other change gives the same error.
func Final(err error) bool

// OptIn appends an opt-in row. source names where the consent came from, and ref names the proof (6.2).
// A call with a source and a reference that the ledger already holds for the number adds no row and returns nil.
func (s *Service) OptIn(ctx context.Context, q Execer, tenantID int64, number, source, ref string) error
// OptOut appends a stop row for a person who said stop in another place than a text. It always appends.
func (s *Service) OptOut(ctx context.Context, q Execer, tenantID int64, number, source, ref string) error
// Consent returns the consent state of a number in a tenant.
func (s *Service) Consent(ctx context.Context, q Querier, tenantID int64, number string) (State, error)
// Ledger returns each row of a number in a tenant, oldest first.
func (s *Service) Ledger(ctx context.Context, q Querier, tenantID int64, number string) ([]Entry, error)

// SetNumber gives a number to a tenant: it starts one allocation (7.4). RemoveNumber ends it. Numbers lists them.
func (s *Service) SetNumber(ctx context.Context, q Execer, tenantID int64, number string) error
func (s *Service) RemoveNumber(ctx context.Context, q Execer, tenantID int64, number string) error
func (s *Service) Numbers(ctx context.Context, q Querier, tenantID int64) ([]string, error)

// HandleInbound works one text of a person. The service commits the ledger row of a keyword before the call,
// and an error of the function does not remove that row (6.4).
type HandleInbound func(ctx context.Context, tx pgx.Tx, tenantID int64, in Inbound) error

// Binding returns the webhook binding of the receiver (section 6). It fails with no receiver. handle can be nil.
func (s *Service) Binding(handle HandleInbound) (webhooks.Binding, error)
// Work registers the upkeep job of the module on the worker (8.5).
func (s *Service) Work(w *jobs.Worker)
// Prune runs the retention step of 8.2 for each text that finished before the cutoff. It returns the number of texts.
func (s *Service) Prune(ctx context.Context, before time.Time) (int64, error)
// PurgeTenant removes at the vendor the body of each text of a tenant that the policy covers (8.6).
func (s *Service) PurgeTenant(ctx context.Context, tenantID int64) (int, error)
// Command returns the app command sms (section 12).
func (s *Service) Command() func(ctx context.Context, args []string) error

// State is the consent state of one number in one tenant.
type State struct {
	// Allowed is true when the last row is an opt-in or a start.
	Allowed bool
	// Kind and At are the kind and the time of the last row that counts. Kind is empty for a number with no row.
	Kind string
	At   time.Time
}

// Entry is one row of the ledger.
type Entry struct {
	ID        int64
	Kind      string
	Source    string
	SourceRef string
	At        time.Time
}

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
```

`Execer` and `Querier` are the small interfaces of `kit/audit` (`Exec` and `Query`). A pool and a transaction implement both.

4.1 Each function takes the tenant ID as a parameter, and each query has the tenant predicate. Consent in tenant A means nothing in tenant B. Reason: the rule of ADR 0043. A person agrees to texts of one business, not of each tenant of the app.

4.2 `OptIn` and `OptOut` take the transaction of the caller. Reason: the app writes the consent in the same transaction as its own row, for example the row of the call in which the person agreed. A consent with no proof row, and a proof row with no consent, must not exist.

4.3 No error and no log line of the package holds a number or a body. A log line holds the tenant ID, the ID of the row, the outcome, and the code. Reason: 3.2.

4.4 `New` refuses a pool with fewer than two connections. The resolver and the handler commit on the pool while the event holds one connection. They take the second connection with the context of the event. When the pool has no free connection until that context ends, the try fails, and the webhook retry runs it again.

4.5 Validation errors and command errors name the field, and never repeat the value or an argument. This rule covers `New` and each of its options, `Env.Options`, and each check of an ID or a limit. An error can state the allowed range. Reason: an operator can put a number or a body in a variable by mistake, and the startup error goes to the log.

### 5. The send

5.1 `Send` does these steps in this order. A step that fails ends the call.

| Step | Action | Result when it stops here |
|---|---|---|
| 1 | Check the message: both numbers by 3.3, the body length, the key length. | An error with a `Try:` line |
| 2 | The service has a sender and a storage policy. | `ErrNotConfigured` |
| 3 | Start the first transaction. Take the lock of the tenant for texts: `pg_advisory_xact_lock` with a key from the text `sms:<tenant id>`. | |
| 4 | Read the row with the tenant and the key. When a row exists, decide by 5.3 and stop. | 5.3 |
| 5 | `From` is a number of the tenant (section 7). | `ErrFrom` |
| 6 | The consent state of `To` in the tenant is allowed (6.1). | `ErrNoConsent` |
| 7 | The tenant has fewer than the limit of rows from the last 24 hours with the status `sending`, `sent`, or `unknown`. | `ErrLimit` |
| 8 | Insert the row with the status `sending`. Commit. | |
| 9 | `Sender.Send`, one call. | |
| 10 | In a second transaction: store the result by 5.4. | 5.4 |

5.2 Steps 5, 6, and 7 make no request to the vendor and store no row. So a send with no consent makes zero requests, and a later call with the same key decides again. Reason: the consent can arrive later, and a row for a refused send would block the key for ever.

5.3 A row that exists for the key.

| The row | Result | Request to the vendor |
|---|---|---|
| Its number is present and is not `To` | `ErrKeyReuse` | none |
| `sent` | The result with `Duplicate` true | none |
| `failed` | `ErrRejected`, or `ErrNoConsent` when the code is `opted_out` | none |
| `unknown` | `ErrUnknownOutcome` | none |
| `sending`, claimed less than 2 minutes ago | `ErrInProgress` | none |
| `sending`, claimed 2 minutes ago or more | The row gets the status `unknown` with the code `lost`. `ErrUnknownOutcome`. | none |

The claim time of 2 minutes is longer than the time limit of one send (30 seconds). Reason for the last row: the process that made the claim stopped between step 8 and step 10. Its request left or did not leave, and nothing in the database says which (1.3).

5.4 The result of step 9.

| Result of the sender | The row | Result of `Send` |
|---|---|---|
| Accepted | `sent`, with the provider ID | The result |
| `Rejected` | `failed`, with the code | `ErrRejected` |
| `OptedOut` | `failed`, with the code `opted_out`. The same transaction appends a ledger row: `stop`, the source `provider`, and the code of the vendor as the reference. | `ErrNoConsent` |
| `NotSent` | Deleted | `ErrNotSent` |
| `Unknown` | `unknown`, with the code | `ErrUnknownOutcome` |

When the second transaction fails, the row stays `sending`, and the last row of 5.3 handles it. Reason for the delete: the vendor did no work, so the key must be free for the next try of the job, and the text must not count against the limit.

5.5 The single-send rule has two parts. The claim of step 8 commits before step 9, under a unique key, so two calls at once make one request. And the adapter sends one request: it sets no idempotency header, so the standard transport sends the write one time (ADR 0045 section 2.7), and it has no retry loop. Reason: either part alone leaves a path to a second text.

5.6 The idempotency key outlives each retention step. The unique key `(tenant_id, idempotency_key)` is on the row, and the prune of 8.2 never deletes a row. A call with the key of a pruned text gets the stored result by 5.3. Reason: a job can run again after the body is gone, and the key is the only thing that stops the second text.

5.7 What a job does with the error. `Final(err)` is true for `ErrNoConsent`, `ErrRejected`, `ErrUnknownOutcome`, `ErrKeyReuse`, `ErrFrom`, and an error of step 1. The job then ends with `jobs.Cancel`. It is false for `ErrNotSent`, `ErrInProgress`, `ErrLimit`, and `ErrNotConfigured`. The job then returns the error, and the worker tries again later. The docs page shows this job.

5.8 An `unknown` text is a case for a person. The command `sms list --status unknown` shows each one with its row ID, its tenant, and its time. The operator looks for the text in the console of the vendor. The app can send the text again only under a new key, and that is a decision of the app.

5.9 The limit. One value holds for each tenant: `SMS_MAX_PER_DAY`. The count is over a moving window of 24 hours. A `failed` text does not count. Reason: the limit guards against a loop in the code of the app and against a session that someone stole. It is not a limit of a billing plan. A limit for each tenant from a plan is a later step with the billing module.

### 6. The consent ledger and the replies

6.1 The state of a number in a tenant is the kind of its last row, by the row ID, among the kinds `opt_in`, `stop`, and `start`. The order of the row IDs of one number in one tenant is the order of the commits (6.8). The state is allowed for `opt_in` and for `start`. It is not allowed for `stop` and for a number with no row. A `help` row does not change the state. Reason: with no row the answer is no, so a lost row can never make a send possible.

One rule holds for each part of this section: when the order or the origin of a consent change is in doubt, the result is no consent. A `stop` never loses.

6.2 The sources. `source` matches `^[a-z][a-z0-9_]{0,31}$`. The app names its own sources, for example `call` or `form`. Two names are reserved for the kit: `inbound` (a keyword in a text of the person, with the message ID of the vendor as the reference) and `provider` (the vendor refused a send as stopped, 5.4). `OptIn` and `OptOut` refuse a reserved name. `OptIn` refuses an empty reference. Reason: an opt-in with no reference is a claim with no proof. The reference is what the owner shows when someone asks where the consent came from, for example the ID of the call.

One reference names one act of consent of the person. `OptIn` with a source and a reference that the ledger already holds for the tenant and the number adds no row, changes no state, and returns nil. The unique key `sms_consent_proof_key` (8.1) and `ON CONFLICT DO NOTHING` give this rule. Reason: a caller can run two times, for example a tool call that the vendor sends again (ADR 0049 section T2.5). A second copy that runs after a `stop` of the person is no new consent, so it must not open the number again. A new consent of the person is a new act, with a new reference. The app never builds a reference from the time of the write or from a random value. `OptOut` always appends. Reason: one more `stop` row can only keep a number closed.

6.3 The keywords. The service reads the body of each inbound text itself. It removes the spaces at both ends and compares the whole text with these words, with no regard to letter case.

| Keyword | Words |
|---|---|
| `stop` | `STOP`, `STOPALL`, `UNSUBSCRIBE`, `CANCEL`, `END`, `QUIT`, `REVOKE`, `OPTOUT` |
| `start` | `START`, `UNSTOP` |
| `help` | `HELP`, `INFO` |

A text with a keyword and more words is not a keyword. When the adapter set `Inbound.Keyword` from a field of the vendor, that value wins. Reason: the stop words and the start words are the list of the vendor page, so the ledger of the kit and the block list of the vendor change together. `YES` is not a start word of the kit, though the vendor takes it as one for some number types. Reason: "yes" is a common answer to a question, and the kit must not read it as a new consent. The kit is then stricter than the vendor, and that is the safe side.

6.4 The binding. `Binding` returns a `webhooks.Binding` with the source of the receiver, one handler for `Receiver.EventType`, and the resolver of 7.4. The handler does these steps.

1. Parse the payload, and set the keyword by 6.3.
2. For a keyword: write the ledger row by the rules of 6.7, in a transaction of its own on the pool of the service. Commit it. When this transaction fails, the handler returns the error, and the event runs again.
3. Call `handle` in the transaction of the event, when it is not nil.

Step 2 does not use the transaction of the event. Reason: ADR 0044 section 7.3 rolls the transaction of the event back when a handler fails, and after the last try the event is `failed`. With the row in that transaction, a `handle` that fails each time would remove the `stop` of the person, and the next send would go out. A consent change must not depend on code of the app. With its own commit, the row holds for each result of `handle`.

A second run of the event writes no second row. The row of step 2 has the source `inbound` and the message ID of the vendor as the reference, and the insert is `ON CONFLICT DO NOTHING` on the unique key `sms_consent_proof_key` (8.1). Reason: the event runs again after a failed `handle`, and an operator can replay it. The event store gives the signature check, the retry, and the refusal of a copy by the message ID.

6.5 A `stop` of a person holds for each number of the tenant, not only for the number that got the text. Reason: the person told the business to stop. The vendor blocks only the one sender number, so the kit is stricter.

6.6 What the vendor does by itself, and what the kit does not do. By its default setting the vendor adds a person who sends a stop word to its own block list for that sender number, refuses each later send to that person with an error code, removes the block for a start word, and still passes the text to the app. The vendor also answers a stop word, a start word, and a help word with a text of its own. The first part is partly verified, and the answer texts are not verified (10.6). The kit sends no answer to a keyword. Reason: two answers to one "stop" would be a text after a stop. If the first test with the real vendor shows that no answer goes out, a later ADR adds an answer that needs no consent. `Send` cannot carry it: the state of the person is `stop` at that time.

6.7 The order of the texts of one person. The vendor signs no time of a text: the page that lists the fields of a reply names no time field, and the signature covers only the address and the fields (not verified, 10.6). So the time of a reply is the time at which its request reached the app: `received_at` of its event (ADR 0044 section 5.1). The ledger stores that time in `event_at`. For each other row, `event_at` is the time of the insert.

Events can run in an order that is not the order of arrival (ADR 0044 section 7.7), and a try can run hours after the request. So step 2 of 6.4 follows these rules, under the lock of 6.8.

- A `stop` is always appended.
- A `start` is appended only when the time of its event is later than `event_at` of each `stop` row of the tenant and the number. In each other case the service appends no row, and it logs one line with the event ID and the code `late_start`.
- A `help` row is always appended.

Reason: a `start` that the person sent before a `stop` must not open the number when its event runs late. The arrival order decides, and a `stop` wins when the two times are equal. The rule has one cost. When a person sends `stop` and then `start`, and the event of the `stop` runs last, its row is the last row, and the state is `stop`. The person must send `start` again. That is the safe side. `handle` gets the text in each case.

6.8 The inserts of one number in one tenant run one after the other. The trigger `sms_consent_order` (8.1) takes a transaction lock for the tenant and the number before each insert, and it gives the row its ID only after it holds the lock. The lock stays until the transaction of the insert ends. So the order of the row IDs is the order of the commits, also for a row that SQL of the app inserts. Reason: a transaction can take an ID early and commit late. With no lock, a `stop` that commits last can have a lower ID than an opt-in that committed before it, and the state of 6.1 would be allowed.

The service takes the same lock itself, with the same key, before it reads the `stop` rows for the rule of 6.7. `OptIn` and `OptOut` in a transaction of the caller hold the lock until the caller commits. The docs page says: keep that transaction short.

### 7. The numbers of a tenant

7.1 The table `sms_numbers` holds each sender number with its tenant. A number belongs to one tenant. `SetNumber` for a number of another tenant fails with a `Try:` line. The app calls `SetNumber` when it gives a number to a tenant, for example in its setup flow.

7.2 The table has two users. The resolver of 7.4 finds the tenant of a reply by the number that got it. Step 5 of `Send` refuses a `From` that is not a number of the tenant. Reason for the second: a bug that mixes two tenants must not send a text of tenant A from the number of tenant B.

7.3 A tenant with no number can send no text and gets no reply. The kit buys no number. Reason: the owner gets the numbers in the console of the vendor.

7.4 A row of `sms_numbers` is one allocation of a number to a tenant. Its `created_at` is the start of the allocation, and the delete of the row is the end. `SetNumber` for a number that the tenant already holds keeps the row and its start. `RemoveNumber`, and the removal of the tenant, end the allocation. A number that goes to a second tenant gets a new row with a new start.

The resolver of the binding does these steps.

1. Parse the payload.
2. Record the key of the event by 7.5. When the key belongs to another event, return `webhooks.ErrUnresolved`.
3. Find the row of `To` in `sms_numbers` whose `created_at` is not later than `received_at` of the event, and return its tenant. With no such row, return `webhooks.ErrUnresolved`.

So a reply resolves only to the allocation that was active when the reply arrived. A reply that arrived before the start of the allocation of today belongs to an allocation that ended, or to none. Its event is stored with the status `unresolved`, no ledger row is written, and `handle` does not run. A replay of that event gives the same result. Reason: a number can leave one tenant and go to another. A `start` that a person sent to the first tenant is no consent for the second one. Both times come from the clock of the module: the webhooks module writes `received_at` with its clock, and `SetNumber` writes `created_at` with the clock of the service. In production both are the wall clock of the API process. A skew between two API processes can move the boundary by that skew. Tests set one clock for both. The app calls `SetNumber` before the owner gives the address to the vendor (9.9).

`SetNumber` and `RemoveNumber` take a transaction lock on the number (`pg_advisory_xact_lock` of `sms-number:<number>`). With a pool, each one runs in a transaction of its own. `SetNumber` also waits for an open transaction that deletes the row of the number, for example the removal of the tenant. `SetNumber` reads `created_at` after both waits. So a reply that arrives while the old allocation is open never resolves to the new allocation. The remaining window is the clock skew between two API processes.

7.5 The table `sms_inbound_keys` holds the key of each reply that reached the resolver: the source, the event key, and the ID of the event. It has no tenant, no number, no payload, and no foreign key. The module never deletes a row of it, and the removal of a tenant does not touch it. Step 2 of the resolver inserts the row with `ON CONFLICT DO NOTHING`, on the pool of the service and so outside the transaction of the event. Then it reads the event ID of the row. The same ID means a new try or a replay of the same event, and the resolver goes on. Another ID means a copy of a reply that the app already got, and the resolver returns `webhooks.ErrUnresolved`.

Reason: the signature of the vendor holds no time, so a copy of a signed request passes the check for ever (9.6). The event store refuses a copy by its key, but the removal of a tenant deletes the events of that tenant with their keys (ADR 0044 section 5.3). With no table of this section, a copy of an old `start` that arrives after the number went to a second tenant would be a new event, and it would open the number of that person in the second tenant. The key is a message ID of the vendor. It names no person without the account of the owner at the vendor.

### 8. The store and the retention

8.1 Kit migration `00021_sms.sql` is the next free number after ADR 0049. The file is new: `internal/templates/packs/sms/files/api/db/kit/00021_sms.sql`, class `seed`. It carries the lint marker and the audit actor line of ADR 0043 section 3.7.

```sql
CREATE TABLE sms_numbers (
    number text PRIMARY KEY CONSTRAINT sms_numbers_number_check CHECK (number ~ '^\+[1-9][0-9]{6,14}$'),
    tenant_id bigint NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX sms_numbers_tenant_id_idx ON sms_numbers (tenant_id);

CREATE TABLE sms_consent (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    tenant_id bigint NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    number text NOT NULL CONSTRAINT sms_consent_number_check CHECK (number ~ '^\+[1-9][0-9]{6,14}$'),
    kind text NOT NULL CONSTRAINT sms_consent_kind_check CHECK (kind IN ('opt_in', 'stop', 'start', 'help')),
    source text NOT NULL CONSTRAINT sms_consent_source_check CHECK (source ~ '^[a-z][a-z0-9_]{0,31}$'),
    source_ref text NOT NULL DEFAULT '' CONSTRAINT sms_consent_source_ref_check CHECK (octet_length(source_ref) <= 200),
    event_at timestamptz NOT NULL DEFAULT now(),
    created_at timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT sms_consent_opt_in_ref_check CHECK (kind <> 'opt_in' OR source_ref <> '')
);
CREATE INDEX sms_consent_number_idx ON sms_consent (tenant_id, number, id DESC);
CREATE UNIQUE INDEX sms_consent_proof_key ON sms_consent (tenant_id, number, kind, source, source_ref)
    WHERE kind = 'opt_in' OR source = 'inbound';

CREATE FUNCTION sms_consent_order() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    PERFORM pg_advisory_xact_lock(hashtextextended('sms-consent:' || NEW.tenant_id || ':' || NEW.number, 0));
    NEW.id := nextval(pg_get_serial_sequence('sms_consent', 'id'));
    RETURN NEW;
END $$;
CREATE TRIGGER sms_consent_order BEFORE INSERT ON sms_consent
    FOR EACH ROW EXECUTE FUNCTION sms_consent_order();

CREATE FUNCTION sms_consent_guard() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'DELETE' AND NOT EXISTS (SELECT 1 FROM tenants WHERE id = OLD.tenant_id) THEN
        RETURN OLD;
    END IF;
    RAISE EXCEPTION 'sms_consent is append-only' USING ERRCODE = 'restrict_violation';
END $$;
CREATE TRIGGER sms_consent_guard BEFORE UPDATE OR DELETE ON sms_consent
    FOR EACH ROW EXECUTE FUNCTION sms_consent_guard();
CREATE TRIGGER sms_consent_guard_truncate BEFORE TRUNCATE ON sms_consent
    FOR EACH STATEMENT EXECUTE FUNCTION sms_consent_guard();

CREATE TABLE sms_inbound_keys (
    source text NOT NULL CONSTRAINT sms_inbound_keys_source_check CHECK (source ~ '^[a-z][a-z0-9_]{0,31}$'),
    event_key text NOT NULL CONSTRAINT sms_inbound_keys_event_key_check CHECK (octet_length(event_key) BETWEEN 1 AND 200),
    event_id bigint NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT sms_inbound_keys_pkey PRIMARY KEY (source, event_key)
);

CREATE TABLE sms_messages (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    tenant_id bigint NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    idempotency_key text NOT NULL CONSTRAINT sms_messages_key_check CHECK (octet_length(idempotency_key) BETWEEN 1 AND 200),
    to_number text CONSTRAINT sms_messages_to_number_check CHECK (to_number ~ '^\+[1-9][0-9]{6,14}$'),
    from_number text NOT NULL CONSTRAINT sms_messages_from_number_check CHECK (from_number ~ '^\+[1-9][0-9]{6,14}$'),
    body text,
    status text NOT NULL DEFAULT 'sending' CONSTRAINT sms_messages_status_check
        CHECK (status IN ('sending', 'sent', 'failed', 'unknown')),
    error_code text NOT NULL DEFAULT '' CONSTRAINT sms_messages_error_code_check CHECK (error_code ~ '^([a-z0-9][a-z0-9_]{0,63})?$'),
    provider text NOT NULL DEFAULT '',
    provider_id text NOT NULL DEFAULT '' CONSTRAINT sms_messages_provider_id_check CHECK (octet_length(provider_id) <= 200),
    created_at timestamptz NOT NULL DEFAULT now(),
    claimed_at timestamptz NOT NULL DEFAULT now(),
    finished_at timestamptz,
    pruned_at timestamptz,
    vendor_redacted_at timestamptz,
    CONSTRAINT sms_messages_tenant_key_key UNIQUE (tenant_id, idempotency_key),
    CONSTRAINT sms_messages_sending_check CHECK (status <> 'sending' OR (body IS NOT NULL AND to_number IS NOT NULL))
);
CREATE INDEX sms_messages_limit_idx ON sms_messages (tenant_id, created_at);
CREATE INDEX sms_messages_open_idx ON sms_messages (claimed_at) WHERE status = 'sending';
CREATE INDEX sms_messages_prune_idx ON sms_messages (finished_at) WHERE pruned_at IS NULL AND status <> 'sending';
```

The `Down` part drops the four tables and the two functions.

8.2 The retention of a text. Each status apart from `sending` is a terminal status: `sent`, `failed`, and `unknown`. Each one has the same retention: the value of `SMS_RETENTION_DAYS`, counted from `finished_at`. After it, the prune sets `body` and `to_number` to `NULL` and sets `pruned_at`. It keeps the row: the tenant, the key, the status, the code, the provider ID, and the times. It never deletes a row. A `sending` row never stays: after 2 minutes the upkeep job gives it the status `unknown` (5.3). Reason: the body and the number of a person are personal data, and the row of the kit is not the record of the app. The key must stay (5.6). A row with no body and no number is small and names no person.

8.3 The storage policy at the vendor is explicit. `WithVendorStorage` has no default, and `Send` returns `ErrNotConfigured` with a `Try:` line that names `SMS_VENDOR_STORAGE` until the owner sets `keep` or `remove`. Reason: the vendor keeps the body and both numbers of each text in its own log by its own rule, and the page of the vendor states no end for that. A value that the owner did not choose must not become storage with no end for the texts of other people.

8.4 With `remove`, the prune of 8.2 also calls `Sender.Redact` for each pruned text with a provider ID and no `vendor_redacted_at`, and it sets that column after a success. A failed call stays for the next run. One run makes at most 500 such calls. With `keep`, the kit makes no such call, and the docs page says what the vendor keeps.

What the policy does not cover, in both modes: the numbers of a text at the vendor, and each inbound text at the vendor. The docs page states this, and it names the two calls of the vendor that an owner can use. Reason: the vendor page states a call that removes the body of one message. A setting that keeps a number or a body out of the log at the send exists as two parameters on the page, and what an account needs for them is not verified (10.6).

8.5 The upkeep job has the kind `sms_upkeep`. `Work` registers it with an interval of one hour. One run marks each `sending` row that is older than 2 minutes as `unknown` with the code `lost`, and then runs `Prune` with the cutoff of the retention when the retention is not zero.

8.6 Where a number of a person and a body are stored, how long, and what tenant removal does.

| Place | Holds | How long | Tenant removal |
|---|---|---|---|
| `sms_consent` | The number of the person | For the life of the tenant. The ledger has no prune. | The foreign key deletes the rows. |
| `sms_messages` | The number of the person and the body | The retention of 8.2. Then both are `NULL`. | The foreign key deletes the rows. |
| `sms_numbers` | The number of the tenant | Until `RemoveNumber` | The foreign key deletes the rows. |
| `sms_inbound_keys` | The message ID of the vendor and the ID of the event. No number, no body, and no tenant. | No end (7.5) | The rows stay. |
| `webhook_events.payload` of the source | The number of the person and the body of a reply | `WEBHOOKS_RETENTION_DAYS` (ADR 0044 section 5.8). Then `NULL`. | The foreign key deletes the rows (ADR 0044 section 5.3). |
| `webhook_events.event_key` of the source | The message ID of the vendor. No number and no body. | With the row | The same |
| A log line, an error text, a trace span, an audit event | Nothing: 4.3, 9.6 | | |
| The vendor | The body and both numbers of each text | The rule of the vendor, and the policy of 8.3 for the body of a sent text | `PurgeTenant` |

8.7 The ledger has no prune by age. Reason: a `stop` must hold for as long as the tenant can send, and an opt-in is the proof for each text that followed it. A later ADR on retention can add the erase of one number. With no row the state is "no" (6.1), so an erase is safe for the stop rule.

8.8 The ledger is append-only in the database. The trigger refuses each `UPDATE`, each `TRUNCATE`, and each `DELETE` of a row whose tenant still exists. A row leaves in one way only: the delete of its tenant. The foreign key then deletes the rows after the tenant row is gone, and the trigger lets that delete pass. Reason: an app bug, a trigger of another table, or a hand at the SQL prompt must not change a consent. The trigger does not use the trigger depth as the test. Reason: a delete from each trigger of the app has a depth above 1, so that test would let an unrelated trigger remove a `stop`. The package has no function that updates or deletes a row.

8.9 The ledger gets no audit trigger, and the other two tables get none. Reason: the ledger is itself the record of each change, with the source and the reference. An audit copy of a text would hold the body and the number for longer than the retention of 8.2.

8.10 `PurgeTenant` is the hook for the later ADR of tenant removal. With the policy `remove` it calls `Redact` for each text of the tenant that has a provider ID and no `vendor_redacted_at`. That ADR calls it before it deletes the tenant. With `keep` it does nothing and returns 0.

8.11 The four tables are kit tables. The schema assertion of ADR 0043 section 8.6 skips them with `SkipTablesOf`.

### 9. The Twilio adapter

9.1 The adapter and its config.

```go
package twilio

// DevAccountSID and DevAuthToken are the credentials that the adapter and the fake use in dev.
const (
	DevAccountSID = "ACdevfake00000000000000000000000000"
	DevAuthToken  = "dev-fake-token"
)

// Env holds the variables of the adapter. Load it with config.Load.
type Env struct {
	AccountSID string `env:"TWILIO_ACCOUNT_SID"`
	AuthToken  string `env:"TWILIO_AUTH_TOKEN"`
	APIBase    string `env:"TWILIO_API_BASE"`
	DevFakes   string `env:"SPINUP_DEV_FAKES"`
}

// New returns the adapter. It returns sms.ErrNotConfigured when no rule of 9.2 gives credentials.
func New(cfg config.Base, env Env, opts ...Option) (*Provider, error)

// WithTransport replaces the network. A test passes the transport of the fake.
func WithTransport(t http.RoundTripper) Option
```

`*Provider` implements `sms.Sender` and `sms.Receiver`. Its name is `twilio`. The name of its webhook source is `twilio_sms`. Reason for the longer source name: the vendor has other products with webhooks, and each one needs its own source.

9.2 The base URL and the credentials, in this order.

| Case | Base URL | Credentials |
|---|---|---|
| `TWILIO_API_BASE` is set | The value, by `httpc.APIBase` (ADR 0045 section 4). In production this fails the start. | The two variables, or the dev values when both are empty |
| `TWILIO_ACCOUNT_SID` and `TWILIO_AUTH_TOKEN` are set | `https://api.twilio.com` | The two variables |
| Each variable is empty, `cfg.Env` is `dev`, and `SPINUP_DEV_FAKES` is set | `<SPINUP_DEV_FAKES>/twilio` | The dev values |
| Each other case | none: `sms.ErrNotConfigured` | none |

One of the two variables with no value for the other is an error with a `Try:` line. Outside dev the adapter does not read `SPINUP_DEV_FAKES`. Reason: a fake must never serve a real tenant.

9.3 The send is one `httpc.Do` call: `POST /2010-04-01/Accounts/<account SID>/Messages.json`, with a form body of `To`, `From`, and `Body`, and with HTTP Basic of the account SID and the auth token. It sends no status callback address and no idempotency header. The time limit is 30 seconds. The account SID in the path is an ID and not a secret, so the rule of ADR 0045 section 3.2 holds: the credential is in a header.

9.4 The result of the send.

| Answer | Result |
|---|---|
| A 2xx status with a JSON body that has `sid` | Accepted. The provider ID is the `sid`. |
| 400 with the code 21610 in the JSON body | `OptedOut`, with the code `21610` |
| 400 with another code | `Rejected`, with the code of the vendor as text. With no readable code: `http_400`. |
| 401, 403, 404, 429 | `NotSent`, with the code `http_<status>` |
| Each other 4xx status | `Rejected`, with the code `http_<status>` |
| A 5xx status, a 2xx status with no `sid`, a 3xx status | `Unknown`, with the code `http_<status>` |
| An error of the dial step: `*net.OpError` with the operation `dial` | `NotSent`, with the code `dial` |
| Each other error with no complete answer, the time limit included | `Unknown`, with the code `network` |

Reason for the row of 401, 403, 404, and 429: the vendor refuses these before it works the text. A wrong credential or a busy account must not end each text of that hour for ever. Reason for the dial row: with no connection, no byte left the process, so a short loss of the network does not turn each text into an unknown one. Reason for the 5xx row: the page of the vendor says "try again later" for 503, and it does not say that a 5xx answer means no text (not verified). The kit takes the safe side.

An error of a call with no complete answer keeps the kind of the failure (dial or network) and never the text of the transport error.

9.5 `Redact` is one call: `POST /2010-04-01/Accounts/<account SID>/Messages/<message SID>.json` with the form body `Body=` and an empty value. A 2xx answer and a 404 answer are a success. Reason: the page of the vendor states this call for the removal of a body, and a message that is gone has no body.

9.6 The source. `Source()` returns a `webhooks.Source` with the name `twilio_sms`.

- `Verify` needs `Request.URL` (section 2) and the header `X-Twilio-Signature`. It decodes the body with `webhooks.DecodeForm`. It builds one text: the URL, then for each name of the form in byte order, the name and then its value, with nothing between them. The expected value is the standard base64 of the HMAC-SHA1 of that text with the auth token. The check compares in constant time. A missing header, an empty URL, and a body that does not decode all return `webhooks.ErrSignature`.
- A reply with a name that is present more than one time fails with `webhooks.ErrSignature`. The vendor sends one value for each name of a reply. With two values, the signature text equals the text of one value that joins them, so another value order can change the keyword and keep the signature.
- `Verify` checks the URL with and without the default port of its scheme (443 for https, 80 for http), as the validator of the vendor does. Both forms come only from `WEBHOOK_ORIGIN`.
- A reply with a form name that does not match `^[A-Z][A-Za-z0-9]*$` fails with `webhooks.ErrSignature`. The text of a value can hold a name: the body `Start Doing it` has the same signature text as the body `Start ` with the name `Doing it` and an empty value, and the second form is the keyword START. Each name of a reply on the page `messaging/guides/webhook-request` of the vendor (read 2026-12-10) matches the pattern. The check does not refuse a name only because it is unknown. Reason: a lost STOP is worse than the risk of an unknown name.
- The remaining limit: a split that gives a name of the correct form keeps the signature, for example the body `STARTBodySTOP` as the body `START` and the name `BodySTOP`. The check cannot see this split. The new name must sort after `Body` and before the next name of the reply. The key of the event stops a later copy, so the attack must change the first delivery in transit. TLS to the public route prevents this. The fix that ends the limit is the HMAC-SHA256 signature of the vendor, which covers the body as bytes. Section 10.6 lists it as open.
- `Meta` returns the type `message` and the key of the value `MessageSid`. A body with no `MessageSid` is an error.
- The signature holds no time. A copy of a request passes the check for ever. The row of the event store with its key stops it (ADR 0044 section 5.8), and after the removal of a tenant the key table of 7.5 stops it.

Reason for SHA-1: it is the rule of the vendor. An adapter cannot pick the hash.

9.7 `ParseInbound` reads `MessageSid`, `From`, `To`, and `Body`. When the field `OptOutType` is present, it sets the keyword: `STOP`, `START`, and `HELP` give the three keywords. Reason: with the opt-out service of the vendor turned on, the owner can change the words in the console, and the vendor then names the kind in that field.

9.8 `EventType()` returns `message`. A text with pictures arrives as a text: the adapter reads no media field.

9.9 The address that the owner gives the vendor for each number is the URL that `webhooks urls` prints for `twilio_sms`. The signature covers that exact text. The docs page says: copy the printed line, add no slash and no query, and set the method of the address to `POST`. Reason for the method: the vendor lets the owner pick the method, and the public route of ADR 0044 takes only `POST`. The app calls `SetNumber` for the number first. A reply that arrives before the allocation is `unresolved` and stays so (7.4).

### 10. The fake and its provenance

10.1 The fake follows `retellfake`.

```go
package twiliofake

type Options struct {
	// AccountSID and AuthToken are the credentials that the fake accepts and signs with. Empty means the dev values.
	AccountSID string
	AuthToken  string
	// Now is the clock. Zero means time.Now.
	Now func() time.Time
	// Client sends the replies. Zero means a client with a time limit of 10 seconds.
	Client *http.Client
}

func New(o Options) *Fake
// Handler serves the API of the vendor and the control routes of 10.3.
func (f *Fake) Handler() http.Handler
// Transport returns a transport that serves each request from the fake with no socket.
func (f *Fake) Transport() http.RoundTripper
// Requests returns each API request that the fake got: method, path, and body.
func (f *Fake) Requests() []Request
// FailNext makes the next request on path answer with status and, when code is not 0, the vendor code.
func (f *Fake) FailNext(path string, status, code int)
// AddNumber makes a sender number. inboundURL is the address that gets the replies to it. It can be empty.
func (f *Fake) AddNumber(number, inboundURL string)
// Messages returns each text that the fake accepted. The body is empty after a redact.
func (f *Fake) Messages() []Message
// Blocked reports whether the person stopped texts of the sender number.
func (f *Fake) Blocked(sender, person string) bool
// Inbound sends one reply of a person: a signed form request to the inbound address of the number.
func (f *Fake) Inbound(ctx context.Context, in InboundInput) (messageSID string, err error)
// Sign returns the header value for a request to address with the form.
func Sign(authToken, address string, form url.Values) string
// Form returns the form of one reply. A test posts it straight to a handler.
func Form(accountSID, messageSID string, in InboundInput) url.Values

// InboundInput describes a synthetic reply.
type InboundInput struct {
	From, To, Body string
	// OptOutType is sent as the field of that name when it is not empty.
	OptOutType string
}

// Provenance lists each behavior of the fake.
var Provenance []devfakes.Fact
```

10.2 Each payload that the fake builds is synthetic. A number in a test is from the range that is reserved for fiction, for example `+15555550100`.

10.3 The control routes, for dev. `POST /_fake/numbers` with `{"number": "...", "url": "..."}` calls `AddNumber`. `POST /_fake/inbound` with the fields of `InboundInput` calls `Inbound` and answers with the message ID. `GET /_fake/messages` lists the texts that the fake accepted. Reason: an owner with no vendor account must see a text "arrive" and must send a `STOP`.

10.4 The fake applies the keyword rule of the vendor: a reply with a stop word blocks the person for that sender number, and a reply with a start word removes the block. A send to a blocked person answers 400 with the code 21610.

10.5 The entries. Each page is under `https://www.twilio.com/docs/`, apart from T10, and each one was read on 2026-12-10. That day is also the date of each entry with no page.

| ID | Behavior of the fake | Page | Status |
|---|---|---|---|
| T1 | The base address of the API is `https://api.twilio.com`. A send is `POST /2010-04-01/Accounts/{AccountSid}/Messages.json` with a form body. | `messaging/api/message-resource` | verified |
| T2 | Each API call needs HTTP Basic with the account SID and the auth token. | `usage/requests-to-twilio` | verified |
| T3 | A call with wrong credentials answers 401. | `usage/twilios-response` | partly: the page states 401 for credentials that are missing or not valid. The body, the code 20003, and the answer for another account SID in the path are guesses (read 2026-12-10). |
| T4 | A send needs `To`, `Body`, and `From`. | `messaging/api/message-resource` | partly: the page states a recipient, a sender, and content, and also allows a messaging service, media, or a content template. The fake does not. The 400 answer and the codes for a missing field are guesses (read 2026-12-10). |
| T5 | An accepted send answers 201 with JSON that has `sid` and the status `queued`. | `messaging/api/message-resource` | verified |
| T6 | An error answer is JSON with `code`, `message`, `more_info`, and `status`. | `usage/twilios-response` | verified |
| T7 | A body of more than 1600 characters answers 400. | `messaging/api/message-resource` | partly: the page states the limit, and the status and the code are a guess |
| T8 | A send from a number that the fake does not have answers 400. | none | assumed. Reason: the vendor sends only from a number of the account. The status and the code are a guess. |
| T9 | A send to a person who stopped texts of the sender number answers 400 with the code 21610. | `api/errors/21610` | partly: the page states the code and its cause, and the status is a guess |
| T10 | A reply with one of the stop words blocks the person for that sender number, and a reply with `START` or `UNSTOP` removes the block. The reply still goes to the inbound address. | `https://help.twilio.com/articles/223134027` | partly: read as a summary of the page. That the reply still reaches the webhook is a part of that summary. |
| T11 | A reply is a `POST` with a form body: `MessageSid`, `AccountSid`, `From`, `To`, `Body`, `NumMedia`, and `NumSegments`. | `messaging/guides/webhook-request` | partly: the page states the form encoding and the fields. The method is a setting of the number at the vendor, and the fake always sends `POST`. Each name of a reply on the page is a capital letter followed by letters and digits. The source refuses a reply with a name of another form (9.6). |
| T12 | The reply has the header `X-Twilio-Signature`: the base64 of the HMAC-SHA1, with the auth token, of the full URL followed by each form name and value in the order of the names. | `usage/webhooks/webhooks-security` | partly: the page states the full URL, the parameters sorted by name and appended, HMAC-SHA1, and the auth token as the key. It does not state the join of a name and a value, the byte order, the base64 step, or the rule for a repeated name. The account can switch to HMAC-SHA256, and the adapter supports only the default (read 2026-12-10). |
| T13 | The fake sends `OptOutType` only when the input names it. | `messaging/tutorials/advanced-opt-out` | verified: the field exists only with the opt-out service of the vendor |
| T14 | `POST .../Messages/{Sid}.json` with an empty `Body` removes the body of the text and answers 200. For an unknown ID it answers 404. | `messaging/api/message-resource` | partly: the page states the call, and both statuses are a guess |
| T15 | The fake sends a reply one time and does not send it again after a failure. | none | assumed. Reason: the retry rule of the vendor for this webhook was not read. |
| T16 | `POST /_fake/numbers` makes a sender number. | none | control. Reason: an owner with no vendor account needs a number in dev. |
| T17 | `POST /_fake/inbound` sends one reply. | none | control. Reason: in dev no phone sends a text. |
| T18 | `GET /_fake/messages` lists the accepted texts. | none | control. Reason: in dev no phone shows a text. |

10.6 Not verified, and so open in the design:

- An idempotency value for a send. No page that was read names one. The promise of 1.2 does not depend on one.
- The meaning of a 5xx answer of a send (9.4).
- The text and the conditions of the answers that the vendor sends to a keyword by itself (6.6).
- How the vendor signs a form with a name that is present more than one time (9.6). The pages do not say. This point no longer affects safety: the source refuses such a reply.
- The HMAC-SHA256 signature of the vendor, which covers the body as bytes. It ends the remaining limit of 9.6. The pages that were read do not state its header and its text (not verified). The adapter supports only HMAC-SHA1.
- What the vendor does with the answer 204 and an empty body of the webhooks module. The page on the request says that the vendor expects its markup language in the answer, and it states no rule for an empty answer. If the vendor needs another answer, ADR 0044 needs an addition for the answer of a source. The real-vendor smoke of the app must prove this first, before each other point.
- How long the vendor keeps a text, and what an account needs for the two send parameters that keep a body or a number out of its log (8.4).
- Whether a number that is also bound to a voice vendor by a phone trunk still sends and gets texts through this API. The plan of the first user depends on it.
- The time field of a reply (6.7), and the retry rule of the vendor for a reply (T15).

10.7 The dev program `api/cmd/fakes/main.go` of ADR 0046 section 5.2 gets one line from the docs page: `devfakes.Fake{Name: "twilio", Handler: twiliofake.New(twiliofake.Options{}).Handler()}`.

### 11. The pack, the wiring, and the install path

11.1 The pack new: `internal/templates/packs/sms/` holds: `pack.toml` (`requires = ["auth", "jobs", "webhooks"]`), the kit migration (`seed`), the file `api/internal/sms/sms.go` (`scaffold`), and the fragment `fragments/agents-rows.md.tmpl`. It has no page and no generator. Reason: the texts of an app show in the pages of the app, next to the thing that they are about, and no file of the module comes from `spinup.toml`.

11.2 The scaffold file has the function `func HandleInbound(ctx context.Context, tx pgx.Tx, tenantID int64, in kitsms.Inbound) error`. It returns nil, and a comment shows how to store a reply in a table of the app. The comment says that an error makes the event run again, and that the ledger row of a keyword is stored before the call and stays (6.4).

11.3 Both `main.go` templates get a branch for the module: `internal/templates/packs/api/files/api/cmd/api/main.go.tmpl` and `internal/templates/packs/jobs/files/api/cmd/worker/main.go.tmpl`. The branch:

- loads `twilio.Env` and `kitsms.Env`, and calls `twilio.New`. For `sms.ErrNotConfigured` it logs one warning with a `Try:` line and goes on with no sender and no receiver.
- calls `kitsms.New` with the options of `kitsms.Env`, and with `WithReceiver` when the adapter exists.
- with a receiver, appends `smsSvc.Binding(appsms.HandleInbound)` to the list of `appwebhooks.Bindings()` before the webhooks module is built. Both processes do this (ADR 0044 section 4.7).
- in the API, adds `app.WithCommand("sms", smsSvc.Command())`. In the worker, calls `smsSvc.Work(worker)`.

The code of the app gets the service from the owner: a job that sends a text needs it in the `Deps` of the jobs package of the app. The docs page shows the two lines. Reason: `Deps` is a scaffold file of the app, and a template cannot add a field to it.

11.4 The install path into an app that exists is the path of ADR 0044 section 11.4, with these differences: the module `webhooks` is added first, the module name is `sms`, the kit migration is 00021, and the check is `sms-wired`. The text of the next steps is in new: `internal/modules/sms.go`. It starts with the review rule of ADR 0044 section 11.5: check the two `main.go` files after the merge, and add only what is missing. It then names the four variables that have no default or that the owner must choose, `spinup db migrate`, `spinup doctor`, the scaffold file, the line for `api/cmd/fakes/main.go`, and the docs page. It does not say that `module add` leaves the `main.go` files alone.

11.5 The pack change needs no codemod. Each template change is inside a branch of the module, and the change of the webhooks branch (the list of bindings as a variable) gives the same program for an app with no `sms` module. The digest note is `none`.

### 12. The command

| Command of the app binary | Output |
|---|---|
| `sms list [--tenant <id>] [--status <status>] [--limit <n>]` | One line for each text, newest first: the row ID, the tenant, the status, the code, the provider ID, and the times. It never prints a number or a body. The default limit is 50. |
| `sms consent --tenant <id> --number <number>` | The state, and each ledger row of the number: the kind, the source, the reference, and the time. |
| `sms prune --before <duration>` | `pruned <n> texts` |

Each error ends with a `Try:` line. Reason for the consent command: when a person asks why a text came, the operator must find the proof with one command.

### 13. The environment variables

| Name | Secret | Default | Meaning |
|---|---|---|---|
| `TWILIO_ACCOUNT_SID` | no | none | The account ID at the vendor. |
| `TWILIO_AUTH_TOKEN` | yes | none | The token for each send and for the signature check of each reply. |
| `TWILIO_API_BASE` | no | empty | A base URL of a fake. Empty means the real API. A value in production fails the start. |
| `SMS_VENDOR_STORAGE` | no | none. With no value no text goes out (8.3). | `keep` or `remove`. |
| `SMS_MAX_PER_DAY` | no | `100` | The send limit of each tenant for 24 hours. The range is 1 to 100000. A value outside it fails the start. |
| `SMS_RETENTION_DAYS` | no | `30` | The age at which the worker removes the body and the number of a finished text. `0` keeps them. The range is 0 to 3650. |
| `WEBHOOK_ORIGIN` (ADR 0044) | no | ADR 0044 section 8 | The origin of the address that the vendor signs. |
| `SPINUP_DEV_FAKES` (ADR 0046) | no | none | The address of the dev server for fakes. Read only in dev. |

```go
// Env holds the variables of the module. Load it with config.Load.
type Env struct {
	VendorStorage string `env:"SMS_VENDOR_STORAGE"`
	MaxPerDay     int    `env:"SMS_MAX_PER_DAY" default:"100"`
	RetentionDays int    `env:"SMS_RETENTION_DAYS" default:"30"`
}

// Options checks the values and returns the options for them. An empty storage value gives no option.
func (e Env) Options() ([]Option, error)
```

The token goes through `spinup secrets` on a VM and through `.env` in dev. Until a later ADR gives the deploy a way to pass a plain variable, a production value of each other name goes into a file of the secrets directory.

One auth token signs each reply of the account. It is not for each tenant. The tenant comes from the number that got the reply (6.4).

### 14. The doctor check

14.1 The check `sms-wired` is in new: `internal/doctor/smswired/`. It runs only when the lock holds the pack `sms`. It registers itself in `init()`. The main loop adds the blank import to `cmd/spinup/wire_gen.go`.

14.2 It fails, with a `Try:` line that names the docs page, in each of these cases.

- No Go file under `api/cmd/api/` or `api/internal/` calls the method `Binding` of the kit service. Then no reply reaches the ledger, and a `STOP` does nothing.
- No Go file under `api/cmd/worker/` or `api/internal/` calls the method `Binding`. The worker runs the handler of a reply, so it needs the same binding.
- No Go file under `api/cmd/worker/` or `api/internal/` calls the method `Work` of the kit service. Then no text is pruned.
- The file `api/internal/sms/sms.go` or the file `api/db/kit/00021_sms.sql` is missing.

14.3 The check reads each Go file under the named directories (ADR 0044 section 13.4). It reads no variable and no secret. A value of the service is one of these: a variable that gets the result of `sms.New` in an assignment, a short declaration (`x, err := sms.New(...)`), or a `var` declaration (`var x, err = sms.New(...)`), or a variable, a parameter, or a field of the type `*sms.Service`. A call of the same method on another value does not count.

### 15. Tests and docs

15.1 The tests of the two helpers need no database. `PublicURL`: a request that the server sees as `http://127.0.0.1:8080/api/webhooks/x?a=1` gives the origin with that path and query, a `Host` header and an `X-Forwarded-Host` header change nothing, and an escaped path stays as it is. `DecodeForm`: a normal body, a name two times, a plus sign and a percent escape, a body that does not parse, and a body over the pair limit. The handler test of the module shows that a source gets the URL.

15.2 The tests of the service need PostgreSQL. They use `smstest.Sender`, which records each request and returns a programmed result. The tests that guard a rule of this ADR are these: no consent gives `ErrNoConsent` and zero requests. One opt-in and five calls with one key, three of them at the same time, give one request. Each row of 5.3 and of 5.4. A claim that is older than 2 minutes becomes `unknown`, and a new call makes no request. A call with the key of a pruned text makes no request. A stop row blocks the next send, and a start row opens it. Consent in tenant A does not open tenant B. `OptIn` two times with one reference makes one row, and a third call with that reference after a `stop` changes no state (6.2). Two inserts for one number from two transactions: the second one waits for the commit of the first one, and the state follows the order of the commits (6.8). The limit refuses call 101, and a `failed` text does not count. A `From` of another tenant is refused. An `UPDATE`, a direct `DELETE`, a `TRUNCATE`, and a `DELETE` from a trigger of another table fail, and the delete of the tenant removes its rows (8.8). A marker in a number and in a body is in no log line and no error text. The prune removes the body and the number, keeps the row, and with `remove` calls `Redact` one time.

15.3 The tests of the adapter use `Fake.Transport` and bind no socket. They cover each row of 9.2 and of 9.4, the single request of a send with a transport that fails after the request left, the signature check with the vectors of the fake, a signature for the external URL that passes when the request has a local address, a changed value, a changed URL, a missing header, and an empty URL. One test of the fake uses a real listener for `Inbound`.

15.4 The flow test needs PostgreSQL. It builds a webhooks module with the binding of the service, lets the fake send a signed `STOP`, runs the job with `webhookstest.Run`, and checks the ledger row with the source `inbound` and the message ID. The next `Send` to that person makes no request. A second copy of the reply makes no second row. A reply to a number of no tenant is `unresolved`.

Four tests of the binding guard the consent rules. A `handle` that fails each time: after the last try the event is `failed`, the ledger holds one `stop` row, and the next `Send` makes no request (6.4). A `start` whose event arrived before a `stop` and runs after it adds no row, and the state stays `stop` (6.7). A number that moved to a second tenant after the removal of the first one: a copy of an old `start` of the first tenant is `unresolved` and writes no row in the second tenant (7.5). A reply that arrived before the start of the allocation is `unresolved`, also after a replay (7.4).

15.5 The page new: `docs/build/texts.md` covers: a send from a job with `Final`, the key rule, the four results with what the job does, the consent calls with a source and a reference, the consent rules of 6.2, 6.4, 6.7, and 6.8, the keywords and what the vendor does by itself, the numbers of a tenant with the rules of 7.4 and 7.5, the storage policy with what it does not cover, the table of 8.6, the variables, the dev flow with the fake and its control routes, a test with `smstest`, the limits of 1.3 and 1.4, the list of 10.6, and the install path as numbered steps. The page new: `docs/build/webhooks.md` of ADR 0044 gets a section on the two helpers.

## Not done, with the reason

- No status callback, so no delivery state of a text (1.4). Reason: the first user needs to know that a text went out, not that a phone got it. A callback is a second source with its own deduplication, and it can land with the first user that needs it. It would also settle an `unknown` text.
- No answer of the kit to a keyword (6.6).
- No lookup of an `unknown` text at the vendor. Reason: the list call of the vendor filters by number and by day, and a match by those two is a guess, not a proof.
- No erase of one number from the ledger (8.7). A later ADR on retention.
- No binding of the signed address to one allocation of a number. The rules of 7.4 and 7.5 stop each copy of a reply that the app stored, and each reply that arrived before the allocation. They do not stop a signed request that never reached the app and that arrives after the number went to a second tenant. It resolves to the tenant that holds the number at that time. Such a request exists only for someone who can read the traffic between the vendor and the app, or who holds the auth token. Reason: the binding needs one address for each allocation and a path for the address to the resolver, and the event of ADR 0044 holds no address. A later ADR can add both.
- No limit from a billing plan (5.9), and no send window by the hour of the day. Reason: both are rules of an app.
- No page (11.1), and no audit events (8.9).
- No second adapter, no picture, no messaging service of the vendor as the sender, and no purchase of a number.
- No template store for bodies. Reason: the app writes the text.
- No registration of a sender with the carriers. Reason: the owner does it at the vendor, and it has a lead time that no code changes.

## Consequences

- A text to a person with no consent in the tenant cannot go out: the check is in the one function that sends.
- A job that runs ten times sends one text. In the one case where the kit cannot know, it sends nothing more and says so.
- A `STOP` of a person stops each text of that tenant, with one row that names its source. The row holds when the code of the app fails, and an older `START` that runs late does not remove it.
- A copy of a call that writes an opt-in adds no row. A new consent needs a new reference.
- A number that goes to a second tenant brings no consent and no old reply with it.
- The owner must choose what the vendor keeps before the first text goes out. No default exists.
- A phone number of a person is in two kit tables and, for the retention time, in the event store. Each place has a stated end, apart from the ledger, which ends with the tenant.
- A vendor that signs the public URL works behind a proxy and a tunnel, because the address comes from one setting.
- The first real-vendor smoke has a list: section 10.6.

## Notes on acceptance

- The live check of the webhook answer remains open and must run before the other live checks (section 10.6).
- ADR 0054 section 1.6 amends purchased numbers, allocation times, and cleanup.
- ADR 0056 section 2.6 refuses sends for inactive tenants.

## Amendment 2026-12-13

The status stays Accepted.
The signature joins each form name and value without a separator.
A sender can put a field sequence into the body and preserve the signature while changing the parsed fields.
The signature check alone cannot authorize an inbound text.

The optional `sms.InboundConfirmer` interface checks the parsed text before step 2 of resolution.
The service confirms before it records the inbound key or reads a tenant row.
The adapter reads `GET /2010-04-01/Accounts/{AccountSid}/Messages/{Sid}.json` with the client and credentials of `Send`.
The message must exist with `direction` equal to `inbound`.
Its `from`, `to`, and `body` must match the parsed text exactly.
The adapter keeps the response size limit of `kit/httpc`.

A missing message or a mismatch causes a permanent refusal through `webhooks.Fail` with `webhooks.ErrUnresolved`.
The worker marks the event `unresolved` and cancels its job.
This rule applies to the resolver and the handler.
The service logs a warning with `code=sms_inbound_refused` and the event ID.
The warning contains no body or number.

A network failure, a 429 response, or a 5xx response causes a temporary failure through `webhooks.Fail`.
The worker keeps the event pending and retries the job within its attempt limit.
Other read failures also permit a retry, including invalid JSON and a refusal of the credentials.
Neither an error nor a log contains a body, a number, or a credential.

Confirmation adds one extra read for each inbound text before resolution.
The handler confirms again because the binding passes the raw payload without a confirmed value.
Thus a normal event uses two reads.
A replay with an assigned tenant still confirms in the handler.
The binding opens the event transaction before either call, so each read occurs within that transaction.

After confirmation, the service accepts a keyword only when the trimmed body has one word.
It removes the keyword from each other text and passes that text as a normal reply.
The fake stores inbound texts before delivery and serves the message read for inbound and sent texts.
Entry T34 of `twiliofake.Provenance` cites the [Messages resource page](https://www.twilio.com/docs/messaging/api/message-resource) for the read fields.

## Appendix A: Verification of the claims

| Claim | Evidence |
|---|---|
| The request type and the note on a later field | `docs/adr/0044-signed-webhooks.md` sections 3.1 and 3.2 |
| The two helpers are listed as not done | `docs/adr/0044-signed-webhooks.md`, "Not done" |
| The prune keeps the key | `docs/adr/0044-signed-webhooks.md` section 5.8 |
| The standard transport sends a write with no idempotency header one time | `docs/adr/0045-outbound-http-client.md` section 2.7 |
| The `_API_BASE` rule | `docs/adr/0045-outbound-http-client.md` section 4 |
| The fake rules and the dev program | `docs/adr/0046-voice-provider.md` sections 5 and 6 |
| A job runs again, and a unique job is not a unique run | `kit/jobs/jobs.go`, `kit/jobs/worker.go` |
| The small interfaces for a pool and a transaction | `kit/audit/audit.go` |
| The ledger triggers: the ID that the trigger gives after the lock, the wait of a second insert for the commit of the first one, the refusal of a delete from a trigger of another table, and the cascade delete of a tenant at the levels read committed and repeatable read | PostgreSQL 18.6, test tables on the test server of the run, 2026-12-10 |
| The event holds its ID, its key, and its arrival time, and the removal of a tenant deletes its events | `docs/adr/0044-signed-webhooks.md` sections 4.1, 5.1, and 5.3 |
| A failed handler rolls the transaction of the event back | `docs/adr/0044-signed-webhooks.md` section 7.3 |
| The app wiring of a module with a worker part | `internal/templates/packs/jobs/files/api/cmd/worker/main.go.tmpl` (the billing branch) |
| The vendor facts | section 10.5 |

## Appendix B: Units

- M4c-1: the field and the two helpers of section 2, in the webhooks package of ADR 0044. It needs no other unit of this step.
- M4c-2: the package `sms` with `smstest`, and kit migration 00021. It needs no other unit of this step.
- M4c-3: the packages `twilio` and `twiliofake`. After M4c-1 and M4c-2, and after unit M3c-2 of ADR 0049, which makes the provenance type.
- M4c-4: the pack `sms`, the wiring, the doctor check, and the docs. After M4c-3, and after unit M3c-3 of ADR 0049, which edits the same templates.
