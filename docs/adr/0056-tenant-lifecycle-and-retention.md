# ADR 0056: The tenant lifecycle (delete, export, the delete list) and the retention engine

Status: accepted (owner, 2026-12-12).
Date: 2026-12-10
Extends: ADR 0043 (tenancy), sections 2.9, 5.2, 6, and 8.6, ADR 0025 (audit trail), ADR 0047 (tenant jobs), and ADR 0051 (calendar schedule), sections 3, 4.7, and 5
Related: ADR 0044 (signed webhooks) section 5, ADR 0046 (voice) section 3.13, ADR 0049 (connected accounts) section 9.6, ADR 0050 (texts) sections 7.5 and 8, ADR 0052 (billing extensions), ADR 0053 (model client) section 7.8, ADR 0054 (phone numbers) section 6.5, ADR 0055 (operator entry), ADR 0011 (backups)

## Context

ADR 0043 section 2.9 has no tenant delete. The data of a tenant stays in the database, at the vendors, in job rows, in the audit trail, and in each backup. Four ADRs left a hook for this ADR: `connect.Service.RemoveTenant` (ADR 0049 section 9.6), `sms.Service.PurgeTenant` (ADR 0050 section 8.10), `sms.Service.ReleaseTenantNumbers` (ADR 0054 section 6.5), and the agent of ADR 0046.

The owner accepted these answers before this ADR:

- A delete has two phases: a mark with a wait time, then the removal.
- Backups are kept for less time than the delete promise. A list of removed tenants lives outside the restored data, and a restore replays it.
- The audit events of a removed tenant are exported, and then pruned.

A removal that loses an ID before the vendor cleanup leaves a paid object or an open grant with no owner. So the removal runs the vendor steps first, and it deletes the rows last.

## Decisions

### 1. Promise and limits

1.1 A tenant admin or an operator marks a tenant for removal. After the wait time, the worker removes the tenant. During the wait, a tenant admin or an operator can cancel the mark.

1.2 The removal deletes each row of the tenant in the database, the River rows of the tenant, the objects of the tenant at each vendor that a kit module or the app registered, and the audit events of the tenant after an export to a file.

1.3 A restore of an older backup, then the replay of the delete list, gives zero rows of a removed tenant.

1.4 A tenant admin or an operator can export the data of one tenant as one archive.

1.5 A rule of the app or of the kit deletes or clears rows after a period. A calendar job of ADR 0051 runs the rules.

1.6 The user account is not removed. Reason: a user can be a member of other tenants, and user delete is a separate decision. A user with no membership gets a new personal tenant at the next sign-in (`sessionTenant` of `kit/auth/tenants.go`).

### 2. The states of a tenant

2.1 The columns. Kit migration `00025_operator_entries.sql` of ADR 0055 section 3.1 adds the state columns to `tenants`: `state` (`active`, `marked`, or `removing`, default `active`), `delete_requested_at`, `delete_after`, `delete_requested_by`, `delete_reason`, and `removing_at`, with two checks: `delete_after` is set exactly when the state is not `active`, and `removing_at` is set exactly when the state is `removing`.
Reason: the operator list and the enter route of ADR 0055 read the state, and their unit comes first.

A new kit migration of the `auth` pack makes the tables of this ADR: new: `internal/templates/packs/auth/files/api/db/kit/00027_tenant_lifecycle.sql`. It holds the tables of section 9 (`tenant_exports`, `tenant_export_parts`), the table of section 4.8 (`tenant_removal_skips`), and the table of section 4.10 (`tenant_removals`). These are kit tables, and the schema assertion skips them with `SkipTablesOf`.
`delete_requested_by` is text: `user:<id>`, `operator:<id>`, `command:<login>`, or `retention:<rule>`. Reason: a user can be gone when the removal runs.

2.2 The states:

| State | Set by | What the tenant can do | Next state |
|---|---|---|---|
| `active` | the start, and a cancel | each thing | `marked` |
| `marked` | a mark (section 3) | Members sign in and read. Each write gets 403 (2.3), with a session and with an API key, apart from the cancel, the export routes, sign-out, and the tenant switch. No invitation is accepted, and no new grant of a connected account is stored (2.5). Vendor events are handled as before. A job that is in the queue runs, but each send of a text, each purchase of a number, and each call of a model is refused (2.6). The fan-out of each tenant schedule skips the tenant (2.4). | `active` (cancel) or `removing` (the due scan, section 4.1) |
| `removing` | the due scan | Nothing. No session and no API key works (4.2). A tenant job is cancelled before it runs, apart from the removal job (2.6). | the row is gone |

Reason for reads in `marked`: the members can check the data and export it before it is gone. Reason for no writes: new data after the mark would be lost in silence.

2.3 The write rule of `marked` is in `Auth.Middleware` of `kit/auth`, at the place of the rule of ADR 0055 section 4.2. It applies to the session path and to the bearer path of ADR 0030. The session join reads the state with the tenant. The bearer path reads the state of the tenant of the key with one query, only for a method other than `GET`, `HEAD`, and `OPTIONS`.
Reason: an API key must not write when the session cannot, and a read with a key needs no extra query. The answer is problem JSON with the type suffix `tenant_marked` and the detail "This tenant is marked for removal on <date>. Try: cancel the removal in the settings, or export the data.". The date is `delete_after` in UTC, as `YYYY-MM-DD`.
Known limit: the rule reads the state at the start of the request. A write that passed the check can still finish after a concurrent mark. This is accepted. The mark only starts the grace period, and the removal of section 4 waits for the drain time and for each running job of the tenant. A side effect at a vendor uses `db.TenantActive` with `FOR SHARE` (section 2.6).

2.4 `jobs.AllTenants` of ADR 0047 and `jobs.AllTenantsIn` of ADR 0051 list only tenants with the state `active`.
Reason: a scheduled job for a tenant that will go makes data that the removal deletes again.

2.5 `findSessionSQL` and `pickTenantSQL` of `kit/auth` skip a tenant with the state `removing`. So a session of such a tenant has no member, and ADR 0043 section 4.3 destroys it. An invitation of such a tenant gets 404 at the lookup and at the accept.
The accept of an invitation also refuses a `marked` tenant, in each of the four cases of ADR 0043 section 13.6, also with no session. The accept locks the tenant row with `FOR SHARE` in its transaction and reads the state. The answer is 409 with the detail "This team is marked for removal. Try: ask an admin of the team to cancel the removal, then open the link again.".
The callback of a connected account (ADR 0049 section 6.5) refuses a tenant that is not `active` in the transaction of its step 8, with the check of 2.6 and the code `session`. It stores no grant, and it drops the tokens, as for each failure of step 8.
Reason: a membership or a grant that starts during the wait is lost at the removal, and a grant is an open access at a vendor.

2.6 The admission check. new: `kit/db/tenant_state.go` holds the one check:

```go
// ErrTenantNotActive is the error of TenantActive.
var ErrTenantNotActive = errors.New("db: the tenant is not active")

// TenantActive locks the row of the tenant with FOR SHARE in the transaction of q and
// returns ErrTenantNotActive when the row is gone or its state is not active (ADR 0056).
func TenantActive(ctx context.Context, q pgx.Tx, tenantID int64) error
```

- `jobs.RegisterTenant` reads the state before it calls the function of the job. For `removing` and for a tenant that is gone, it cancels the job with `jobs.Cancel` and the error of `TenantActive`, and the function does not run. For `marked` the job runs. A registration with the new option `jobs.AnyTenantState()` skips the read. Only the removal job uses it.
- These kit paths call `TenantActive` in the transaction that admits the side effect, before the call of the vendor: the send of a text (ADR 0050), the purchase of a number (ADR 0054), the admission of a model call (ADR 0053 section 7.1 step 2), and step 8 of the callback of ADR 0049 section 6.5. The error wraps `ErrTenantNotActive` and ends with "Try: cancel the removal of the tenant first.".
- The cleanup functions that the hooks of 4.5 call never call `TenantActive`: `ReleaseTenantNumbers`, `PurgeTenant`, `RemoveTenantStrict`, `RemoveTenant` of billing, and the app hooks. The handling of a vendor event, the billing sync, and the reconcile jobs also skip it.
Reason: the lock `FOR SHARE` makes the update of the due scan wait for each open admission. After the update, no new side effect starts. The cleanup must still reach the vendor, and the vendor state must stay in step with the rows until the rows go.
- An app adds the check to its own sender with one call.

