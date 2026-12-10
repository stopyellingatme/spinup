# ADR 0044: Signed webhooks and public vendor routes

Status: proposed (lane ARCH2, 2026-12-10). The owner accepts it before a lane builds from it.
Date: 2026-12-10
Extends: ADR 0028 (the kit migration space), ADR 0043 (tenancy)
Related: ADR 0032 section 8 (the billing webhook, which does not change), ADR 0045 (the outbound HTTP client), ADR 0046 (the voice provider), ADR 0047 (tenant jobs)

## Context

An app that works with a vendor gets signed HTTP requests from that vendor. A request reports an event: a call ended, a message arrived, a payment changed.
The only webhook in the kit today is the Stripe webhook of the billing module (`kit/x/billing/webhook.go`). It is built into that module, and its table `billing_events` holds Stripe data only.
The next apps need the same mechanics for other vendors. This ADR fixes one module for them.

A study of the code on 2026-12-10 (base `c1632d14` plus ADR 0043) found these facts. Appendix A has the evidence.

- `kit/app/app.go` has one `http.ServeMux` and one middleware chain. Each route passes each middleware of `app.WithMiddleware`: the session middleware with its CSRF check, the flags middleware, and the API key middleware.
- A request with an `Authorization: Bearer` header therefore meets the API key check before the handler. A key that is not valid gets 401. A vendor request is not a key request.
- The default chain has no body limit. `httpx.MaxBody` is a middleware that a route adds by itself.
- `httpx.DecodeJSON` refuses an unknown field (ADR 0027). A vendor adds fields without notice.
- `spinup dev` sets `PUBLIC_ORIGIN` to the localhost address of the web app. The process environment wins over the dotenv file. So `PUBLIC_ORIGIN` cannot hold the address of a public tunnel in dev.
- A vendor request has no session. After ADR 0043 the tenant of a request comes from the session or from an API key. A vendor request has neither.
- A tagged config field also reads the file `NAME` in the secrets directory (`kit/config/config.go`). The production Compose file mounts that directory. So a new secret needs no change of a managed file.

The owner fixed these decisions before this ADR. They are not open here.

- The module is a kit package and a pack. It follows the pattern of the billing webhook: verify, store once, queue a job in the same transaction.
- The event store has a tenant column that can be empty. The tenant comes from the payload, through a resolver that the app writes.
- The admin view is behind the operator guard of ADR 0043.
- The billing webhook does not move onto this module.

## Decisions

### 1. Promise and limits

1.1 The promise. A vendor event with a valid signature is stored exactly once, and its handler commits its database writes exactly once. A request with a signature that is not valid changes nothing. A vendor request reads no session and no API key.

1.2 The limits. The module does not make a call to a vendor. It does not parse a form body, and it does not check a signature over a URL: both come with their first user in a later ADR. It has no rate limit: a later ADR adds one for each public route. A handler that calls an external service can repeat that call after a failure, because only the database writes are in the transaction.

1.3 The parts. The kit package is new: `kit/x/webhooks/`. The pack is new: `internal/templates/packs/webhooks/`. The pack requires `auth` and `jobs`. Reason: the event table names `tenants`, the admin routes use the operator guard, and the work runs in a job.

### 2. The public route in `kit/app`

2.1 `kit/app` gets one option and one option type. The file is `kit/app/options.go`.

```go
// DefaultPublicMaxBody is the body limit of a public route with no PublicMaxBody option: 1 MiB.
const DefaultPublicMaxBody = 1 << 20

// PublicOption changes one public route.
type PublicOption func(*publicRoute)

// PublicMaxBody sets the body limit of the route in bytes. A value below 1 panics.
func PublicMaxBody(n int64) PublicOption

// WithPublicRoute mounts handler on pattern outside the middleware of WithMiddleware.
// Use it for a route that a vendor calls with a signature. The handler checks the signature itself.
func WithPublicRoute(pattern string, handler http.Handler, opts ...PublicOption) Option
```

