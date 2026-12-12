# ADR 0043: Tenancy

Status: accepted (owner, 2026-12-12).
It was proposed on 2026-12-09 and revised on 2026-12-10 after the independent review and the rulings of the main loop.
Date: 2026-12-09
Amends: ADR 0015 section 1 (resource ownership), ADR 0024 (roles and registration modes), ADR 0025 (the audit trail), ADR 0029 decision 5 (flag precedence), ADR 0030 (API keys), ADR 0031 (the MCP role filter), ADR 0032 (billing), ADR 0033 sections 4 and 13 (the live key), ADR 0039 section 10.2 (the browser session layer), ADR 0041 (the upgrade step `sqlc`)
Extends: ADR 0028 (the kit migration space)

## Context

A generated app is single-tenant today. A row belongs to one user (`user_id`), or it is shared by all users.
The role of a user is one column, `users.role`, and the admin role guards the pages under `/admin/`.
An app for more than one customer needs a boundary that is not the user: a team of users owns the data together, and an operator of the app works across teams.

The owner fixed these decisions before this ADR. They are not open here.

- The boundary is a table `tenants` and a table `memberships(user_id, tenant_id, role)`. A user can have many memberships. A session has one active tenant. PostgreSQL row-level security is not used.
- Each sign-up makes a personal tenant in the same transaction. An accepted invitation makes no tenant.
- The roles of `[auth] roles` are membership roles. A separate `operator` mark on the user guards `/admin/*` and each cross-tenant query. Only a command of the app binary sets the mark.
- The registration mode `first-user` keeps its count of all users. The first account gets no operator mark.
- A generated table keeps `user_id` as the maker column.
- The audit trail gets a tenant column. `owner_id` keeps its meaning.
- A feature flag keeps user overrides and gets tenant overrides.
- A billing plan grants an entitlement to the tenant. It writes no membership role.
- The move ships as one release of the kit and the templates, with a short maintenance stop. A later release drops `users.role` and the old kit columns.

A study of the code on 2026-12-09 (base `c1632d14`) found these facts. Appendix A has the evidence.

- `kit/auth/session_store.go` reads the session and the user in one query, and reads `u.role`. `CommitCtx` writes only `user_id` into a column.
- Three code paths insert a user: `kit/auth/store.go` (register), `kit/auth/oidc_store.go` (first OIDC sign-in), and `kit/auth/users.go` (`CreateUser`).
- `auth.User.HasRole` checks a set. The kit has no role rank.
- `kit/x/apikeys/store.go` joins `users` in the key lookup and reads `u.role`.
- Four kit tables have a primary key that holds `user_id`: `api_key_plans`, `billing_customers`, `billing_entitlements`, and `billing_usage_reports`.
- `audit_row_change` takes the owner column as its first argument. The guard trigger `audit_events_immutable` refuses each `UPDATE` of `audit_events`.
- `migrate up` runs the kit space first, then the app space. A kit migration cannot name an app table (ADR 0028).
- `internal/gen/resource` finds a parent table only in a `CREATE TABLE` body, and it finds the owner key only in a unique clause or a unique index.
- A lock entry does not name the resource of a file. A codemod gets no flag (`internal/migrate/contract.go`).
- `spinup upgrade` runs each `Before` codemod two times: first in a preview on a temporary tree, before the worktree exists, and then in the worktree `.spinup/upgrade/<version>`. A codemod that fails in the preview leaves no file behind.
- The kit has no code path that deletes a user.

## Decisions

Paths in this ADR. A path that starts with `api/` or `web/`, and the files `spinup.toml` and `spinup.resources.toml`, are paths of a generated app. Each other path is a path of this repository. The mark `new:` is in front of a path of this repository that M1 creates. Each kit migration file of the table in 3.1 is also new.

### 1. Promise and limits

1.1 A request of a member of tenant B cannot read or change a row of tenant A through generated code or through a kit module. Three things prove it: the generated isolation test of each resource, the isolation tests of each kit module, and the doctor checks of section 8.

1.2 The boundary is in the queries. Each query on a tenant table holds a `tenant_id` filter, and each reference between two tenant tables is a composite foreign key. Reason: the owner decided against row-level security, so the schema and the checks must carry the rule.

1.3 No URL and no request body selects the tenant of a data request. The active tenant comes from the session, or from the API key. Reason: a tenant parameter needs a membership check on every route, and one missed check is a leak.

1.4 An app without the `auth` module has no tenants. Its resources do not change.

1.5 With the module `teams` off, an app looks as it does today: each user works in a personal tenant and sees no tenant in the web app. The tables, the routes of the Go API, and the checks are the same with `teams` on and off. The module adds only the team pages of the web app (13.1). Reason: one data model is easier to keep correct than two, and an app can then turn the pages on later with no data migration.

1.6 With the module `teams` off, the one member of a personal tenant holds the admin role. A role guard then passes every signed-in user. This is intended. A role guard separates the members of one tenant. The operator mark separates the staff of the app from its users.

### 2. Data model

2.1 Kit migration `00012_tenants.sql` creates these objects. `tenants` holds a name and no product field. The name limit is 254 characters. Reason: the name of a personal tenant is the email of its user, and the kit accepts an email of at most 254 bytes on each path (`maxEmailLength` of `kit/auth/handlers.go`).

```sql
CREATE TABLE tenants (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    name text NOT NULL CONSTRAINT tenants_name_check CHECK (char_length(name) BETWEEN 1 AND 254),
    personal_user_id bigint CONSTRAINT tenants_personal_user_id_key UNIQUE REFERENCES users(id) ON DELETE SET NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE memberships (
    tenant_id bigint NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    user_id bigint NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    role text NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, user_id)
);
CREATE INDEX memberships_user_id_idx ON memberships (user_id, created_at, tenant_id);

ALTER TABLE users ADD COLUMN operator boolean NOT NULL DEFAULT false;
ALTER TABLE sessions ADD COLUMN tenant_id bigint;
```

2.2 `tenants.personal_user_id` marks the personal tenant of a user. The unique constraint allows one personal tenant for each user. A tenant that an operator makes later has no value in this column. Reason: the sign-in path, the backfills, and the empty-role rule must find the personal tenant without a guess.

2.3 `memberships.role` holds a name of `[auth] roles`, or the empty string. Only the backfill of 2.6 writes the empty string. The kit resolves an empty role when it reads it: the admin role when the tenant is the personal tenant of that user, otherwise the default role. Reason: a migration cannot read the role names of `spinup.toml`. The action `user backfill` writes the resolved names (4.13).

2.4 `sessions.tenant_id` has no foreign key, as `sessions.user_id` has none. The session lookup joins `memberships` on it (4.3). Reason: the join is the check, and the session store of scs owns the table.

2.5 `users.operator` is the operator mark. No HTTP route and no migration writes `true`. Only the action `user set-operator` of the app binary does (4.13).

2.6 The backfill runs in `00012`, in the same transaction as the DDL:

```sql
INSERT INTO tenants (name, personal_user_id) SELECT left(email, 254), id FROM users ORDER BY id;
INSERT INTO memberships (tenant_id, user_id, role)
    SELECT t.id, t.personal_user_id, '' FROM tenants AS t ORDER BY t.id;
UPDATE sessions AS s SET tenant_id = t.id FROM tenants AS t
    WHERE s.user_id IS NOT NULL AND t.personal_user_id = s.user_id;
```

Each user that exists gets one personal tenant, named after the email, and one membership with an empty role. `left(email, 254)` keeps the migration safe for a `users` row that other code wrote with a longer address. A tenant ID does not equal the ID of its user. No code can assume that it does.

Each open session that has a `user_id` moves into the personal tenant of its user, so the user of such a session is not signed out. A session with no `user_id` gets no tenant. This is a session from before kit migration 00007, which added the column. The session data is not readable in SQL, so the backfill cannot find its user. Today the kit reads the user of such a session with a second query. After this migration it does not: the session ends at its next request (4.3), and the user signs in again. This is intended, and this ADR promises no more for it. A session lives 7 days by default (`DefaultLifetime`). So only an app that applies 00007 and 00012 in the same week, or an app with a longer lifetime, has such a session.

2.7 `users.role` stays in the schema in this release. From M1a the session path does not read it. Section 4.14 has the rule for the time until every reader is gone.

2.8 Operator entry (an operator who works inside the tenant of a customer) is not part of this ADR. `00012` adds no column for it. Reason: a column that can be null is an expand-only change, so a later ADR adds it at no cost, and the entry design (the audit event, the time limit, the banner) is not fixed. In this release an operator has an own active tenant like every user, and reads other tenants only through the routes under `/api/admin/`.

2.9 The kit has no user delete and no tenant delete, and this ADR adds none. The foreign keys above say what a manual `DELETE` does. A later ADR designs both deletes (see "Not done").

### 3. Kit migrations

3.1 The owners of the kit numbers, in the order that the units merge:

| Number | Pack | File under `internal/templates/packs/<pack>/files/api/db/kit/` | Unit | Content |
|---|---|---|---|---|
| 00012 | `auth` | `00012_tenants.sql` | M1a-1 | section 2 |
| 00013 | `audit` | `00013_audit_tenant.sql` | M1b-1 | section 6 |
| 00014 | `apikeys` | `00014_api_keys_tenant.sql` | M1d | section 9 |
| 00015 | `flags` | `00015_flags_tenant.sql` | M1e-1 | section 10 |
| 00016 | `live` | `00016_live_tenant.sql` | M1e-2 | section 11 |
| 00017 | `billing` | `00017_billing_tenant.sql` | M1f | section 12 |
| 00018 | `auth` | `00018_invitations.sql` | M1g-1 | section 13 |

Each file has the class `seed`. Its pack declares it in `pack.toml` or in a `pack.d` fragment. `TestKitMigrationNumbers` refuses a number that two packs use.

3.2 A kit migration from `00013` on can name `tenants` and `memberships`: each of these packs requires `auth`, and goose applies pending kit files in number order.

3.3 The audit triggers of a kit table whose columns change follow one rule. The migration drops the row trigger when it exists, changes the columns and moves the data, and creates the trigger again with the new arguments. The create step uses the `DO` block of the earlier kit migrations: it acts only when `to_regprocedure('public.audit_row_change()')` is not null. Reason: a backfill with an active row trigger writes one audit event for each row, and a trigger that names a dropped column fails each later write.

3.4 The trigger arguments after the move. The tenant of an audit event comes from the column `tenant_id` of the row (6.2), so no trigger passes it.

| Table | Trigger | Arguments before | Arguments after |
|---|---|---|---|
| `memberships` | `memberships_audit` | (new) | `('user_id', 'tenant_id,user_id')` |
| `api_keys` | `api_keys_audit` | `('user_id', 'id', 'token_hash')` | unchanged |
| `api_key_plans` | `api_key_plans_audit` | `('user_id', 'user_id')` | `('', 'tenant_id')` |
| `feature_flag_users` | `feature_flag_users_audit` | `('', 'flag_key,user_id')` | unchanged |
| `feature_flag_tenants` | `feature_flag_tenants_audit` | (new) | `('', 'flag_key,tenant_id')` |
| `billing_customers` | `billing_customers_audit` | `('user_id', 'user_id')` | `('', 'tenant_id')` |
| `billing_subscriptions` | `billing_subscriptions_audit` | `('user_id', 'id')` | `('', 'id')` |
| `billing_entitlements` | `billing_entitlements_audit` | `('user_id', 'user_id')` | `('', 'tenant_id')` |
| `invitations` | `invitations_audit` | (new) | `('', 'id', 'token_hash')` |

Each new table also gets the truncate trigger `<table>_audit_truncate`, as the earlier kit tables have. `00012` attaches the triggers of `memberships` in its `DO` block, and `00018` attaches the triggers of `invitations` in its `DO` block. Both blocks act only when the audit function exists. `00013` attaches the triggers of both tables, each one when its table exists and the trigger is absent. This is for an app that adds the `audit` module after `00012` and `00018` ran. So each order of the modules gives the four triggers, as `00004` and `00006` do for `user_identities` today. M1b-1 writes the block of `00013` with the arguments of the table above, and tests it with a table `invitations` that the test creates. M1g-1 tests both orders with the real files. The doctor checks `apikeys-wired`, `flags-wired`, and `billing-wired` print the new attach statements for the same case.

