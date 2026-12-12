# ADR 0055: The operator tenant list and the operator entry into a tenant

Status: accepted (owner, 2026-12-12).
Date: 2026-12-10
Extends: ADR 0043 (tenancy), sections 2.8, 4.1, 4.3, 4.8, 4.10 to 4.12, 4.16, 4.17, 6, 11.3, 11.4, 14.2, and 14.3
Related: ADR 0025 (audit trail), ADR 0030 (API keys), ADR 0031 (MCP), ADR 0032 (billing), ADR 0033 (live), ADR 0039 (embed layout), ADR 0049 (connected accounts)

## Context

ADR 0043 gives each user one active tenant in a session, and an operator mark on the account (`users.operator`). Section 2.8 of that ADR defers the operator entry into a tenant. The operator can see no page of a tenant today. A support case needs that view.

The owner fixed these points before this ADR. They are not open here.

- The operator enters a tenant with an operator mark. The entry is not a membership.
- The entry is read-only by default. A write needs a typed reason.
- Each entry, each view of tenant data, each write, and each exit goes to the audit trail.

The risk of an entry is access that nobody sees. So each rule below takes the safe side: a check that fails refuses the request, and an entry ends at the first doubt.

## Decisions

### 1. Promise and limits

1.1 An operator can list the tenants of the app, and can enter one tenant at a time in one browser session.

1.2 An entry is read-only. A write mode needs a typed reason, and it ends after at most 15 minutes.

1.3 An entry ends after at most 60 minutes, at a sign-out, at the exit, and when the operator mark goes away. Nothing renews it.

1.4 An entry exists only in a browser session. An API key and an MCP call never carry an entry.

1.5 Some acts are never allowed in an entry (section 7). The write mode does not allow them.

1.6 The entry needs the audit module. Without it, the kit refuses to turn the entry on (section 9.4).
Reason: an entry with no trail is the access that this ADR must prevent.

### 2. The tenant list for an operator

2.1 The route `GET /api/admin/tenants` lists the tenants. `RequireOperator` of ADR 0043 section 4.8 guards it. The route is in the new package new: `kit/x/tenants/`.

2.2 The query parameters:

| Parameter | Meaning |
|---|---|
| `q` | Optional, 1 to 100 characters. A whole number matches the tenant ID. A text with `@` matches the email of a member exactly, with no case. Each other text matches the start of the tenant name, with no case. |
| `state` | Optional. One state of ADR 0056 section 2: `active`, `marked`, or `removing`. |
| `after` | Optional. The ID of the last row of the previous page. |
| `limit` | 1 to 100. The default is 50. |

Reason for the exact email match: a part of an email would let an operator list the members of each tenant by guess. An exact match finds the tenant of one known person, which is the support case.

2.3 The answer, ordered by ID:

```json
{
  "tenants": [
    {"id": 41, "name": "Example Team", "state": "active", "members": 3, "plan": "pro", "created_at": "2026-12-01T10:00:00Z", "delete_after": null}
  ],
  "next": 41,
  "entry": true
}
```

- `members` is the count of rows of `memberships` for the tenant.
- `plan` is the plan of the billing module (ADR 0032), or `null` without that module. The kit reads it through the option of 2.4.
- `next` is the value for `after`, or `null` on the last page.
- `entry` is true when the entry of section 3 is on. The page shows the button "Enter" only then.

2.4 The options of the list:

```go
package tenants

// Querier runs a query. A *pgxpool.Pool, a *pgx.Conn, and a pgx.Tx satisfy it.
type Querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Plans returns the plan of each tenant in ids. A tenant with no plan has no key.
type Plans func(ctx context.Context, q Querier, ids []int64) (map[int64]string, error)

// WithPlans sets the plan source of the tenant list. Without it, the field plan is null.
func WithPlans(p Plans) Option

// AdminRoutes registers GET /api/admin/tenants. Each route uses a.RequireOperator.
func (s *Service) AdminRoutes(mux *http.ServeMux, a *auth.Auth)
```

