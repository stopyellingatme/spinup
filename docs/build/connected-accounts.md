---
title: Connected accounts
parent: Build your app
nav_order: 27
---

# Connected accounts

The `connect` module lets an admin of a team connect an outside account of the team with OAuth 2.0.
For example, a team connects its calendar account, and your app reads the calendar for that team.
The kit keeps the tokens of each connection, sealed with the [data keys](encryption.md), and refreshes them.
Your code asks the kit for a header and calls the outside service with it.

A connection is not a sign-in.
A user signs in to your app with [accounts and sign-in](../auth.md).
A connection gives your app access to an account of the team at another service.
It belongs to the tenant, not to the user who made it.

## The parts

| Part | Where |
| --- | --- |
| The tables `connect_connections` and `connect_states` | the kit migration `api/db/kit/00020_connect.sql` |
| Your providers | `Providers` in `api/internal/connect/connect.go` |
| The routes under `/api/connect/` | `connectSvc.Routes(authn)` in `api/cmd/api/main.go` |
| The app command `crypt` | `crypt.Command(keys, connectSvc.Rotator())` in `api/cmd/api/main.go` |
| The page `/settings/connections` | `web/src/routes/settings/connections/` |
| The admin role of the page | `web/src/lib/connect-role.ts` |

Only a user with the admin role of the active tenant connects or removes an account.
The default admin role is `manager`. If `[auth] admin_role` in `spinup.toml` names another role, write that role in `web/src/lib/connect-role.ts`.
The Go API checks the role on each call. A request with an API key gets 403.
The operator mark alone does not pass.

## Declare a provider

A provider that follows the standards is a `kitconnect.Generic`.
Edit `Providers` in `api/internal/connect/connect.go`:

```go
func Providers(cfg config.Base) ([]kitconnect.Provider, error) {
    var providers []kitconnect.Provider
    env, err := kitconnect.LoadEnv("calendar")
    if err != nil {
        return nil, err
    }
    calendar, err := kitconnect.NewGeneric(cfg, kitconnect.GenericOptions{
        Name:          "calendar",
        Env:           env,
        AuthorizeURL:  "https://auth.example.com/authorize",
        TokenURL:      "https://auth.example.com/token",
        RevokeURL:     "https://auth.example.com/revoke",
        Scopes:        []string{"read"},
        ClientAuth:    kitconnect.AuthBasic,
        IdentityURL:   "https://api.example.com/userinfo",
        IdentityID:    "sub",
        IdentityLabel: "email",
    })
    switch {
    case errors.Is(err, kitconnect.ErrNotConfigured):
        slog.Warn("connect: calendar is not configured. Try: set CONNECT_CALENDAR_CLIENT_ID and CONNECT_CALENDAR_CLIENT_SECRET.")
    case err != nil:
        return nil, err
    default:
        providers = append(providers, calendar)
    }
    return providers, nil
}
```

The name is one path segment: lowercase letters, digits, and `_`, with a letter first.
`IdentityID` names the field with the stable ID of the account. `IdentityLabel` names a field with a text for a person.
Read the documentation of the service for the URLs, the scopes, and the form of the client credentials.
`NewGeneric` refuses options that break a rule. The error ends with a `Try:` line.

When no client ID is set, `NewGeneric` returns `kitconnect.ErrNotConfigured`.
Leave that provider out. The app starts, and the page does not show the provider.

## Register the redirect URL

The service sends the browser back to your app after the consent.
Register this redirect URL at the service for each provider:

```text
<PUBLIC_ORIGIN>/api/connect/<name>/callback
```

For example, `https://app.example.com/api/connect/calendar/callback`.
In dev, the origin is the address of the web dev server, which passes `/api/` to the API.

## The variables

`<NAME>` is the provider name in upper case.

| Variable | Secret | Default | What it does |
| --- | --- | --- | --- |
| `CONNECT_<NAME>_CLIENT_ID` | no | none | The client ID of your app at the service. |
| `CONNECT_<NAME>_CLIENT_SECRET` | yes | none | The client secret. |
| `CONNECT_<NAME>_API_BASE` | no | empty | The base URL of a fake. A value outside dev stops the start. |
| `DATA_KEYS` | yes | none. In dev, a public dev key. | The data keys that seal the tokens. See [Encryption at rest](encryption.md). |
| `PUBLIC_ORIGIN` | no | `http://localhost:5173` | The origin of the redirect URL. |

