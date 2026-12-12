---
title: Signed webhooks
parent: Build your app
nav_order: 24
---

# Signed webhooks

A vendor sends an event to your app with a signed HTTP request.
The `webhooks` module checks the signature, stores the event one time, and runs your code for it in a job.
A request with a signature that is not valid changes nothing.
A copy of an event that the vendor sends again makes no new row and no new job.
An operator sees each event on the page `/admin/webhooks`, and replays an event that failed.
The `webhooks` module needs the `auth` and `jobs` modules.

```console
$ spinup new sample --module example.com/sample --modules auth,jobs,webhooks --no-git --non-interactive
...
$ cd sample
$ spinup doctor --quick 2>/dev/null | grep webhooks-wired
warn	webhooks-wired	webhooks wiring is present, but Bindings in api/internal/webhooks/webhooks.go returns no binding, so the app has no webhook source yet.
```

The warning is correct for a new app. The app has no vendor source yet.
Run `spinup db migrate up` after you enable the module. The kit migration adds the table `webhook_events`.

## The parts

| Part | Where | What it does |
| --- | --- | --- |
| The source | an adapter package of the vendor | Checks the signature, and reads the event type and the event key. |
| The binding | `api/internal/webhooks/webhooks.go` | Joins a source with your resolver and your handlers. |
| The public route | `POST /api/webhooks/{source}` | Verifies the request, stores the event, and queues a job. |
| The job | the worker | Finds the tenant of the event, and runs the handler. |
| The operator view | `/admin/webhooks` and the `webhooks` command | Lists the events, and replays an event. |

The module adds these files:

| Path | Class | What it holds |
| --- | --- | --- |
| `api/db/kit/00019_webhook_events.sql` | seed | The table `webhook_events`. |
| `api/internal/webhooks/webhooks.go` | scaffold | The function `Bindings`. The API and the worker both build the module from it. |
| `web/src/lib/webhooks-admin.ts` | managed | The client of the admin routes. |
| `web/src/lib/webhooks-admin.test.ts` | managed | The vitest tests of the client. |
| `web/src/routes/admin/webhooks/+page.ts` | scaffold | The load of the operator page. |
| `web/src/routes/admin/webhooks/+page.svelte` | scaffold | The operator page. |

## The public route

The vendor calls `POST /api/webhooks/<source>`.
The module mounts this route with `app.WithPublicRoute` in `api/cmd/api/main.go`:

```go
app.WithPublicRoute(kitwebhooks.Pattern, hooks, app.PublicMaxBody(hooks.MaxBody()), app.PublicRateLimit("webhook")),
app.WithRoutes(hooks.Routes(authn)),
app.WithCommand("webhooks", hooks.Command()),
```

A public route is outside the session middleware and the API key middleware.
A vendor has no session and no API key. The signature is the only proof of the sender.
So the rule is: put no session guard and no API key check in a vendor route.
Do not mount `/api/webhooks/` with `app.WithRoutes` or `mux.Handle`.
That mount is inside the middleware, and the doctor check `webhooks-wired` fails for it.

The route does these steps in this order:

1. It finds the binding of `<source>`. An unknown source gets 404.
2. It reads the body with the limit of the binding. A body over the limit gets 413.
3. It checks the signature. A bad signature gets 400, and the request costs no query.
4. It reads the type and the key of the event.
5. In one transaction, it stores the event and queues its job.
6. It answers 204 with no body.

A copy of an event has the same key, so the insert makes no row and no job. The copy also gets 204.
A body with a valid signature and no readable type or key is stored as `failed` with the code `meta_error`.
The event is real, so the module keeps it for an operator.

## Public limit

Mount the handler with `app.PublicRateLimit("webhook")`.
The class permits 20 failures at once and then one more failure each 3 seconds for each client.
The handler counts an unknown source, an oversized body, a read error, and a failed signature.
The first failures keep their usual status: 404, 413, or 400.
When the bucket is empty, another failure gets 429 with `Retry-After` and `Cache-Control: no-store`.
The answer has no address, key, or class name.

The check before the handler never refuses a request of this class.
A valid signature never consumes its budget.
A duplicate stays 204.
Unreadable metadata stays 204 with a stored `meta_error` row.
A valid event still passes when previous failures exhausted the bucket.