The package `kit/x/billing/` gets `func (s *Service) TenantPlans(ctx context.Context, q Querier, ids []int64) (map[int64]string, error)`. It reads `billing_entitlements` with the tenant column of ADR 0043. `billing.Querier` has the same two methods as `tenants.Querier`. The api template passes a function of the type `Plans` that calls the method, when the billing module is on.
Reason: the tenant package must not import the billing package, because the billing module is optional.

2.5 The list writes the audit event `admin.tenants.listed` (section 6) for each call. It holds the query text only as a count of characters. The list writes the event only when the app has the `audit` module (`tenants.WithAudit`).
Reason: the search text can be the email of a person.

2.6 The web page `/admin/tenants` shows the list with the search field, the state filter, the columns name, state, members, plan, and created, and a button "Enter" for each row with the state `active` or `marked`. The guard `requireOperator` of ADR 0043 section 14.2 protects the page, and the admin link of section 14.3 points to it.

### 3. The entry in the session

3.1 A new kit migration of the `auth` pack holds the entry: new: `internal/templates/packs/auth/files/api/db/kit/00025_operator_entries.sql`.

```sql
CREATE TABLE operator_entries (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    tenant_id bigint NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    operator_id bigint NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    home_tenant_id bigint,
    reason text NOT NULL CONSTRAINT operator_entries_reason_check CHECK (char_length(btrim(reason)) BETWEEN 10 AND 500),
    started_at timestamptz NOT NULL DEFAULT now(),
    expires_at timestamptz NOT NULL,
    write_reason text CONSTRAINT operator_entries_write_reason_check CHECK (write_reason IS NULL OR char_length(btrim(write_reason)) BETWEEN 10 AND 500),
    write_until timestamptz,
    ended_at timestamptz,
    end_cause text CONSTRAINT operator_entries_end_cause_check CHECK (end_cause IS NULL OR end_cause IN ('exit', 'sign_out', 'operator_cleared', 'tenant_removed')),
    CONSTRAINT operator_entries_expires_check CHECK (expires_at > started_at AND expires_at <= started_at + interval '60 minutes'),
    CONSTRAINT operator_entries_write_check CHECK (write_until IS NULL OR (write_reason IS NOT NULL AND write_until <= expires_at)),
    CONSTRAINT operator_entries_tenant_id_id_key UNIQUE (tenant_id, id)
);
CREATE INDEX operator_entries_operator_idx ON operator_entries (operator_id) WHERE ended_at IS NULL;
ALTER TABLE sessions ADD COLUMN entry_id bigint REFERENCES operator_entries(id) ON DELETE SET NULL;
ALTER TABLE tenants
    ADD COLUMN state text NOT NULL DEFAULT 'active'
        CONSTRAINT tenants_state_check CHECK (state IN ('active', 'marked', 'removing')),
    ADD COLUMN delete_requested_at timestamptz,
    ADD COLUMN delete_after timestamptz,
    ADD COLUMN delete_requested_by text,
    ADD COLUMN delete_reason text,
    ADD COLUMN removing_at timestamptz,
    ADD CONSTRAINT tenants_delete_check CHECK ((state = 'active') = (delete_after IS NULL)),
    ADD CONSTRAINT tenants_removing_check CHECK ((state = 'removing') = (removing_at IS NOT NULL));
CREATE INDEX tenants_delete_after_idx ON tenants (delete_after) WHERE state <> 'active';
```

Amendment (build, GATE-1): migration `00031_tenants_delete_after_index.sql` creates `tenants_delete_after_idx` with `CREATE INDEX CONCURRENTLY IF NOT EXISTS`.
It declares `-- +goose NO TRANSACTION`, so the scan permits reads and writes.
Migration 00025 adds the columns and commits before the scan.

- The state columns of the tenant belong to ADR 0056 section 2. They are in this migration because the list (2.2) and the enter route (3.6) read the state, and this migration comes first. ADR 0056 adds no column to `tenants`.

- The table is a kit table. The schema assertion of ADR 0043 section 8.6 skips it with `SkipTablesOf`. It gets no audit trigger. Reason: the events of section 6 record each change of a row.
- `home_tenant_id` has no foreign key. The exit reads it, and a tenant that is gone gives the rule of 3.6.
- The `Down` part drops the column and the table.