2.2 The pattern needs a method and a path that starts with `/api/`, for example `POST /api/webhooks/{source}`. `app.New` panics for another pattern, and for a nil handler. Reason: the proxy and the static file handler already send `/api/` to the Go routes, and a route with no method would also answer a browser `GET`. A wrong pattern is a programming error, as a duplicate pattern is today.

2.3 The route is registered on the one mux of the app. Reason: a duplicate pattern still stops the start, the tracing handler still finds the pattern for the span name, and the dev route list still shows the route.

2.4 The order of the chain. The default middleware stays first: request ID, recover, access log, security headers, default cache control, the request deadline, and the dev tools in dev. A new step comes next. It asks the mux for the pattern of the request. When the pattern is a public route, the step puts the body limit on the request and calls the mux. It calls no middleware of `app.WithMiddleware`. For each other request the step calls the next middleware, as today.

2.5 What a public route gets: the request ID, the panic recovery, the access log line, the security headers, the request deadline, the trace span, and a body limit. What it does not get: the session, the CSRF check, the flags of a user, and the API key check. `auth.UserFrom` returns no user. Reason: ruling of the main loop on the mount point. A vendor request with a `Bearer` header must not meet the key check, and it must not use the quota of a key.

2.6 The body limit uses `http.MaxBytesReader`. A handler that reads past the limit gets `*http.MaxBytesError` and answers 413. A public route always has a limit. Reason: the route has no sign-in in front of it, so each caller on the internet can send a body.

2.7 A handler of a public route must not use `RequireUser`, `RequireRole`, or `RequireOperator`. Those guards answer 500 when the session middleware did not run. The docs page states this rule.

2.8 `kit/app` is a stable package. The unit adds four names and changes none. The main loop adds the lines to `kit/api/current.txt`.

### 3. The source: the vendor part

3.1 A source is one vendor endpoint. An adapter package of a vendor implements it. The app does not write it.

```go
package webhooks

// Request is one vendor request after the body limit.
type Request struct {
	// Header holds the request headers.
	Header http.Header
	// Body holds the raw body bytes, exactly as they arrived.
	Body []byte
	// Now is the time of the check. Tests set it.
	Now time.Time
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
```

3.2 `Request` is a struct. Reason: a later vendor signs the public URL of the request. A later ADR then adds one field, and no source that exists changes.

3.3 The event key rule. The key is what the vendor says is unique for one event. A vendor with an event ID gives that ID. A vendor with no event ID gives a value that the adapter builds from the payload, and the ADR of the adapter states the rule. A key never depends on the time of arrival. Reason: a vendor sends one event more than once, and the store refuses the second copy by the key.

3.4 `Verify` runs before any database work. Reason: a request with a bad signature must cost no query.

### 4. The binding: the app part

4.1 The app binds each source to a resolver and to handlers.

```go
// Event is one stored event.
type Event struct {
	ID         int64
	Source     string
	Type       string
	Key        string
	// TenantID is 0 in the resolver, and 0 for an event that belongs to no tenant.
	TenantID   int64
	// Payload is the raw body.
	Payload    []byte
	ReceivedAt time.Time
	// Attempt is the number of this try. The first try is 1.
	Attempt    int
}

// Resolver finds the tenant of one event from its payload. It reads with tx.
// It returns 0 and no error for an event that belongs to no tenant.
// It returns ErrUnresolved when the event names an object that the app does not know.
type Resolver func(ctx context.Context, tx pgx.Tx, ev Event) (tenantID int64, err error)

// Handler works one event. It writes with tx. The commit of tx also marks the event as done.
type Handler func(ctx context.Context, tx pgx.Tx, ev Event) error

// ErrUnresolved marks an event whose tenant the app cannot find.
var ErrUnresolved = errors.New("webhooks: the tenant of the event is not known")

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
```