A semaphore also bounds public requests in each process.
When all slots are occupied, a request gets 503 with `Retry-After: 1` before a body read.
See [Public routes](public-routes.md) for the settings, proxies, and division by replicas.

## Write a source

A source is one vendor endpoint. It implements three methods:

| Method | What it does |
| --- | --- |
| `Name()` | The path segment of the route and the value of the column `source`. It matches `^[a-z][a-z0-9_]{0,31}$`. |
| `Verify(req)` | Checks the signature. It returns `kitwebhooks.ErrSignature` when the check fails. It makes no database call and no network call. |
| `Meta(body)` | Reads the event type and the event key from a verified body. |

The key is what the vendor says is unique for one event, for example the event ID of the vendor.
A key never depends on the time of arrival.

This source `example` signs the body with HMAC-SHA256 in the header `X-Example-Signature`.
Save it as `api/internal/example/source.go`:

```go
package example

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"

	kitwebhooks "github.com/stopyellingatme/spinup/kit/x/webhooks"
)

type source struct{ secret []byte }

// Source returns the webhook source of the example vendor.
func Source(secret string) kitwebhooks.Source { return source{secret: []byte(secret)} }

func (source) Name() string { return "example" }

func (s source) Verify(req kitwebhooks.Request) error {
	got, err := hex.DecodeString(req.Header.Get("X-Example-Signature"))
	if err != nil {
		return kitwebhooks.ErrSignature
	}
	mac := hmac.New(sha256.New, s.secret)
	mac.Write(req.Body)
	if !hmac.Equal(got, mac.Sum(nil)) {
		return kitwebhooks.ErrSignature
	}
	return nil
}

func (source) Meta(body []byte) (kitwebhooks.Meta, error) {
	var ev struct {
		ID   string `json:"id"`
		Type string `json:"type"`
	}
	if err := kitwebhooks.DecodeJSON(body, &ev); err != nil {
		return kitwebhooks.Meta{}, err
	}
	return kitwebhooks.Meta{Type: ev.Type, Key: ev.ID}, nil
}
```

`kitwebhooks.DecodeJSON` accepts unknown fields. A vendor adds fields, and your app must not refuse them.
The request bodies of your own clients stay strict with `httpx.DecodeJSON`.

A real vendor also signs a time, and its check refuses an old request. Follow the rules of the vendor.
Keep the signing secret in an environment variable or in a file of the secrets directory. Never put it in the code.

## A source that signs the URL or a form body

Some vendors sign more than the body.
The signature can cover the address that the vendor called, with its query.
The body can be a form of the type `application/x-www-form-urlencoded`, not JSON.
The package gives two helpers for these vendors:

| Helper | What it does |
| --- | --- |
| `Request.URL` | The public address of the request: the external origin, the escaped path, and the raw query. The handler sets it before it calls `Verify`. |
| `kitwebhooks.DecodeForm(body)` | Reads a form body from the raw bytes. It keeps each value of a name that is present two or more times, in the order of the body. It refuses a body that does not parse and a body with more than 1000 pairs. |
| `kitwebhooks.PublicURL(origin, r)` | The function that gives `Request.URL`. Use it in a test of a source. |

The address comes from `WEBHOOK_ORIGIN` (or `PUBLIC_ORIGIN`), never from a header of the request.
Behind a proxy or a tunnel the API sees a local address, for example `http://127.0.0.1:8080`.
The vendor signs the external address that you gave it.
A caller can set `Host`, `X-Forwarded-Host`, or `Forwarded` to any value, so these headers change nothing.
Set `WEBHOOK_ORIGIN` to the origin that you give the vendor, with no path.

If `Request.URL` is empty, the module has no origin. A source that needs the address refuses each request then.
`DecodeForm` takes the bytes of `req.Body`. It does not read the request again, and the signature covers those bytes.
No error of `DecodeForm` holds a part of the body.

This source `example` signs the URL and the form body with HMAC-SHA256 in the header `X-Example-Signature`.
The signed text is the URL, then each name and value of the form, sorted by name.
Save it as `api/internal/example/formsource.go`:

```go
package example

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"slices"

	kitwebhooks "github.com/stopyellingatme/spinup/kit/x/webhooks"
)

type formSource struct{ secret []byte }

// FormSource returns the webhook source of the example vendor for form bodies.
func FormSource(secret string) kitwebhooks.Source { return formSource{secret: []byte(secret)} }

func (formSource) Name() string { return "example" }

func (s formSource) Verify(req kitwebhooks.Request) error {
	if req.URL == "" {
		return kitwebhooks.ErrSignature
	}
	got, err := base64.StdEncoding.DecodeString(req.Header.Get("X-Example-Signature"))
	if err != nil {
		return kitwebhooks.ErrSignature
	}
	form, err := kitwebhooks.DecodeForm(req.Body)
	if err != nil {
		return kitwebhooks.ErrSignature
	}
	mac := hmac.New(sha256.New, s.secret)
	mac.Write([]byte(req.URL))
	names := make([]string, 0, len(form))
	for name := range form {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		for _, value := range form[name] {
			mac.Write([]byte(name + value))
		}
	}
	if !hmac.Equal(got, mac.Sum(nil)) {
		return kitwebhooks.ErrSignature
	}
	return nil
}

func (formSource) Meta(body []byte) (kitwebhooks.Meta, error) {
	form, err := kitwebhooks.DecodeForm(body)
	if err != nil {
		return kitwebhooks.Meta{}, err
	}
	return kitwebhooks.Meta{Type: form.Get("EventType"), Key: form.Get("EventId")}, nil
}
```

The map of a form has no order, so the source sorts the names. Follow the rules of the vendor for the signed text.
Keep the signing secret in an environment variable or in a file of the secrets directory.

## Bind a source

Add a binding to `Bindings` in `api/internal/webhooks/webhooks.go`.
A binding has a source, a resolver, and a handler for each event type.

```go
func Bindings() []kitwebhooks.Binding {
	return []kitwebhooks.Binding{{
		Source:   example.Source(os.Getenv("EXAMPLE_WEBHOOK_SECRET")),
		Resolver: resolveExample,
		Handlers: map[string]kitwebhooks.Handler{
			"item_updated": itemUpdated,
		},
	}}
}

func resolveExample(ctx context.Context, tx pgx.Tx, ev kitwebhooks.Event) (int64, error) {
	var body struct {
		Account string `json:"account"`
	}
	if err := kitwebhooks.DecodeJSON(ev.Payload, &body); err != nil {
		return 0, kitwebhooks.Fail("bad_payload", "the payload is not valid JSON", err)
	}
	var tenantID int64
	// spinup:tenant-scope resolver: the account ID of the vendor finds the tenant
	err := tx.QueryRow(ctx, "SELECT tenant_id FROM example_accounts WHERE vendor_account = $1", body.Account).Scan(&tenantID)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, kitwebhooks.ErrUnresolved
	}
	return tenantID, err
}
```

The API and the worker build the module from the same function. So the two processes cannot have different lists.

The resolver finds the tenant of the event from its payload. It runs in the job, not in the request.

- It returns the tenant ID for an event of a tenant.
- It returns 0 and no error for an event that belongs to no tenant.
- It returns `kitwebhooks.ErrUnresolved` when the event names an object that the app does not know.