### 3. The mark and the cancel

3.1 The routes, in new: `kit/x/tenants/`:

| Route | Who | Body | Answer |
|---|---|---|---|
| `POST /api/tenant/delete` | the admin role of the active tenant, browser session only, refused in an entry (ADR 0055 section 7) | `{"name": "<the tenant name>", "reason": "..."}` | 200 `{"state": "marked", "delete_after": "..."}` |
| `DELETE /api/tenant/delete` | the same | none | 200 `{"state": "active"}` |
| `POST /api/admin/tenants/{id}/delete` | `RequireOperator`, not in an entry | `{"reason": "..."}` | the same as the tenant route |
| `DELETE /api/admin/tenants/{id}/delete` | the same | none | the same |

- `name` must equal the name of the tenant, with no trim. A wrong name gets 422 with a field error for `name`. Reason: a typed name stops a click by mistake.
- `reason` is 10 to 500 characters after the trim, as in ADR 0055.
- A mark of a tenant that is not `active` gets 409. A cancel of a tenant that is not `marked` gets 409.
- The tenant route refuses a mark when the mark check of 3.3 fails.

3.2 The Go API:

```go
package tenants

// Mark marks a tenant for removal after the wait time. by is the value of delete_requested_by.
func (s *Service) Mark(ctx context.Context, tenantID int64, by, reason string) (time.Time, error)

// MarkNow marks a tenant with no wait time. Only the app command uses it (3.4).
func (s *Service) MarkNow(ctx context.Context, tenantID int64, by, reason string) error

// Cancel sets a marked tenant back to active.
func (s *Service) Cancel(ctx context.Context, tenantID int64, by, reason string) error

// MarkCheck refuses a mark by a tenant admin. It runs in the transaction of the mark.
// It returns an error with a Try: line. Querier is the type of ADR 0055 section 2.4.
type MarkCheck func(ctx context.Context, q Querier, tenantID int64) error

// WithMarkCheck adds a check that the tenant route runs before a mark.
func WithMarkCheck(c MarkCheck) Option

// WithWait sets the wait time. The default is TENANT_DELETE_WAIT_DAYS.
func WithWait(d time.Duration) Option
```

`ErrNotActive` and `ErrNotMarked` are the errors of the wrong state.

3.3 The package `kit/x/billing/` gets `func (s *Service) DeleteCheck(ctx context.Context, q Querier, tenantID int64) error`. It returns `billing.ErrSubscriptionRenews` when a row of `billing_subscriptions` of the tenant has a status in `active`, `trialing`, `past_due`, `unpaid`, or `incomplete`, and `cancel_at_period_end` false. The text is "The subscription of this tenant renews. Try: cancel the subscription in the billing portal, then mark the tenant again.". `billing.Querier` is the type of ADR 0055 section 2.4. The api template passes a function of the type `MarkCheck` that calls the method, when the billing module is on.
Reason: a tenant admin must not be charged again during the wait. The operator route and the command skip the check, because the removal ends the subscription at the vendor (section 5).

3.4 The app command `tenants` (new: `kit/x/tenants/command.go`), mounted with `app.WithCommand("tenants", ...)`:

| Command | Effect |
|---|---|
| `tenants status --tenant <id>` | Prints the state, `delete_after`, and the last error of the removal job. |
| `tenants mark --tenant <id> --reason <text> [--now]` | `Mark`, or `MarkNow` with `--now`. `--now` needs `--i-know`. |
| `tenants cancel --tenant <id> --reason <text>` | `Cancel` |
| `tenants skip-hook --tenant <id> --hook <name> --reason <text> --i-know` | Section 4.8 |
| `tenants export --tenant <id> --out <file> --reason <text>` | Section 9.9 |
| `tenants replay-deletions --file <path>` | Section 8.4 |

The actor of a command is `command:<login>`, with the login rule of ADR 0025 section 4, item 7.

3.5 The audit events, with `WithAudit` of the package (the form of ADR 0049 section 10): `tenant.delete_marked` (the reason, `delete_after`, `by`), `tenant.delete_cancelled`, `tenant.removing`, `tenant.hook_failed` (the hook name, no error text), `tenant.hook_skipped`, and `tenant.removed`. The last one has no tenant column, so the prune of section 7 keeps it: its `record_id` is the tenant ID, and its `changes` hold the count of pruned events and the SHA-256 of the audit file.

### 4. The removal

4.1 The due scan. The calendar job `tenants.due` runs at `jobs.Hourly(7)` (ADR 0051 section 3). In one transaction it does these steps:

1. `UPDATE tenants SET state = 'removing', removing_at = $now WHERE state = 'marked' AND delete_after <= $now RETURNING id`, where `$now` is the clock of the worker (ADR 0051 section 7).
2. For each tenant of step 1, the steps of 4.2.
3. For each tenant with the state `removing`, and for each row of `tenant_removals` (4.10), insert the job `tenants.remove` with `UniqueByArgs` for the states `available`, `pending`, `retryable`, `running`, and `scheduled`.

Reason for the unique states: a discarded removal job must get a new job at the next scan. A live job must not get a second one.

4.2 The stop of the requests. The transaction of 4.1 deletes the rows of `sessions` with the tenant, and the rows of `api_keys` with the tenant when that table exists (`to_regclass('public.api_keys')`). It sets `ended_at` and `end_cause` `tenant_removed` on each open row of `operator_entries` of the tenant.
This is the stop of the requests that ADR 0054 section 6.5 states as a condition.

4.3 The removal job `tenants.remove` has the arguments `{"tenant_id": <id>}` and implements `jobs.TenantArgs`. Its time limit is 30 minutes, and its `MaxAttempts` is 10. It does these steps in this order:

1. Read the tenant row. With no row and a row in `tenant_removals` (4.10), go to step 7. With no row in either table, return with no error: the removal is complete. With a state that is not `removing`, return `jobs.Cancel` with the error "the tenant is not in the state removing".
2. The drain. When the clock is before `removing_at` plus the drain time, snooze the job until that time. Then, when a River row of the tenant other than this job has the state `running`, snooze the job for 1 minute. The drain time is 5 minutes, or two times `REQUEST_TIMEOUT` of `kit/app` when that is longer. A snooze is not a failed try. `kit/jobs` gets `func Snooze(d time.Duration) error`, a wrapper of River `JobSnooze`.
Reason: a request or a job that passed the admission of 2.6 before the state change can still make a vendor object, such as a number that a purchase buys. A request ends at its deadline (`REQUEST_TIMEOUT`, default 30 seconds). The hooks must run after such work ends, so that they find each object.
3. Run each hook of section 4.5 in order. Skip a hook that has a row in `tenant_removal_skips`.
4. Delete the River rows of the tenant (section 6).
5. Append the line of the tenant to the delete list (section 8).
6. In one transaction: `SET LOCAL spinup.audit_values = 'off'` (section 7.3), insert the row of 4.10, then `DELETE FROM tenants WHERE id = $1 AND state = 'removing'`. The foreign keys of ADR 0043 section 5.2 delete each row of the tenant.
7. When the audit module is on and `audit_events` holds events of the tenant: write the audit file (section 7), then prune the events. Write `tenant.removed`. Then delete the row of 4.10.

A table that references `tenants` with no `ON DELETE CASCADE` blocks step 6. `sms_number_orders` of ADR 0054 is such a table on purpose: "the foreign key blocks a delete with no call" (ADR 0054 section 6.6). The hook `sms.numbers` deletes its rows after the vendor release. When such a row is still there, step 6 fails with "tenants: the table <table> still holds rows of tenant <id>\nTry: run the cleanup of that table, then the job tries again". The job reads the table name from the catalog. Nothing is deleted.
Reason: a row in such a table is a record of a paid object or of a duty at a vendor. A delete of it with no cleanup would lose that record in silence.