4.2 The resolver is required for each binding. Reason: the tenant never comes from a guess. An app with one event stream for the whole account writes a resolver that returns 0.

4.3 The resolver and the handler run in the job, not in the request. Reason: the vendor waits only a short time for the answer, and a resolver query must not run before the event is safe in the store.

4.4 An SQL query of a resolver finds a tenant by a vendor ID. In the sqlc files of the app that statement carries the annotation `-- spinup:tenant-scope resolver: <reason>` of ADR 0043 section 8.3. A handler query carries the tenant predicate with `ev.TenantID`, as each other query does.

4.5 An event type with no handler and no `Default` is stored with the status `ignored`. No job runs for it. Reason: a vendor adds event types, and an operator can still see that they arrive.

4.6 The module and its options.

```go
// New checks the bindings and returns the module. It fails for a source name that is used twice,
// for a name that does not match the pattern, and for a binding with no source or no resolver.
func New(pool *pgxpool.Pool, bindings []Binding, opts ...Option) (*Module, error)

type Option func(*Module)

// WithJobs sets the client that queues the work. The API process needs it.
func WithJobs(c *jobs.Client) Option
// WithOrigin sets the external origin (section 8). The command urls needs it.
func WithOrigin(origin string) Option
// WithMaxBody sets the body limit of each binding with no limit of its own. The default is 1 MiB.
func WithMaxBody(n int64) Option
// WithMaxAttempts sets the number of tries of one event. The default is 8.
func WithMaxAttempts(n int) Option
// WithRetention sets the age at which the worker removes a finished event. Zero keeps each event.
func WithRetention(d time.Duration) Option
func WithLogger(l *slog.Logger) Option
// WithClock sets the clock. Tests use it.
func WithClock(now func() time.Time) Option

// Pattern is the pattern of the public route.
const Pattern = "POST /api/webhooks/{source}"

// ServeHTTP is the handler of the public route.
func (m *Module) ServeHTTP(w http.ResponseWriter, r *http.Request)
// MaxBody returns the largest body limit of the bindings.
func (m *Module) MaxBody() int64
// URL returns the address that the vendor of source calls: <origin>/api/webhooks/<source>.
func (m *Module) URL(source string) (string, error)
// Routes returns the admin routes (section 9).
func (m *Module) Routes(a *auth.Auth) func(*http.ServeMux)
// Work registers the job kinds of the module on the worker.
func (m *Module) Work(w *jobs.Worker)
// Command returns the app command webhooks (section 9).
func (m *Module) Command() func(ctx context.Context, args []string) error
// Replay queues one stored event again.
func (m *Module) Replay(ctx context.Context, id int64, force bool) error
// Prune removes each finished event that arrived before the cutoff.
func (m *Module) Prune(ctx context.Context, before time.Time) (int64, error)
```

4.7 The API process and the worker process build the module from the same bindings. The pack gives the app one file for them, `api/internal/webhooks/webhooks.go` (class `scaffold`), with the function `func Bindings() []kitwebhooks.Binding`. Reason: the API needs the sources to verify and to know which types have a handler, and the worker needs the resolvers and the handlers. One list cannot drift.

### 5. The event store

5.1 Kit migration `00019_webhook_events.sql` is the next free number after ADR 0043. The file is new: `internal/templates/packs/webhooks/files/api/db/kit/00019_webhook_events.sql`, class `seed`. It carries the lint marker and the audit actor line of ADR 0043 section 3.7.