A client ID with no client secret is an error, and a secret with no ID is an error.
Outside dev, an empty `DATA_KEYS` does not stop the app. The API logs one warning, and the connect routes answer 503.
On a VM, set the values with `spinup secrets`.
See [the configuration reference](../reference/configuration.md#connected-accounts).

## The settings page

The page `/settings/connections` shows one card for each configured provider, with a **Connect** button.
The button asks the API for the consent address and opens it.
After the consent, the page shows a fixed text and removes the parameters from the address.
It never shows a text of the service.

The table lists the connections of the team: the provider, the account label, the status, and the date.
A connection that needs a new consent shows the reason and a **Connect again** button.
The **Remove** button asks before it sends.
The page never shows a token or a scope.

One team can connect two accounts of one provider. Each account gets its own row.
A second consent for the same account updates its row and keeps its ID.

## Call the outside service

An adapter of your app holds one [outbound client](http-clients.md) with no credential.
For each call, it asks the service for the header of the connection.
The token goes in a header, never in a path or a query.

```go
func (c *Calendar) Events(ctx context.Context, tenantID, connectionID int64) (*httpc.Response, error) {
    h, err := c.conns.Header(ctx, tenantID, connectionID)
    if err != nil {
        return nil, err
    }
    resp, err := c.http.Do(ctx, httpc.Request{Method: "GET", Path: "/v1/events", Header: h})
    if err != nil || resp.Status != http.StatusUnauthorized {
        return resp, err
    }
    // The service ended the token early. Renew it one time, then send the request again one time.
    token, err := c.conns.Renew(ctx, tenantID, connectionID, strings.TrimPrefix(h.Get("Authorization"), "Bearer "))
    if err != nil {
        return nil, err
    }
    return c.http.Do(ctx, httpc.Request{Method: "GET", Path: "/v1/events", Header: http.Header{"Authorization": {"Bearer " + token}}})
}
```

`Header` returns a valid token. It refreshes the token when the token ends soon.
Two processes that refresh at the same time make one call to the service.
A second 401 after `Renew` is an error of your adapter.

These errors tell your code what to do:

| Error | Meaning | What to do |
| --- | --- | --- |
| `kitconnect.ErrNotFound` | The tenant has no such connection. | Use an ID from the list of the tenant. |
| `kitconnect.ErrNeedsReconnect` | An admin must connect the account again. | Tell the team. Do not try again. |
| `kitconnect.ErrRefreshFailed` | The refresh failed for a reason that can pass. | Try again later. The kit waits 30 seconds before the next call. |
| `kitconnect.ErrNotConfigured` | The provider or the data key is not configured. | Set the variables, then start the app again. |

Never store or log a token. A `kitconnect.Token` prints as `connect.Token(redacted)`.

A job in the worker builds the service from the same `Providers` function.
The worker template gets no wiring, so add it to your worker code:

```go
keys, err := crypt.Load(cfg, cryptEnv)
if err != nil {
    return err
}
providers, err := appconnect.Providers(cfg)
if err != nil {
    return err
}
conns, err := kitconnect.New(pool, keys, providers, kitconnect.WithLogger(slog.Default()))
if err != nil {
    return err
}
```

## Reference a connection from a table

A table of your app references a connection with the composite key of the tenant.
The database then refuses a row of one tenant that points at a connection of another tenant.

```sql
CREATE TABLE calendar_syncs (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    tenant_id bigint NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    connection_id bigint NOT NULL,
    last_sync_at timestamptz,
    FOREIGN KEY (tenant_id, connection_id) REFERENCES connect_connections (tenant_id, id) ON DELETE CASCADE
);
```

Use `ON DELETE CASCADE` for rows that have no use without the connection.
Leave the action out for rows that must stay. A removal then keeps the connection row with no token, until you delete those rows.

## The states

| Status | Meaning | Tokens |
| --- | --- | --- |
| `active` | The grant works, as far as the kit knows. | Sealed in the row |
| `needs_reconnect` | The service refused the grant, or the grant cannot be refreshed. The reason holds a code. | Removed |
| `revoked` | An admin removed the connection, or the tenant cleanup cleared its credentials before the final cascade. | Removed |

The reason `invalid_grant` means that the service ended the grant.
The reason `no_refresh_token` means that the token ended, and the service gave no refresh token.
A `needs_reconnect` row stays until an admin connects the account again or removes the connection.

## The removal

An admin removal first removes the tokens from the row. Then it asks the service to end the grant, and it deletes the row.
The answer has two fields:

| Field | Values | Meaning |
| --- | --- | --- |
| `deleted` | `true`, `false` | `false` when a row of your app still references the connection. |
| `revoke` | `done`, `not_confirmed` | `done` when the service confirmed that the grant ended. |

`not_confirmed` covers each other case. The call failed, the service has no revoke call, or another connection shares the grant.
The page then tells the admin that the app holds no token, and that the account settings of the service can end the access.
A server log line holds the case as a code with the connection ID. It holds no account ID.

### Tenant removal

The tenant lifecycle calls `RemoveTenantStrict` after the drain.
The hook keeps the account lock and row lock during the revoke.
If the revoke fails, the row and its sealed tokens stay unchanged for the next attempt.
A shared account, absent tokens, or `ErrNoRevoke` permits cleanup without a confirmed revoke.

After cleanup, the hook retains the row with the status `revoked`.
It clears both tokens, the expiry, the retry time, the refresh time, and the reason.
It advances `generation` and records `connect.removed` once.
It sets `updated_at` from the service clock.
The result counts newly sanitized connections.
A repeated call returns zero for sanitized connections and changes neither their rows nor their events.

App tables can retain their composite references to the connection with the default `NO ACTION` rule.
Each app table must also reference `tenants(id)` with `ON DELETE CASCADE`.
The final tenant deletion removes the tenant, its app rows, and its retained connections in one statement.
A direct reference to `tenants(id)` without a cascade still blocks deletion until its cleanup completes.

### The revocation scope

One revoke call can end more than one grant at a service.
The kit makes no revoke call while another `active` connection, in any tenant, has the same account in the same revocation scope.
The default scope of a `Generic` provider is its `TokenURL`. Two providers with one token endpoint are in one scope.
Set `GenericOptions.RevokeScope` for another scope.

Each provider of one scope must give the same account ID for the same account.
`kitconnect.New` fails when two `Generic` providers of one scope differ in `IdentityURL` or in `IdentityID`.

## Dev with the fake

The package `kit/x/connect/oauthfake` is one generic authorization server for dev and tests.
It is not the fake of a vendor. Its consent page lists synthetic accounts.
Add it to `api/cmd/fakes/main.go`, as in [Vendor fakes in dev](vendor-fakes.md):

```go
devfakes.Main(devfakes.Fake{Name: "oauth", Handler: oauthfake.New(oauthfake.Options{}).Handler()})
```

In dev, with no client ID and with `SPINUP_DEV_FAKES` set, a `Generic` provider uses the fake under `<SPINUP_DEV_FAKES>/oauth`.
To point one provider at a fake, set `CONNECT_<NAME>_API_BASE`.
The fake accepts `kitconnect.DevClientID` and `kitconnect.DevClientSecret`.
With an `IdentityURL`, the fake answers `GET /userinfo` with the fields `sub` and `email`.

Run `spinup dev`, open `/settings/connections`, and connect the provider.
The browser opens the consent page of the fake. Pick an account, and the page shows the new connection.

## Test with the fake

A test passes the transport of the fake to the provider, so no socket is bound:

```go
func TestCalendarProvider(t *testing.T) {
    fake := oauthfake.New(oauthfake.Options{})
    calendar, err := kitconnect.NewGeneric(config.Base{Env: "test"}, kitconnect.GenericOptions{
        Name:         "calendar",
        Env:          kitconnect.ProviderEnv{ClientID: kitconnect.DevClientID, ClientSecret: kitconnect.DevClientSecret},
        AuthorizeURL: "https://auth.example.com/authorize",
        TokenURL:     "https://auth.example.com/token",
        Scopes:       []string{"read"},
        ClientAuth:   kitconnect.AuthBasic,
        IdentityURL:  "https://auth.example.com/userinfo",
        IdentityID:   "sub",
        Transport:    fake.Transport(),
    })
    if err != nil {
        t.Fatal(err)
    }
    _ = calendar // Pass the provider to kitconnect.New with a testkit pool.
}
```

`fake.Approve(authURL, accountID)` plays the consent page with no browser.
`fake.EndGrant(accountID)` ends each grant of an account, as when a user removes the access at the service.
`fake.FailNext(path, status, code)` makes the next call on a path fail.
`fake.Calls("/token")` counts the token calls.

## Data keys and the crypt command

The app command `crypt` shows and rotates the data keys of the sealed tokens.
Run it in `api/`:

<!-- doctest: skip -->
```console
$ go run ./cmd/api crypt status
primary key: dev
connect dev: 1
$ go run ./cmd/api crypt rotate
```

`crypt status` prints the primary key ID and the count of values under each key.
`crypt rotate` seals each value again with the primary key.
See [Rotate a key](encryption.md#rotate-a-key).

## Limits

- A service that rotates the refresh token gives a new one with each refresh. If the store of a new refresh token fails after the service answered, the token is lost. The next refresh gets `invalid_grant`, and the admin must connect again.
- The refresh is lazy. No job refreshes a token ahead of time. Some services end a refresh token that is not used for a long time. If your app needs a keep-alive, add a tenant job that calls `Token`.
- An admin removal that cannot reach the service still removes the tokens from the app. The grant can stay open at the service.
- A grant that fails a check in the callback is not stored, and the kit does not revoke it at the service.
- The kit does not show a scope list on the page. It checks that each scope of the provider is in the grant.

## Add connected accounts to an existing app

`connect` needs `auth`. The command adds it for you when it is off.

1. Run `spinup upgrade --plan`, then `spinup upgrade --yes`. The app gets a template version with the pack and a kit version with the package.
2. Run `spinup module add connect --yes --non-interactive`, then merge the branch `spinup/module-connect`.
   The branch holds the files of the pack. It also brings the wiring into `api/cmd/api/main.go`.
3. Review `api/cmd/api/main.go`. Check that each line of the wiring is present one time. The worker gets no wiring.
4. Set `DATA_KEYS` outside dev with `spinup secrets`. `openssl rand -base64 32` prints a key.
5. Run `spinup db migrate up`. It applies the kit migration `00020_connect.sql`.
6. Run `spinup doctor`. The check `connect-wired` proves the wiring. It warns until `Providers` holds a provider.
7. Declare your providers in `api/internal/connect/connect.go`.

<!-- doctest: skip -->
```console
$ spinup upgrade --yes
$ spinup module add connect --yes --non-interactive
...
Next: git merge spinup/module-connect
$ git merge spinup/module-connect
```

Step 3 is a review, not a paste.
If you did not edit `main.go`, spinup writes it again from the new template, with the wiring.
If you edited it, spinup does a three-way merge, as in an upgrade. A clean merge adds the wiring next to your edits.
A merge that cannot join the two sides gives a conflict. Then repair only the missing parts by hand.
`module add` prints the lines as `Next:` steps. They are the reference. Do not add a line that is already present.

## Troubleshooting

| Symptom | Cause | Fix |
| --- | --- | --- |
| The page shows no provider | `Providers` returns no provider, or the client ID is not set. | Declare a provider, and set `CONNECT_<NAME>_CLIENT_ID` and `CONNECT_<NAME>_CLIENT_SECRET`. |
| The connect routes answer 503 | `DATA_KEYS` is empty outside dev. | Set `DATA_KEYS` with `spinup secrets`, then restart the API. |
| The service refuses the redirect URL | The registered URL differs. | Register `<PUBLIC_ORIGIN>/api/connect/<name>/callback`. |
| The page says that the link of the flow is old or used | The flow took more than 10 minutes, or the browser sent the callback two times. | Connect again from the page. |
| A connection shows "Needs a new connection" | The service ended the grant. | Click **Connect again**. |
| `connect-wired` warns | `Providers` returns no provider. | Declare a provider. A new app has none. |

## See also

- [Encryption at rest](encryption.md) for the data keys
- [Outbound HTTP clients](http-clients.md) for the client of the adapter
- [Vendor fakes in dev](vendor-fakes.md) for the fakes program
- [Doctor checks](../reference/doctor-checks.md#connect-wired) and [the configuration](../reference/configuration.md#connected-accounts)
- [Add the connect module to an existing app](../commands/module.md#add-the-connect-module-to-an-existing-app)
- Design record: [connected accounts](https://github.com/stopyellingatme/spinup/blob/main/docs/adr/0049-connected-accounts-and-voice-tools.md)