4.4 Retry and delivery:

- A failed hook stops the job at that hook. The job returns the error, and River tries again with its backoff. Each try runs the hooks from the first. No later step runs, and no row is deleted.
Reason: the rows hold the IDs that a hook needs, such as a customer ID, a number, or an agent reference.
- A hook runs at least once. It can run more than once. A hook must be safe to run again after a success and after a failure at any point. It must treat an object that the vendor does not have as a success.
- After 10 failed tries River discards the job. The next due scan inserts a new one (4.1). This is also true after step 6, because the row of 4.10 stays until step 7 ends.
- Each failure writes one `Error` line with the tenant ID, the hook name or the step, and a fixed code, adds 1 to the counter `tenants.removal.failures` with the attribute `hook`, and writes the event `tenant.hook_failed`. The job returns the error "tenants: the step <name> of the removal of tenant <id> failed (<code>)". River stores only this text.
- The code is the value of `Code() string` of the error when the error chain has such a method and the value matches `^[a-z][a-z0-9_]{0,31}$`. Otherwise the code is `unknown`. The text of the error of a hook or of a vendor is never in a log line, a River row, an answer, or an event.
Reason: ADR 0045 gives no redaction of free error text, and `logx` keeps the text of an error apart from the URLs in it. A vendor error can hold a number, a name, or a key.

4.5 The hooks:

```go
// Hook is one cleanup step of a tenant removal.
type Hook struct {
	// Name is stable and unique: ^[a-z][a-z0-9_.]{0,63}$.
	Name string
	// Order sets the place. A lower order runs first. Two hooks with one order run in the order of Name.
	Order int
	// Run removes what the hook owns for the tenant. It must be safe to run again (section 4.4).
	Run func(ctx context.Context, tenantID int64) error
}

// AddHook adds a hook. It panics after Work, for a name that breaks the pattern,
// for a second hook with one name, and for a nil Run.
func (s *Service) AddHook(h Hook)
```

| Order | Name | Run | Where |
|---|---|---|---|
| 100 | `billing.customer` | new: `billing.Service.RemoveTenant(ctx, tenantID) error`: it deletes the customer of the tenant at the vendor | the api and worker templates, with the billing module |
| 200 | `connect.accounts` | new: `connect.Service.RemoveTenantStrict` (4.11) | the templates, with the connect module |
| 300 | `voice.agent` | a function of the app that calls new: `voice.Provider.DeleteAgent` for each stored agent of the tenant | the app (a recipe of the docs page) |
| 400 | `sms.numbers` | `sms.Service.ReleaseTenantNumbers` (ADR 0054 section 6.5) | the templates, with the sms module |
| 410 | `sms.vendor` | `sms.Service.PurgeTenant` (ADR 0050 section 8.10) | the templates, with the sms module |
| 500 | the default of an app hook | | the app |

Reason for this order: the payment stops first, so no new charge happens during the other steps. Grants close next. The numbers go before `PurgeTenant`, because ADR 0054 section 3.12 makes `PurgeTenant` refuse a live order.

4.6 `billing.Service.RemoveTenant` reads the customer ID of the tenant and calls new: `stripe.Client.DeleteCustomer(ctx, id string) error` (`DELETE /v1/customers/{id}`). An answer 404 with the code `resource_missing` is a success. The vendor then cancels each subscription of the customer at once. With no customer row it does nothing. The call carries an idempotency key `tenant-remove-<tenant id>`.
The fact that the delete of a customer cancels each subscription is to be verified in the docs of the vendor by unit M9c-8 before the merge. If the page does not say so, the hook first cancels each subscription with `DELETE /v1/subscriptions/{id}`, and the unit writes the change in NOTES.

4.7 `voice.Provider` gets the method `DeleteAgent(ctx context.Context, ref AgentRef) error`. `ErrNotFound` of the vendor is a success. The Retell adapter calls `DELETE /delete-agent/{agent_id}`, and then `DELETE /delete-retell-llm/{llm_id}` for the part of the ref. The fake implements both and adds two entries to its provenance list with the status `assumed` until a unit verifies them in the docs of the vendor.
What the vendor does with the stored calls of a deleted agent is not verified. The storage days of ADR 0046 section 3.13 still end them.

4.8 A hook that fails for ever. An operator can skip one hook of one tenant: `tenants skip-hook --tenant <id> --hook <name> --reason <text> --i-know`. It writes a row of `tenant_removal_skips (tenant_id, hook, reason, skipped_by, skipped_at)` with the foreign key `ON DELETE CASCADE`, and the event `tenant.hook_skipped`.
Reason: a closed vendor account can make a hook fail for ever. The operator then cleans up at the vendor by hand, and the trail records it.
A skipped hook of a table with no cascade leaves its rows, and step 6 stays blocked (4.3). No command deletes those rows. The operator cleans up at the vendor, deletes the rows with SQL in the database console, and the next try passes. The docs page shows the two statements for `sms_number_orders`.
Reason: such a row is a record of a paid object. A delete of it needs a person who checked the vendor.

4.9 Tests with fakes. The kit test of the package uses plain function hooks with a switch that makes a hook fail once, or always. The flow test of the wiring unit builds each module with its fake (`stripefake`, `oauthfake`, `twiliofake`, `retellfake`) and checks that each fake got its delete or release call once for tenant A and none for tenant B.

4.10 The record of a removal. The table `tenant_removals` of 00027 holds `tenant_id bigint PRIMARY KEY` (no foreign key), `removed_at timestamptz NOT NULL`, and `job_id bigint`. Step 6 inserts the row in the transaction of the delete. Step 7 deletes it at its end. The due scan inserts a job for each row (4.1).
Reason: after step 6 the tenant row is gone, so the due scan cannot find the tenant from `tenants`. A discarded job must still get a new one until the audit export and the prune end.

4.11 The cleanup of connected accounts. `connect.Service.Remove` of ADR 0049 clears the tokens before the revoke call, and it deletes the row also when the revoke fails. That is right for the act of an admin, but a removal must not lose the only means to revoke. `kit/x/connect` gets:

```go
// RemoveTenantStrict removes each connection of a tenant for a tenant removal (ADR 0056).
// For each connection it opens the tokens into memory and calls the revoke while the row
// still holds the sealed tokens. It deletes the row only after a revoke that succeeded, an
// ErrNoRevoke of the provider, a connection with no token, or a shared account (ADR 0049
// section 9.3). A failed revoke returns an error and keeps the row and its tokens, so the
// next try can revoke again. It returns the number of rows that it deleted.
func (s *Service) RemoveTenantStrict(ctx context.Context, tenantID int64) (int, error)
```

- The shared-account rule of ADR 0049 section 9.3 stays: a shared account gets no revoke call, and its row is deleted.
- A provider that refuses the revoke for ever makes the hook fail for ever. The operator then revokes at the provider by hand and uses `skip-hook` (4.8). The cascade of step 6 then deletes the rows with their sealed tokens.

### 5. Each surface of a tenant