```sql
CREATE TABLE webhook_events (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    source text NOT NULL CONSTRAINT webhook_events_source_check CHECK (source ~ '^[a-z][a-z0-9_]{0,31}$'),
    event_key text NOT NULL CONSTRAINT webhook_events_event_key_check CHECK (octet_length(event_key) BETWEEN 1 AND 200),
    event_type text NOT NULL DEFAULT '' CONSTRAINT webhook_events_event_type_check CHECK (octet_length(event_type) <= 100),
    tenant_id bigint REFERENCES tenants(id) ON DELETE CASCADE,
    payload bytea NOT NULL,
    status text NOT NULL DEFAULT 'pending' CONSTRAINT webhook_events_status_check
        CHECK (status IN ('pending', 'done', 'failed', 'unresolved', 'ignored')),
    attempts integer NOT NULL DEFAULT 0,
    last_error text NOT NULL DEFAULT '',
    received_at timestamptz NOT NULL DEFAULT now(),
    processed_at timestamptz,
    CONSTRAINT webhook_events_source_event_key_key UNIQUE (source, event_key)
);
CREATE INDEX webhook_events_open_idx ON webhook_events (status, id) WHERE status IN ('pending', 'failed', 'unresolved');
CREATE INDEX webhook_events_tenant_id_idx ON webhook_events (tenant_id, id) WHERE tenant_id IS NOT NULL;
CREATE INDEX webhook_events_received_at_idx ON webhook_events (received_at);
```

The `Down` part drops the table.

5.2 `payload` is `bytea`. Reason: the signature covers the exact bytes, a replay must give the handler the same bytes, and a later vendor sends a form body that is not JSON.

5.3 `tenant_id` can be empty. It is empty until the resolver ran, and it stays empty for an event of no tenant. The delete of a tenant removes its events. Reason: a payload can hold personal data of that tenant.

5.4 The states.

| Status | Meaning | Next |
|---|---|---|
| `pending` | A job is queued or runs. | `done`, `failed`, `unresolved` |
| `done` | The handler committed. | `pending` only by a forced replay |
| `failed` | The last try failed and no try is left, or the event had no readable type. | `pending` by a replay |
| `unresolved` | The resolver returned `ErrUnresolved`. | `pending` by a replay |
| `ignored` | The type has no handler. | `pending` by a replay, when a handler exists now |

5.5 `last_error` holds at most 1000 bytes of the last error text. It never holds a part of the payload. `attempts` counts the tries of the job.

5.6 The table gets no audit trigger. Reason: the table is itself a log of what arrived, and a trigger would copy each payload into the audit trail.

5.7 The table is a kit table. The schema assertion of ADR 0043 section 8.6 skips it with `SkipTablesOf`. The doctor checks `tenant-filter` and `tenant-schema` read only the files of the app.

### 6. The request

6.1 The route is `POST /api/webhooks/{source}`, mounted with `app.WithPublicRoute` and the limit `Module.MaxBody()`. The handler does these steps in this order.

| Step | Action | Answer when it fails |
|---|---|---|
| 1 | Find the binding of `{source}`. | 404 |
| 2 | Read the body with the limit of the binding. | 413 for a body over the limit, 400 for a read error |
| 3 | `Source.Verify`. | 400. The log line holds the request ID and the source. It holds no header value and no body. |
| 4 | `Source.Meta`. | No refusal. See 6.3. |
| 5 | In one transaction: insert the event, and queue the job when the insert made a row and the type has a handler. | 500 |
| 6 | Answer. | 204 with no body |

6.2 The insert is `INSERT ... ON CONFLICT (source, event_key) DO NOTHING`. A second copy of an event makes no row and no job, and it gets 204. Reason: the vendor sent the copy because it did not see the first answer. A refusal would make it send again.

6.3 A body with a valid signature and no readable type or key is stored with the key `sha256:<hex of the body>`, an empty type, the status `failed`, and the error of `Meta`. The answer is 204. Reason: the event is real, because the signature is valid. A refusal would lose it. An operator sees it in the list.

6.4 Each problem answer is a problem document of `httpx.WriteProblem`, with `Cache-Control: no-store`, and with a detail that ends with a `Try:` line. The detail for a bad signature does not say which part of the check failed.

6.5 The job is queued with `jobs.InsertTx` in the transaction of the insert. Reason: an event with no job would never run, and a job with no event would fail.

### 7. The job