3.5 An old `user_id` column that is no longer a key stays for one release. The migration drops its `NOT NULL` and its foreign key, and the new code does not write it. These columns are `api_key_plans.user_id`, `billing_customers.user_id`, `billing_subscriptions.user_id`, `billing_entitlements.user_id`, and `billing_usage_reports.user_id`. Reason: the owner decided that the drop ships one release later (15.9). The dropped foreign key prevents a cascade from a user row into a tenant row.

3.6 Each `Down` part restores the old schema. Before it changes a table, it checks that the old schema can hold each row. It raises an exception with a `Try:` hint when a row has no `user_id`, or when the `tenant_id` of a row is not the personal tenant of its `user_id`. The `Down` part of `00012` raises it when a tenant is not a personal tenant, or when a user has a membership outside the own personal tenant. Before `00012` drops its tables, it copies each role of a personal membership that is not empty into `users.role`. Reason: a `Down` part that drops `tenant_id` gives each row back to one user. For a row of a tenant with more than one member, that moves data of the tenant to its maker. Section 15.10 has the full rollback rule.

3.7 Each new kit migration carries the lint markers of the migration lint (`-- spinup:safe`, or `-- spinup:allow-destructive <reason>` where it drops or deletes), and its first statement sets the audit actor: `SELECT set_config('spinup.audit', '{"kind":"system","source":"migrate"}', true);`.

3.8 The tests of the kit read the kit migrations of the packs through the package new: `kit/internal/packsql`. `func Kit(t testing.TB, packs ...string) fstest.MapFS` returns each `*.sql` file of `internal/templates/packs/<pack>/files/api/db/kit/` for the named packs, with the file name as the key. M1a-1 adds the package and moves the test helpers of `kit/x/apikeys`, `kit/x/billing`, `kit/x/flags`, and `kit/audit/authsink` to it. Reason: a helper that names each file needs an edit in each unit that adds a kit migration, and those units run in parallel.

3.9 The script harness gets the command `migration <VAR> <name>` (M1a-1, in `internal/testutil/scripttest/scripttest_test.go`). It sets the environment variable `<VAR>` of the script to the path `api/db/migrations/<number>_<name>.sql` under the current directory. It fails when no file matches, or when more than one file matches. Reason: each new kit migration moves the number of the next app migration, and a script must not name that number.

### 4. `kit/auth`

4.1 `auth.User` gets two fields:

```go
type User struct {
	ID       int64  `json:"id"`
	Email    string `json:"email"`
	Role     string `json:"role"`
	TenantID int64  `json:"tenant_id"` // the active tenant, 0 when the request has none
	Operator bool   `json:"operator"`  // the operator mark of the user
}
```

On the session path, `Role` is the role of the membership in the active tenant, after the rule of 2.3. On the bearer path, `Role` is the role of the key and `TenantID` is the tenant of the key (section 9). `Operator` is always false on the bearer path: the kit sets it to false after `Bearer.AuthenticateBearer` returns. Reason: a key that leaks must never carry the rights of an operator.

4.2 The accessors. `auth.UserFrom(ctx)` is unchanged. `auth.TenantFrom(ctx context.Context) (int64, bool)` is new: it returns `User.TenantID`, and false when no user is present or the ID is 0. Generated code and handwritten code read the active tenant only through these two functions. `auth.WithUser` is unchanged, so a test can set each field.

4.3 The session lookup. `sessionStore.FindCtx` reads the session, the user, and the membership in one query. It joins `users` on `sessions.user_id`, and it joins `memberships` and `tenants` on `sessions.tenant_id` and the user. `loadUser` accepts the session only when the membership row exists. A session with no membership row is destroyed, and the request continues without a user. A session with no `user_id` (2.6) has no membership row, so it ends the same way. The kit no longer reads the user of such a session with a second query. Reason: a membership that ends must end the access at the next request, with no second query.

4.4 The session values get the key `auth.tenant_id`. `CommitCtx` writes the value into `sessions.tenant_id`. When the values hold no such key (a session from before `00012`), `CommitCtx` keeps the column as it is. Reason: the backfill of 2.6 writes only the column, and a later commit of that session must not clear it.

4.5 The tenant of a new session. `startSession` picks, in this order: the personal tenant of the user when the user is a member of it, then the oldest membership (`ORDER BY created_at, tenant_id`), then a new personal tenant that it makes in the same transaction. When the personal tenant row exists and its membership is missing, it adds the membership again with the admin role. The kit stores no last-used tenant. Reason: this is the smallest rule that is stable, and a user with no membership must still be able to sign in.

4.6 The sign-up transaction. The three inserts of a user (`store.go`, `oidc_store.go`, and `CreateUser` in `users.go`) call one helper in the file new: `kit/auth/tenants.go`. In the transaction of the insert, the helper inserts a tenant with `name = email` and `personal_user_id = user`, and a membership with the admin role (`Roles.Admin`). The accept path of an invitation is the only insert that makes no tenant (13.6).

4.7 The registration modes. `open` lets each visitor register, as today. `first-user` keeps the count of all users: the first account can register, and each later self-registration is refused. `closed` refuses each self-registration. In each mode the new account gets a personal tenant and the admin role in it, and no operator mark. An invitation works in `first-user` and in `closed` mode (13.6). `registrationRole` no longer picks a role by mode. `Roles.Default` is the role of an invitation that names no role, and the role of an empty membership outside a personal tenant.

4.8 The guards.

- `(*Auth).RequireUser` and `auth.Required` are unchanged.
- `(*Auth).RequireRole(roles ...string)` keeps its signature. It passes when the membership role of the active tenant (or the role of the key) is one of `roles`. The operator mark does not pass it.
- `(*Auth).RequireOperator(next http.Handler) http.Handler` is new. With no user it answers 401. With a user that has no operator mark it answers 403 with the detail `This route needs an operator account. Try: ask an operator of this app.` A request with an API key always gets 403.
- Each route under `/api/admin/` uses `RequireOperator`. M1a-2 moves the routes of `kit/x/flags/routes.go` and `kit/x/apikeys/routes.go`, as the next unit after M1a-1 on its chain. Reason: after 1.6 the admin role no longer separates staff from users. Between the two units a member with the admin role of a personal tenant passes the old guard, and no kit tag goes out in that time (4.14).

4.9 The role rank. The order is: `Roles.Admin` first, then the other names in the order of `Roles.Names`. Two methods are new:

```go
// Rank returns 0 for the admin role, 1 and up for the other names in declared order, and -1 for an unknown name.
func (r Roles) Rank(role string) int
// AtMost reports whether role is declared and is not higher than limit.
func (r Roles) AtMost(role, limit string) bool
```

`HasRole` stays a set check. Only the role of a new API key uses the rank (9.3). Reason: the order of `[auth] roles` exists in every app, and the rule needs no new key in `spinup.toml` and no change of `internal/project/roles.go`.

4.10 The switch endpoint. `POST /api/session/tenant` with the body `{"tenant_id": 12}`. It needs a session. It checks that the user is a member of the tenant, renews the session token, puts `auth.tenant_id`, and answers 200 with the body of `GET /api/session`. Errors: 401 with no session, 403 for a request with an API key, 404 when the user is not a member (`You are not a member of this tenant. Try: ask an admin of the tenant for an invitation.`), 422 for a body that is not valid. The token renewal follows the rule of `startSession`: the old token stops at once.

4.11 `GET /api/session` answers with this body. M1a-1 adds the two fields of `user`. M1g-1 adds `tenant` and `tenants`.

```json
{
  "user": {"id": 7, "email": "a@example.com", "role": "manager", "tenant_id": 12, "operator": false},
  "tenant": {"id": 12, "name": "Acme", "personal": false},
  "tenants": [
    {"id": 3, "name": "a@example.com", "role": "manager", "personal": true},
    {"id": 12, "name": "Acme", "role": "manager", "personal": false}
  ]
}
```

`tenants` lists the memberships of the user in the order of 4.5. `personal` is true when `tenants.personal_user_id` is the user.

The membership list needs a session. A request with an API key gets only what belongs to the key: `user` holds the maker ID, the role of the key, and the tenant of the key, with an empty email (9.4). `tenant` is the tenant of the key. `tenants` holds that one tenant, with the role of the key. The kit reads no membership of the maker for this answer. Reason: a key is limited to one tenant, and the body must not show the other tenants and roles of its maker. M1g-1 tests it with a key whose maker is also a member of a second tenant.

4.12 The Go API for members. Each function is a method of `*Auth`.

| Function | Rule |
|---|---|
| `CreateUser(ctx, email, password, role string) (User, error)` | Unchanged signature. It makes the personal tenant. `role` is the membership role in it. |
| `SetRole(ctx, email, role string) error` | Unchanged signature. It changes the one membership of the user. With more than one membership it fails with `ErrManyMemberships`. |
| `SetMemberRole(ctx, tenantID int64, email, role string) error` | New. It changes one membership. |
| `AddMember(ctx, tenantID int64, email, role string) error` | New. The user must exist. A second add fails with `ErrAlreadyMember`. |
| `RemoveMember(ctx, tenantID int64, email string) error` | New. It fails with `ErrPersonalMember` for the personal tenant of the user. |
| `Memberships(ctx, userID int64) ([]Membership, error)` | New. The order of 4.5. |
| `SetOperator(ctx, email string, on bool) error` | New. The session lookup reads the mark on each request, so the change is in effect at the next request. |
| `BackfillRoles(ctx) (int64, error)` | Unchanged signature. It writes the resolved name into each empty membership role. |
| `ListUsers(ctx) ([]User, error)` | Unchanged signature. `TenantID` and `Role` are those of the first membership in the order of 4.5. |

New types: `Tenant{ID int64; Name string; Personal bool}` and `Membership{Tenant Tenant; Role string}`, with the JSON names of 4.11. New errors: `ErrManyMemberships`, `ErrAlreadyMember`, `ErrNotMember`, `ErrPersonalMember`. `ErrLastAdmin` now counts for each tenant: a change is refused when it leaves a tenant with members and no member with the admin role.

4.13 The command `user` of the app binary.

| Action | Rule |
|---|---|
| `user create --email <e> --role <r> --password-stdin` | Unchanged. The role is the membership role in the new personal tenant. |
| `user set-role --email <e> --role <r> [--tenant <id>]` | With no `--tenant` it calls `SetRole`. |
| `user set-operator --email <e> [--off]` | New. It calls `SetOperator`. It prints `operator on <email>` or `operator off <email>`. |
| `user add-member --email <e> --tenant <id> --role <r>` | New. It calls `AddMember`. |
| `user remove-member --email <e> --tenant <id>` | New. It calls `RemoveMember`. It prints `removed <email> from tenant <id>`. It fails with a `Try:` line for `ErrNotMember`, `ErrPersonalMember`, and `ErrLastAdmin`. |
| `user list` | It prints the email, the operator mark, and each membership (tenant ID, tenant name, role). |
| `user backfill` | It calls `BackfillRoles`. |

Each error ends with a `Try:` line, as today. M1a-2 adds the three new actions and the flag `--tenant`. `set-operator` gives the event `EventOperatorSet` or `EventOperatorClear` to the event sink when one is set (4.17).

4.14 `users.role` until its drop. Until M1d and M1f merge, the bearer path and the billing sync still read `users.role`. So from M1a-1 each kit write of a membership role in the personal tenant of the member also writes the same value into `users.role`. M1d removes the reader of the bearer path. M1f removes the reader and the writer of billing. M1g-1 removes the mirror write. After M1 no kit code reads or writes `users.role`. No kit tag goes out between M1a and M1h. Reason: the module tests of `kit/x` set a role through `CreateUser` and `SetRole` and read it through a key, and they must stay green between the units.