| Surface | Removal | Note |
|---|---|---|
| Each table with `tenant_id` and the foreign key of ADR 0043 section 5.2 | The cascade of step 6 | generated tables, `memberships`, `invitations`, the tables of flags, live, apikeys, billing, connect, sms, llm, and `operator_entries` |
| A table with a foreign key to `tenants` and no cascade | Its hook deletes the rows. A row that stays stops step 6 (4.3). | `sms_number_orders`, by the hook `sms.numbers` |
| `sessions` (no foreign key) | 4.2 | |
| `api_keys` and their use counters | 4.2, then the cascade | |
| River rows of the tenant, queued and finished | Section 6 | |
| River rows with no tenant, such as `mail.send` | Not covered by the removal. River deletes a finished row after 24 hours, and a discarded row after 7 days (ADR 0051 section 4.7). | A queued mail goes out. |
| `webhook_events` of the tenant | The cascade (ADR 0044 section 5.3) | |
| `webhook_events` with no tenant | The payload prune of ADR 0044 section 5.8 | An event that the kit could not resolve has no tenant. |
| `billing_events` | Stays. It has no tenant column and holds an event ID, a type, and a customer ID of the vendor. | ADR 0052 keeps the IDs for the dedupe of a late event. |
| The customer and the subscription at the vendor | Hook `billing.customer` | The invoices stay at the vendor. They are records of the vendor. |
| `llm_usage`, `llm_reservations` | The cascade (ADR 0053) | |
| `sms_numbers`, `sms_messages` | The cascade | |
| `sms_consent` | The cascade. The guard trigger of ADR 0050 section 8.8 lets the delete pass after the tenant row is gone. | |
| `sms_inbound_keys` | Stays. It holds no tenant, no number, and no body. | It stops a second handling of a late vendor retry (ADR 0050 section 7.5). |
| `sms_number_orders`, and the numbers at the vendor | Hook `sms.numbers` | |
| The texts at the vendor | Hook `sms.vendor`, with the policy `remove` | With `keep`, the vendor keeps them by its own rule (ADR 0050 section 8.3). |
| Connected accounts | Hook `connect.accounts` revokes, then deletes (4.11) | A failed revoke keeps the row for the next try. |
| `live_feeds` of the tenant, and their patches in `live_outbox` | The cascade of the new column `live_feeds.tenant_id` (5.1), then the cascade of ADR 0033 to `live_outbox` | A shared feed and a feed of one user have no tenant and stay. |
| `tenant_removals` | Step 7 deletes the row (4.10). | It holds no data apart from the ID. |
| The voice agent | Hook `voice.agent` of the app | |
| The stored calls at the voice vendor | The storage days of the agent (ADR 0046 section 3.13) | |
| `audit_events` of the tenant | Section 7 | |
| `tenant_exports`, `tenant_export_parts` | The cascade | |
| Backups | Section 8 | |
| Logs and traces | No step. The ADRs of each module keep personal data out of them. Loki deletes lines after its retention (ADR 0010). | |

5.1 The live feeds of a tenant. The key of a tenant feed (`live.TenantKey`) has the form of a user feed (`live.OwnedKey`): `<name>:<number>` (ADR 0043 section 11.1). So the key alone does not tell the tenant. Released kit migrations never change, so a new kit migration of the `live` pack adds the tenant: new: `internal/templates/packs/live/files/api/db/kit/00028_live_feed_tenant.sql`.

```sql
ALTER TABLE live_feeds ADD COLUMN tenant_id bigint REFERENCES tenants(id) ON DELETE CASCADE;
CREATE INDEX live_feeds_tenant_idx ON live_feeds (tenant_id) WHERE tenant_id IS NOT NULL;
```

Amendment (build, REV-M9c16): the index moves to `00029_live_feed_tenant_index.sql` with `-- +goose NO TRANSACTION` and `CREATE INDEX CONCURRENTLY`, so the migration holds no long lock on `live_feeds`. Migration 00028 adds the column and a foreign key `NOT VALID`. Migration 00029 then validates the key, which permits reads and writes during the scan.

Known limit: a tenant feed that existed before migration 00028 keeps a NULL `tenant_id` until its next publish, because the key alone does not tell the tenant. If the tenant is removed before that, its old feed row and its patches stay until the patch retention of ADR 0033 prunes them (one hour by default). Patches hold the published data of the feed, so an app that publishes personal data on a tenant feed should publish once to each tenant feed after the upgrade.

- `live.TenantKey` adds the feed name to a set of tenant feed names in the process. `Publish` sets `tenant_id` to the number of the key when the name of the key is in that set, in the insert and in the update of the feed row. A shared key and a key of `OwnedKey` get `NULL`.
Reason: each generated publish of a tenant feed builds its key with `TenantKey` in the same call, and ADR 0043 section 11.1 gives one scope to each feed name. The type `Key` and the wire form do not change.
- A feed row from before 00028 has `NULL` until its next publish. Its patches are older than one hour, so the prune of ADR 0033 already deleted them. The feed row holds no data apart from the key, and the prune of idle feeds deletes it after 30 days.
- The cascade of step 6 deletes the feeds of the tenant, and the cascade of ADR 0033 deletes their patches. `AssertTenantRemoved` (section 12) reads `live_feeds` from the catalog, because the table now has the column `tenant_id`.
- The live pack requires the `auth` pack, so the table `tenants` exists.

### 6. The River rows of a tenant

6.1 From this ADR, each insert of `kit/jobs` with arguments that implement `TenantArgs` sets the River metadata `{"tenant_id": <id>}`. This covers `Insert`, `InsertTx`, `FanOutTx`, and the inserts of `CalendarTenants`.

6.2 The package `kit/jobs` gets:

```go
// ErrTenantJobRunning marks a job of the tenant that runs now.
var ErrTenantJobRunning = errors.New("jobs: a job of the tenant is running")

// DeleteTenantJobs deletes each River row of tenantID apart from the job keep, in each state.
// A row of the tenant has the metadata tenant_id, or the argument tenant_id at the top level.
// It returns ErrTenantJobRunning, and deletes nothing, when such a row is running.
func (c *Client) DeleteTenantJobs(ctx context.Context, tx pgx.Tx, tenantID, keep int64) (int, error)
```

It lists the rows with `JobListTx` of River (the filters `Metadata` and `Where`), in pages of 1,000, and deletes them with `JobDeleteManyTx` by ID.
Reason: these are public functions of River. The argument test covers rows of a release before 6.1.

6.3 Step 4 of 4.3 calls it with the ID of the removal job as `keep`. `ErrTenantJobRunning` is a failure of the step, and the job tries again (4.4). Step 2 of 4.3 makes this case rare.

### 7. The audit data of a removed tenant (Q21)

7.1 The answer: export, then prune. Step 7 of 4.3 writes the events of the tenant to a file, and then deletes them from the database.
Reason: the trail of a removed tenant can be needed in a dispute, but the database and its backups must not hold the data of a removed tenant past the promise.

7.2 The file is `<dir>/audit/tenant-<id>.jsonl.gz`, where `<dir>` is the directory of `TENANT_DELETE_LIST` (section 8). One line is one event in the JSON form of `audit.Event`, ordered by ID. The worker writes a temporary file, syncs it, renames it, and syncs the directory. The mode is 0600. With no audit module, no file is written.
The file holds the changes of rows, so it holds personal data. It is not in the backups of the database. The retention rule `tenants.audit_files` deletes a file after `TENANT_AUDIT_FILE_DAYS` (default 365, `0` keeps each file).

7.3 A new kit migration of the `audit` pack: new: `internal/templates/packs/audit/files/api/db/kit/00026_audit_tenant_prune.sql`.

- `audit_prune_tenant(tenant bigint, reason text) RETURNS bigint`. It refuses an empty reason, and a tenant whose row exists in `tenants`. It deletes each event with that `tenant_id` under the setting `spinup.audit_prune`, as `audit_prune` does. It appends the event `audit.prune_tenant` with no tenant, the tenant ID as `record_id`, and the count.
- `audit_row_change()` gets one rule: when `current_setting('spinup.audit_values', true) = 'off'`, the event holds `{}` as `changes`. The action, the table, the key, the tenant, and the actor stay.
Reason: a cascade delete or a retention delete would copy each row into the trail. The copy would hold the data that the delete removes.
- The migration takes the body of `audit_row_change()` from `00013_audit_tenant.sql` and adds the rule. The `Down` part puts that body back and drops `audit_prune_tenant`.

7.4 `kit/audit` gets:

```go
// PruneTenant deletes the events of a removed tenant through audit_prune_tenant.
// It refuses a tenant that still exists and an empty reason.
func PruneTenant(ctx context.Context, pool *pgxpool.Pool, tenantID int64, reason string) (int64, error)

// ExportTenant writes the events of one tenant as JSON Lines, ordered by ID, and returns the count.
func ExportTenant(ctx context.Context, q Querier, tenantID int64, w io.Writer) (int64, error)
```