7.1 The job kind is `webhooks_process`. Its arguments are `{"event_id": <id>}`. It is not a tenant job of ADR 0047. Reason: the tenant is not known when the job is queued.

7.2 One try does these steps in one transaction. It locks the event row with `FOR UPDATE`. An event that is `done` or `ignored` ends the job with no work. When `tenant_id` is empty it calls the resolver and writes the result. It calls the handler of the type. It sets `status = 'done'`, `processed_at`, and `attempts`. It commits.

7.3 When the resolver or the handler fails, the transaction rolls back. A second statement outside it writes `attempts` and `last_error`. With a try left, the status stays `pending` and the job runs again with the backoff of `kit/jobs`. With no try left, the status is `failed`.

7.4 `ErrUnresolved` sets the status `unresolved` and ends the job with `jobs.Cancel`. Reason: a new try cannot find an object that the app does not hold. An operator replays the event after the object exists.

7.5 The default is 8 tries. Reason: with the backoff of River that is about two hours. A longer silent wait hides a broken handler.

7.6 The context of the handler holds the audit actor of the job (`audit.System("job", "webhooks_process")`), and the module calls `audit.Bind` on the transaction before the resolver. Reason: a write of the handler to an audited table then has an actor.

7.7 Events of one source can run in an order that is not the order of arrival. A handler must accept that. The docs page shows the pattern: write the row with an upsert, and never overwrite a later state with an earlier one.

7.8 The job kind `webhooks_prune` removes each event with the status `done` or `ignored` that is older than the retention. The worker adds it with `PeriodicOnStart` and an interval of 24 hours when the retention is not zero. Reason: a payload can hold personal data, and the event table is not the system of record. The tables of the app are.

### 8. The external origin

8.1 The external origin is the address that a vendor calls. It is one setting, the variable `WEBHOOK_ORIGIN`. It is separate from `PUBLIC_ORIGIN`, the origin of the browser app.

```go
// Origin returns the external origin. value is WEBHOOK_ORIGIN, and publicOrigin is PUBLIC_ORIGIN.
func Origin(cfg config.Base, value, publicOrigin string) (string, error)
```

| Case | Result |
|---|---|
| `value` is set | `value`, after the check of 8.2 |
| `value` is empty, and `cfg.Env` is `dev` | `http://localhost:<cfg.Port>` |
| `value` is empty, in each other environment | `publicOrigin`, after the check of 8.2. An empty `publicOrigin` is an error. |

8.2 The check. The value is a scheme and a host, with an optional port, and with no path, no query, and no trailing slash. Outside dev the scheme is `https`. In dev it is `http` or `https`. An error names the variable and ends with a `Try:` line.

8.3 `spinup dev` never sets `WEBHOOK_ORIGIN`. A test of the dev loop pins this. Reason: the dev loop sets only `SPINUP_ENV`, `PORT`, and `PUBLIC_ORIGIN` (and the telemetry and service names) on top of the environment of the shell. A value in the shell or in `.env` therefore reaches the API and the worker. The owner of a tunnel writes the tunnel address into `.env`.

8.4 Production needs no value when the vendor calls the same host as the browser. That is the generated deploy: one proxy serves the web app and `/api/`. Reason: then no managed file changes for this setting.

8.5 The tunnel process is not a part of spinup. Reason: the choice of a tunnel belongs to the app owner.

### 9. The operator view

9.1 The admin routes. Each one uses `RequireOperator`.

| Route | Answer |
|---|---|
| `GET /api/admin/webhooks` | 200 with `{"events": [...], "next_before_id": <id or null>}`. Query: `status`, `source`, `tenant_id`, `before_id`, `limit` (default 50, at most 200). Newest first. |
| `POST /api/admin/webhooks/{id}/replay` | 204. Body: `{"force": false}`. 404 for an unknown ID. 409 for an event that is `pending`, and for an event that is `done` with no `force`. |