4.15 The bearer path between M1a and M1d. `kit/auth` does not change `Role` or `TenantID` of the user that a `Bearer` returns (apart from the empty-role rule that exists and the `Operator` rule of 4.1). A test with a fake `Bearer` states this. In that time a key request has `TenantID == 0`, and a generated tenant handler answers 401 (5.6).

4.16 `kit/auth/authtest` gets the fixtures that each isolation test uses:

```go
// Fixture is two tenants. Tenant A has two members, tenant B has one. No tenant ID equals a user ID of the fixture.
type Fixture struct {
	TenantA, TenantB        int64
	AdminA, MemberA, AdminB auth.User // ID, Email, Role, and TenantID are set
}
func TwoTenants(t testing.TB, pool *pgxpool.Pool, roles auth.Roles) Fixture
func AddMember(t testing.TB, pool *pgxpool.Pool, tenantID, userID int64, role string)
func AsMember(h http.Handler, userID, tenantID int64, role string) http.Handler
func AsOperator(h http.Handler, userID, tenantID int64) http.Handler
```

`AdminA` and `AdminB` hold `roles.Admin`. `MemberA` holds `roles.Default`. The emails are `admin-a@example.test`, `member-a@example.test`, and `admin-b@example.test`. The tenants are not personal tenants. `As`, `AsRole`, and `AsUser` are unchanged: `As` gives a user with no tenant. A generated handler reads the role from the user of the request context. So a test gives a member of the fixture another role with `AsMember(h, fixture.MemberA.ID, fixture.TenantA, role)`, and the membership row of the fixture does not need that role.

4.17 Auth events. `auth.Event` is unchanged. Its `User` carries `TenantID`, and `kit/audit/authsink` writes it into the tenant column of each explicit event (6.4). M1a-1 adds eight constants to `kit/auth/events.go` and their cases to `kit/audit/authsink/authsink.go`. A later unit only emits them. Reason: the sink refuses an unknown name, and the units that emit run in parallel with the unit that changes `kit/audit`.

| Constant | Value | Emitted by | Sink class |
|---|---|---|---|
| `EventTenantSwitch` | `tenant_switched` | M1a-2 | explicit event `auth.tenant_switched`, as `sign_in` |
| `EventMemberAdd` | `member_added` | M1a-2 | row change, as `role_change`: the sink binds the actor, and the trigger of `memberships` writes the event |
| `EventMemberRemove` | `member_removed` | M1a-2 | row change |
| `EventMemberRoleChange` | `member_role_changed` | M1a-2 | row change |
| `EventOperatorSet` | `operator_set` | M1a-2 | row change of `users` |
| `EventOperatorClear` | `operator_cleared` | M1a-2 | row change of `users` |
| `EventInvitationSend` | `invitation_sent` | M1g-1 | explicit event `auth.invitation_sent` |
| `EventInvitationAccept` | `invitation_accepted` | M1g-1 | row change |

`Event.User` is the subject account, and `Event.User.TenantID` is the tenant of the membership or of the invitation. `EventRoleChange` stays the event of `SetRole`.

4.18 The rule for `kit/api/current.txt`. In M1 a stable kit package (`kit/auth`, `kit/auth/authtest`, `kit/audit`, `kit/testkit`) only gets new names. No exported name of a stable package goes away or changes its signature. A lane does not edit `kit/api/current.txt`. It runs `go test ./internal/apicompat`, expects the failure of `TestKitAPI`, and reports the added lines in NOTES. The main loop writes the file again with `SPINUP_GOLDEN_UPDATE=1 go test ./internal/apicompat`, without `SPINUP_API_BREAK`. The packages under `kit/x/` are exempt from the baseline and change in place. Reason: the meaning of `Role` changes, but no app stops compiling because of the stable API.

### 5. The resource generator

5.1 Scopes. With the `auth` module, `spinup g resource` makes a tenant resource by default. `--shared` makes a shared resource, as today. The owner-scoped form of ADR 0015 (one user owns a row) is no longer generated. Reason: with one personal tenant for each user, the tenant scope gives the same result for an app without teams.

5.2 The table of a tenant resource. The example is `notes` with a reference to `projects`:

```sql
CREATE TABLE notes (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    tenant_id bigint NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    user_id bigint NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    title text NOT NULL,
    project_id bigint NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT notes_project_id_fkey FOREIGN KEY (project_id, tenant_id) REFERENCES projects (id, tenant_id)
);
CREATE UNIQUE INDEX notes_tenant_id_id_idx ON notes (tenant_id, id);
CREATE INDEX notes_user_id_idx ON notes (user_id);
CREATE INDEX notes_project_id_idx ON notes (project_id);
```

- `tenant_id` is the boundary. The unique index `<table>_tenant_id_id_idx` on `(tenant_id, id)` is the tenant key. It is the target of each composite reference.
- `user_id` is the maker column: the user that created the row. Its definition does not change. No query filters on it, and no update changes it. Reason: the owner decided to keep the column and its name, and a column that can be null would change the Go type that sqlc writes.
- A reference to a tenant table is the composite foreign key `(<ref>_id, tenant_id) REFERENCES <parent> (id, tenant_id)`, also for a self reference. A reference that can be null uses the same form (the default `MATCH SIMPLE`). Reason: the database then refuses a reference across tenants.
- A reference to a shared table or to a kit table stays a plain foreign key.
- A shared resource cannot reference a tenant table. The generator refuses it with an error that ends with a `Try:` line.

5.3 How the generator finds the tenant key of a parent. A parent is a tenant table when the migrations of the app hold a unique index or a unique constraint on exactly `(tenant_id, id)` for it. The generator reads three forms: a `UNIQUE` clause in `CREATE TABLE`, `CREATE UNIQUE INDEX ... ON <table> (tenant_id, id)`, and `ALTER TABLE <table> ADD CONSTRAINT ... UNIQUE (tenant_id, id)`. It does not need the column in the `CREATE TABLE` body. Reason: codemod `0009_tenancy` adds the column with `ALTER TABLE` and the key with `CREATE UNIQUE INDEX` (15.5). A test runs `g resource` with a reference to a parent in that form and expects the composite key.

5.4 A parent that still has only the old key `(user_id, id)` is refused: `cannot reference <parent>: the table has no tenant key (tenant_id, id). Try: run spinup upgrade, or add the column and the unique index in a migration.` Reason: a plain foreign key to such a parent allows a reference across tenants.

5.5 The queries of a tenant resource. Each statement filters on `tenant_id`. The insert writes both columns.

```sql
-- name: ListNotes :many
SELECT sqlc.embed(notes), (SELECT count(*) FROM notes AS counted WHERE counted.tenant_id = sqlc.arg(tenant_id))::bigint AS total
FROM notes
WHERE tenant_id = sqlc.arg(tenant_id)
ORDER BY id
LIMIT sqlc.arg(row_limit) OFFSET sqlc.arg(row_offset);

-- name: CountNotes :one
SELECT count(*) FROM notes WHERE tenant_id = $1;

-- name: GetNote :one
SELECT id, tenant_id, user_id, title, project_id, created_at, updated_at FROM notes
WHERE id = $1 AND tenant_id = $2;

-- name: CreateNote :one
INSERT INTO notes (title, project_id, tenant_id, user_id) VALUES ($1, $2, $3, $4)
RETURNING id, tenant_id, user_id, title, project_id, created_at, updated_at;

-- name: UpdateNote :one
UPDATE notes SET title = $2, project_id = $3, updated_at = now()
WHERE id = $1 AND tenant_id = $4
RETURNING id, tenant_id, user_id, title, project_id, created_at, updated_at;

-- name: DeleteNote :execrows
DELETE FROM notes WHERE id = $1 AND tenant_id = $2;
```

The OpenAPI schema of the resource (`api/openapi/schemas/<singular>.yaml`) gets the read-only property `tenant_id`, after `id`. The schema holds no `user_id` today, and it gets none. The input schema does not change.

5.6 The handler of a tenant resource. Each operation starts with `user, ok := auth.UserFrom(ctx)`. It answers 401 when `!ok || user.TenantID == 0`. It passes `user.TenantID` to each query, and `user.ID` only as the maker of an insert. A row of another tenant answers 404, as a row of another owner does today. A `--role` guard stays the inline check `user.HasRole(...)` and reads the membership role. A foreign key violation of a composite reference answers as the owner reference does today.

5.7 Writes to a shared resource. Each write operation (create, update, delete) of a `--shared` resource answers 403 unless `user.Operator` is true. The detail is `Only an operator can change <resource>. Try: ask an operator of this app.` The read operations are open to each signed-in user, and `--role` guards only the reads. The OpenAPI file of the resource (`api/openapi/paths/<plural>.yaml`) declares the 403 answer for each write operation. Each write statement of the shared query file carries the line `-- spinup:tenant-scope operator: shared table, written by operators only` (8.3). Reason: after 1.6 a role guard no longer limits who can change data that every tenant reads.

5.8 The generated tests. The CRUD test of a tenant resource uses `authtest.TwoTenants` and `authtest.AsUser` in place of the two user inserts. A second file is new for each tenant resource: `api/internal/handlers/<table>_tenant_test.go`, with the test `Test<Resource>TenantIsolation`. It inserts one row of tenant A with SQL, with the required columns that the generator reads from the migrations. Then it proves:

- `MemberA` (the second member of tenant A) lists the row, reads it, and can update it.
- `AdminB` lists no row, and gets 404 for a read, an update, and a delete of the row. The row is unchanged after each call.
- A create by `AdminB` with a reference to a parent row of tenant A is refused, when the resource has a reference to a tenant table.
- A user with no tenant (`authtest.As`) gets 401.

Each caller of the isolation test holds a role that the guard of the resource allows. With no `--role`, the callers keep the roles of the fixture. With `--role`, the test gives `MemberA` and `AdminB` the first allowed role through `authtest.AsMember` (4.16). Reason: with a role that the guard refuses, a caller of tenant B gets 403 from the guard, and the test then proves nothing about the tenant filter. The role guard keeps its own test: `Test<Resources>RejectsForbiddenRoles` of the CRUD test file calls each operation as a member of tenant A with a role outside the allowed set, and expects 403.

The exported function `resource.TenantTestFile(root string, table string) (path string, data []byte, err error)` renders this file from the files of the app. The migrations give the columns. The handler file gives the role guard, read as `ExistingSpec` of `internal/gen/resource/live.go` reads it today. Codemod `0009_tenancy` calls it for each generated table that it moves. Reason: the codemod has no generator arguments, only the files of the app.

5.9 One more generated file is shared by all resources: `api/internal/handlers/tenant_schema_test.go`. It calls `testkit.AssertTenantSchema` (8.6) with the kit migrations of the app and with the shared tables of the resource list (section 7). `g resource` writes it again on each run.

5.10 The options of a resource.

- `--audit`: the trigger arguments do not change (`audit_row_change('user_id', 'id', ...)`). The tenant of the event comes from the row (6.2). The History operation filters with `audit.Filter{TenantID: user.TenantID}` and no longer with the owner. The History of a shared resource needs `user.Operator`.
- `--live`: the generated key is `live.TenantKey("<feed>", user.TenantID)` (11.1). A shared resource keeps `live.SharedKey`.
- `--mcp`: the generated tool reads the tenant with `auth.UserFrom`, as a handler does.
- `--role` and `--history-role`: unchanged flags. They read the membership role.
- The resource pages of the web app do not change. They hold no tenant.

5.11 `spinup g audit <table>` and `spinup g live <feed>` follow the same rules: a History operation filters on the tenant, and a new feed uses `kitlive.TenantKey`. `g live --shared` is unchanged. A feed for one user is a manual edit to `kitlive.OwnedKey`.

5.12 The render of a resource that exists. Codemod `0009_tenancy` needs the files of a resource in the form of this section, and it has no generator arguments. The handler renderer of `internal/gen/resource` is not exported today, and `ExistingSpec` reads no field. So the package gets one more exported function (M1b-3):

```go
// ExistingFiles renders the files of the generated resource of table again, in the form that
// spinup g resource of this version writes. It reads the app under root and writes nothing.
func ExistingFiles(root, table string) ([]vfs.File, error)
```