3.2 The session holds the entry in two columns. `sessions.tenant_id` is the entered tenant. `sessions.entry_id` is the ID of the row. The session data has the value `auth.entry_id`, and `CommitCtx` writes it into the column, as it does for `auth.tenant_id`.
Reason: an entry ID lives only in one session row. A new session never gets an old entry, so a sign-out ends the entry by construction.

3.3 `findSessionSQL` of `kit/auth/session_store.go` gets one join:

```sql
LEFT JOIN operator_entries AS e ON e.id = s.entry_id AND e.operator_id = s.user_id
    AND e.tenant_id = s.tenant_id AND e.ended_at IS NULL AND current_timestamp < e.expires_at
```

For a session with a value in `entry_id`, the lookup has a member only when all of these are true: the join finds the row, `users.operator` is true, and the tenant exists. Then the user has the entered tenant as `TenantID`, the admin role of `auth.Roles` as `Role`, and `Operator` false. `EntryFrom` gives the entry (3.5). The membership join gives nothing to such a session.
Reason for `Operator` false: each guard that reads the flag then refuses the request. Such guards are `RequireOperator` and the guard that `spinup g resource` writes for a write to a shared table (`if !user.Operator` in `internal/gen/resource/handlers.go`). So an entry cannot change shared data or data of other tenants, also in the write mode. The generator needs no change, and an app guard that reads the flag gets the same rule.
In each other case the lookup has no member. The rule of ADR 0043 section 4.3 then destroys the session, and the next request gets 401.
Reason: an entry that is over must not fall back to a tenant in silence. One rule, a new sign-in, is clear to the operator.

3.4 The admin role in an entry is only the value of `User.Role`. It gives no membership row, and section 5 and section 7 limit it.
Reason: the generated read routes check the role (ADR 0024). Without the admin role, the operator could not see each page that a member of the tenant sees.

3.5 The kit gives the entry to the handlers:

```go
package auth

// Entry is the operator entry of a session (ADR 0055).
type Entry struct {
	ID         int64
	TenantID   int64
	OperatorID int64
	ExpiresAt  time.Time
	// WriteUntil is the end of the write mode. It is the zero time without the write mode.
	WriteUntil time.Time
}

// Write reports whether the write mode is on at now.
func (e Entry) Write(now time.Time) bool

// EntryFrom returns the entry of the request. ok is false outside an entry and for each request with an API key.
func EntryFrom(ctx context.Context) (e Entry, ok bool)

// ContextWithEntry stores e in ctx. Use it only in tests.
func ContextWithEntry(ctx context.Context, e Entry) context.Context
```

3.6 The routes of the entry. Each one is in `kit/auth`, needs the browser session, and answers 403 for a request with an API key.

| Route | Body | Effect | Answer |
|---|---|---|---|
| `POST /api/admin/tenants/{id}/enter` | `{"reason": "...", "minutes": 30}` | Makes the entry, sets the entered tenant and the entry ID in the session, and renews the session token | 200 with the body of `GET /api/session` |
| `POST /api/admin/entry/write` | `{"reason": "...", "minutes": 15}` | Starts the write mode | 200 with the body of `GET /api/session` |
| `DELETE /api/admin/entry/write` | none | Ends the write mode | 200 with the body of `GET /api/session` |
| `POST /api/admin/entry/exit` | none | Ends the entry with the cause `exit`, sets the home tenant, clears the entry ID, and renews the session token | 200 with the body of `GET /api/session` |

- `enter` needs `RequireOperator` and a session with no entry. In an entry it answers 409 with the detail "This session is already in a tenant. Try: exit the tenant first.". `minutes` is 5 to 60, and the default is 30. The tenant must exist, and its state must not be `removing` (ADR 0056). If not, the answer is 404.
- `write` needs an entry. `minutes` is 1 to 15, and the default is 15. The end is never after `expires_at`. A second call while the write mode is on gives a new reason and a new end, and a new event.
- `exit` sets `home_tenant_id` as the active tenant when the operator is still a member of it. If not, it uses the first membership of ADR 0043 section 4.5. With no membership, it destroys the session and answers 401.
- A reason is 10 to 500 characters after the trim. A shorter reason gets 422 with a field error for `reason`.
Reason for the token renewal: it is the rule of ADR 0043 section 4.10 for each change of the active tenant.