### 8. The delete list for backups

8.1 The place. `TENANT_DELETE_LIST` names the file. In production the deploy pack sets `/run/deletions/tenants.jsonl` and mounts the host directory `/opt/<app>/deletions` at `/run/deletions` with read and write in the services `worker` and `migrate`. See ADR 0058 section 5.
Reason for write in `migrate`: the replay of 8.4 runs there, and it writes the audit file of 7.2 into the same directory.
The directory is on the disk of the VM and outside the volume of the database. A restore of the database does not touch it.

8.2 The format is JSON Lines in UTF-8 with `\n`. One line for each removal:

```json
{"v":1,"tenant_id":41,"removed_at":"2026-12-10T10:00:00Z"}
```

The worker opens the file with append, writes the line, and syncs the file before step 6 of 4.3. A line whose delete fails later is harmless: the tenant is in the state `removing`, and it goes in any case.
The file holds tenant IDs only. A tenant ID is not personal data.

8.3 With an empty `TENANT_DELETE_LIST`, a removal in `dev` writes one `Warn` line and no list. In each other environment the removal job fails at step 5 with "tenants: the delete list has no path\nTry: set TENANT_DELETE_LIST, or run spinup upgrade to get the deploy pack that sets it".
Reason: a removal with no list breaks the promise after a restore.

8.4 The replay. The app command `tenants replay-deletions --file <path>` reads each line. A line that does not parse stops the command before any change, with the line number and a `Try:` line. Then it does these steps:

1. The sequence. It sets the identity sequence of `tenants.id` to the largest tenant ID of the list, when that ID is larger than the current value: `SELECT setval(pg_get_serial_sequence('tenants', 'id'), $1, true) WHERE $1 > (SELECT last_value FROM <the sequence>)`. It never lowers the value.
Reason: a restored database has an older sequence. Without the step, a new tenant could get the ID of a removed tenant, and a later replay would delete the new tenant.
2. For each tenant ID of the list whose row exists: when `created_at` of the row is after `removed_at` of the line, the row is a new tenant with a reused ID. The replay skips it and prints one warning line with the ID.
3. For each other tenant ID whose row exists, in one transaction: set the state `removing`, `removing_at`, and `delete_after` when it is empty, with `delete_requested_by` `command:replay`. Then do the steps of 4.2: delete the sessions and the API keys of the tenant, and end its open entries.
Reason: the backup can be from before the mark, so the row can be `active`. The delete of step 6 of 4.3 needs the state `removing`, and no session of the tenant must work after the replay.
4. Then steps 4, 6, and 7 of 4.3 with no hook and no drain. Before step 6 it deletes the rows of the tenant in each table that references `tenants` with no cascade, read from the catalog. Reason: the first removal already did the vendor cleanup of those rows, so the restored rows are stale copies.

It prints `replayed <n> removals, <m> already gone, <k> skipped`.
Reason for no hook: the vendor objects were removed at the first removal. A second vendor call can only fail.

8.4.1 A running River row of a listed tenant is stale in a restored database: no worker serves the database during the replay (8.5). The replay sets each such row to `cancelled` before the job deletion of section 6, because River does not delete a running row. The normal removal keeps its guard: a running row there stops the removal. The first app restore test found this (2026-12-11).

8.5 `spinup backup restore --into in-place` (ADR 0011 section 3) runs the replay after the step `migrate` and before the start of the live color, with the binary of the live release in the service `migrate`. A failed replay stops the restore with the error, and the live color does not start.
`spinup backup restore --into new` prints the replay command for the new container. It does not run it.

8.6 The copy outside the VM. new: `spinup backup deletions pull --env <name>` and `spinup backup deletions push --env <name>` keep a copy at `~/.config/spinup/deletions/<app>-<env>.jsonl` (mode 0600). Neither command ever drops a line.

- Both commands parse each line of both files first. A line that does not parse stops the command with the file, the line number, and a `Try:` line, and nothing is written.
- `pull` merges. The local file becomes the union of the two lists: one line for each tenant ID, with the earliest `removed_at`, in the order of `removed_at` and then of the tenant ID. It writes a temporary file, syncs it, and renames it.
- `push` appends. It appends to the file of the VM each line of the local copy whose tenant ID the VM file does not hold, with append mode and a sync. It never replaces the file. Reason: the worker can append to the file at the same time, and a rename would lose its line.
- `spinup deploy` runs `pull` after a successful release. A failed pull writes a warning and does not fail the deploy.
- The length of a file is not a test of its content. Two lists with the same length can hold other IDs, and the merge keeps both.
Reason: a lost VM loses the file. The copy on the machine of the owner is the second place.

8.7 What the list does not cover:

- A removal after the last `pull`, when the VM disk is lost.
- A restore with another tool than `spinup backup restore`, and a restore `--into new` until the owner runs the printed command.
- Data outside the database: the vendors, log lines, and files of the app.
- A backup that is kept longer than the promise. Q21 says: keep backups for less time than the promise. The docs page states it, and `spinup doctor` does not check it.

### 9. Export

9.1 The routes, in new: `kit/x/tenants`, with the admin role of the active tenant, the browser session only, and refused in an entry:

| Route | Answer |
|---|---|
| `POST /api/tenant/exports` | 202 `{"id": 7, "state": "queued"}`. 409 when an export of the tenant is `queued` or `running`. |
| `GET /api/tenant/exports` | 200 with the list: `id`, `state` (`queued`, `running`, `ready`, `failed`), `size`, `created_at`, `expires_at`, `error`. |
| `GET /api/tenant/exports/{id}/download` | 200 with `Content-Type: application/gzip`, `Content-Disposition: attachment; filename="tenant-<tenant id>-export-<id>.tar.gz"`, and `Cache-Control: no-store`. 404 for an export that is not `ready`. |

A tenant in the state `marked` can export. A tenant in the state `removing` cannot.

9.2 The tables of 00027:

```sql
CREATE TABLE tenant_exports (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    tenant_id bigint NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    requested_by text NOT NULL,
    state text NOT NULL DEFAULT 'queued' CONSTRAINT tenant_exports_state_check CHECK (state IN ('queued', 'running', 'ready', 'failed')),
    error text CONSTRAINT tenant_exports_error_check CHECK (error IS NULL OR error IN ('too_large', 'failed')),
    size bigint,
    sha256 text,
    created_at timestamptz NOT NULL DEFAULT now(),
    ready_at timestamptz,
    CONSTRAINT tenant_exports_tenant_id_id_key UNIQUE (tenant_id, id)
);
CREATE UNIQUE INDEX tenant_exports_open_idx ON tenant_exports (tenant_id) WHERE state IN ('queued', 'running');
CREATE TABLE tenant_export_parts (
    export_id bigint NOT NULL REFERENCES tenant_exports(id) ON DELETE CASCADE,
    seq integer NOT NULL,
    data bytea NOT NULL CONSTRAINT tenant_export_parts_size_check CHECK (octet_length(data) BETWEEN 1 AND 1048576),
    PRIMARY KEY (export_id, seq)
);
```

Reason for the database: the api and the worker share no disk, and the archive must reach the browser through the api. The parts of 1 MiB keep each row small. The parts go with the tenant, and the retention rule of 9.7 deletes them.

9.3 The job `tenants.export` has the arguments `{"tenant_id", "export_id"}`, a time limit of 30 minutes, and 3 tries. It reads in one `REPEATABLE READ` transaction, so each table file shows one moment.

9.4 The format. One `tar` archive (the `ustar` format) compressed with `gzip`. The entries in this order:

1. `manifest.json`
2. `tenant.json`: the tenant row with `id`, `name`, `state`, and `created_at`.
3. `members.jsonl`: one line for each membership with `email`, `role`, and `created_at`.
4. `tables/<table>.jsonl` for each table of 9.5, in the byte order of the name.