One event in the list has `id`, `source`, `type`, `key`, `tenant_id`, `status`, `attempts`, `last_error`, `received_at`, and `processed_at`.

9.2 No HTTP route returns a payload. Reason: a payload holds the data of a tenant, and the entry of an operator into tenant data gets its own ADR with a reason and an audit event. Until then the payload leaves the database only through the command of 9.4, which needs shell access.

9.3 The page `/admin/webhooks` lists the events with a filter for the status and the source, and it has a replay button for each row that can be replayed. It uses `requireOperator` of ADR 0043 section 14. The layout of the web pack shows its link to an operator, with the other admin links.

9.4 The app command `webhooks`.

| Action | Rule |
|---|---|
| `webhooks list [--status <s>] [--source <name>] [--limit <n>]` | One line for each event: ID, source, type, status, attempts, time. |
| `webhooks show <id> [--payload]` | The fields of 9.1. With `--payload` it also writes the raw payload to standard output. |
| `webhooks replay <id> [--force]` | It sets `pending` and queues a job in one transaction. It refuses a `pending` event. It refuses a `done` event with no `--force`. It prints `replayed <id>`. |
| `webhooks prune --before <duration>` | It removes each `done` and `ignored` event that is older. It prints `pruned <n> events`. |
| `webhooks urls` | One line for each source: the name and the address of `Module.URL`. |

Each error ends with a `Try:` line. A replay runs the handler again with the stored bytes. It does not check the signature again. Reason: the signature has a time window, and the event passed the check when it arrived.

### 10. Lenient JSON and the body reader

10.1 The package `webhooks` gets two helpers for vendor bodies.

```go
// DecodeJSON reads one JSON value from payload into dst. It accepts unknown fields.
// It refuses a body that is not valid JSON, a duplicate name, and data after the value.
func DecodeJSON(payload []byte, dst any) error

// ReadBody reads the whole request body. It returns *http.MaxBytesError for a body over the limit of the route.
func ReadBody(r *http.Request) ([]byte, error)
```

10.2 `httpx.DecodeJSON` does not change, and app request bodies stay strict. Reason: ADR 0027 holds for the requests of the app's own clients. Only a vendor body needs the lenient rule.

10.3 `ReadBody` is for a public route outside the module, for example a route that a vendor calls for an answer during a call. Such a route is mounted with `app.WithPublicRoute` by the app, and its handler checks the signature itself. This ADR adds no helper for it apart from these two.

### 11. The pack, the wiring, and the install path

11.1 The pack new: `internal/templates/packs/webhooks/` holds: `pack.toml` (`requires = ["auth", "jobs"]`), the kit migration (`seed`), the file `api/internal/webhooks/webhooks.go` (`scaffold`), the embed page files of `/admin/webhooks`, and the fragment `fragments/agents-rows.md.tmpl`. It needs no generator. Reason: no file of the module comes from `spinup.toml`.

11.2 The template `internal/templates/packs/api/files/api/cmd/api/main.go.tmpl` gets a branch for the module. The branch loads the variables of section 12, builds the module with `appwebhooks.Bindings()`, and adds three options: `app.WithPublicRoute(kitwebhooks.Pattern, hooks, app.PublicMaxBody(hooks.MaxBody()))`, `app.WithRoutes(hooks.Routes(authn))`, and `app.WithCommand("webhooks", hooks.Command())`. The template `internal/templates/packs/jobs/files/api/cmd/worker/main.go.tmpl` gets a branch that builds the module from the same function and calls `hooks.Work(worker)`.

11.3 A new app gets the module with the module answer of `spinup new`, as each other module.

11.4 An app that exists gets the module by this path. Each command exists today.

