---
title: Texts
parent: Build your app
nav_order: 28
---

# Texts

The `sms` module lets your app send a text to a person and read the replies of that person.
A text goes out only when the person gave consent in the tenant, and a `STOP` closes the number at once.
The kit keeps a consent ledger for each tenant. The ledger is the proof of each consent.
The adapter is Twilio. The package `kit/x/sms` holds no vendor word, so a later adapter can replace it.

The module covers a text with words.
It covers no picture, no group text, and no short code setup.

The service confirms each inbound text against the message record at the vendor before it uses the fields.
A missing message or a mismatch causes a permanent refusal.
A network failure, a 429 response, or a 5xx response causes a retry.
Confirmation adds a read before resolution and another before the handler.
Only a body with one word can change consent through a keyword.

## The parts

| Part | Where |
| --- | --- |
| The tables `sms_numbers`, `sms_consent`, `sms_messages`, and `sms_inbound_keys` | the kit migration `api/db/kit/00021_sms.sql` |
| The table `sms_number_orders` | the kit migration `api/db/kit/00022_sms_number_orders.sql` |
| The number side of the adapter and the address of the replies | `kitsms.WithNumbers` and `smsSvc.UseInboundURL` in both `main.go` files |
| The service `smsSvc` | the sms part of `api/cmd/api/main.go` and of `api/cmd/worker/main.go` |
| The binding of the replies | `smsSvc.Binding(appsms.HandleInbound)` in both `main.go` files |
| Your code for a reply | `HandleInbound` in `api/internal/sms/sms.go` |
| The hourly upkeep job `sms_upkeep` and the settle job `sms.settle_orders` | `smsSvc.Work(w)` in `api/cmd/worker/main.go` |
| The app command `sms` | `app.WithCommand("sms", smsSvc.Command())` in `api/cmd/api/main.go` |

The module needs `auth`, `jobs`, and [`webhooks`](webhooks.md).
A reply of a person arrives as a signed webhook event on the source `twilio_sms`.

## Send a text from a job

Send each text from a job of the worker, not from a request handler.
The job gives you retries, and the key of the text makes a retry safe.

First, pass the service to your jobs through `Deps`. Add a field in `api/internal/jobs/deps.go`:

```go
SMS *kitsms.Service
```

Then set it in `api/cmd/worker/main.go`. Move the line `jobsapp.Register` below `smsSvc.Work(w)`, because the service must exist first:

```go
jobsapp.Register(w, jobsapp.Deps{DB: pool, SMS: smsSvc})
```