- It reads the columns, the references, and the scope from the migrations. It reads the fields from `api/openapi/schemas/<singular>.yaml`, the role guards from the handler file, and the options from the files that exist (the History handler, the live feed file, the MCP tool).
- The scope comes from the schema after each migration of the tree. A table with the tenant key of 5.2 is a tenant resource. A table with no `tenant_id` and no `user_id` is a shared resource. A table in the form before this ADR gives an error with a `Try:` line. So the codemod writes its migration into the tree first, and then calls the function.
- It returns, in path order, each file under `api/` that belongs to the one resource: the query file, the two OpenAPI files, the handler, the CRUD test, and, when the resource has them, the History handler with its OpenAPI file, the live feed file, and the MCP tool.
- It does not return the migration, a file that resources share (`server.go`, `routes_gen.go`, `validation.go`, `feeds_gen.go`, `tools_gen.go`), the isolation test (`TenantTestFile` gives it), or a page of the web app.
- The contract is a round trip. For an app that `spinup g resource` of this version wrote, each returned file is byte-equal to the file in the app. M1b-3 proves it for each field type, a field that can be null, a reference, a self reference, and the options `--shared`, `--role`, `--history-role`, `--audit`, `--live`, and `--mcp`.
- A resource that the function cannot read back gives an error with a `Try:` line. The codemod then treats each file of that resource as an edited file (15.6).

Reason: a codemod that copies template text of the generator drifts from the generator.

### 6. The audit trail

6.1 Kit migration `00013_audit_tenant.sql` (pack `audit`) adds `audit_events.tenant_id bigint`, with no foreign key, and the index `audit_events_tenant_idx ON audit_events (tenant_id, table_name, record_id, id DESC)`. `owner_id` keeps its meaning: the user that owns or made the row. Reason: an event must outlive its tenant row, as it outlives its record.

6.2 `00013` replaces `audit_row_change()` with `CREATE OR REPLACE FUNCTION`. The new body is the old body with one more step: when the row has a column `tenant_id` with a number, the function passes it as the tenant of the event. The column name is fixed. No trigger argument names it. Reason: no trigger that exists must change, and a table gets the tenant by having the column.

6.3 `00013` adds a second `audit_append` with 13 arguments: the 12 arguments of `00006`, then `tenant_id bigint`. The form with 12 arguments stays and writes no tenant. `audit_truncate` is unchanged.

6.4 `kit/audit`: `Event` gets `TenantID int64`, and `Filter` gets `TenantID int64`. `Record` calls the form with 13 arguments. A `Filter` with `TenantID == 0` does not filter on the tenant: only an operator route and the operator command use that. The operator command `audit` of the app binary gets the filter flag `--tenant <id>`. `authsink` writes `Event.User.TenantID`.

6.5 The backfill of old events, in `00013`:

```sql
UPDATE audit_events AS e SET tenant_id = t.id FROM tenants AS t
WHERE e.tenant_id IS NULL AND e.owner_id IS NOT NULL AND t.personal_user_id = e.owner_id;
```

Before the move, each row with an owner belonged to one user, and that user's data moves into the personal tenant. So the personal tenant of the owner is the tenant of each old event. An event with no owner (a shared table, a flag) keeps an empty tenant, and only an operator reads it.

6.6 The guard. `audit_events_immutable` refuses the `UPDATE`. The backfill runs in a `DO` block that executes `ALTER TABLE audit_events DISABLE TRIGGER audit_events_immutable`, the `UPDATE`, and `ALTER TABLE audit_events ENABLE TRIGGER audit_events_immutable`, in the transaction of the migration. Verified on PostgreSQL 18.6: the owner of the table can do this without superuser rights, and a failed migration rolls the disable back.

6.7 The fallback. `ADD COLUMN` and `DISABLE TRIGGER` both need the role that owns `audit_events`. That is the role that ran `00006`. With another role, `00013` fails at its first statement with the error of PostgreSQL, and nothing changes. The guide tells the owner to run `migrate up` with the role that owns the tables. The `DO` block of the backfill is between the comment lines `-- spinup:audit-backfill begin` and `-- spinup:audit-backfill end`. It catches exactly `insufficient_privilege` around its three statements, raises a notice (`audit: the tenant backfill of old events was skipped`), and continues. This path is for a host that refuses the `DISABLE TRIGGER` statement to the owner. Old events then have an empty tenant and do not show in a tenant History. The upgrade guide gives the three statements for a role that can run them. The migration adds no permanent bypass to `audit_immutable`. Reason: a setting that turns the guard off would stay as a way around the guard for good.

6.8 `00013` attaches the two triggers of `memberships` and the two triggers of `invitations`, each one when its table exists and the trigger is absent (3.4).

### 7. The resource list

7.1 The file `spinup.resources.toml` in the app root is the list of the app tables and their scope. The resource generator, the generator `spinup g tenancy` (7.5), the doctor checks, and codemod `0009_tenancy` read it. The owner commits it.

```toml
# The tables of this app and their tenant scope (ADR 0043).
# `spinup g resource` adds an entry. Edit `scope` and `reason` by hand for a handwritten table.
schema = 1
confirmed = true

[[tables]]
name = "notes"
scope = "tenant"
generated = true

[[tables]]
name = "plans"
scope = "shared"
reason = "generated with --shared"
generated = true
```

7.2 The keys. `schema` is 1. `confirmed` is the confirmation of the owner for the codemod (15.3). Each `[[tables]]` entry has `name` (the table), `scope`, `reason`, and `generated`.

| `scope` | Meaning |
|---|---|
| `tenant` | The table has `tenant_id` and the tenant key. |
| `shared` | The table has no tenant. `reason` is required. |
| `manual` | The owner moves this table by hand. `reason` is required. Only `spinup g tenancy` proposes this scope, for a table that the codemod cannot move. The doctor check `tenant-schema` warns on it. The generated schema test (5.9) fails for it, until the owner moves the table or gives it the scope `shared` with a reason. |

`generated = true` marks a table that `g resource` made. The codemod changes code only for such a table. The entries are sorted by `name`. An unknown key is an error with a `Try:` line.

7.3 The package new: `internal/tenancy` (M1b-2) is the only reader and writer:

```go
package tenancy

const ListPath = "spinup.resources.toml"

type Scope string

const (
	ScopeTenant Scope = "tenant"
	ScopeShared Scope = "shared"
	ScopeManual Scope = "manual"
)

type Table struct {
	Name      string
	Scope     Scope
	Reason    string
	Generated bool
}

type List struct {
	Schema    int
	Confirmed bool
	Tables    []Table
}

func Read(root string) (list List, found bool, err error)
func (l List) Marshal() []byte
func (l List) Find(name string) (Table, bool)
func (l *List) Put(t Table)
```

7.4 `g resource` adds or replaces the entry of its table through an in-place edit (`gen.Output.Edits`). When it creates the file, it writes `confirmed = true`. It never changes `confirmed` in a file that exists. `spinup destroy resource` removes the entry of its table. A hand edit of the file must not make the doctor check `gen-drift` report it. Reason: the later codemods of the tenancy line then need no second reconstruction of the resources.

7.5 `spinup g tenancy` (new: `internal/gen/tenancy`, M1h-1) writes or completes the list from the migrations of the app. It takes no argument. It needs the `auth` module. It works on an app of an older template version, because it reads only `spinup.lock` and `api/db/migrations`.

- With no list, it writes one with `confirmed = false` and one entry for each table of the app space.
- With a list, it adds an entry for each table that has none. It changes no entry that exists, and it never changes `confirmed`.
- Its `Next:` lines tell the owner to check the scope of each table and to set `confirmed = true`. `--dry-run --diff` shows the entries before a write.

The proposal rules are in `func Propose(root string, lock *manifest.Lock) (List, error)` of new: `internal/tenancy`:

- A table with `tenant_id` and a unique key on `(tenant_id, id)` gets the scope `tenant`.
- A table in the form before this ADR, with `user_id bigint NOT NULL REFERENCES users`, gets the scope `tenant` when `id` alone is its primary key or when it has a unique key on `(user_id, id)`. Reason: an older resource generator made a plain index on `(user_id, id)` and no unique key. A primary key on `id` already makes each pair `(user_id, id)` unique, and the codemod adds the key `(tenant_id, id)` itself (15.3).
- A generated table with no `user_id` and no `tenant_id` gets the scope `shared` and the reason `generated with --shared`.
- Each other table gets the scope `manual` and a reason that names what the rules did not find.
- `generated` is true when the lock holds the query file of the table (`api/db/queries/<table>.sql`) as a file of the resource generator.

Reason: the upgrade cannot write a proposal (15.3), and a handwritten table needs an entry after the upgrade too.

### 8. Doctor checks and the schema assertion

8.1 Two checks are new. Both are `Local`. Neither one is `Quick`: they are full checks, as `openapi-drift` and `sqlc-drift` are. Reason: the verification of `spinup upgrade` skips each `Quick` check (`internal/upgrade/verify.go`), and 15.6 needs both checks there. So `spinup doctor --quick` and the checks before `spinup dev` do not run them. Both skip when the app has no `auth` module or no `api/db/migrations`.

An app from before the move gets one line from each check, not one failure for each table. Such an app has a lock that holds the `auth` pack and no entry for `api/db/kit/00012_tenants.sql`. Each lock below `TenancySince` is in this state. The check then reads no table and gives one warning: `this app is from before the tenancy move. Try: spinup upgrade`. The rule does not compare versions, because a development build writes the template version `0.0.0-dev` into a lock.

| ID | Package | Reads |
|---|---|---|
| `tenant-filter` | new: `internal/doctor/tenantfilter` | `api/db/queries/*.sql`, `api/db/migrations/*.sql`, `spinup.resources.toml` |
| `tenant-schema` | new: `internal/doctor/tenantschema` | `api/db/migrations/*.sql`, `spinup.resources.toml` |

8.2 `tenant-filter` is a text rule on each sqlc statement (the text from one `-- name:` line to the next, with the comments removed). A table is a tenant table when the list gives it the scope `tenant`, or when a migration gives it a column `tenant_id`.

A tenant predicate is an equality between the column `tenant_id` and one bound argument: `tenant_id = $1`, `tenant_id = sqlc.arg(tenant_id)`, `tenant_id = sqlc.narg(tenant_id)`, or `tenant_id = @tenant_id`. The two sides can be in the other order, and the column can have a table name or an alias in front. A predicate counts only in a `WHERE` clause or in the `ON` clause of a join. The word `tenant_id` in a `SELECT` list, in a `SET` clause, in a `RETURNING` clause, or in a comparison with a literal is not a tenant predicate. Reason: `SELECT tenant_id, title FROM notes` holds the word and has no boundary.

- A `SELECT`, an `UPDATE`, or a `DELETE` that names a tenant table must hold a tenant predicate for that table.
- A statement names a tenant table one time for each table name or alias after `FROM`, `JOIN`, `UPDATE`, or `DELETE FROM`. Each name needs its own predicate, with the name in front of the column. A predicate with no name in front counts for the one name that has no alias.
- In place of the bound argument, a name can be equal to the `tenant_id` of another name of the statement that has a tenant predicate (`n.tenant_id = p.tenant_id`).
- An `INSERT` into a tenant table must hold `tenant_id` in its column list.
- An `UPDATE` of a tenant table must not set `tenant_id`.
- A write statement (`INSERT`, `UPDATE`, `DELETE`) on a table with the scope `shared` must carry the `operator` annotation of 8.3.
- A statement on a table with the scope `manual` gives a warning.

A statement on a tenant table that needs another form (a list of tenants, a literal, a subquery, a change of the tenant) carries an annotation of 8.3. The predicate rules and the `SET` rule then do not apply to it.

A failure names the file, the statement, and the table, and ends with a `Try:` line. The check proves that a tenant predicate with a bound argument exists. It does not prove that the argument is the active tenant, and it does not read the logic of the clause (an `OR` next to the predicate). The generated isolation test proves the behavior.

8.3 The annotation. It is one comment line in the statement, directly after the `-- name:` line:

```sql
-- name: FindNoteByShareToken :one
-- spinup:tenant-scope resolver: the share token finds the tenant before a session exists
SELECT id, tenant_id, title FROM notes WHERE share_token = $1;

-- name: CountNotesOfAllTenants :one
-- spinup:tenant-scope operator: the admin dashboard counts across tenants
SELECT count(*) FROM notes;
```

`resolver` marks a query that finds the tenant itself. `operator` marks a query for a route that an operator guard protects. The reason after the colon is required and has at least 10 characters. An annotation with another word, or with no reason, fails the check. The OK message counts the annotated statements. The check does not prove that the route of an `operator` query has the operator guard. A reviewer does.

8.4 `tenant-schema` reads the migrations of the app space in order and builds the schema of each table from the statement forms that the generator and codemod `0009_tenancy` write: `CREATE TABLE`, `ALTER TABLE ... ADD COLUMN`, `ALTER COLUMN ... SET NOT NULL`, `ADD CONSTRAINT`, `DROP CONSTRAINT`, `CREATE UNIQUE INDEX`, `DROP INDEX`, and `DROP TABLE`. It fails when:

- a table of the app space has no entry in the list,
- a table with the scope `tenant` has no column `tenant_id bigint NOT NULL` with a foreign key to `tenants(id)`,
- a table with the scope `tenant` has no unique index or constraint on exactly `(tenant_id, id)`,
- a foreign key from a tenant table to a tenant table is not the composite form of 5.2,
- a table with the scope `shared` has a column `tenant_id`.

A table with the scope `manual` gives a warning. A statement that changes a constraint in a form that the check cannot read gives a warning that names the file and the line. The failure for a table with no entry, and the failure for a list file that is missing, end with a `Try:` line that names `spinup g tenancy`.

8.5 Both packages register themselves in `init()`. The main loop adds the two blank imports to `cmd/spinup/wire_gen.go`.

8.6 The schema assertion of the kit reads the catalog of a real database, so it does not depend on a statement form:

```go
// AssertTenantSchema fails t when a table of the schema public breaks a rule of ADR 0043 section 8.4.
func AssertTenantSchema(t testing.TB, pool *pgxpool.Pool, opts ...TenantSchemaOption)
// SharedTables names the tables that have no tenant on purpose.
func SharedTables(names ...string) TenantSchemaOption
// SkipTablesOf skips each table that a migration of fsys creates (the kit migrations of the app).
func SkipTablesOf(fsys fs.FS) TenantSchemaOption
```

It always skips `goose_db_version`, `spinup_kit_version`, and each table with the prefix `river_`. Each other table must be a tenant table by the rules of 8.4, or be named by `SharedTables`. The functions are in `kit/testkit` (M1b-1).

### 9. API keys and MCP

9.1 A key belongs to one tenant. Kit migration `00014_api_keys_tenant.sql` (pack `apikeys`) changes two tables:

```sql
ALTER TABLE api_keys
    ADD COLUMN tenant_id bigint REFERENCES tenants(id) ON DELETE CASCADE,
    ADD COLUMN role text NOT NULL DEFAULT '';
UPDATE api_keys AS k SET tenant_id = t.id, role = u.role
    FROM users AS u JOIN tenants AS t ON t.personal_user_id = u.id WHERE u.id = k.user_id;
ALTER TABLE api_keys ALTER COLUMN tenant_id SET NOT NULL;
CREATE INDEX api_keys_tenant_id_idx ON api_keys (tenant_id, id);

ALTER TABLE api_key_plans ADD COLUMN tenant_id bigint REFERENCES tenants(id) ON DELETE CASCADE;
UPDATE api_key_plans AS p SET tenant_id = t.id FROM tenants AS t WHERE t.personal_user_id = p.user_id;
ALTER TABLE api_key_plans DROP CONSTRAINT api_key_plans_pkey;
ALTER TABLE api_key_plans ALTER COLUMN user_id DROP NOT NULL;
ALTER TABLE api_key_plans DROP CONSTRAINT api_key_plans_user_id_fkey;
ALTER TABLE api_key_plans ADD PRIMARY KEY (tenant_id);
```

The trigger rule of 3.3 surrounds these statements. `api_keys.user_id` stays. It is the maker of the key. `api_key_usage` does not change.

9.2 The backfill copies `users.role` into the key. Reason: a key that exists acted with the role of its user, and the move must not give it more rights. An empty key role reads as the default role.

9.3 The role of a new key. The body of `POST /api/me/keys` gets the optional field `role`. With no value, the key gets the membership role of its maker. The kit refuses a role that is not declared, or that is higher than the role of the maker (`Roles.AtMost(role, maker.Role)` is false), with 422 and the detail `The role <role> is higher than your role. Try: pick your role or a lower one.` The role of a key never changes after that. Reason: a member must not make a key that can do more than the member.

9.4 The key lookup. `AuthenticateBearer` reads the key and the plan of its tenant in one query. It joins `api_key_plans` on `tenant_id`. It reads no row of `users` and no row of `memberships`. It returns `auth.User{ID: <maker>, Role: <key role>, TenantID: <key tenant>}`. `Email` is empty. Reason: the key is the principal. A key works after its maker leaves the tenant, until a member with the admin role revokes it (owner decision). An audit event of a key request keeps the maker in `actor_id` and has no `actor_email`.

9.5 The routes.

| Route | Guard | Rule |
|---|---|---|
| `GET /api/me/keys` | session | The keys that the caller made in the active tenant. For a member with the admin role: each key of the active tenant. Each entry gets `role`, `maker_email`, and `mine`. The body also gets `assignable_roles`: the declared roles that the caller can give a key, the highest first. |
| `POST /api/me/keys` | session | Creates the key in the active tenant (9.3). |
| `DELETE /api/me/keys/{id}` | session | The maker revokes an own key. A member with the admin role revokes each key of the active tenant. A key of another tenant answers 404. |
| `GET /api/admin/apikeys` | operator | One account for each tenant: the tenant ID, the tenant name, the plan, and the keys. |
| `PUT /api/admin/apikeys/tenants/{id}/plan` | operator | Replaces `PUT /api/admin/apikeys/users/{email}/plan`. |
| `DELETE /api/admin/apikeys/keys/{id}` | operator | Unchanged. |

9.6 Plans, quotas, and usage sit on the tenant. The quotas for each minute and each day, and the key limit, count for the tenant where they count for the user today. The key limit locks the `tenants` row. `SetPlanForTenant(ctx, tx, tenantID, plan)` is new. M1d keeps `SetPlanForUser` as a wrapper that finds the personal tenant of the user, so that `kit/x/billing` compiles and passes its tests until M1f. M1f removes the wrapper. The command `apikeys` of the app binary takes `--tenant <id>` where it took the email of a user. The usage counters of `api_key_usage` stay per key.

9.7 MCP. The role filter of `kit/x/mcp/checks.go` reads `auth.User.Role`, which is now the role of the key. No code of `kit/x/mcp` reads a user row. A generated tool reads the tenant as a handler does (5.10). `spinup g mcp tool` writes that form.

9.8 The tests of this unit. A maker loses the membership, the key still authenticates in its tenant, and a member with the admin role revokes it. A member of tenant B cannot list or revoke a key of tenant A. A key of tenant A reads no row of tenant B through an MCP tool. A member with the default role cannot make a key with the admin role.

9.9 The web pages. `/settings/api-keys` shows the role of each key and a role choice that offers only roles up to the role of the user. `/admin/apikeys` lists tenants.

### 10. Feature flags

10.1 The subject:

```go
type Subject struct {
	UserID    int64
	TenantID  int64
	Role      string // the membership role, or the role of the key
	Operator  bool
	Anonymous bool
}
```

The middleware fills it from `auth.UserFrom`.

10.2 Kit migration `00015_flags_tenant.sql` (pack `flags`):

```sql
ALTER TABLE feature_flags ADD COLUMN operators boolean NOT NULL DEFAULT false;
CREATE TABLE feature_flag_tenants (
    flag_key text NOT NULL REFERENCES feature_flags(key) ON DELETE CASCADE,
    tenant_id bigint NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    enabled boolean NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (flag_key, tenant_id)
);
```

`feature_flag_users` does not change.

10.3 The precedence replaces ADR 0029 decision 5. The first step that matches decides:

1. An unknown key or a store error gives the declared default, as today.
2. A user override.
3. A tenant override.
4. The global switch `enabled`.
5. The operator rule: `operators` is true and the subject is an operator.
6. The role rule: the role of the subject is in `roles`.
7. The percentage, with the sticky bucket on the user ID, as today.
8. Otherwise false.

Reason: the most specific rule decides. A user override is above a tenant override, so that support can turn a feature off for one person of a tenant.

10.4 The routes under `/api/admin/flags` use the operator guard (4.8). `PUT /api/admin/flags/{key}` accepts the field `operators`. Two routes are new: `PUT /api/admin/flags/{key}/tenants/{id}` with the body `{"enabled": true}`, and `DELETE /api/admin/flags/{key}/tenants/{id}`. A tenant that does not exist answers 404. `GET /api/admin/flags` returns `operators` and `tenant_rules` (the tenant ID, the tenant name, and the value) for each flag. The command `flags` of the app binary gets the action `flags tenant KEY --tenant <id> (--on|--off|--clear)`, in the form of its action `user`, and `flags set` gets `--operators=<true|false>`. The page `/admin/flags` shows both.

### 11. Live data

11.1 `kit/x/live` gets `func TenantKey(feed string, tenantID int64) Key`. The wire form is the form of `OwnedKey`: `<feed>:<number>`. Reason: the check constraint of `live_feeds`, the hub, and the web helper need no change. One feed name has one scope: an app must not use `OwnedKey` and `TenantKey` with the same feed name, because user 5 and tenant 5 would share a feed. The generators never do.

11.2 Kit migration `00016_live_tenant.sql` (pack `live`) has one statement: `DELETE FROM live_feeds WHERE key ~ ':[0-9]+$';`. The rows of `live_outbox` go with the cascade. Reason: before the move, `notes:5` is the feed of user 5. After the move it is the feed of tenant 5. A replay from the old outbox would send rows of user 5 to the members of tenant 5. A feed that is created again gets a larger epoch (ADR 0033), so each old cursor gets a reset and a new snapshot.

11.3 The server keeps the rule of ADR 0033 section 8: it checks the user and builds the key when the stream connects. It does not watch a membership while a stream is open. A stream lives at most 15 minutes, so a member that an admin removes can read live changes of the tenant for at most that time. This is the limit that a removed session has today.

11.4 The browser. The session layer compares `tenant_id` and `operator` in `sameUser` (`web/src/lib/session.svelte.ts`). A change of either one calls `leaveSession(home)`: each stream stops, and the document loads again. The tenant switcher calls `leaveSession(home)` after a successful switch. So a tenant switch in one tab ends the streams of every tab of that session at its next session read. The live helper needs no change.

11.5 The stream limit for each user (`WithMaxStreamsPerUser`) stays a limit for each user.

### 12. Billing

12.1 The tenant is the customer. Kit migration `00017_billing_tenant.sql` (pack `billing`) moves four tables with the trigger rule of 3.3 and the column rule of 3.5:

| Table | New column | New key |
|---|---|---|
| `billing_customers` | `tenant_id bigint NOT NULL REFERENCES tenants(id) ON DELETE CASCADE` | primary key `(tenant_id)` |
| `billing_subscriptions` | the same column | the primary key `id` stays, new index `(tenant_id)` |
| `billing_entitlements` | the same column | primary key `(tenant_id)` |
| `billing_usage_reports` | the same column | primary key `(tenant_id, day)` |

The backfill sets `tenant_id` to the personal tenant of `user_id` in each table. `billing_events` does not change. Each `customer_id` that exists stays in its row.

12.2 Stripe. The kit makes no customer for a new tenant. Checkout makes it, as today. A new customer gets the metadata `tenant_id` and the idempotency key `customer:tenant:<id>`. Reason: the old key form `customer:<user id>` could match the number of a tenant inside the idempotency window. A Checkout session gets `client_reference_id = <tenant id>` and the metadata `tenant_id`. The webhook and the sync job find the tenant through `billing_customers.customer_id`, so an old customer with the metadata `user_id` keeps working. Nothing reads that metadata.