3.7 The end of an entry, for each cause:

| Cause | What happens | `end_cause` |
|---|---|---|
| The operator presses "Exit" | Section 3.6 | `exit` |
| The operator signs out | The logout handler ends the open entry of the session in the transaction of `DeleteCtx`. The dead session row stops the entry also when that write fails. | `sign_out` |
| The operator mark goes away | `SetOperator(ctx, email, false)` ends each open entry of the user in its transaction. `findSessionSQL` also reads `users.operator` on each request. | `operator_cleared` |
| The time limit passes | The next request finds no row in the join of 3.3, and the session is destroyed. The row keeps `ended_at` as `NULL`, and `expires_at` states the end. | none |
| The tenant is removed (ADR 0056) | The foreign key deletes the row. The session loses its entry ID, and it then has no member (3.3). | none |

3.8 `POST /api/session/tenant` of ADR 0043 section 4.10 answers 409 in an entry, with the detail "This session is in a tenant as an operator. Try: exit the tenant first.".
Reason: a switch would leave the entry row open with a session in another tenant.

3.9 `GET /api/session` adds the field `entry`. In an entry, the field `operator` is false (3.3).
The field `entry` is `null` outside an entry. In an entry it is `{"id", "tenant_id", "tenant_name", "expires_at", "write_until"}`, with `write_until` as `null` when the write mode is off.

### 4. Where a write is refused

4.1 The layer is `Auth.Middleware` of `kit/auth`. It runs after the session load and before the mux of the app. It reads the method of the request.

4.2 In an entry with no write mode, the middleware answers 403 for each method apart from `GET`, `HEAD`, and `OPTIONS`. The only routes that pass are `POST /api/admin/entry/write`, `POST /api/admin/entry/exit`, `DELETE /api/admin/entry/write`, and `POST /api/auth/logout`.
The answer is problem JSON with `Cache-Control: no-store`, the type suffix `entry_read_only`, and the detail "An operator in a tenant can only read. Try: start the write mode with a reason, or exit the tenant.".
Reason: one check at one layer covers each generated handler and each kit module with no change of their code.

4.3 What each part does in an entry:

| Part | In an entry, read-only | In the write mode |
|---|---|---|
| A generated handler | A `GET` runs as for an admin member. A write gets 403 from the middleware. | It runs as for an admin member. The audit triggers record the operator as the actor (6.4). |
| A kit module route | The same as a generated handler, apart from the routes of section 7. | The same, apart from section 7. |
| A job | A read inserts no job. | A handler that runs in the write mode can insert a job. The job runs as each job runs, with the tenant of its arguments. The job holds no entry. |
| A live stream (ADR 0033) | A `GET` stream works. It ends within 15 seconds after the entry or the session ends (4.6), and at the latest at `expires_at`. | The same |
| `/api/admin/*` | 403, apart from the routes of the entry (section 5.2) | 403, apart from the routes of the entry |

4.4 A `GET` handler of an app must not write. The docs page states this rule. The rule is not new: a `GET` of the browser has no CSRF check in ADR 0008. An app that writes in a `GET` breaks the read-only rule of an entry.

4.5 A job is not tied to an entry. Reason: the entry can end before the job runs. The event `admin.tenant.write` of the request records the act, and the trigger events of the job record its row changes.

4.6 The session check of a live stream. A stream reads its session again on a timer, and it ends when the session no longer gives the same user, tenant, and entry.

```go
package auth

// ErrSessionChanged is the error of Recheck for a session that is gone, or whose user,
// tenant, or entry differs from the user in the context of r.
var ErrSessionChanged = errors.New("auth: the session changed")

// Recheck reads the session of r again from the database, with the lookup of 3.3 and with
// no cache. It returns ErrSessionChanged, or the error of the read.
// A request that an API key authenticated has no session, so `Recheck` returns nil for it.
func (a *Auth) Recheck(ctx context.Context, r *http.Request) error
```