The job works for one tenant, as in [Jobs for a tenant](jobs.md#jobs-for-a-tenant):

```go
type NotifyReadyArgs struct {
    TenantID int64 `json:"tenant_id"`
    OrderID  int64 `json:"order_id"`
}

func (NotifyReadyArgs) Kind() string    { return "notify_ready" }
func (a NotifyReadyArgs) Tenant() int64 { return a.TenantID }

func NotifyReady(d Deps) func(ctx context.Context, tenantID int64, job jobs.Job[NotifyReadyArgs]) error {
    return func(ctx context.Context, tenantID int64, job jobs.Job[NotifyReadyArgs]) error {
        var to string
        err := d.DB.QueryRow(ctx, `SELECT phone FROM orders WHERE tenant_id = $1 AND id = $2`,
            tenantID, job.Args.OrderID).Scan(&to)
        if err != nil {
            return err
        }
        numbers, err := d.SMS.Numbers(ctx, d.DB, tenantID)
        if err != nil {
            return err
        }
        if len(numbers) == 0 {
            return jobs.Cancel(errors.New("notify_ready: the tenant has no sender number"))
        }
        _, err = d.SMS.Send(ctx, tenantID, kitsms.Message{
            To:   to,
            From: numbers[0],
            Body: "Your order is ready.",
            Key:  fmt.Sprintf("order-ready:%d", job.Args.OrderID),
        })
        if kitsms.Final(err) {
            return jobs.Cancel(err)
        }
        return err
    }
}
```

The table `orders` is a table of your app with a `tenant_id` column.
The job arguments hold the ID of the row, not the number of the person. The jobs table is not a place for personal data.

### The key

The key names one logical text of a tenant.
Each try of the job uses the same key, so the kit gives the text to the vendor at most one time.
Build the key from the ID of the thing that the text is about, for example `order-ready:<order id>`.
The key holds 1 to 200 bytes and no personal data.
A key that an earlier text to another number used gives `ErrKeyReuse`.

### The four results

`Send` returns one of four kinds of result:

| Result | What it means | What the job does |
| --- | --- | --- |
| A `Result` and a nil error | The vendor accepted the text. `Duplicate` is true when an earlier call with the same key sent it. | Returns nil. |
| `ErrNoConsent`, `ErrRejected`, `ErrKeyReuse`, `ErrFrom`, or an error of the message check | A new try with the same key gives the same error. | Ends with `jobs.Cancel`. |
| `ErrUnknownOutcome` | The request left, and no answer says what the vendor did. The kit never sends the text again under this key. | Ends with `jobs.Cancel`. An operator reads `sms list --status unknown`. |
| `ErrNotSent`, `ErrInProgress`, `ErrLimit`, or `ErrNotConfigured` | A later try can succeed. | Returns the error, and the worker tries again later. |

`kitsms.Final(err)` is true for each error of the second and the third rows.
A send with no consent, from a number of another tenant, or over the limit makes no request to the vendor and stores no row.
So the same key decides again on the next call, for example after the person gave consent.

The limit is `SMS_MAX_PER_DAY` texts for each tenant in a moving window of 24 hours.
A `failed` text does not count. The limit guards against a loop in your code. It is not a limit of a billing plan.

### A text with an unknown result

An unknown text is a case for a person.
List each one, with its row ID, its tenant, and its time:

<!-- doctest: skip -->
```console
$ cd api && go run ./cmd/api sms list --status unknown
41 tenant=3 status=unknown code=lost provider_id=- created=2026-12-10T09:00:00Z finished=2026-12-10T09:02:00Z pruned=-
```

Look for the text in the console of the vendor.
Your app can send the text again only under a new key. That is a decision of your app.

## Record the consent

A text goes out only when the state of the number in the tenant is allowed.
A number with no ledger row is not allowed.

| Call | What it does |
| --- | --- |
| `OptIn(ctx, tx, tenantID, number, source, ref)` | Appends an opt-in row. `ref` is required. |
| `OptOut(ctx, tx, tenantID, number, source, ref)` | Appends a stop row. |
| `Consent(ctx, q, tenantID, number)` | Returns the state: `Allowed`, and the kind and the time of the last row that counts. |
| `Ledger(ctx, q, tenantID, number)` | Returns each row of the number. |

`source` names where the consent came from, for example `call` or `form`.
It matches `^[a-z][a-z0-9_]{0,31}$`. The kit keeps two names for itself: `inbound` and `provider`.
`ref` names the proof, for example the ID of the call in which the person agreed.

Call `OptIn` in the transaction that writes the proof row of your app.
Then a consent with no proof, or a proof with no consent, cannot exist.

### An opt-in from a tool call

A voice agent can ask the caller for consent and call a tool of your app, as in [Voice agents](voice.md).
Use the ID of the call as the reference:

```go
func recordConsent(db *pgxpool.Pool, texts *kitsms.Service) voice.Tool {
    return func(ctx context.Context, tenantID int64, call voice.ToolCall) (map[string]any, error) {
        if call.Call.From == "" {
            return map[string]any{"recorded": false}, nil
        }
        tx, err := db.Begin(ctx)
        if err != nil {
            return nil, err
        }
        defer tx.Rollback(ctx)
        if _, err := tx.Exec(ctx, `INSERT INTO consent_calls (tenant_id, call_id) VALUES ($1, $2)
ON CONFLICT (tenant_id, call_id) DO NOTHING`, tenantID, call.Call.ID); err != nil {
            return nil, err
        }
        if err := texts.OptIn(ctx, tx, tenantID, call.Call.From, "call", call.Call.ID); err != nil {
            return nil, err
        }
        return map[string]any{"recorded": true}, tx.Commit(ctx)
    }
}
```

The table `consent_calls` is a table of your app with a unique `(tenant_id, call_id)`.

### The consent rules

- With no row, the answer is no. When the order or the origin of a change is in doubt, the result is no consent. A `stop` never loses.
- One reference names one act of consent. `OptIn` with a source and a reference that the ledger already holds adds no row and returns nil. So a tool call that the vendor sends two times makes one row, and a second copy after a `stop` does not open the number again.
- A new consent of the person is a new act, with a new reference. Never build a reference from the time or from a random value.
- `OptOut` always appends. One more `stop` row can only keep a number closed.
- A `stop` holds for each number of the tenant, not only for the number that got the text.
- Consent in one tenant means nothing in another tenant.
- The kit writes the row of a keyword in its own transaction, before your `HandleInbound` runs. When your handler fails, the event runs again, and the row stays. The next send to that person makes no request.
- A late `START` does not open a number. The time of a reply is the time at which its request reached the app. A `start` is appended only when it arrived after each `stop` of the number. Else the kit logs one line with the code `late_start` and writes no row. When a person sends `STOP` and then `START`, and the `STOP` runs last, the state is `stop`. The person must send `START` again.
- The inserts of one number in one tenant run one after the other, in the order of the commits. `OptIn` and `OptOut` hold a lock on the number until your transaction ends. Keep that transaction short.
- The ledger is append-only in the database. An `UPDATE`, a `TRUNCATE`, or a `DELETE` of a row fails. A row leaves only with the delete of its tenant.

### See the proof

When a person asks why a text came, run the consent command:

<!-- doctest: skip -->
```console
$ cd api && go run ./cmd/api sms consent --tenant 3 --number +15555550123
state: allowed (opt_in at 2026-12-10T09:00:00Z)
1 opt_in source=call ref=call_1 at=2026-12-10T09:00:00Z
```

## The keywords

The kit reads the body of each reply. It removes the spaces at both ends, and it compares the whole text with these words, with no regard to letter case:

| Keyword | Words | Ledger row |
| --- | --- | --- |
| `stop` | `STOP`, `STOPALL`, `UNSUBSCRIBE`, `CANCEL`, `END`, `QUIT`, `REVOKE`, `OPTOUT` | `stop` |
| `start` | `START`, `UNSTOP` | `start`, by the rule of a late `START` |
| `help` | `HELP`, `INFO` | `help`. It does not change the state. |

A text with a keyword and more words is not a keyword.
`YES` is not a start word of the kit. "Yes" is a common answer to a question, and the kit must not read it as a new consent.
Each row of a keyword has the source `inbound` and the message ID of the vendor as the reference.
A second copy of the same reply writes no second row.

What the vendor does by itself, by its default setting:

- It adds a person who sends a stop word to its block list for that sender number. It refuses each later send to that person. The kit then stores a `stop` row with the source `provider`.
- It removes the block for a start word.
- It still passes the reply to your app.
- It answers a stop word, a start word, and a help word with a text of its own.

The kit sends no answer to a keyword. Two answers to one "stop" would be a text after a stop.
The answer texts of the vendor are not verified. Check them in the first test with the real vendor.

## Handle a reply

Edit `HandleInbound` in `api/internal/sms/sms.go`.
It runs in the transaction of the webhook event, after the kit wrote the ledger row of a keyword.
`in.Keyword` names the keyword, or is empty.
Store the reply in a table of your app with the tenant ID.
An error makes the event run again, as in [Write a handler](webhooks.md#write-a-handler).

## The numbers of a tenant

Each sender number belongs to one tenant. Get a number in the console of the vendor and give it with `SetNumber`, or buy it with `BuyNumber`. See [Buy a number for a tenant](#buy-a-number-for-a-tenant).

| Call | What it does |
| --- | --- |
| `SetNumber(ctx, q, tenantID, number)` | Gives a number to the tenant. A number of another tenant fails. A number with a live number order gives `ErrNumberHasOrder`. |
| `RemoveNumber(ctx, q, tenantID, number)` | Ends the allocation. A number with a live number order gives `ErrNumberHasOrder`. |
| `Numbers(ctx, q, tenantID)` | Lists the numbers of the tenant. |

A tenant with no number can send no text and gets no reply.
`Send` refuses a `From` that is not a number of the tenant. So a bug that mixes two tenants cannot send a text of tenant A from the number of tenant B.

Follow these rules when a number goes to a tenant:

1. Call `SetNumber` in your setup flow first.
2. Then give the vendor the address of the replies. See [Give the address to the vendor](#give-the-address-to-the-vendor).

A row of `sms_numbers` is one allocation, and its start is the time of `SetNumber`.
A reply resolves only to the allocation that was active when the reply arrived.
A reply that arrived before `SetNumber` is stored as `unresolved`. It writes no ledger row, and `HandleInbound` does not run. A replay gives the same result.

When a number moves to a second tenant, it gets a new allocation with a new start.
A reply that the first tenant got is no consent for the second tenant.
The table `sms_inbound_keys` keeps the message ID of each reply for ever. A copy of an old signed reply is then `unresolved`, also after the removal of the first tenant.

## Buy a number for a tenant

`BuyNumber` buys a sender number at the vendor and gives it to a tenant in one call.
Use it when your tenants sign up by themselves and need a number in the setup flow.
A purchase costs money each month. So the kit guards it with a key, and no retry of the kit buys a number.

### Register the number with the carriers

A number that the kit buys is not registered with the carriers.
The purchase does not do that work, and the kit does not do it.
Until you register the number, the vendor can block its texts.
Do the registration in the console of the vendor before the first text to a person.

### The guard

`BuyNumber` returns `ErrPurchaseRefused`, and it makes no order and sends no request, in each of these cases:

- The service has no number provider. The generated programs pass `kitsms.WithNumbers(smsProvider)` when the adapter exists.
- The service has no address for the replies. The generated programs call `smsSvc.UseInboundURL` with the address that `webhooks urls` prints, after they built the webhooks module. If that fails, they log one warning, and each purchase is refused.
- The adapter does not allow a purchase in this process.

The adapter allows a purchase only for these destinations:

| Destination of the adapter | Environment | Purchase |
| --- | --- | --- |
| The transport of a test | each value | allowed |
| A fake on a loopback host, for example under `SPINUP_DEV_FAKES` | each value except `production` | allowed |
| The real API, with no value of `TWILIO_API_BASE` | `production` | allowed |
| Each other case | each value | refused |

So a dev machine with real credentials buys no number. A refused purchase uses up no key, and the same key can buy in production later.

The generated deploy sets `SPINUP_ENV=production` for staging also.
So a staging host with real credentials can buy a number.
Give staging no credentials of the vendor, or give it an account of its own.

`SMS_MAX_NUMBERS` is the maximum number of live orders of one tenant. The default is `1`.
A call over the maximum fails with a `Try:` line and sends no request.
The maximum limits the cost of a bug that makes a new key in a loop.

### Where the key comes from

The key is the idempotency key of your app: 1 to 200 bytes of printable ASCII.
One key of a tenant makes at most one purchase request, for ever.
A second call with the key returns the state of the order. It never sends the purchase again.

Take the key from a row of your app that exists before the call.
An example is the setup row of the tenant with a counter that a person increases with a button.
Then a job that runs again sends the same key, and a new click of the person makes a new key.

```go
func buyNumber(ctx context.Context, db *pgxpool.Pool, texts *kitsms.Service, tenantID int64, number string) (kitsms.NumberOrder, error) {
    var attempt int
    err := db.QueryRow(ctx, `SELECT number_attempt FROM tenant_setup WHERE tenant_id = $1`, tenantID).Scan(&attempt)
    if err != nil {
        return kitsms.NumberOrder{}, err
    }
    return texts.BuyNumber(ctx, tenantID, number, fmt.Sprintf("setup-number:%d", attempt))
}
```

The table `tenant_setup` is a table of your app with a `tenant_id` column.
The person picks `number` from the result of `SearchNumbers`:

```go
found, err := texts.SearchNumbers(ctx, tenantID, kitsms.NumberSearch{Country: "US", AreaCode: "201", Limit: 5})
```

The same key with another number gives `ErrOrderKeyReused`.
A number that a tenant holds, or that another live order holds, gives an error with a `Try:` line.

### The states of an order

`BuyNumber` returns a nil error and the order for each state. Read `Status`.
An error means that the kit could not make or read the order: a bad value, the guard, or the database.

| Status | What it means | What the app shows |
| --- | --- | --- |
| `started` | The order exists, and no result is stored yet. | "The purchase runs." Call `BuyNumber` with the same key again later. |
| `bought` | The tenant has the number. `sms_numbers` holds it. | The number, ready for texts after the registration. |
| `failed` | No purchase. The vendor refused, the kit sent no request, or an operator closed the order. `Code` says which. | "No number was bought." A new try needs a new key, and that is a decision of a person. |
| `unknown` | A request left, and no answer proves what the vendor did. | "The purchase is checked." Do not offer a new purchase. |
| `releasing` | A release started. The tenant has no number. | "The number is released." |
| `released` | The number is back at the vendor. | Nothing, or the history of the tenant. |

A `failed` order uses up its key. A key that could buy again after a failure would let a retry loop buy with no person in it.
A number that the account has already gives `failed` with the code `already_owned`, and the kit sends no purchase.

An `unknown` order keeps the reservation of the tenant.
It counts as a live order for `SMS_MAX_NUMBERS`, and no other order can take its number.
It never becomes `failed` by itself, because the vendor can finish the work after the client stopped its wait.
A call of `BuyNumber` with the same key reads the number at the vendor, and the worker does the same each 15 minutes.
When the account has the number with the tag and the address of the order, the order becomes `bought`.

When an `unknown` order is older than 1 hour, the worker logs one error line with the order ID. It logs the line again after 24 hours.
Check the number in the console of the vendor, then close the order:

<!-- doctest: skip -->
```console
$ cd api && go run ./cmd/api sms numbers fail 7
order 7: failed (closed_by_operator)
```

With no flag, the command closes the order only when the account does not have the number.
With `--owned`, it closes the order only when the account has the number. With that flag you state that a person takes care of the number: release it in the console of the vendor, or give it to a tenant with `SetNumber`.
The command refuses an order that is not `unknown`, and an order that is younger than 1 hour.

`SetNumber` and `RemoveNumber` refuse a number with a live order, and return `ErrNumberHasOrder`.
`SetNumber` by the tenant that holds the bought number is a success with no write.
Only `ReleaseNumber` ends the allocation of a bought number.

The allocation of a bought number starts at the time of the order, because a reply can arrive before `BuyNumber` returns.
A reply that arrived before the kit stored the allocation is stored as `unresolved`.
The kit does not replay it by itself. After the order is `bought`, find the event and replay it:

<!-- doctest: skip -->
```console
$ cd api && go run ./cmd/api webhooks list --status unresolved --source twilio_sms
$ go run ./cmd/api webhooks replay 12
replayed 12
```

The replay resolves the reply to the tenant of the order.

### Release a number

`ReleaseNumber(ctx, tenantID, number)` gives a bought number back to the vendor and removes it from the tenant.
A release cannot be undone. The vendor can give the number to another customer.
Ask the person before the call.

`ReleaseNumber` works only for a number that the kit bought.
For a number of `SetNumber`, call `RemoveNumber`, and release the number in the console of the vendor.
When the call to the vendor fails, the order stays `releasing`. A new call, or the worker, finishes the release.

A tenant with a number order cannot be deleted before `ReleaseTenantNumbers` released its numbers and deleted its orders.

A bought number can also take calls through a voice vendor. `RouteCalls(ctx, tenantID, number)` sends each call of the number to the phone trunk of `TWILIO_TRUNK_SID`.
The release of such a number then needs a function of `BeforeRelease` that removes the number at the voice vendor first.
See [One number for calls and texts](voice.md#one-number-for-calls-and-texts) for the trunk, the order of the calls, and the lines for both programs.

### Dev with the fiction numbers

In dev, the fake answers a search with five numbers of the range for fiction.
For the area code `201` they are `+12015550100` to `+12015550104`. With no area code the area code is `555`.
A purchase at the fake makes a sender number with the address of the replies, so a `STOP` to it reaches the ledger.
No dev run and no test buys a number at the real vendor.

<!-- doctest: skip -->
```console
$ curl -s -X POST http://127.0.0.1:8089/twilio/_fake/inbound -d '{"from": "+15555550123", "to": "+12015550100", "body": "STOP"}'
$ cd api && go run ./cmd/api sms numbers
1 tenant=3 number=+12015550100 status=bought code=- provider_id=PN00000000000000000000000000000001 calls_routed=- created=2026-12-10T09:00:00Z updated=2026-12-10T09:00:01Z
```

## Give the address to the vendor

Print the address of the replies:

<!-- doctest: skip -->
```console
$ cd api && go run ./cmd/api webhooks urls
twilio_sms	https://app.example.com/api/webhooks/twilio_sms
```

Copy the printed line into the setting of each number at the vendor.
Add no slash and no query. The signature covers that exact text.
Set the method of the address to `POST`. The public route takes only `POST`.

## The storage policy

`SMS_VENDOR_STORAGE` has no default. With no value no text goes out, and `Send` returns `ErrNotConfigured`.
The vendor keeps the body and both numbers of each text in its own log, by its own rule. Choose what happens to the body of a sent text:

| Value | What the kit does |
| --- | --- |
| `keep` | Nothing at the vendor. The vendor keeps each text by its own rule. |
| `remove` | When the kit prunes its own copy of a text, it also removes the body of the text at the vendor. |

With `remove`, the hourly upkeep makes at most 500 such calls in one run. A failed call stays for the next run.

The policy does not cover these, in both modes:

- the numbers of a text at the vendor
- each reply of a person at the vendor

For those, the vendor documents a call that removes the body of one message: `POST /2010-04-01/Accounts/<account SID>/Messages/<message SID>.json` with an empty `Body`. You can make it by hand.
The message resource of the vendor also lists two send parameters that keep a body or a number out of its log. What an account needs for them is not verified.

### The retention

The upkeep job removes the body and the number of each finished text after `SMS_RETENTION_DAYS`.
It keeps the row: the tenant, the key, the status, the code, the provider ID, and the times.
The key must stay, so a later call with the key of a pruned text makes no request.
`0` keeps the body and the number.
The upkeep also gives the status `unknown` with the code `lost` to each `sending` row that is older than 2 minutes.

### Where personal data is stored

| Place | Holds | How long | Tenant removal |
| --- | --- | --- | --- |
| `sms_consent` | The number of the person | For the life of the tenant. The ledger has no prune. | The foreign key deletes the rows. |
| `sms_messages` | The number of the person and the body | `SMS_RETENTION_DAYS`. Then both are `NULL`. | The foreign key deletes the rows. |
| `sms_numbers` | The number of the tenant | Until `RemoveNumber` | The foreign key deletes the rows. |
| `sms_inbound_keys` | The message ID of the vendor and the ID of the event. No number, no body, and no tenant. | No end | The rows stay. |
| `webhook_events.payload` of the source | The number of the person and the body of a reply | `WEBHOOKS_RETENTION_DAYS`. Then `NULL`. | The foreign key deletes the rows. |
| `webhook_events.event_key` of the source | The message ID of the vendor. No number and no body. | With the row | The same |
| A log line, an error text, a trace span, an audit event | Nothing | | |
| The vendor | The body and both numbers of each text | The rule of the vendor, and the storage policy for the body of a sent text | `PurgeTenant` |
| `sms_number_orders` | The sender number of the tenant, the ID of the number at the vendor, and the order key | For the life of the tenant. An order row has no prune. | `ReleaseTenantNumbers` releases and deletes. The foreign key blocks a delete with no call. |
| The vendor | The number in the account of the owner | Until a release | `ReleaseTenantNumbers` |

## The variables

| Variable | Secret | Default | What it does |
| --- | --- | --- | --- |
| `TWILIO_ACCOUNT_SID` | no | none | The account ID at the vendor. |
| `TWILIO_AUTH_TOKEN` | yes | none | The token for each send and for the signature check of each reply. |
| `TWILIO_API_BASE` | no | empty | The base URL of a fake. Empty means the real API. A value in production stops the start. |
| `TWILIO_TRUNK_SID` | no | empty | The ID of the phone trunk at the vendor. `RouteCalls` sends the calls of a bought number to it. Empty means no trunk: `RouteCalls` returns `ErrCallsNotConfigured`. A value that is not 1 to 64 letters and digits stops the start. |
| `SMS_VENDOR_STORAGE` | no | none. With no value no text goes out. | `keep` or `remove`. |
| `SMS_MAX_PER_DAY` | no | `100` | The send limit of each tenant for 24 hours. The range is 1 to 100000. |
| `SMS_RETENTION_DAYS` | no | `30` | The age at which the worker removes the body and the number of a finished text. `0` keeps them. The range is 0 to 3650. |
| `SMS_MAX_NUMBERS` | no | `1` | The maximum number of live number orders of one tenant. The range is 1 to 100. |
| `WEBHOOK_ORIGIN` | no | see [Signed webhooks](webhooks.md#configuration) | The origin of the address that the vendor signs. |
| `SPINUP_DEV_FAKES` | no | none | The address of the dev server for fakes. Read only in dev. |

A value outside its range stops the start of the API and of the worker.
An account SID with no token is an error, and a token with no account SID is an error.
With neither, the app starts, logs one warning, and sends no text.
On a VM, set the token with `spinup secrets`. In dev, use `.env`.
Until the deploy can pass a plain variable, put a production value of each other name into a file of the secrets directory.
One auth token signs each reply of the account. The tenant comes from the number that got the reply.
See [the configuration reference](../reference/configuration.md#texts).

## Dev with the fake

The package `kit/x/sms/twilio/twiliofake` is a fake of the vendor.
Add it to the list of `api/cmd/fakes/main.go`, as in [Vendor fakes in dev](vendor-fakes.md):

```go
devfakes.Fake{Name: "twilio", Handler: twiliofake.New(twiliofake.Options{}).Handler()},
```

In dev, with no credential and with `SPINUP_DEV_FAKES` set, the adapter uses the fake under `<SPINUP_DEV_FAKES>/twilio`.
The fake has three routes that the vendor does not have:

| Route | Body | What it does |
| --- | --- | --- |
| `POST /twilio/_fake/numbers` | `{"number": "+15555550100", "url": "<address of the replies>"}` | Makes a sender number. The URL gets the replies to it. |
| `POST /twilio/_fake/inbound` | `from`, `to`, `body`, and the optional `opt_out_type` | Sends one signed reply of a person to the address of the number. It answers with the `message_sid`. |
| `GET /twilio/_fake/messages` | none | Lists the texts that the fake accepted. |

<!-- doctest: skip -->
```console
$ curl -s -X POST http://127.0.0.1:8089/twilio/_fake/numbers -d '{"number": "+15555550100", "url": "http://localhost:8080/api/webhooks/twilio_sms"}'
$ curl -s -X POST http://127.0.0.1:8089/twilio/_fake/inbound -d '{"from": "+15555550123", "to": "+15555550100", "body": "STOP"}'
$ curl -s http://127.0.0.1:8089/twilio/_fake/messages
```

Use the address that `webhooks urls` prints in dev.
Call `SetNumber` for `+15555550100` in a tenant before the first reply.
The fake applies the keyword rule of the vendor: after a `STOP`, a send to that person answers 400 with the code 21610.
A fake forgets its objects when it stops.

## Test with smstest

The package `kit/x/sms/smstest` has a sender that records each request and returns a result that the test set.
It needs no network:

```go
func TestNotifyReadyNoConsent(t *testing.T) {
    pool := testkit.DBWithMigrations(t, migrations.FS, testkit.WithKitMigrations(kitmigrations.FS))
    sender := smstest.NewSender()
    svc, err := kitsms.New(pool, sender, kitsms.WithVendorStorage(kitsms.KeepAtVendor))
    if err != nil {
        t.Fatal(err)
    }
    ctx := t.Context()
    tenantID := int64(1) // Insert a tenant first, as in your other tests.
    if err := svc.SetNumber(ctx, pool, tenantID, "+15555550100"); err != nil {
        t.Fatal(err)
    }
    _, err = svc.Send(ctx, tenantID, kitsms.Message{
        To: "+15555550123", From: "+15555550100", Body: "Your order is ready.", Key: "order-ready:1",
    })
    if !errors.Is(err, kitsms.ErrNoConsent) || len(sender.Requests()) != 0 {
        t.Fatalf("Send = %v with %d requests, want ErrNoConsent and none", err, len(sender.Requests()))
    }
}
```

`sender.SetNext(providerID, err)` programs the next result, for example `&kitsms.SendError{Outcome: kitsms.Rejected, Code: "bad_number"}`.
`smstest.NewReceiver(source, secret)` and `smstest.Payload(in)` drive a reply through a webhooks module with `webhookstest`.
Each number in a test is from the range for fiction, for example `+15555550100`.

## The sms command

Run the app command in `api/`:

| Command | Output |
| --- | --- |
| `sms list [--tenant <id>] [--status <status>] [--limit <n>]` | One line for each text, newest first. It never prints a number or a body. The default limit is 50. |
| `sms consent --tenant <id> --number <number>` | The state, and each ledger row of the number. |
| `sms prune --before <duration>` | `pruned <n> texts` |
| `sms numbers [--tenant <id>]` | One line for each number order, newest first. It never prints a key. |
| `sms numbers fail <order id> [--owned]` | Closes an `unknown` order as `failed`, or prints why it did not. |

See [App commands](../reference/app-commands.md#sms).

## Limits

- The vendor documents no idempotency value for a send. So a request whose answer was lost was sent or was not sent, and no call of the kit can tell which. The kit marks the text `unknown` and never sends it again under that key. A second text to a person who got the first one is the worse error.
- `sent` means that the vendor accepted the text. It does not mean that the phone got it. The adapter asks for no delivery state.
- The kit sends no answer to a keyword.
- The send limit is one value for each tenant. A limit from a billing plan is a later step.
- The ledger has no prune by age, and no erase of one number.

## Checklist for the first test with the real vendor

These points are not verified. Check each one with a real account before the first text to a person:

1. Send a reply to a number of the app. Check that the vendor accepts the answer 204 with an empty body of the webhooks module. Do this first.
2. Check the meaning of a 5xx answer of a send.
3. Send `STOP`, `START`, and `HELP`. Note the text and the conditions of each answer that the vendor sends by itself.
4. Check how the vendor signs a form with a name that is present more than one time.
5. Check whether the vendor documents an idempotency value for a send.
6. Check how long the vendor keeps a text, and what the account needs for the two send parameters that keep a body or a number out of its log.
7. If a number is also bound to a voice vendor by a phone trunk, check that it still sends and gets texts through this API.
8. Check whether a reply holds a time field, and whether the vendor sends a reply again after a failure.

## Add texts to an existing app

`sms` needs `auth`, `jobs`, and `webhooks`.

1. Run `spinup upgrade --plan`, then `spinup upgrade --yes`. The app gets a template version with the pack and a kit version with the package.
2. If the app has no `webhooks` module, run `spinup module add webhooks --yes --non-interactive`, and merge its branch.
3. Run `spinup module add sms --yes --non-interactive`, then merge the branch `spinup/module-sms`. The branch holds the files of the pack and the wiring of both `main.go` files.
4. Review `api/cmd/api/main.go` and `api/cmd/worker/main.go`. Check that each line of the wiring is present one time. Add only what is missing.
5. Set `TWILIO_ACCOUNT_SID` and `TWILIO_AUTH_TOKEN` with `spinup secrets`.
6. Set `SMS_VENDOR_STORAGE` to `keep` or `remove`.
7. Set `WEBHOOK_ORIGIN` when the vendor calls another origin. Give the vendor the address of [Give the address to the vendor](#give-the-address-to-the-vendor).
8. In dev, add the line of the fake to `api/cmd/fakes/main.go`.
9. Run `spinup db migrate up`. It applies the kit migrations `00021_sms.sql` and `00022_sms_number_orders.sql`.
10. Run `spinup doctor`. The check `sms-wired` proves the wiring.
11. Write the code for a reply in `HandleInbound` in `api/internal/sms/sms.go`.

<!-- doctest: skip -->
```console
$ spinup upgrade --yes
$ spinup module add sms --yes --non-interactive
...
Next: git merge spinup/module-sms
$ git merge spinup/module-sms
```

Step 4 is a review, not a paste.
If you did not edit a `main.go`, spinup writes it again from the new template, with the wiring.
If you edited it, spinup does a three-way merge. A merge that cannot join the two sides gives a conflict. Then repair only the missing parts by hand.
`module add` prints the lines as `Next:` steps. They are the reference.

## Troubleshooting

| Symptom | Cause | Fix |
| --- | --- | --- |
| The API logs `sms: TWILIO_ACCOUNT_SID and TWILIO_AUTH_TOKEN are not set` | No credential, and no fake in dev. | Set both variables, or set `SPINUP_DEV_FAKES` in dev. Restart the API and the worker. |
| `Send` returns `ErrNotConfigured` | `SMS_VENDOR_STORAGE` is empty, or no sender exists. | Set `SMS_VENDOR_STORAGE` to `keep` or `remove`. |
| `Send` returns `ErrNoConsent` | The number has no opt-in, or its last row is a `stop`. | Run `sms consent` for the number. Record a new act of consent with `OptIn`. |
| `Send` returns `ErrFrom` | `From` is not a number of the tenant. | Call `SetNumber`, or use a number of `Numbers`. |
| A `STOP` changes nothing | The reply did not reach the app, or it arrived before `SetNumber`. | Run `webhooks list`. Check the address at the vendor and the `sms-wired` check. |
| `sms-wired` fails | A `main.go` has no `Binding` call, or the worker has no `Work` call. | Add the missing lines from the `Next:` steps of `module add sms`. |

## See also

- [Signed webhooks](webhooks.md) for the replies
- [Background jobs](jobs.md) for the send job
- [Vendor fakes in dev](vendor-fakes.md) for the fakes program
- [Doctor checks](../reference/doctor-checks.md#sms-wired) and [the configuration](../reference/configuration.md#texts)
- [Add the sms module to an existing app](../commands/module.md#add-the-sms-module-to-an-existing-app)
- Design record: [texts](https://github.com/stopyellingatme/spinup/blob/main/docs/adr/0050-texts.md)