12.3 The routes. `GET /api/me/billing` answers for the active tenant, for each member. `POST /api/me/billing/checkout`, `/portal`, and `/sync` need the admin role of the active tenant. A request with an API key gets 403, as today. A Checkout that started before the maintenance stop and returns after it fails the return check, because its reference is a user ID. The webhook still applies its subscription.

12.4 Entitlements. `Entitlement(ctx, tenantID int64)` reads the row of the tenant. `Has` and `Require` read the tenant with `auth.TenantFrom`. They work for a session and for an API key. The actions `billing status` and `billing sync` of the app binary take `--tenant <id>` in place of the email argument.

12.5 A plan grants an entitlement to the tenant and nothing else. `applyRole` and `billing.WithRoles` are removed. No billing code writes `memberships.role` or `users.role`. The field `Plan.Role` of `kit/x/billing` stays for this release and has no effect, so that a generated `billing.gen.go` from before the change compiles. The key `role` of a plan in `[billing]` of `spinup.toml` stays valid and has no effect. The doctor check `billing-drift` warns on it: `plan <name> sets role, which has no effect since ADR 0043. Try: remove the key and guard the route with billing.Require.` Reason: with one admin in each personal tenant, a plan role would never apply, and a route with that role guard would refuse a paying customer.

12.6 The API key plan of a billing plan goes to the tenant through `apikeys.SetPlanForTenant`. The usage report sums the usage of the keys of the tenant.

The identifier of a meter event must not change for a report that is pending across the move. Today the identifier is `apikeys:<user id>:<day>:<target>`. A row of `billing_usage_reports` with `pending > reported` means that Stripe can hold an event with that identifier: the send passed, and the write of `reported` did not. The rule after the move:

- A row that has a `user_id` is a row from before the move (3.5). Each later send for it keeps the old form, with that user ID.
- A row with no `user_id` is a row that the new code made. It uses `apikeys:tenant:<tenant id>:<day>:<target>`.

So a retry sends the identifier of the first try, and Stripe counts the event one time. The two forms are never equal, so user 5 and tenant 5 share no identifier. The totals agree: after the backfill of 9.1 the keys of a user are the keys of the personal tenant. This is the one read of an old `user_id` column in the new code. M1f tests a move after a send that passed and a checkpoint that failed.

12.7 The main loop changes `internal/project/billing.go`: the generated file no longer writes `Role` for a plan. The check that a plan role is a declared role stays, so an old `spinup.toml` stays valid. The unit reports the exact text. The later release of 15.9 removes `Plan.Role`.

### 13. Teams in the kit

13.1 The teams feature has two parts. The Go API part is in each app with the `auth` module: the member routes, the invitation routes, and kit migration `00018_invitations.sql`. The web part is the module `teams`: the pack new: `internal/templates/packs/teams/`, with `requires = ["auth"]`. It holds only files of the web app (14.4). `spinup new --modules auth,teams` turns it on for a new app. `spinup module add teams` turns it on for an app that exists. That command adds web files and renders the files of 13.2 again. It needs no data migration and no change of the kit. There is no question and no flag `--teams`. Reason: the owner decided that the choice only shows or hides the team pages. A pack that is not a core pack is a module (`internal/modules/modules.go`), and a module is the one kind of choice that `spinup module` can add later.

13.2 What renders.

- In each app with `auth`: `api/cmd/api/teams.go`, its call in `main.go.tmpl`, and kit migration `00018_invitations.sql`. The entries are in new: `internal/templates/packs/auth/pack.d/teams.toml`.
- With the `mail` module: the three mail templates of 13.7.
- With the module `teams`: the web files of 14.4, and the tenant switcher in the user menu.

`teams.go` passes the mailer options to `TeamRoutes` only when the app has both `mail` and `teams`. Reason: the link of an invitation mail opens the page `/invite`, and that page exists only with the module `teams`. `spinup module add` renders the app again with the new module set. So `teams.go` gets the mailer options when the second of the two modules arrives.

13.3 `(*Auth).TeamRoutes(mux *http.ServeMux, opts ...TeamOption) error` registers the routes of this section. The options are `WithTeamMailer(mail.Mailer)`, `WithInviteURL(baseURL string)`, `WithTeamFrom(from string)`, and `WithInviteTemplates(files fs.FS)`. It registers each route of this section in each app. With no mailer, only `POST /api/tenant/invitations` answers in another way (13.6). With a mailer, it validates the URL, the sender, and the templates at start, as `ResetRoutes` does. The switch endpoint of 4.10 is not part of it: `Auth.Routes` always registers that one.

13.4 The member routes. Each one acts on the active tenant of the session. A request with an API key gets 403.

| Route | Guard | Rule |
|---|---|---|
| `PUT /api/tenant` | admin role | Body `{"name": "Acme"}`. Answers 200 with `{"tenant": {...}}`. |
| `GET /api/tenant/members` | member | `{"members": [{"user_id", "email", "role", "created_at"}], "roles": ["manager", "staff"], "can_manage": true, "can_invite": true}`. The members are sorted by email. `roles` is `Roles.Names` in the declared order. `can_manage` is true when the caller holds the admin role in the active tenant. `can_invite` is true when `can_manage` is true and `TeamRoutes` has a mailer. |
| `PUT /api/tenant/members/{user_id}` | admin role | Body `{"role": "staff"}`. 409 for `ErrLastAdmin`. |
| `DELETE /api/tenant/members/{user_id}` | admin role, or the member for the own row | 409 for `ErrLastAdmin` and for `ErrPersonalMember`. Answers 204. |

A user that is not a member of the active tenant gets 404 for each `{user_id}`. Reason for `roles`, `can_manage`, and `can_invite`: the web app has no file with the declared roles or with the mail setting, and the team page must not guess them. The server checks the guard again on each write.

13.5 Kit migration `00018_invitations.sql`, in each app with `auth`:

```sql
CREATE TABLE invitations (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    tenant_id bigint NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    email text NOT NULL,
    role text NOT NULL,
    token_hash bytea NOT NULL CONSTRAINT invitations_token_hash_key UNIQUE,
    invited_by bigint NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    created_at timestamptz NOT NULL DEFAULT now(),
    expires_at timestamptz NOT NULL,
    accepted_at timestamptz
);
CREATE UNIQUE INDEX invitations_open_idx ON invitations (tenant_id, email) WHERE accepted_at IS NULL;
```

The token has 32 random bytes. The table stores only its SHA-256 hash. `InvitationLifetime` is 7 days. The email is stored trimmed and in lower case, as `users.email` is. The `DO` block of the migration attaches the two audit triggers when the audit function exists (3.4).

13.6 The invitation routes.

| Route | Guard | Rule |
|---|---|---|
| `GET /api/tenant/invitations` | admin role | The open invitations of the active tenant. |
| `POST /api/tenant/invitations` | admin role | Body `{"email", "role"}`. `role` is optional and defaults to `Roles.Default`. It must be declared. Answers 201. A second invitation for the same email replaces the first one and its token. 409 when the email is already a member. |
| `DELETE /api/tenant/invitations/{id}` | admin role | Deletes the row. Answers 204. |
| `POST /api/auth/invitations/lookup` | none | Body `{"token"}`. Answers `{"email", "tenant_name", "role", "account_exists"}`. 404 for a token that is unknown, used, or expired. |
| `POST /api/auth/invitations/accept` | none | Body `{"token", "password"}`. See below. |

Only a member with the admin role invites, so an invitation never grants more than its maker holds.

With no mailer (an app with no `mail` module, or with no module `teams`), `POST /api/tenant/invitations` answers 501 with the detail `This app sends no invitation mail. Try: ask an operator of this app to add the member.` It writes no row. An operator adds the member with `user add-member`. The other four routes do not depend on the mailer: an invitation from the time before a module was removed stays valid until it expires.

The accept path has four cases:

- The request has a session, and the email of the user is the email of the invitation. The kit adds the membership, marks the invitation as accepted, and switches the session to the new tenant by the rule of 4.10.
- The request has a session of another email. It answers 409: `This invitation is for another email address. Try: sign out, then open the link again.`
- The request has no session, and an account with the email exists. It answers 401: `Sign in to accept this invitation. Try: sign in, then open the link again.`
- The request has no session, and no account with the email exists. The body needs `password`. In one transaction the kit inserts the user, adds the membership, and marks the invitation. It makes no personal tenant. It starts a session in the tenant of the invitation. This case works in each registration mode. Reason: the token proves the mailbox, and the owner decided that an invitation is the way into a `closed` app.

The two public routes use the rate limit class that `POST /api/auth/reset/confirm` uses (ADR 0016).

13.7 The mail. The link is `<invite URL>#<token>`, with the token in the URL fragment, as the reset link has it. The templates are `invitation.subject.tmpl`, `invitation.txt.tmpl`, and `invitation.html.tmpl` in `api/internal/mail/templates/` (class `seed`). Each one gets `InvitationData{URL, TenantName, InviterEmail, Role string}`. The invitation page of the web app is `/invite`.

13.8 A user that joined by invitation and then loses the last membership gets a personal tenant at the next sign-in (4.5).

### 14. The web app

14.1 The types. `App.User` gets `tenant_id: number` and `operator: boolean`. `App.Tenant` is `{ id: number; name: string; personal: boolean }`. `App.TenantChoice` is `App.Tenant` with `role: string`. `SessionData` gets `tenant: App.Tenant | null` and `tenants: App.TenantChoice[]`, read from `GET /api/session`.

14.2 The guards of `web/src/lib/auth.ts`. `requireRole` is unchanged and reads the membership role. `requireOperator(user, url)` is new: it checks like `requireUser`, then shows the 403 error `Only an operator can open this page. Try: ask an operator of this app.` `switchTenant(fetch, tenantID)` is new: it posts to `/api/session/tenant` and calls `leaveSession(home)` on success.

14.3 Each page under `/admin/` uses `requireOperator`: `/admin/flags` and `/admin/apikeys` today, and each later one. The layout shows the admin links only to an operator. The Go API checks the operator again on every call.

14.4 With the module `teams`: the user menu holds the tenant switcher (`web/src/lib/components/app/tenant-switcher.svelte`), which lists `tenants` and marks the active one. The page `/settings/team` shows the members, the role of each one, and the rename form. For a caller with `can_manage` it shows the open invitations, and for a caller with `can_invite` it shows the invite form. The page `/invite` reads the token from the fragment, calls the lookup, and then shows the accept form for the case. The browser code is in `web/src/lib/team.ts`. The token never goes into a query or into storage that outlives the tab. The sources are in new: `internal/templates/packs/teams/`. The pack renders each of its files in each app with the module: no file of it depends on the `mail` module.

The source of the user menu becomes a template: `internal/templates/packs/web/embed/components/app/user-menu.svelte` gets the name new: `internal/templates/packs/web/embed/components/app/user-menu.svelte.tmpl`, and `internal/templates/packs/web/pack.d/embed.toml` names the new source. Reason: the render executes only a source that ends in `.tmpl` (`internal/render/render.go`), and a static file cannot hold the switcher for one module set only.

14.5 With the module `teams` off, none of these files render, and the rendered user menu is byte-equal to the file of today.

### 15. The upgrade path

15.1 The release. M1 ships as one release of the kit and the templates. It holds the kit migrations 00012 to 00018, the generator `spinup g tenancy` (7.5), the codemods `0009_tenancy` (stage `Before`) and `0010_tenancy_report` (stage `After`), the OpenAPI step of the upgrade (15.13), and the guide new: `docs/upgrade/tenancy.md`. Both codemods use the constant `TenancySince` of new: `internal/migrate/0009_tenancy.go`. The main loop sets its value to the template version of the release. The script harness gives each script `TENANCY_SINCE` and `TENANCY_BEFORE`, as it does for the removal of the old web server.