```go
package live

// WithStreamCheck sets a check that each open stream runs every interval. A check that
// returns an error ends the stream with the frame bye and the reason "session".
// The default interval is 15 seconds.
func WithStreamCheck(check func(ctx context.Context, r *http.Request) error, every time.Duration) Option
```

- The check runs on its own timer. A patch or a ping does not move it.
- An error of the read also ends the stream. Reason: a check that cannot run must take the safe side.
- The bound: a stream ends at most one interval (15 seconds) plus the time of one query after an exit, a sign-out, the end of the operator mark, or the removal of a membership. This is also true when the change happens in another API process, because the check reads the database.
- The cost: one query for each open stream every 15 seconds. 1,000 open streams make about 67 queries each second.
- The client gets `bye`, connects again, and gets 401. The session layer of ADR 0043 section 11.4 then leaves the session.
- The api template passes `a.Recheck` for each app with the `live` module. This also shortens the limit of ADR 0043 section 11.3 for a removed member from 15 minutes to 15 seconds.

### 5. The operator guard

5.1 `RequireOperator` reads only `User.Operator`, which comes from `users.operator`. A membership role never sets it. The bearer path of ADR 0043 section 4.1 sets it to false. In an entry it is false (3.3).

5.2 In an entry, `RequireOperator` answers 403. It reads `EntryFrom` before the flag, so the answer has this detail. The routes of section 3.6 under `/api/admin/entry/` do not use `RequireOperator`. They need an entry. The detail is "This route works outside a tenant. Try: exit the tenant first.".
Reason: a route for all tenants in an entry would mix the two scopes in the trail.

5.3 Tests prove the guard (section 10).

### 6. The audit events

6.1 The kit sends the events through the `EventSink` of ADR 0043 section 4.17. `auth.Event` gets these fields:

```go
type Event struct {
	// The fields of today: Name, User, Actor, Method, Reason.

	// TenantID is the tenant of the event. Zero means the tenant of User.
	TenantID int64
	// EntryID is the ID of the operator entry, or zero.
	EntryID int64
	// HTTPMethod and Path name the request of a view or a write event.
	HTTPMethod string
	Path       string
	// Until is the end of the entry or of the write mode.
	Until time.Time
	// Cause is the end cause of an exit event.
	Cause string
}
```

6.2 `authsink` of `kit/audit/authsink/` maps an event name that starts with `admin.` to the action of that same name, with no prefix `auth.`. Each other name keeps the prefix.

6.3 The events:

| Action | When | `table_name`, `record_id`, `tenant_id` | `changes` | `reason` | Written |
|---|---|---|---|---|---|
| `admin.tenants.listed` | Each call of `GET /api/admin/tenants` | `tenants`, `*`, none | `{"q_chars": {"new": n}, "state": {"new": s}}` | empty | After the read. A failed write gives 503. |
| `admin.tenant.entered` | `enter` | `tenants`, the tenant ID, the tenant | `{"entry_id": {"new": id}, "expires_at": {"new": t}}` | the typed reason | In the transaction of the entry row |
| `admin.tenant.viewed` | Each request with `GET` in an entry, apart from `GET /api/session` and the routes of the entry | `tenants`, the tenant ID, the tenant | `{"entry_id": {"new": id}, "method": {"new": "GET"}, "path": {"new": p}}` | empty | Before the handler. A failed write gives 503, and the handler does not run. |
| `admin.tenant.write_started` | `POST /api/admin/entry/write` | the same | `{"entry_id": {"new": id}, "write_until": {"new": t}}` | the typed reason | In the transaction of the update |
| `admin.tenant.write` | Each request with another method than `GET`, `HEAD`, or `OPTIONS` in the write mode, apart from the routes of the entry | the same | `{"entry_id": {"new": id}, "method": {"new": m}, "path": {"new": p}}` | the reason of the write mode | Before the handler. A failed write gives 503, and the handler does not run. |
| `admin.tenant.exited` | `exit`, a sign-out, the end of the operator mark | the same | `{"entry_id": {"new": id}, "cause": {"new": c}}` | empty | In the transaction of the end |
| `admin.audit.listed` | Each call of `GET /api/admin/audit` | `audit_events`, `*`, none | `{"tenant_id": {"new": id or null}}` | empty | After the read. A failed write gives 503. |