Each entry has the mode 0644, the owner 0, and the time `created_at` of the export. A line of a table file is one JSON object of one row, with the keys in the order of the columns. The rows are in the order of the primary key. A table with no primary key is in the order of the text of the row.
`manifest.json` holds `{"format": "spinup-tenant-export", "version": 1, "tenant_id", "created_at", "tables": [{"name", "rows", "sha256"}], "omitted": {"<table>": ["<column>"]}}`.
Reason for a stable order: two exports of the same data give the same files, so a person can compare them.

9.5 The tables. The job reads the catalog: each table of the schema `public` with a column `tenant_id`. The app adds no list. These are never in the archive:

| Table | Reason |
|---|---|
| `sessions`, `api_keys`, each table with the prefix `api_key_` | Credentials and their counters |
| `connect_states` | Short-lived flow state with a sealed verifier |
| `webhook_events` | Raw payloads of a vendor, with the data of other parties and signatures |
| `billing_checkout_sessions`, `billing_hook_events` | Short-lived vendor objects |
| `live_outbox`, `live_feeds` | A queue and its positions, not data |
| `llm_reservations` | A short-lived counter |
| `tenant_exports`, `tenant_export_parts`, `tenant_removal_skips`, `tenant_removals` | The export itself and the removal state |
| `invitations` | Each row holds a token digest, and an open invitation is not data of the tenant |

The kit keeps this list in one place in the package. A test fails when a kit migration adds a table with `tenant_id` that is neither in the list nor in a test list of exported kit tables.

9.6 The columns. In each table of the archive, the job omits a column of the type `bytea`, and a column whose name matches `(?i)(password|passwd|secret|token|api_?key|hash|credential|digest|cipher|sealed|verifier)`. The manifest lists each omitted column.
The pattern holds each word of the redaction rule of ADR 0025 section 4, item 11 (`password`, `passwd`, `secret`, `token`, `api_?key`, `hash`, `credential`), plus four words of the sealed values of ADRs 0048 and 0049. A test keeps the two patterns in step: each word of the audit pattern must be in the export pattern.
The app changes the set with two options:

```go
// ExcludeTable keeps a table of the app out of each export.
func ExcludeTable(name string) Option

// ExcludeColumns keeps columns of a table out of each export.
func ExcludeColumns(table string, columns ...string) Option
```

Reason: a sealed value or a hash is of no use to the tenant, and it helps an attacker who gets the archive.

9.7 Storage and life. The parts stay for `TENANT_EXPORT_DAYS` (default 7) after `created_at`. The retention rule `tenants.exports` deletes the row and its parts. A tenant has at most one open export.

9.8 The size limit. `TENANT_EXPORT_MAX_BYTES` (default 268435456, 256 MiB) bounds the compressed archive. When the archive passes it, the job stops, deletes the parts, and sets `failed` with `too_large`. The list shows the text "The export is larger than the limit. Try: ask an operator to export with the app command.".

9.9 The app command `tenants export --tenant <id> --out <file> --reason <text>` writes the archive to a file with no size limit and no row in `tenant_exports`. The file has the mode 0600. It refuses an existing file.

9.10 The audit events: `tenant.export_requested`, `tenant.export_ready` (the size and the SHA-256), `tenant.export_failed` (the error code), and `tenant.export_downloaded` (each download). The command writes `tenant.export_requested` and `tenant.export_ready` with the actor of the command and the reason.

### 10. The retention engine

10.1 The package new: `kit/x/retention/`.

```go
package retention

// Querier runs a query. A *pgxpool.Pool, a *pgx.Conn, and a pgx.Tx satisfy it.
type Querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Action is what a rule does with an old row.
type Action int

const (
	// Delete deletes the row.
	Delete Action = iota + 1
	// Clear sets the columns of Rule.Columns to NULL and keeps the row.
	Clear
	// MarkTenants marks the tenant of the row for removal (ADR 0056 section 3).
	MarkTenants
)

// Rule is one retention rule.
type Rule struct {
	// Name is stable and unique: ^[a-z][a-z0-9_.]{0,63}$.
	Name string
	// Table is a table of the schema public.
	Table string
	// TimeColumn is a column of the type timestamptz or date.
	TimeColumn string
	// Period is the age after which a row is old. At least 1 hour.
	Period time.Duration
	// Action is Delete, Clear, or MarkTenants.
	Action Action
	// Columns are the columns that Clear sets to NULL.
	Columns []string
	// Where is an optional SQL condition that the rule adds with AND. It is code, never input of a user.
	Where string
	// TenantPeriod returns the period of each tenant that has its own. The table needs the column tenant_id.
	TenantPeriod func(ctx context.Context, q Querier) (map[int64]time.Duration, error)
	// Func is the other form of a rule: it does one batch itself and returns the count.
	// A rule has either Table, TimeColumn, and Action, or Func.
	Func func(ctx context.Context, before time.Time, limit int) (int, error)
}

// Registry holds the rules of a program.
type Registry struct{ /* unexported */ }

// New returns an empty registry.
func New(pool *pgxpool.Pool, opts ...Option) *Registry

// Add adds rules. It panics for a rule that breaks the rules of 10.2, and after Schedule.
func (r *Registry) Add(rules ...Rule)

// Check reads the catalog and returns an error for each rule whose table or column does not exist,
// or whose column has another type. The worker template calls it at the start, and an error stops the start.
func (r *Registry) Check(ctx context.Context) error

// Schedule adds the calendar job retention.run with the calendar cal (ADR 0051 section 3).
func (r *Registry) Schedule(w *jobs.Worker, cal jobs.Calendar)

// Run runs each rule once, in the order of the name, and returns the count of each rule.
func (r *Registry) Run(ctx context.Context) (map[string]int64, error)

// Command returns the app command retention with the actions list and run.
func (r *Registry) Command() func(ctx context.Context, args []string) error

// Options.
func WithClock(now func() time.Time) Option
func WithBatch(n int) Option            // 100 to 10000. The default is 1000.
func WithBudget(d time.Duration) Option // the time for one run. The default is 10 minutes.
func WithMarker(m func(ctx context.Context, tenantID int64, reason string) error) Option
func WithLogger(l *slog.Logger) Option
```

10.2 `Add` panics for a name that breaks the pattern, a second rule with one name, a period under 1 hour, a rule with both forms or neither, `Clear` with no column, `MarkTenants` with no `WithMarker`, and `TenantPeriod` or `MarkTenants` on a table that the name check of `Check` finds with no column `tenant_id`. Each panic text names the rule and ends with a `Try:` line.

10.3 One run of a rule:

1. Take the session advisory lock `pg_try_advisory_lock` with the key `hashtextextended('spinup.retention:' || <name>, 0)` on one connection of the pool. When another process holds it, skip the rule, and count the result `skipped`.
2. Compute the cut in Go: `before = now() - Period` with the clock of the registry. For a `date` column, the cut is the UTC date of `before`.
3. Run batches. Each batch is one transaction with `SET LOCAL spinup.audit_values = 'off'` and the audit actor `{"kind": "system", "source": "job", "reason": "retention:<name>"}`. A batch of `Delete` is:
   `DELETE FROM <t> WHERE ctid = ANY (ARRAY(SELECT ctid FROM <t> WHERE <col> < $1 [AND <where>] [AND <tenant filter>] LIMIT $2 FOR UPDATE SKIP LOCKED))`.
   A batch of `Clear` adds `AND (<c1> IS NOT NULL OR ...)` and sets the columns to `NULL`. A batch of `MarkTenants` selects `DISTINCT tenant_id` and calls the marker for each tenant that is `active`.
   Known limit: the marker owns its transaction (the signature of `WithMarker` holds no transaction). The engine commits the select of the batch before it calls the marker. So a tenant whose source row changes between the select and the mark can still be marked, and a failed marker leaves the marks of the earlier tenants. This is accepted: a mark only starts the wait of section 2, and an owner can cancel it.
4. Stop when a batch has fewer rows than the batch size, or when the budget of the run is spent. The rest waits for the next run.
5. Release the lock.