The tenant never comes from a guess, so each binding needs a resolver.
An app with one event stream for the whole account writes a resolver that returns 0.
In the sqlc files of your app, mark the query of a resolver with `-- spinup:tenant-scope resolver: <reason>`.
See [the check tenant-filter](../reference/doctor-checks.md#tenant-filter).

An event type with no handler and no `Default` handler gets the status `ignored`. No job runs for it.
Set `MaxBody` on a binding when its vendor sends a body larger than the limit of the module.

## Write a handler

A handler works one event. It writes with `tx`. The commit of `tx` also marks the event as `done`.
So the writes of the handler commit exactly one time.
Each query of a handler has the tenant predicate with `ev.TenantID`.

Events of one source can run in an order that is not the order of arrival.
A retry, a replay, or two workers can change the order. A handler must accept that.
Write the row with an upsert, and never replace a later state with an earlier one:

```go
func itemUpdated(ctx context.Context, tx pgx.Tx, ev kitwebhooks.Event) error {
	var body struct {
		Item      string    `json:"item"`
		Status    string    `json:"status"`
		UpdatedAt time.Time `json:"updated_at"`
	}
	if err := kitwebhooks.DecodeJSON(ev.Payload, &body); err != nil {
		return kitwebhooks.Fail("bad_payload", "the payload is not valid JSON", err)
	}
	_, err := tx.Exec(ctx, `
INSERT INTO example_items (tenant_id, vendor_id, status, updated_at)
VALUES ($1, $2, $3, $4)
ON CONFLICT (tenant_id, vendor_id) DO UPDATE
SET status = EXCLUDED.status, updated_at = EXCLUDED.updated_at
WHERE example_items.updated_at < EXCLUDED.updated_at`,
		ev.TenantID, body.Item, body.Status, body.UpdatedAt)
	return err
}
```

The `WHERE` clause keeps the later state when an earlier event runs last.
The time comes from the payload of the vendor, not from the time of arrival.

A handler that calls an outside service can repeat that call after a failure.
Only the database writes are in the transaction.
The context of the handler holds the audit actor `job` `webhooks_process`. A write to an audited table gets this actor.

## Errors and Fail

When the resolver or the handler fails, the transaction rolls back.
With a try left, the event stays `pending` and the job runs again with the backoff of `kit/jobs`.
The default is 8 tries, which is about 80 minutes.
With no try left, the status is `failed`.

The module stores a code and a short text for the error. It never stores the text of a Go error.
The text of an error can hold a secret or a part of the payload, and the row stays longer than the payload.
Use `kitwebhooks.Fail` to store a reason of your own:

```go
return kitwebhooks.Fail("item_locked", "the item is locked", err)
```

The code matches `^[a-z][a-z0-9_]{0,63}$`. The module cuts the text to 200 bytes.
The module never stores and never logs the text of the cause. `errors.Is` and `errors.As` still reach it.
Put no secret and no part of the payload in the code or in the text.

| Code | When |
| --- | --- |
| `meta_error` | The source could not read the type or the key. |
| `resolver_error` | The resolver returned an error that is not from `Fail`. |
| `handler_error` | The handler returned an error that is not from `Fail`. |
| `panic` | The resolver or the handler panicked. |
| `unresolved` | The resolver returned `ErrUnresolved`. |
| `job_lost` | The job of the event is gone. See [A lost job](#a-lost-job). |
| the code of `Fail` | The resolver or the handler returned an error from `Fail`. |

A code of `Fail` that does not match the pattern becomes `resolver_error` or `handler_error`.
`ErrUnresolved` sets the status `unresolved` at once, with no retry. A new try cannot find an object that the app does not hold.
Replay the event after the object exists.

## The states of an event

| Status | Meaning | Next |
| --- | --- | --- |
| `pending` | A job is queued or runs. | `done`, `failed`, `unresolved` |
| `done` | The handler committed. | `pending` only by a forced replay |
| `failed` | The last try failed, the event had no readable type, or its job was lost. | `pending` by a replay |
| `unresolved` | The resolver returned `ErrUnresolved`. | `pending` by a replay |
| `ignored` | The type has no handler. | `pending` by a replay, when a handler exists now |

## Payload retention

The worker removes old payloads one time each hour.
After `WEBHOOKS_RETENTION_DAYS` days (30 by default), counted from the arrival, it sets the payload of each event in a terminal status to `NULL`.
The terminal statuses are `done`, `ignored`, `failed`, and `unresolved`. A `pending` event keeps its payload.
A payload can hold personal data, and the tables of your app are the system of record.

The row stays: the source, the key, the type, the tenant, the status, the tries, the error, and the times.
The module needs the key to refuse a copy of the event that the vendor sends later.

An event with no payload cannot run again. A replay refuses it.
So an operator has the retention time to replay a `failed` or an `unresolved` event.
The value `0` keeps each payload.

## A lost job

An event can stay `pending` with no job.
For example, the process stops in the last try, and the job queue then discards the job.
Each hour, the worker finds each `pending` event that was queued more than 24 hours ago.
It sets the status `failed` with the code `job_lost`.
Replay the event to run it again.

## Test a binding

The package `kit/x/webhooks/webhookstest` gives a test source and helpers.

| Helper | What it does |
| --- | --- |
| `webhookstest.Source(name, secret)` | A source with an HMAC-SHA256 signature over the body in the header `X-Test-Signature`. The body is JSON with the fields `type` and `id`. The key is the `id`. |
| `webhookstest.Sign(secret, body)` | The header value for the body. |
| `webhookstest.Post(t, h, source, secret, body)` | Sends a signed body to `h` on the route of the source, and returns the answer. |
| `webhookstest.Run(t, m)` | Works each pending event of the module with no worker process, and returns the number. |

Use the test source in place of the vendor source, with your own resolver and handler:

```go
func TestItemUpdated(t *testing.T) {
	pool := testkit.DBWithMigrations(t, migrations.FS, testkit.WithKitMigrations(kitmigrations.FS))
	hooks, err := kitwebhooks.New(pool, []kitwebhooks.Binding{{
		Source:   webhookstest.Source("example", "test-secret"),
		Resolver: resolveExample,
		Handlers: map[string]kitwebhooks.Handler{"item_updated": itemUpdated},
	}})
	if err != nil {
		t.Fatal(err)
	}
	body := []byte(`{"id":"evt_1","type":"item_updated","account":"acct_1","item":"item_1","status":"open","updated_at":"2026-01-02T03:04:05Z"}`)
	if rec := webhookstest.Post(t, hooks, "example", "test-secret", body); rec.Code != http.StatusNoContent {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	if n := webhookstest.Run(t, hooks); n != 1 {
		t.Fatalf("ran %d events, want 1", n)
	}
}
```

Insert the tenant and the row of `example_accounts` before the post, or the event becomes `unresolved`.
Each payload in a test is synthetic. Do not commit a recorded payload of a vendor.

## The operator view

The page `/admin/webhooks` lists the events, newest first.
It has a filter for the status and the source, and a replay button for each event that can run again.
Only an operator sees the link. The page calls `requireOperator` first.
The Go API checks the operator mark on every admin call.

| Route | Answer |
| --- | --- |
| `GET /api/admin/webhooks` | 200 with `events` and `next_before_id`. Query: `status`, `source`, `tenant_id`, `before_id`, `limit` (default 50, at most 200). |
| `POST /api/admin/webhooks/{id}/replay` | 204. Body: `{"force": false}`. 404 for an unknown ID. 409 for an event that is `pending` or `done` with no `force`, and for an event with no payload. |

One event has `id`, `source`, `type`, `key`, `tenant_id`, `status`, `attempts`, `last_error_code`, `last_error`, `has_payload`, `received_at`, and `processed_at`.
No HTTP route returns a payload. A payload holds the data of a tenant.
Only the `webhooks show --payload` command reads it, and that needs shell access.

## The webhooks command

The app binary has the command `webhooks`. See [the command reference](../reference/app-commands.md#webhooks).

Run the command from the `api/` folder:

<!-- doctest: skip -->
```console
$ cd api
$ go run ./cmd/api webhooks urls
example	https://app.example.com/api/webhooks/example
$ go run ./cmd/api webhooks list --status failed
12	example	item_updated	failed	8	2026-01-02T03:04:05Z
$ go run ./cmd/api webhooks replay 12
replayed 12
```

`webhooks urls` prints the address that each vendor calls. Give this address to the vendor.
A replay runs the handler again with the stored bytes. It does not check the signature again.
The event passed the check when it arrived, and the signature of a vendor has a time window.

## Configuration

| Variable | Default | What it does |
| --- | --- | --- |
| `WEBHOOK_ORIGIN` | see below | The address that a vendor calls, as a scheme and a host with an optional port. |
| `WEBHOOKS_MAX_BODY` | `1048576` | The body limit in bytes of each source with no limit of its own. The range is 1024 to 16777216. |
| `WEBHOOKS_RETENTION_DAYS` | `30` | The age in days at which the worker removes the payload of a finished event. `0` keeps each payload. The range is 0 to 3650. |

A value outside its range stops the start of the API and of the worker.
When `WEBHOOK_ORIGIN` is empty, the origin is `http://localhost:<PORT>` in dev, and `PUBLIC_ORIGIN` in each other environment.
Outside dev, the scheme must be `https`. The value has no path, no query, and no trailing slash.
An origin that fails this check stops the start of the API, the start of the worker, and the app command `webhooks`.
The app commands `migrate`, `jobs-migrate`, and the other app commands do not need the origin, so they still run.
The generated deploy serves the web app and `/api/` on one host, so production needs no value.

`spinup dev` never sets `WEBHOOK_ORIGIN`. To test with a real vendor in dev, start a tunnel of your choice.
Then write the tunnel address into `WEBHOOK_ORIGIN` in the environment of your shell.
For production, put a value in a file of the secrets directory. The config loader reads it there.
See [the configuration reference](../reference/configuration.md#the-webhooks-module).

## Add webhooks to an existing app

An app that exists gets the module by this path:

1. Run `spinup upgrade --plan`, then `spinup upgrade --yes`. The app gets a template version with the pack and a kit version with the package.
2. Run `spinup module add webhooks --yes --non-interactive`, then merge the branch `spinup/module-webhooks`.
   The branch holds the files of the pack. It also brings the wiring into `api/cmd/api/main.go` and `api/cmd/worker/main.go`.
3. Review `api/cmd/api/main.go` and `api/cmd/worker/main.go`. Check that each line of the wiring is present one time.
4. Run `spinup db migrate up`. It applies the kit migration `00019_webhook_events.sql`.
5. Run `spinup doctor`. The check `webhooks-wired` proves the wiring.

<!-- doctest: skip -->
```console
$ spinup upgrade --yes
$ spinup module add webhooks --yes --non-interactive
...
Next: git merge spinup/module-webhooks
$ git merge spinup/module-webhooks
```

Step 3 is a review, not a paste.
If you did not edit a `main.go` file, spinup writes it again from the new template, with the wiring.
If you edited it, spinup does a three-way merge, as in an upgrade. A clean merge adds the wiring next to your edits.
A merge that cannot join the two sides gives a conflict. Then repair only the missing parts by hand.
Also repair by hand when your app keeps its wiring in another file.
`module add` prints the lines as `Next:` steps. They are the reference. Do not paste a line that is already present.
See [Upgrading](../upgrading.md#add-a-new-module-to-an-existing-app).

## Limits

- The module makes no call to a vendor.
- It does not read a form body, and it does not check a signature over a URL.
- The public route limits failed checks through the class `webhook`. Valid signatures use no token.
- A handler that calls an outside service can repeat that call after a failure.
- An event with no payload cannot run again.
- `/admin/webhooks` and the admin routes never show a payload.

## Troubleshooting

| Symptom | Cause | Fix |
| --- | --- | --- |
| The vendor gets 404 | The source has no binding, or the name in the URL differs. | Run `go run ./cmd/api webhooks urls` in `api/`. Give that address to the vendor. |
| The vendor gets 400 | The signature check failed. | Check the signing secret of the source. Check that no proxy changes the body. |
| The vendor gets 413 | The body is over the limit. | Set `MaxBody` on the binding, or `WEBHOOKS_MAX_BODY`. |
| An event stays `pending` | The worker does not run, or it does not call `hooks.Work`. | Run `spinup doctor`, and read the check `webhooks-wired`. |
| An event is `ignored` | Its type has no handler. | Add a handler, then replay the event. |
| A replay fails with no payload | The retention removed the payload. | Raise `WEBHOOKS_RETENTION_DAYS` for the next events. |
| `webhooks-wired` warns | `Bindings` returns no binding. | Add a binding. A new app has none. |

## See also

- [The webhooks command](../reference/app-commands.md#webhooks) and [the configuration](../reference/configuration.md#the-webhooks-module)
- [Doctor checks](../reference/doctor-checks.md#webhooks-wired)
- [Jobs](jobs.md) for the worker and the backoff
- [Testing](testing.md) for `testkit` and the kit migrations
- [Add the webhooks module to an existing app](../commands/module.md#add-the-webhooks-module-to-an-existing-app)
- Design record: [signed webhooks](https://github.com/stopyellingatme/spinup/blob/main/docs/adr/0044-signed-webhooks.md)