- `path` is the URL path with no query string, cut to 256 bytes. Reason: a query can hold the search text of a person.
- `HEAD` and `OPTIONS` write no event. They return no tenant data.
- A time limit that passes writes no event. The event `admin.tenant.entered` holds `expires_at`, so the end is known.
- A view event comes before the handler. Reason: a record that a read happened must exist before the data leaves. A record after the read could fail after the data left.

6.4 The actor. In an entry, the actor context of `authsink.ActorContext` holds the operator: the kind `user`, the ID and the email of the operator, the role `operator`, the source `api`, and the reason `entry:<id>`. Each trigger event of a row change in the write mode has this actor.
Reason: the trail of the tenant must show that an operator, and not a member, changed the row, and in which entry.

6.5 The audit page `/admin/audit` and its route `GET /api/admin/audit`:

- `RequireOperator` guards the route, and section 5.2 applies.
- The query parameters are the fields of `audit.Filter`: `tenant_id`, `table`, `record_id`, `action`, `actor_email`, `since`, `until`, `limit`, and `offset`, with the limits of ADR 0025. With no `tenant_id`, the list holds the events of each tenant and the events with no tenant.
- The route is new: `kit/audit/admin.go` with `func AdminHandler(pool *pgxpool.Pool) http.Handler`. The api template mounts it with `a.RequireOperator`.
- A member of a tenant never reaches events of another tenant. The history route of ADR 0043 section 6 keeps its tenant filter. A test states it.
- The web page `/admin/audit` is in the `audit` pack. It shows the filter fields and the list, and it uses the guard `requireOperator`.

### 7. What an operator in a tenant can never do

7.1 These routes answer 403 in an entry, also in the write mode. The wrapper is in `kit/auth`:

```go
// RefuseInEntry answers 403 for a request in an operator entry. Wrap each route
// that must never run in an entry (ADR 0055 section 7).
func RefuseInEntry(next http.Handler) http.Handler
```

The detail is "An operator in a tenant cannot do this. Try: exit the tenant, and ask an admin of the tenant to do it.".

| Route or act | Package | Reason |
|---|---|---|
| Each route of `/api/me/keys` | `kit/x/apikeys` | A key would outlive the entry. A list of keys shows the prefix of a secret. |
| `POST /api/me/billing/checkout`, `POST /api/me/billing/portal`, `POST /api/me/billing/sync` | `kit/x/billing` | A payment act needs the owner of the account. |
| `POST /api/connect/{provider}/start`, `GET /api/connect/{provider}/callback`, `DELETE /api/connect/connections/{id}` | `kit/x/connect` | A grant or a revoke at a provider needs the owner of the account. |
| `POST /api/auth/invitations/accept`, `POST /api/tenant/invitations`, `DELETE /api/tenant/invitations/{id}` | `kit/auth` | An invitation gives a membership, and a membership outlives the entry. |
| `PUT /api/tenant/members/{user_id}`, `DELETE /api/tenant/members/{user_id}`, `PUT /api/tenant` | `kit/auth` | The members and the name of a tenant belong to its admins. |
| The delete, the cancel of a delete, the export, and the export download of ADR 0056 | new: `kit/x/tenants` | A bulk copy or a removal of the data needs the owner of the tenant. |
| `POST /api/session/tenant` | `kit/auth` | Section 3.8 (409) |

7.2 No route of the kit returns a secret, an API key, a connected-account token, a sealed value of ADR 0048, or a webhook payload of ADR 0044. This was true before this ADR, and ADR 0044 section 9.2 stays: no route returns a payload. A marker test proves it for an entry (section 10).

7.3 An app adds its own routes of this kind with `auth.RefuseInEntry`. The docs page lists the kit routes and shows one example.

### 8. API keys and MCP

8.1 An entry exists only in a browser session. The bearer path of ADR 0043 section 4.1 never sets an entry, and `EntryFrom` returns false for it.

8.2 The routes of section 3.6 and section 2 answer 403 for a request with an API key, by `RequireOperator`. The api template adds the prefixes `/api/admin/tenants` and `/api/admin/entry/` to `apikeys.WithSessionOnly`.