The names of the table and the columns go into the SQL with `pgx.Identifier.Sanitize`, after `Check` proved them.
Reason for `SKIP LOCKED` and small batches: a run must not hold a long lock on a table that the app writes.

10.4 The period of a tenant. `TenantPeriod` runs once in each run. Each tenant of the map gets its own batches with its own cut and `tenant_id = $3`. The batches of the default period add `tenant_id <> ALL($3)` with the tenants of the map. A period of a tenant is 1 hour to 3650 days. Another value is an error of the run for that rule.

10.5 The clock. `WithClock` sets the clock. The SQL never reads `now()`, so a test moves the clock and calls `Run`. The calendar job uses the clock of the worker (ADR 0051 section 7).

10.6 The metrics, through `kit/telemetry` (ADR 0010): the counter `retention.rows` with the attributes `rule` and `action` (Prometheus `retention_rows_total`), and the counter `retention.runs` with the attributes `rule` and `result` (`ok`, `partial`, `skipped`, `error`, Prometheus `retention_runs_total`). An error writes one `Error` line with the rule name.

10.7 No doctor check finds a table with personal data and no rule. Reason: the doctor cannot know which column holds personal data, and the rules are Go code that the doctor does not run. Instead, `retention list` prints the rules, and then each table with a column `tenant_id` that no rule names, under the title "Tables with tenant data and no retention rule". The owner reviews that list.

10.8 The schedule. The worker template calls `Check`, then `Schedule(w, jobs.Daily(3, 30))`. The job `retention.run` has a time limit of 1 hour.

10.9 The earlier ADRs. Each prune of an earlier ADR stays as it is.

| ADR | Prune | Decision | Reason |
|---|---|---|---|
| 0044 | `webhooks_prune`: the payload after `WEBHOOKS_RETENTION_DAYS` | stays | The job also runs `Reconcile`. |
| 0046 | `Storage.Days` at the voice vendor | stays | It is a setting at the vendor. The engine reaches no vendor. |
| 0050 | `sms_upkeep`: the body and the number after `SMS_RETENTION_DAYS` | stays | It calls `Redact` at the vendor for each text. |
| 0052 | the use keys after 90 days, the hook objects after 9 days, the hook rows after 30 days | stays | Each step is in the pass that writes the rows, with its own limit. |
| 0053 | `llm.prune`: the use rows after `LLM_USAGE_RETENTION_DAYS` | stays | The job also moves old reservations. |
| 0054 | the order rows | no rule | An order lives as long as the tenant (ADR 0054 section 6.4). |

Reason: each prune works and has a test with a clock. A move adds risk and gives the first user nothing. The engine serves the new rules: the exports (9.7), the audit files (7.2), and the rules of the app.

10.10 The kit rules of this ADR. `tenants.exports`: `Delete` on `tenant_exports` with `created_at` and `TENANT_EXPORT_DAYS`. `tenants.audit_files`: a `Func` rule that deletes each file of 7.2 whose time is before the cut, with `TENANT_AUDIT_FILE_DAYS`. A value 0 adds no rule.

10.11 The removal after a cancel is one rule of the app. Example for an app with the billing module, with a wait of 14 days:

```go
reg.Add(retention.Rule{
	Name:       "app.ended_subscriptions",
	Table:      "billing_subscriptions",
	TimeColumn: "current_period_end",
	Where:      "status = 'canceled' AND NOT EXISTS (SELECT 1 FROM billing_subscriptions AS other WHERE other.tenant_id = billing_subscriptions.tenant_id AND other.status <> 'canceled')",
	Period:     14 * 24 * time.Hour,
	Action:     retention.MarkTenants,
})
```

The marker of the template is `tenantsService.Mark` with `by` set to `retention:<rule>`. A tenant that is not `active` is skipped. With this rule and the wait of 14 days, the removal starts at most 29 days and 1 hour after the end of the subscription: 14 days of the rule, at most 1 day until the daily run, 14 days of the wait, and at most 1 hour until the due scan. The hooks and the delete then take minutes, apart from a failed hook (4.4).
Reason for the margin: a promise of 30 days must hold with the worst case of each schedule.
A rule of the app with a period for each tenant, such as a table of call records with a value of each tenant in a settings table, uses `TenantPeriod`.

### 11. Environment variables

| Name | Secret | Default | Meaning |
|---|---|---|---|
| `TENANT_DELETE_WAIT_DAYS` | no | `14` | The wait between the mark and the removal. The range is 1 to 90. A value outside it fails the start. |
| `TENANT_DELETE_LIST` | no | empty. The deploy pack sets `/run/deletions/tenants.jsonl`. | The path of the delete list (section 8). Empty fails a removal outside `dev`. |
| `TENANT_EXPORT_MAX_BYTES` | no | `268435456` | The size limit of an export archive. The range is 1048576 to 4294967296. |
| `TENANT_EXPORT_DAYS` | no | `7` | The life of an export. The range is 1 to 30. |
| `TENANT_AUDIT_FILE_DAYS` | no | `365` | The life of the audit file of a removed tenant. `0` keeps each file. The range is 0 to 3650. |

### 12. Test helpers

12.1 `kit/testkit` gets:

```go
// TenantRows is a snapshot of the rows of one tenant.
type TenantRows struct{ /* unexported */ }

// SnapshotTenant reads, for each table of the schema public with a column tenant_id,
// the count and the MD5 digest of the rows of tenantID, and the River rows of tenantID.
func SnapshotTenant(t testing.TB, pool *pgxpool.Pool, tenantID int64) TenantRows

// AssertTenantRemoved fails t when the row of removed in tenants exists, when a table of the
// schema public with a column tenant_id holds a row of removed, when river_job holds a row of
// removed (metadata or argument), or when a table differs from the snapshot kept.
// It skips the one finished or running removal job row of removed (see 12.4).
func AssertTenantRemoved(t testing.TB, pool *pgxpool.Pool, removed int64, kept TenantRows)
```

12.2 The tables come from the catalog. The app keeps no list. From 00028 (5.1), the catalog holds `live_feeds`, so the assertion covers the feeds of the tenant. A shared feed and a feed of one user have no tenant, so the assertion does not count them, and the removal keeps them. The digest is `md5(coalesce(string_agg(t::text, E'\n' ORDER BY t::text), ''))`. Each failure names the table and the count, and ends with a `Try:` line.

12.3 The docs page shows the test of an app: make tenants A and B with `authtest.TwoTenants`, fill rows, take the snapshot of B, mark A with `MarkNow`, run the due scan with `InsertDue` (ADR 0051 section 7) and the removal job, and call `AssertTenantRemoved`.

12.4 The removal job keeps its own River row (section 6), and River deletes the finished row after 24 hours. So `AssertTenantRemoved` skips one row of the kind `tenants.remove` of the removed tenant, in the state `running` or `completed`. A second such row, a queued one, and each row of the kept tenant still fail. Without this rule, the test of 12.3 always fails after the removal job. The first app test that ran the job found this (2026-12-11).

### 13. The web pages

13.1 new: the page `/settings/data` of the `auth` pack (the embed layout of ADR 0039) is for the admin role of the active tenant. It has two parts:

- "Export": the button "Export the data", which calls `POST /api/tenant/exports`, and the list of `GET /api/tenant/exports` with a download link for each `ready` export.
- "Delete this tenant": a text field for the name, a text field for the reason, and the button "Mark for removal". The button stays off until the field holds the exact name. The page states the wait time and the date of the removal.

13.2 While the tenant is `marked`, each page of the layout shows a banner to each member: "This tenant is marked for removal on <date>.". For an admin it adds the button "Cancel the removal", which calls `DELETE /api/tenant/delete`. The session answer of `GET /api/session` gets the field `tenant_state` and the field `delete_after`, so the layout needs no second call.

13.3 The page `/admin/tenants` of ADR 0055 section 2.6 gets the buttons "Mark for removal" and "Cancel the removal" for each row, with a reason field. They call the operator routes of 3.1.

13.4 The page shows each error of the API with its text, which ends with the `Try:` line.

