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

## The parts

| Part | Where |
| --- | --- |
| The tables `sms_numbers`, `sms_consent`, `sms_messages`, and `sms_inbound_keys` | the kit migration `api/db/kit/00021_sms.sql` |
| The service `smsSvc` | the sms part of `api/cmd/api/main.go` and of `api/cmd/worker/main.go` |
| The binding of the replies | `smsSvc.Binding(appsms.HandleInbound)` in both `main.go` files |
| Your code for a reply | `HandleInbound` in `api/internal/sms/sms.go` |
| The hourly upkeep job `sms_upkeep` | `smsSvc.Work(w)` in `api/cmd/worker/main.go` |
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

Each sender number belongs to one tenant. The kit buys no number. Get the numbers in the console of the vendor.

| Call | What it does |
| --- | --- |
| `SetNumber(ctx, q, tenantID, number)` | Gives a number to the tenant. A number of another tenant fails. |
| `RemoveNumber(ctx, q, tenantID, number)` | Ends the allocation. |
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

## The variables

| Variable | Secret | Default | What it does |
| --- | --- | --- | --- |
| `TWILIO_ACCOUNT_SID` | no | none | The account ID at the vendor. |
| `TWILIO_AUTH_TOKEN` | yes | none | The token for each send and for the signature check of each reply. |
| `TWILIO_API_BASE` | no | empty | The base URL of a fake. Empty means the real API. A value in production stops the start. |
| `SMS_VENDOR_STORAGE` | no | none. With no value no text goes out. | `keep` or `remove`. |
| `SMS_MAX_PER_DAY` | no | `100` | The send limit of each tenant for 24 hours. The range is 1 to 100000. |
| `SMS_RETENTION_DAYS` | no | `30` | The age at which the worker removes the body and the number of a finished text. `0` keeps them. The range is 0 to 3650. |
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
9. Run `spinup db migrate up`. It applies the kit migration `00021_sms.sql`.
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