15.2 The maintenance stop. The deploy of this release stops the app, runs `migrate up` (the kit space, then the app space), and starts the new version. Reason: four kit tables get a new primary key, each app table gets a new column that is not null, and the old binary cannot write either form. Each migration is one transaction with one `UPDATE` for each table, so the stop is short for the data sizes of an app on one VM. The guide says how to measure it on a copy of the database.

15.3 The resource list and the two runs. A codemod gets no flag. The upgrade also runs `Plan` and `Apply` of each `Before` codemod in a preview on a temporary tree, before it asks for the confirmation and before the worktree exists. So the codemod cannot leave a proposal for the owner. The owner makes the list with `spinup g tenancy` (7.5) and confirms through the committed file.

- First run. `0009_tenancy` finds no `spinup.resources.toml`. Its `Plan` returns this error, and the upgrade stops in the preview: `cannot move the app to tenants: spinup.resources.toml is missing. Try: run spinup g tenancy, check the scope of each table, set confirmed = true, commit the file, then run spinup upgrade again.` The upgrade wrote nothing, and there is no worktree to remove.
- The owner runs `spinup g tenancy`, reads each entry, sets `confirmed = true`, and commits the list and the lock.
- Second run. The list is in the last commit with `confirmed = true`. The codemod checks that each table of the app space has an entry, and writes.
- A list with `confirmed = false` stops the upgrade with `cannot move the app to tenants: the resource list is not confirmed. Try: check the scope of each table in spinup.resources.toml, set confirmed = true, commit the file, then run spinup upgrade again.`
- A list that misses a table stops the upgrade with `cannot move the app to tenants: the resource list has no entry for the table <table>. Try: run spinup g tenancy, check the new entry, commit the file, then run spinup upgrade again.`
- An app with no `auth` module, or with no table in the app space, needs no list. The codemod writes nothing for it.
- A table with the scope `tenant` that is in the old form and has no `user_id` column stops the upgrade with `cannot move the table <table> to tenants: it has no user_id column that gives the tenant of a row. Try: set its scope to manual in spinup.resources.toml, commit the file, and move the table by hand (docs/upgrade/tenancy.md).`
- A table that already has the tenant key of 5.2 needs no change. The codemod skips it.
- The codemod never changes the list. `Plan` is pure. `spinup upgrade --plan` shows the same errors and the same changes as the run.
- The preview copies only the paths that it knows into its temporary tree. `addPlanGeneratorPaths` of `internal/upgrade/run_plan.go` adds `tenancy.ListPath` to them (M1h-2). Without this line the codemod of the preview never finds the list.

15.4 What `0009_tenancy` writes on the second run, for the tables with the scope `tenant`:

- One app migration `api/db/migrations/<n>_tenancy.sql`. `<n>` is one more than the highest number of the app migrations and of the kit migrations of the new template version, and at least 00019.
- The files of each generated table, in the form of section 5, with the bytes of `resource.ExistingFiles` (5.12): the query file, the handler, the CRUD test, and the two OpenAPI files `api/openapi/schemas/<singular>.yaml` (the property `tenant_id`) and `api/openapi/paths/<plural>.yaml`.
- For a generated table that has them: the History handler with its OpenAPI file, the live feed file, and the MCP tool, from the same function.
- The file `<table>_tenant_test.go` of each generated table, through `resource.TenantTestFile` (5.8), and `tenant_schema_test.go` (5.9).

For a generated table with the scope `shared` it writes the same files in the form of 5.7: the operator check in the write operations, the 403 answer of each write operation in the OpenAPI file, and the annotation in the write statements.

The codemod does not write `api/openapi/bundle.gen.yaml`, the generated Go types, the sqlc output, or the TypeScript client. The upgrade writes them again before `go fix` and after the lock commit (15.13).

15.5 The migration. For each table with the scope `tenant`, in the order of the list:

```sql
ALTER TABLE notes DISABLE TRIGGER USER;
ALTER TABLE notes ADD COLUMN tenant_id bigint REFERENCES tenants(id) ON DELETE CASCADE;
UPDATE notes AS r SET tenant_id = t.id FROM tenants AS t WHERE t.personal_user_id = r.user_id;
ALTER TABLE notes ALTER COLUMN tenant_id SET NOT NULL;
CREATE UNIQUE INDEX notes_tenant_id_id_idx ON notes (tenant_id, id);
CREATE INDEX notes_user_id_idx ON notes (user_id);
ALTER TABLE notes ENABLE TRIGGER USER;
```

Then, for each composite reference `(<ref>_id, user_id)`, it drops the constraint and adds it again as `(<ref>_id, tenant_id) REFERENCES <parent> (id, tenant_id)`. Last, it drops each index `<table>_user_id_id_idx`. `DISABLE TRIGGER USER` stops the audit trigger for the backfill, so the backfill writes no audit event. The file starts with the audit actor line of 3.7 and has a `Down` part. The kit space runs first, so `tenants` and the personal tenants exist when this file runs.

The `Down` part first checks each table that the file moved. It raises an exception when a row has a `tenant_id` that is not the personal tenant of its `user_id`: `cannot move <table> back: a row belongs to a tenant that is not the personal tenant of its maker. Try: restore the backup from before the upgrade (docs/upgrade/tenancy.md).` It changes nothing in that case. Reason: without the tenant column, the row belongs to its maker again. For a row of a tenant with more than one member, that moves data of the tenant to one user.

15.6 Edited files. The codemod replaces a generated file only when the owner did not change it: the hash of the file is the hash that the lock records. It then replaces the whole file with the bytes of `resource.ExistingFiles` (5.12). A file with another hash stays as it is, byte for byte, and the codemod records it for the report. The codemod never changes a part of a file. Reason: the generator of this version cannot write the form from before this ADR, so the codemod cannot know which part of an edited file is still generated text. An edited query file or handler file can stop the upgrade before the report: the codemod replaces the pristine files of the resource, `go fix` checks the types of the API in the upgrade worktree (15.13), and the new handler does not compile against the output of an old query file. The run then stops at `go fix` with the file unchanged. The owner moves the file by hand in the worktree and runs `spinup upgrade --continue` (`docs/upgrade/tenancy.md`). An edited file that does not break the build stays, and the report names it after the merge.

An app with an edited file fails closed. sqlc writes the new parameter types, so a handler that the codemod did not change does not compile. The doctor check `tenant-filter` fails on each statement that has no tenant predicate, also on a statement in a query file that the owner wrote. A write statement of a shared table that has no annotation fails the same check. The verify phase of `spinup upgrade` runs both tenant checks, because they are full checks (8.1). So the owner sees each failure before the merge. The codemod always writes the isolation test of a generated table, so that test also proves a file that the owner moved by hand.

15.7 `0010_tenancy_report` never fails the upgrade. It prints `Manual step:` lines for: each file of 15.6, each table with the scope `manual`, the operator command for the accounts that held the admin role (`<app> user set-operator --email <email>`, with the SQL statement that lists those accounts), the maintenance stop, the three statements of the audit backfill for the case of 6.7, and a plan with the key `role`.

15.8 Operators after the upgrade. No account is an operator after the migrations. Until the owner runs `user set-operator`, the pages under `/admin/` answer 403 for each account. Reason: only the app binary sets the mark, and a migration cannot know which admin of the old app is staff.

15.9 What a later release drops, with a later ADR: `users.role`, the five kit columns of 3.5, and the field `Plan.Role` of `kit/x/billing`. The app tables keep `user_id` as the maker column. A kit migration cannot drop a column of an app table. The drop of `billing_usage_reports.user_id` must wait until each row with a `user_id` is older than the meter event window of Stripe (35 days), because of 12.6.

15.10 Rollback. `migrate down` (the app file) and `migrate kit down` (00018 to 00012) restore the old schema only while the old schema can hold the data. Each `Down` part checks this and refuses with an exception when it cannot (3.6, 15.5). The conditions:

- Each tenant is a personal tenant, and each user is a member of the own personal tenant only. So no invitation was accepted, and no operator added a member.
- Each row of a tenant table, and each API key, is in the personal tenant of its maker.
- No kit row has an empty `user_id`. So the new version wrote no plan row and no billing row.

A sign-up on the new version does not block the rollback. But `users.role` is not written after M1, so the `Down` part of `00012` copies the role of each personal membership back (3.6). A rollback that passes still loses what the old schema cannot hold: the operator marks, the tenant names, the tenant overrides of flags, the open invitations, and the role of each API key. In each other case the way back is the backup that the guide tells the owner to take in the stop.

15.11 The script new: `testdata/script/upgrade_tenancy.txtar` proves the path. M1h-2 writes it for an app with the modules `auth`, `audit`, `live`, `apikeys`, and `mcp`, with a tenant resource that has `--audit`, `--live`, and `--mcp` and a reference to a second tenant resource, a shared resource, and a handwritten table. It covers the first run and its error, `spinup g tenancy`, the confirmation and the commit of the list, the second run, a build, the doctor checks, and, with a database, the backfill of rows that exist. Before the run that must pass, the script gives the handwritten table the scope `shared` with a reason. One more copy of the app keeps the scope `manual`: it proves the warning of `tenant-schema` and the failure of the generated schema test for that table. Another copy holds a handwritten query on a tenant table with no tenant predicate, and runs the upgrade with the verification: the run stops on `doctor tenant-filter`. M1h-3 extends it to an app with every module and adds the lines of the report. Then the main loop runs the upgrade on the dogfood app on a branch.

15.12 The frozen files of an app in the form before this ADR are in new: `testdata/corpus/tenancy/old/` (M1h-2). The CLI of commit `c1632d14` makes them. No unit makes them again with a later CLI. The tests of the two codemods and the script start from these files. Reason: after M1b-2 no CLI of the branch can write the old form, and a codemod that is tested against a hand copy of the old form proves nothing.

15.13 The OpenAPI step of the upgrade. The codemod changes OpenAPI files of the app (15.4). The upgrade has a step for the sqlc output today, and none for the OpenAPI bundle, the Go types, or the TypeScript client. Without one, the handlers of 5.7 do not compile in the upgrade worktree. new: `internal/upgrade/openapi.go` (M1h-1) adds `openapiPhase`. It runs two times in an upgrade step, each time before the sqlc phase: first at the start of the status `gofix`, then in the status `sqlc`. The second run finds no change in most upgrades. Reason for the first run: `go fix` checks the types of the API, and the handlers that codemod `0009_tenancy` writes compile only against the new OpenAPI output and the new sqlc output. The state file gets no new status.

- The phase acts only when the bundle of `openapi.Bundle` differs from `api/openapi/bundle.gen.yaml` in the worktree.
- It then runs the post-step `gen.PostOpenAPI` (the bundle and the Go types) and, when the app has a web app, the post-step `gen.PostClient` (the TypeScript client). These are the steps that `spinup g client` runs for an OpenAPI change.
- The run commits a change as `spinup upgrade: g openapi`.
- When a tool cannot start, the phase prints one `Skipped` line and goes on, as the sqlc phase does. The checks `openapi-drift` and `client-drift` of the verification then report the files.
- A tool error stops the run with a `Try:` line that names `spinup upgrade --continue`.

The phase is not special to this ADR: each later upgrade that changes an OpenAPI file uses it.

### 16. Docs

Each unit changes the page of its feature in its file set, with runnable blocks: `docs/build/auth-security.md`, `docs/build/roles.md`, `docs/commands/generate-resource.md`, `docs/commands/generate-audit.md`, `docs/reference/doctor-checks.md`, `docs/build/api-keys.md`, `docs/build/mcp.md`, `docs/build/flags.md`, `docs/build/live.md`, `docs/build/billing.md`, `docs/commands/new.md`, `docs/commands/module.md`, `docs/commands/upgrade.md` (M1h-1, for the step of 15.13), `docs/reference/app-commands.md` (M1h-3, for the commands of each unit), and `docs/contributing/upgrade-matrix.md`. M1 adds three pages: new: `docs/build/teams.md`, new: `docs/commands/generate-tenancy.md`, and new: `docs/upgrade/tenancy.md`. The file `docs/llms.txt` is generated from the titles and the first sentences of the pages, and `TestLLMSIsCurrent` of `internal/cli` compares it. No unit writes it. The main loop writes it again after each merge, as it does for the golden trees.