13.5 The `jobs` module. The removal, the due scan, and the export are jobs. So the lifecycle needs the `jobs` module.

- The routes of 3.1 and 9.1, the page `/settings/data`, the banner of 13.2, the buttons of 13.3, the hooks, and the app command `tenants` are in an app only when both the `auth` module and the `jobs` module are on. The template files of these parts have `when = "modules contains 'jobs'"`. The `auth` pack does not require the `jobs` pack.
- With no `jobs` module, `spinup new` and `spinup module add auth` render none of these parts. They print no prompt and no warning. `GET /api/session` then has `tenant_state` `active` and `delete_after` `null` for each tenant, and the state rules of 2.3 and 2.5 never apply. The operator list of ADR 0055 works.
- `spinup module add jobs` in an app with `auth` renders the pages and the template files of the lifecycle. The api and worker `main.go` files are scaffold files, so the docs page gives the lines to add.
- The docs page states the rule in its first section.
Reason: a mark with no worker would never end, and an export would stay `queued` for ever. A promise that the app cannot keep must not show.

### 14. Docs

new: `docs/build/tenant-lifecycle.md` (the states, the mark, the removal with its hooks, the surface table, the delete list, the export, the replay, and the test of 12.3) and new: `docs/build/retention.md` (the rules, the example of 10.11, the list command, and the table of 10.9). `docs/commands/backup-restore.md` gets the replay step and the `deletions` commands.

## Not done, with the reason

- No lifecycle in an app with no `jobs` module (13.5). Reason: each removal step is a job.

- No user delete. Reason: a user can be a member of other tenants. It is a later decision.
- No undo of a removal. Reason: the removal is the promise.
- No export in other formats, and no import. Reason: one stable format is enough for the first user.
- No doctor check for the age of backups against the promise (8.7). Reason: the backup retention is a count of backups, and the doctor cannot turn it into days for each schedule.
- No move of the earlier prunes onto the engine (10.9).
- No erase of one number in the consent ledger (ADR 0050 section 8.7). Reason: the first user did not ask for it.

## Consequences

- A tenant admin can end the use of the app, with a wait in which the members can export and cancel.
- A removal ends payments, grants, numbers, and the agent at the vendors before it deletes the rows.
- A hook that fails keeps the tenant in the state `removing` until it passes or an operator skips it. The job alert of ADR 0057 shows the failure.
- A restore needs the delete list. A lost VM with no copy of the list can bring back a removed tenant.
- The trail of a removed tenant leaves the database. Its copy is a file on the VM for one year by default.
- Each insert of a tenant job carries the tenant in the River metadata.
- A marked tenant sends no text, buys no number, and calls no model (2.6). Its members see the reason in the error.
- A removal waits at least 5 minutes after the state change before the first hook (4.3 step 2).

## Notes on acceptance

- The REV-M9c16 amendment splits the column migration and concurrent index into migrations 00028 and 00029 (section 5.1).
- The build amendment cancels stale running jobs during restore replay (section 8.4.1).
- The build amendment exempts one removal job from the removal assertion (section 12.4).
- ADR 0059 sections 1, 2, and 5 amend connection cleanup, tenant mail, and backup age.
- ADR 0059 section 1 replaces section 4.11 for connection cleanup.

## Appendix A: Verification of the claims

| Claim | Evidence (read 2026-12-10) |
|---|---|
| `tenants` has `id`, `name`, `personal_user_id`, and the times. `sessions.tenant_id` has no foreign key. | `internal/templates/packs/auth/files/api/db/kit/00012_tenants.sql` |
| A user with no membership gets the personal tenant again at a new session | `kit/auth/tenants.go` (`sessionTenant`) |
| `audit_prune` is the one delete path, under the setting `spinup.audit_prune` | `internal/templates/packs/audit/files/api/db/kit/00006_audit_events.sql` |
| `audit_row_change()` was replaced in a later migration before | `internal/templates/packs/audit/files/api/db/kit/00013_audit_tenant.sql` |
| `billing_subscriptions` has `status` and `cancel_at_period_end`. `billing_events` has no tenant. | `internal/templates/packs/billing/files/api/db/kit/00010_billing.sql`, `00017_billing_tenant.sql` |
| `api_keys` has `tenant_id` | `internal/templates/packs/apikeys/files/api/db/kit/00014_api_keys_tenant.sql` |
| `AllTenants` reads `SELECT id FROM tenants` | `kit/jobs/tenant.go` |
| River 0.49.0 has `JobListTx` with `Metadata` and `Where`, and `JobDeleteManyTx` with `IDs` | the module cache, `client.go`, `job_list_params.go`, `delete_many_params.go` |
| The mail job holds the rendered mail in its arguments and has no tenant | `internal/templates/packs/mail/files/api/internal/mail/worker.go.tmpl` |
| `voice.Provider` has no delete method | `kit/x/voice/voice.go` |
| The Stripe client has `CreateCustomer` and no delete | `kit/x/billing/stripe/api.go` |
| `RemoveTenant`, `PurgeTenant`, and `ReleaseTenantNumbers` are the hooks for this ADR | ADR 0049 section 9.6, ADR 0050 section 8.10, ADR 0054 section 6.5 |
| The in-place restore runs `migrate` with the live release, then starts the live color | `internal/backup/restore.go` |
| The tables of ADRs 0050, 0052, 0053, and 0054 are not in the base of this lane | They come from the units of those ADRs. This ADR names them from the ADR text. |

## Appendix B: Units

- The state columns of `tenants` are in the migration of M8c-1 (ADR 0055 section 3.1).
- M9c-1: the audit migration, `PruneTenant`, `ExportTenant`, and the rule `spinup.audit_values` (section 7.3 and 7.4). It needs PostgreSQL.
- M9c-2: the lifecycle tables (00027), the state rules in `kit/auth` for the session path and the bearer path, the refusal of an invitation accept, and the session fields of 13.2 (sections 2.1 to 2.3, 2.5 for `kit/auth`, 4.10 for the table, and 13.2 for the API). It needs PostgreSQL. After M8c-1.
- M9c-3: `db.TenantActive`, the state read of `RegisterTenant` with `AnyTenantState`, `Snooze`, the River metadata, the state filter of `AllTenants`, and `DeleteTenantJobs` in `kit/jobs` (sections 2.4, 2.6 for `kit/db` and `kit/jobs`, 4.3 step 2, and 6). It needs PostgreSQL. After M9c-2.
- M9c-4: the retention engine (section 10). It needs PostgreSQL. After M9c-1.
- M9c-5: the test helpers of `kit/testkit` (section 12). It needs PostgreSQL. After M9c-3.
- M9c-6: the mark, the cancel, the due scan, the removal, the hooks, the delete list, the replay, and the command in new: `kit/x/tenants` (sections 3, 4, 8.2 to 8.4). It needs PostgreSQL. After M8c-2, M9c-4, and M9c-5.
- M9c-7: the export in new: `kit/x/tenants` (section 9). After M9c-6.
- M9c-8: `DeleteCheck`, `RemoveTenant`, and `DeleteCustomer` with the fake (sections 3.3 and 4.6). After M8c-3.
- M9c-9: `DeleteAgent` in the voice interface, the adapter, and the fake (section 4.7).
- M9c-14: the delete list commands of the CLI and the replay step of the restore (sections 8.5 and 8.6). After M9c-13 of ADR 0058.
- M9c-16: the column `live_feeds.tenant_id` (00028) and the tenant feed names in `kit/x/live` (section 5.1). It needs PostgreSQL. After M8c-3, because both units edit `kit/x/live`, and after M9c-5.
- M9c-17: `TenantActive` in the senders of new: `kit/x/sms` and new: `kit/x/llm`, the callback check, and `RemoveTenantStrict` in `kit/x/connect` (sections 2.5 for the callback, 2.6, and 4.11). It needs PostgreSQL. After M9c-3 and M8c-3.
- M9c-15: the wiring in the templates, the pages, the flow test with each fake, and the docs (sections 4.9, 12.3, 13, and 14). Last.