| Step | Command | What it does |
|---|---|---|
| 1 | `spinup upgrade --plan`, then `spinup upgrade --yes` | It brings the app to a template version that holds the pack, and to a kit version that holds the package. |
| 2 | `spinup module add webhooks` | It writes the files of the pack on a review branch. It prints the next steps. A file that the owner edited and the module changes gives a conflict, as in an upgrade. |
| 3 | An edit by hand of `api/cmd/api/main.go` and `api/cmd/worker/main.go` | The two files are scaffold files, so `module add` does not write the branch of 11.2 into an app that exists. The next steps hold the exact lines. |
| 4 | `spinup db migrate` | It applies kit migration 00019. |
| 5 | `spinup doctor` | The check `webhooks-wired` proves the wiring. |

11.5 The next steps that `module add` prints hold the imports and the lines of 11.2 for both `main.go` files, step 4, step 5, the file `api/internal/webhooks/webhooks.go`, and the docs page. The text is in new: `internal/modules/webhooks.go`, in the form of `internal/modules/billing.go`. `internal/upgrade/module.go` prints it.

11.6 This path is the rule for each later pack. Its ADR states only what differs. Reason: an app exists before the packs of the later steps exist, and `module add` reads the template version of the lock.

11.7 The pack change needs no codemod. Each template change is inside a branch of the module, so an app without the module gets no change. The digest note is `none`.

### 12. The environment variables

| Name | Secret | Default | Meaning |
|---|---|---|---|
| `WEBHOOK_ORIGIN` | no | section 8 | The external origin. |
| `WEBHOOKS_MAX_BODY` | no | `1048576` | The body limit in bytes of each source with no limit of its own. The range is 1024 to 16777216. A value outside it fails the start. |
| `WEBHOOKS_RETENTION_DAYS` | no | `30` | The age at which the worker removes a `done` or `ignored` event. `0` keeps each event. |

The kit package holds the three names in one struct, so that the two `main.go` files stay short.

```go
// Env holds the variables of the module. Load it with config.Load.
type Env struct {
	Origin        string `env:"WEBHOOK_ORIGIN"`
	MaxBody       int    `env:"WEBHOOKS_MAX_BODY" default:"1048576"`
	RetentionDays int    `env:"WEBHOOKS_RETENTION_DAYS" default:"30"`
}

// Options checks the values and returns WithOrigin, WithMaxBody, and WithRetention for them.
func (e Env) Options(cfg config.Base, publicOrigin string) ([]Option, error)
```

The module itself has no secret. The signing secret of a vendor belongs to the adapter of that vendor.
Until a later ADR gives the deploy a way to pass a plain variable, a production value of these three goes into a file of the secrets directory. The config loader reads it there with no change of a managed file.

### 13. The doctor check

13.1 The check `webhooks-wired` is in new: `internal/doctor/webhookswired/`. It runs only when the lock holds the pack `webhooks`. It registers itself in `init()`. The main loop adds the blank import to `cmd/spinup/wire_gen.go`.

13.2 It fails, with a `Try:` line that names the docs page, in each of these cases.

- No Go file under `api/cmd/api/` or `api/internal/` calls `app.WithPublicRoute` with `Pattern` of the kit package.
- A Go file mounts the path `/api/webhooks/` with `WithRoutes` or `mux.Handle`. That mount is inside the session and API key middleware.
- No Go file under `api/cmd/worker/` or `api/internal/` calls the method `Work` of the module.
- The file `api/internal/webhooks/webhooks.go` or the file `api/db/kit/00019_webhook_events.sql` is missing.

13.3 It warns when `Bindings` returns an empty list in the source text. Reason: a new app has no source yet, and that is not an error.

13.4 The check reads each Go file under the named directories, not only the two `main.go` files. Reason: an owner moves wiring into a helper package, and a check that reads one file then gives a false alarm.

### 14. Tests

14.1 The package new: `kit/x/webhooks/webhookstest/` gives a test source to the tests of the kit and of an app.