Agent guidance. The fragment `internal/templates/packs/auth/fragments/agents-rows.md.tmpl` gets one row (M1g-1). It tells an agent that each query on a tenant table needs a tenant predicate with the active tenant of `auth.TenantFrom`, and it names the doctor check `tenant-filter` and the annotation of 8.3. M1g-1 takes the row because it edits the Go test file `internal/templates/agent_rows_test.go` for the new pack, and that file belongs to chain A (Appendix B). The new pack `teams` gets its own fragment in the same unit.

`CHANGELOG.md` gets one `Breaking` entry for the move. M1h-3 reports the text, and the main loop writes the file.

### 17. Amendments to other ADRs

- ADR 0015 section 1: the owner scope is replaced by the tenant scope of section 5. The History rules follow 5.10.
- ADR 0024: `[auth] roles` are membership roles. `first-user` and `default_role` follow 4.7. The `user` command follows 4.13. The admin role no longer guards `/admin/*`.
- ADR 0025: the event gets a tenant (section 6). `actor_kind = 'operator'` keeps its meaning: the command of the app binary. An operator account that calls an HTTP route is the actor kind `user`.
- ADR 0029: decision 5 is replaced by 10.3. The admin routes use the operator guard.
- ADR 0030: a key belongs to a tenant and has an own role (section 9).
- ADR 0031: the role filter reads the role of the key (9.7).
- ADR 0032: the tenant is the customer, and a plan has no role (section 12).
- ADR 0033: the generated key is the tenant key (section 11).
- ADR 0039 section 10.2: the identity of the session layer includes the tenant and the operator mark (11.4).
- ADR 0041 (the upgrade step `sqlc`): the same status of a step also runs the OpenAPI step of 15.13.

## Not done, with the reason

- **Operator entry into a tenant.** The owner decided what operator entry is: an operator picks a tenant on an admin page and enters it, a banner shows the mode, the entry is read-only, a write needs a typed reason, and the entry, the reason, and each write go to the audit trail. That decision stands. The approved plan builds it in the admin milestone, with its own ADR. This ADR only defers the work, and it changes no part of the decision (2.8).
- **Tenant delete and tenant export.** A later ADR. The cascades of section 2 and section 5 are ready for a delete, but the Stripe customer, the files of a tenant, and the audit events need rules.
- **User delete.** The kit has none. The maker column of a generated table cascades from `users`, so a manual delete of a user removes the rows that the user made in a shared tenant. The ADR that adds a user delete must change that foreign key first.
- **Rate limits for each tenant.** The auth rate limits of ADR 0016 stay keyed on the client address and the email.
- **A last-used tenant.** Sign-in picks the tenant by the fixed rule of 4.5.
- **A merge of an edited resource file.** The codemod leaves an edited file as it is (15.6). A three-way merge needs a generator that still writes the form from before this ADR.
- **Invitations with no mail.** An app with no mailer answers 501 for a new invitation (13.6). A link that an admin copies by hand needs its own design.
- **A tenant in the URL.** See 1.3.
- **Row-level security.** Owner decision.
- **Roles for each tenant.** Each tenant uses the role names of `spinup.toml`.

## Consequences

- Each existing user becomes the admin of a personal tenant. A resource with `--role <admin role>` is then open to each user for the rows of the own tenant. The guide says this.
- The pages under `/admin/` are closed until the owner names an operator (15.8).
- The deploy of this release needs a stop (15.2).
- `spinup doctor --quick` and the checks before `spinup dev` do not run the two tenant checks (8.1).
- The upgrade writes the OpenAPI output and the TypeScript client again (15.13).
- The module `teams` is a new module name. An app turns the team pages on with `spinup module add teams` (13.1).
- An API key request has no email (9.4).
- An app with edited resource files gets a build failure or a doctor failure in the upgrade worktree, never a silent query without a tenant (15.6).
- The number of the next app migration moves by seven, because the next number is the highest of both spaces plus one (ADR 0028). The scripts and the docs blocks that named such a number match by name from M1a-1 on.
- Each query of a tenant resource has one more predicate, and each tenant table has one more index.
- `users.role` and five kit columns stay unused for one release.

## Notes on acceptance

- ADR 0055 sections 3–4 add operator entry and stream rechecks.
- ADR 0056 sections 2.5–2.6 add restrictions for tenant lifecycle states.
- Section 15 permits rollback only while the old schema can hold the data. Otherwise, recovery requires the backup from before the upgrade.

## Appendix A: Verification of the claims

Each claim was checked on 2026-12-09 in the worktree at `c1632d14`.

| Claim | Result | Evidence |
|---|---|---|
| One query reads the session and the user | Verified | `kit/auth/session_store.go` (`FindCtx`, `CommitCtx`) |
| Three paths insert a user | Verified | `kit/auth/store.go`, `kit/auth/oidc_store.go`, `kit/auth/users.go` |
| `HasRole` is a set check | Verified | `kit/auth/roles.go` |
| The key lookup reads `u.role` | Verified | `kit/x/apikeys/store.go` (`AuthenticateBearer`) |
| Four kit tables have `user_id` in the primary key | Verified | `00009_api_keys.sql` (`api_key_plans`), `00010_billing.sql` (`billing_customers`, `billing_entitlements`, `billing_usage_reports`) |
| Five kit triggers name `user_id` as the owner | Verified | `00009_api_keys.sql` (two), `00010_billing.sql` (three) |
| The flags trigger names `user_id` as a key column | Verified. It needs no change, because `feature_flag_users` stays. | `00008_feature_flags.sql` |
| The audit guard refuses an `UPDATE` | Verified | `internal/templates/packs/audit/files/api/db/kit/00006_audit_events.sql` (`audit_events_immutable`) |
| The table owner can disable the guard inside the migration | Verified by run on PostgreSQL 18.6, with a role that is not a superuser. A role that is not the owner gets `insufficient_privilege` for the `DISABLE TRIGGER` statement, and an exception handler can continue. Such a role also cannot add the column (6.7). | a test database on the lane server, dropped after the run |
| The kit space runs before the app space | Verified | `docs/adr/0028-kit-migration-space.md` |
| A codemod gets no flag, and its root is the upgrade worktree | Verified | `internal/migrate/contract.go`, `internal/upgrade/phases.go`, `internal/upgrade/run.go` |
| The upgrade runs `Plan` and `Apply` of a `Before` codemod in a preview on a temporary tree, before the worktree exists | Verified. A codemod that fails in its first run leaves no file behind, so 15.3 uses `spinup g tenancy`. | `internal/upgrade/run.go` (`Run`), `internal/upgrade/run_plan.go` (`preview`, `previewMigrations`) |
| The preview tree holds only the lock files, `spinup.toml`, the migrations, and the paths of two helper functions | Verified. The list file needs one line in `addPlanGeneratorPaths`. | `internal/upgrade/run_plan.go` (`addPlanGeneratorPaths`, `copyPlanTree`) |
| The generator reads a parent only from `CREATE TABLE` | Verified | `internal/gen/resource/sql.go` (`findTable`), `internal/gen/resource/owner.go` (`hasOwnerKey`) |
| The golden trees of the resource generator render the real `auth` pack | Verified. A new kit migration moves the number of the generated migration. | `internal/gen/resource/resource_test.go` |
| The session layer already leaves the session on an identity change | Verified | `internal/templates/packs/web/embed/lib/session.svelte.ts.tmpl` (`changed`, `sameUser`, `leaveSession`) |
| The kit deletes no user | Verified by search | no `DELETE FROM users` under `kit/` outside tests |
| The kit accepts an email of at most 254 bytes on each path | Verified on 2026-12-10 | `kit/auth/handlers.go` (`maxEmailLength`, `normalizeEmail`), `kit/auth/users.go`, `kit/auth/oidc.go` |
| The verification of the upgrade skips each `Quick` doctor check | Verified on 2026-12-10. The two tenant checks are full checks (8.1). | `internal/upgrade/verify.go` (`verify`), `internal/doctor/registry.go` |
| A request with an API key can call `GET /api/session` | Verified on 2026-12-10. The bearer path refuses only `/api/auth/`. | `kit/auth/bearer.go` (`serveBearer`), `kit/x/apikeys/middleware.go` |
| The identifier of a meter event holds the user ID | Verified on 2026-12-10 | `kit/x/billing/usage.go`, `kit/x/billing/stripe/stripefake/api.go` |
| The audit triggers of an auth table attach in each module order | Verified on 2026-12-10 for `user_identities` | `00004_oidc_identities.sql`, `00006_audit_events.sql` |
| A session from before kit migration 00007 has no `user_id`, and the kit reads its user with a second query today | Verified on 2026-12-10. After M1a-1 such a session ends (2.6). | `00007_users_auth_version.sql`, `kit/auth/auth.go` (`sessionUser`) |
| The OpenAPI schema of a resource holds no `user_id`, and a role guard declares its 403 answer in the OpenAPI file | Verified on 2026-12-10 | `internal/gen/resource/openapi.go` (`schemasYAML`), `testdata/golden/gen-resource-role/` |
| The upgrade has a step for sqlc and none for the OpenAPI output | Verified on 2026-12-10 | `internal/upgrade/run.go`, `internal/upgrade/sqlc.go`, `internal/gen/openapi/generator.go`, `internal/gen/client/client.go` |
| The handler renderer is not exported, and `ExistingSpec` reads no field | Verified on 2026-12-10 | `internal/gen/resource/handlers.go` (`handlersGo`), `internal/gen/resource/live.go` |
| The source of the user menu is a static file, and the render executes only a `.tmpl` source | Verified on 2026-12-10 | `internal/templates/packs/web/pack.d/embed.toml`, `internal/render/render.go` |
| Each pack that is not a core pack is a module | Verified on 2026-12-10 | `internal/modules/modules.go` (`catalog`, `core`) |
| A development build writes the template version `0.0.0-dev` | Verified on 2026-12-10 | `internal/templates/source.go`, `testdata/corpus/0.0.0-dev/` |

## Appendix B: Units

The unit files are in the run directory. Each unit names its file set, its tests, and its check. The units form two chains that can run side by side. Chain A changes `kit/auth` and the modules. Chain B changes the audit trail, the generator, the doctor checks, and the codemods. Reason: the units of chain A edit test files of the one Go package `internal/templates`, and two units that edit one Go package run in sequence. A unit of chain B edits no Go file of `internal/templates`.

- M1a-1: kit migration 00012, the session, `auth.User`, the guards, the sign-up, the sign-in, `authtest`, the event names, new: `kit/internal/packsql`. First.
- Chain A, each one after the one before: M1a-2 (the switch endpoint, the member functions, the `user` command, the operator guard of the admin routes), M1d (API keys and MCP, kit migration 00014), M1e-1 (flags, kit migration 00015), M1f (billing, kit migration 00017), M1g-1 (teams in the kit, kit migration 00018, the pack `teams` with no web file yet, the agent guidance row, the end of the `users.role` mirror), M1g-2 (the web app and the web files of the pack `teams`).
- Chain B, each one after the one before: M1b-1 (`kit/audit` and kit migration 00013, `testkit.AssertTenantSchema`, `live.TenantKey`), M1b-2 (the tenant resource and new: `internal/tenancy`), M1b-3 (the resource options, parents in the `ALTER TABLE` form, `g audit`, `resource.ExistingFiles`).
- After M1b-3, side by side: M1c (the doctor checks) and M1e-2 (live, kit migration 00016, `g live`).
- M1h-1: `spinup g tenancy`, `tenancy.Propose`, and the OpenAPI step of the upgrade (15.13). After M1c.
- M1h-2: codemod `0009_tenancy`, the frozen files of 15.12, the harness variables, the script. After M1h-1.
- M1h-3: codemod `0010_tenancy_report`, the guide, the script with every module, `docs/reference/app-commands.md`. After M1h-2, M1e-2, and M1g-2.