8.3 An MCP call (ADR 0031) uses an API key, so it never has an entry and never passes `RequireOperator`.

### 9. Wiring

9.1 The option:

```go
// WithEntry turns the operator entry on (ADR 0055). New fails without WithEvents.
func WithEntry() Option
```

9.2 `New` fails with this error when `WithEntry` has no `WithEvents`: "auth: cannot turn on the operator entry: no event sink is set\nTry: add the audit module (spinup module add audit), or remove auth.WithEntry".

9.3 `Routes` registers the routes of 3.6 only with `WithEntry`. Without it, `POST /api/admin/tenants/{id}/enter` does not exist, and the list answer has `"entry": false`.

9.4 The api template of the `api` pack passes `auth.WithEntry()` when the `audit` module is on, and `live.WithStreamCheck(a.Recheck, 15*time.Second)` when the `live` module is on. It mounts `tenants.AdminRoutes` in each app with the `teams` module or the `auth` module, and `audit.AdminHandler` when the `audit` module is on.

9.5 The web app:

- `web/src/lib/session.svelte.ts` gets the field `entry` of 3.9.
- `sameUser` of ADR 0043 section 11.4 also compares `entry.id`. A change calls `leaveSession`.
- A banner is in each page of the layout while `entry` is not `null`. It shows "Operator view of <tenant name>", the mode ("read only" or "write until HH:MM"), the minutes left, a button "Write mode" that asks for the reason, and a button "Exit". The banner is not in the DOM outside an entry.
- The page `/admin/tenants` is in the `auth` pack. Its button "Enter" asks for the reason and the minutes, calls the route, and loads `/`.

### 10. Tests

10.1 The operator guard:
- A user with the admin role of a membership and no operator mark gets 403 on `GET /api/admin/tenants`, on `enter`, and on `GET /api/admin/audit`.
- A user with each role of `auth.Roles` and no mark gets 403. A loop over the declared roles proves it.
- An API key of a user with the mark gets 403 on each route of section 3.6.
- In an entry, a test route under `/api/admin/` with `RequireOperator` gets 403, and `POST /api/admin/entry/exit` passes.
- In an entry, also in the write mode, a test handler with the guard that the generator writes for a write to a shared table (`if !user.Operator` with the 403 answer) answers 403.

10.2 The end of an entry:
- After `POST /api/auth/logout`, the old cookie gets 401, and the row has `end_cause` `sign_out`. A new sign-in of the operator has no entry.
- After `SetOperator(ctx, email, false)`, the next request of the session gets 401, and the row has `end_cause` `operator_cleared`. A direct SQL update of `users.operator` to false also gives 401 at the next request.
- The test moves `started_at`, `expires_at`, and `write_until` of the row two hours back with one SQL update, so each check of 3.1 stays true. The next request of the session gets 401. A kit test with a test clock gives the same result.
- After the delete of the tenant row, the next request gets 401.
- After `exit`, the session has the home tenant and no entry, and the old token gets 401.

10.3 The read-only rule: in an entry, `POST`, `PUT`, `PATCH`, and `DELETE` on a test route get 403 with the type suffix `entry_read_only`, and the handler does not run. `GET` runs. In the write mode the write runs, and after `write_until` it gets 403 again.

10.4 The never list: each route of 7.1 gets 403 in an entry and in the write mode.

10.5 The events: each row of 6.3 exists with the fields of the table. A sink that fails makes a view get 503, and the handler does not run.

10.6 The marker test: with markers in an API key, a sealed token of ADR 0049, and a webhook payload, no answer of a `GET` route of the kit in an entry holds a marker.

10.7 Tenant isolation: an entry into tenant A gives no row of tenant B on each generated list route of the test app (`authtest.TwoTenants`).

10.8 `authtest` gets `func AsEntry(t testing.TB, f *Fixture, operator User, tenantID int64, write bool) *http.Cookie`. Tests of other packages use it. `ContextWithEntry` (3.5) is only for a test of a handler with no session.

10.9 The live stream: with two `auth.Auth` values on one database and a check interval of 100 ms, a stream of an entry opened through the first one ends with `bye` and the reason `session` after an exit, a sign-out, and `SetOperator` false through the second one. A failed read of the check also ends the stream. A stream of a member ends after the delete of the membership.