```go
// Source is a webhooks.Source with an HMAC-SHA256 signature over the body, in the header X-Test-Signature.
// The body is JSON with the fields "type" and "id". The key is the id.
func Source(name, secret string) webhooks.Source
// Sign returns the header value for body.
func Sign(secret string, body []byte) string
// Post sends a signed body to h on the route of the source and returns the answer.
func Post(t testing.TB, h http.Handler, source, secret string, body []byte) *httptest.ResponseRecorder
// Run works each pending event of the module with no worker process, and returns the number.
func Run(t testing.TB, m *webhooks.Module) int
```

14.2 Each payload in a test of the kit is synthetic. No test holds a recorded vendor payload.

14.3 The isolation test of the module uses the fixture `TwoTenants` of ADR 0043. An event that resolves to tenant A makes a row only for tenant A. A second copy changes nothing. A request with a `Bearer` header of an API key that is not valid still gets 204 through the full app chain with the session and API key middleware installed.

### 15. Docs

The page new: `docs/build/webhooks.md` covers the public route, a binding with a resolver and a handler, the test helpers, the operator view, the command, and the install path of section 11.4. `docs/reference/app-commands.md`, `docs/reference/configuration.md`, and `docs/reference/doctor-checks.md` each get their rows.

## Not done, with the reason

- The billing webhook stays on its own route, its own table `billing_events`, and its own worker. Reason: the billing sync marks rows of that table, and the billing pack does not require this pack. A move needs a compatibility plan first. The billing route also keeps its mount inside the middleware.
- No form decoder and no public URL of a request. Reason: the first vendor signs the raw body. Both helpers land with the first vendor that needs them.
- No rate limit on the public route. Reason: the signature check runs before any database work, and the limit for public routes is a later step with a shared store.
- No payload over HTTP (9.2).
- No metric for the number of open events. Reason: the queue metric of the jobs package is a later step, and it covers the same signal.

## Consequences

- A vendor adapter is small: a name, a signature check, and an event key.
- An app writes one resolver and one handler for each event type, and it gets the store, the retry, the replay, and the operator view.
- `kit/app` has a second mount. A route there has no sign-in. The doctor check and the docs page name the rule.
- The event table holds raw payloads for 30 days by default. An app with a stricter rule sets a shorter time.

## Appendix A: Verification of the claims

| Claim | Evidence (base `c1632d14` plus ADR 0043) |
|---|---|
| One mux, one chain, each route passes the app middleware | `kit/app/app.go` (the last lines of `New`: `httpx.Chain(mux, append(middleware, a.middleware...)...)`) |
| The API key middleware reads a `Bearer` header before the handler | `kit/auth/bearer.go`, `kit/x/apikeys/middleware.go` |
| A guard answers 500 when the session middleware did not run | `kit/auth/required.go` |
| The body limit is opt-in | `kit/httpx/middleware.go` (`MaxBody`) |
| The strict decode | `kit/httpx/problem.go` (`DecodeJSON`), `docs/adr/0027-json-v2.md` |
| The billing webhook reads the body with its own limit and answers 400 for a bad signature | `kit/x/billing/webhook.go` |
| The dev loop sets `PUBLIC_ORIGIN` and does not set other app names | `internal/devloop/run.go` |
| A tagged field reads the secrets directory | `kit/config/config.go` |
| `module add` prints next steps from a central function | `internal/upgrade/module.go`, `internal/modules/billing.go` |
| A `-wired` check reads `main.go` only | `internal/doctor/flagswired/check.go` |
| The job insert in a transaction | `kit/jobs/jobs.go` (`InsertTx`) |

## Appendix B: Units

The unit files are in the run directory. The units of ADR 0043 (M1a-1 to M1h-3) merge before the first one.

- M2c-1: `app.WithPublicRoute` and `app.PublicMaxBody` (section 2).
- M2c-5: the kit package, kit migration 00019, the test package (sections 3 to 10, 12, and 14). After M2c-1.
- M2c-6: the pack, the wiring, the module entry, the page, the doctor check, the scripts, the docs (sections 9.3, 11, 13, and 15). After M2c-5.