### 11. Docs

new: `docs/build/operator-entry.md` explains the list, the entry, the banner, the read-only rule, the write mode, the never list, the events, and the rule of 4.4. `docs/reference/configuration.md` gets no row, because the section adds no variable.

## Not done, with the reason

- No entry with an API key or MCP (section 8). Reason: a key has no human at the moment of the act, and a reason needs one.
- No renewal of an entry. Reason: a new entry with a new reason is one click, and each one is in the trail.
- No partial write mode for one route. Reason: one typed reason for 15 minutes is clear, and a route list would be a second guard to keep.
- No mail to the members of a tenant at an entry. Reason: the owner did not ask for it. The trail holds each entry, and an app can read it.
- No record of the answer body of a view. Reason: the body is the tenant data. The path and the time are enough to find what was seen.

## Consequences

- An operator can see each page of a tenant, as an admin of the tenant sees it, with a banner and a time limit.
- The audit trail of a tenant shows each entry, each page that the operator opened, and each write with its reason.
- A `GET` handler that writes breaks the read-only rule. The docs page states the rule.
- An operator in an entry cannot change shared data. The operator exits first.
- Each open live stream reads its session every 15 seconds (4.6).
- The trail grows by one event for each read request in an entry. An entry has few requests, so the growth is small.

## Notes on acceptance

- Application reads must have no side effects (section 4.4).
- The GATE-1 amendment moves the tenant index into concurrent migration 00031 (section 3.1).
- ADR 0056 section 2.5 excludes removing tenants from sessions.

## Appendix A: Verification of the claims

| Claim | Evidence (read 2026-12-10) |
|---|---|
| The session lookup joins users, memberships, and tenants, and reads `u.operator` | `kit/auth/session_store.go` (`findSessionSQL`) |
| A session with no membership row is destroyed | ADR 0043 section 4.3 |
| `RequireOperator` answers 401, or 403 for a key or a missing mark | `kit/auth/tenants.go` |
| `SetOperator` changes the mark with no change of `auth_version` | `kit/auth/members.go` |
| The auth events go through an `EventSink`, and `authsink` adds the prefix `auth.` | `kit/auth/events.go`, `kit/audit/authsink/authsink.go` |
| `audit.Filter` has `TenantID`, and zero means no tenant filter for an operator route | `kit/audit/audit.go` |
| The paths of the invitation routes, the team routes, the billing session routes, and the connect routes | `kit/auth/ratelimit.go`, `kit/auth/teams.go`, `kit/x/billing/routes.go`, `kit/x/connect/routes.go` |
| The API key routes under `/api/me/keys` | `kit/x/apikeys/routes.go` |
| A live stream lives at most 15 minutes by default | `kit/x/live/stream.go` (`WithMaxStreamAge`) |
| The session web file and the switcher | `internal/templates/packs/web/embed/lib/session.svelte.ts.tmpl`, `internal/templates/packs/teams/embed/components/app/tenant-switcher.svelte` |

## Appendix B: Units

- M8c-1: the migration with the state columns of the tenant, the session join, the entry routes, the middleware rule, `Recheck`, `RefuseInEntry` in `kit/auth`, the guard change, the events, and the `authsink` map (sections 3 to 6, 7.1 for `kit/auth`, 8, 9.1 to 9.3, and 10). It needs PostgreSQL.
- M8c-2: the tenant list in new: `kit/x/tenants/`, `TenantPlans` in `kit/x/billing`, and `audit.AdminHandler` (sections 2 and 6.5). It needs PostgreSQL. After M8c-1.
- M8c-3: `RefuseInEntry` in the routes of `kit/x/apikeys`, `kit/x/billing`, and `kit/x/connect`, and `WithStreamCheck` in `kit/x/live` (sections 4.3, 4.6, and 7.1). It needs PostgreSQL. After M8c-2, because both units edit `kit/x/billing`.
- M8c-4: the wiring in the api template, the web pages, the banner, the session type, and the docs page (sections 2.6, 6.5, 9.4, 9.5, and 11). After M8c-3.
