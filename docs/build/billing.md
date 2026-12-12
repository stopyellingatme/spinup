---
title: Billing with Stripe
parent: Build your app
nav_order: 20
---

# Billing with Stripe

The `billing` module sells subscriptions with Stripe. A user picks a plan on the page `/pricing`, and pays on the Stripe Checkout page.
The tenant (the team) is the billing customer. A plan belongs to the tenant, and each member of the tenant gets its features.
A plan opens features in the API and the web app. A plan can also set the [apikeys](api-keys.md) plan of the tenant.
With the apikeys module, the module sends the API key calls of each tenant to a Stripe meter, so you can bill for usage.
The module needs the `auth` and `jobs` modules.

```console
$ spinup new todo --module example.com/todo --modules auth,jobs,billing --no-git --non-interactive
...
$ cd todo
$ spinup doctor --quick 2>/dev/null | grep billing-
ok	billing-drift	the generated billing files match [billing] in spinup.toml
ok	billing-wired	billing wiring is present
```

## How billing works

The app never sees card data. Stripe hosts the Checkout page and the Customer Portal.

1. An admin of the tenant clicks Subscribe on `/pricing`. The API makes a Stripe customer for the tenant and a Checkout session.
2. The admin pays on the Stripe page. Stripe sends the admin back to `/settings/billing?session_id=...`.
3. Stripe sends a webhook event to `POST /api/billing/webhook`. The API checks the signature, records the event ID, and queues a sync job.
4. The worker runs the job. The job reads the subscriptions of the customer from Stripe and writes the plan of the tenant.
5. The page `/settings/billing` also runs the sync for its `session_id`. So the admin sees the new plan, even when the webhook is late.

The sync always reads the current state from Stripe. It never trusts the event payload. Thus the order of the events does not matter, and a repeated event does nothing.
The billing entity is the tenant. Each tenant has zero or one Stripe customer.
The Stripe customer gets the tenant name, and its metadata `tenant_id` holds the tenant ID.
The active tenant of the session decides which tenant a request reads and pays for. See [Roles](roles.md) for tenants and memberships.

Only a member with the admin role of `[auth]` can start Checkout, open the Customer Portal, or run the sync of a Checkout session.
The sync of a Checkout session answers 404 unless the reference and the metadata `tenant_id` of the session are both the active tenant ID.
Other members see the plan and its features. The summary field `can_manage` tells the pages which buttons to show.
A plan grants no role. The key `role` of a plan has no effect, and the doctor check `billing-drift` warns about it.

## Enable the module

Add the module to a new app with `--modules auth,jobs,billing`, as the first example shows.
Add `apikeys` to the list to link plans to API key plans and to meter API calls.
To add the module to an existing app, upgrade the app and then add the module. The command makes a branch for you to review.

<!-- doctest: skip -->
```console
$ spinup upgrade --yes
$ spinup module add billing --yes --non-interactive
...
Next: git merge spinup/module-billing
```

The migrations go in `api/db/kit/00010_billing.sql` and `api/db/kit/00017_billing_tenant.sql`, so they do not clash with your own migrations.
The second migration moves the billing rows of each user to the personal tenant of that user. Each Stripe customer stays with its row.
The command prints `Next:` lines for the files that spinup does not overwrite: `api/cmd/api/main.go` and `api/cmd/worker/main.go`.
These are the main edits in `api/cmd/api/main.go`. Put this block after `auth.New`:

```go
var billingEnv struct {
	SecretKey     string `env:"STRIPE_SECRET_KEY"`
	WebhookSecret string `env:"STRIPE_WEBHOOK_SECRET"`
	APIBase       string `env:"STRIPE_API_BASE"`
}
if err := config.Load(&billingEnv); err != nil {
	return err
}
var stripeClient *stripe.Client // nil without a key: the billing routes answer 503
if billingEnv.SecretKey != "" {
	var stripeOptions []stripe.Option
	if billingEnv.APIBase != "" {
		stripeOptions = append(stripeOptions, stripe.WithBaseURL(billingEnv.APIBase))
	}
	stripeClient, err = stripe.New(billingEnv.SecretKey, stripeOptions...)
	if err != nil {
		return err
	}
}
jobsClient, err := jobs.New(pool)
if err != nil {
	return err
}
billingSvc, err := kitbilling.New(pool, appbilling.Config, stripeClient,
	kitbilling.WithJobs(jobsClient),
	kitbilling.WithPublicOrigin(web.PublicOrigin),
	kitbilling.WithWebhookSecrets(billingEnv.WebhookSecret),
	kitbilling.WithLogger(slog.Default()),
	kitbilling.WithAPIKeys(keyStore), // only with the apikeys module
)
if err != nil {
	return err
}
```

Then add these options to `app.New`:

```go
app.WithRoutes(billingSvc.Routes(authn)),
app.WithCommand("billing", billingSvc.Command()),
```

With the apikeys module, also add `apikeys.WithSessionOnly(kitbilling.SessionPrefix)` to the options of `apikeys.NewStore`. An API key then cannot call the billing routes.
The worker builds the same service and calls `billingSvc.Register(w)` before `newWorker` returns. The `Next:` lines print the full worker block.
The production Compose file `deploy/compose.yml` gets the two secret files in the `api` and `worker` services. spinup manages that file, so the upgrade merges the change.
Run `spinup db migrate up` before you start the new binaries. The doctor check `billing-wired` finds a missing line.

## Declare plans

Plans are an array of tables in `spinup.toml`. The order is the rank: the first plan is the lowest.

```toml
[billing]
default_plan = "free"
trial_days = 0
automatic_tax = false
allow_promotion_codes = false
meters = ["report_pages"]

[[billing.plans]]
name = "free"
features = ["basic"]
apikeys_plan = "free"

[[billing.plans]]
name = "pro"
prices = ["pro_monthly", "pro_yearly", "pro_overage"]
features = ["basic", "export"]
apikeys_plan = "pro"
meter = "api_calls"
setup_price = "pro_setup"
```

| Key | Default | What it does |
| --- | --- | --- |
| `default_plan` | `free` | The plan of a tenant with no live subscription. It has no prices and no meter. |
| `trial_days` | `0` | The trial of a new subscription, from 0 to 730 days. 0 means no trial. |
| `automatic_tax` | `false` | Turns on Stripe Tax in Checkout. |
| `allow_promotion_codes` | `false` | Shows the promotion code field in Checkout. |
| `meters` | none | Up to 16 event names of Stripe meters for the use that the app records. A name is not the `meter` of a plan. See [Bill what a tenant uses](#bill-what-a-tenant-uses). |
| `plans[].name` | none | The plan name. It matches `^[a-z][a-z0-9_]{0,31}$`. |
| `plans[].prices` | none | 1 to 8 Stripe price lookup keys. A key is on one plan only. The default plan has none. |
| `plans[].features` | none | Up to 32 feature names. A feature matches `^[a-z][a-z0-9_]{0,31}$`. |
| `plans[].apikeys_plan` | none | A plan of `[apikeys]`. It needs the apikeys module. |
| `plans[].role` | none | No effect since ADR 0043. The doctor check `billing-drift` warns about it. Remove the key, and guard the route with `Require`. |
| `plans[].meter` | none | The `event_name` of a Stripe meter for the API key calls. It needs the apikeys module. |
| `plans[].setup_price` | none | The lookup key of a one-time price on the first invoice of a tenant. It is not one of `prices`. The default plan has none. See [Bill a one-time item](#bill-a-one-time-item). |

Without a `[billing]` table, the app has one plan, `free`, with no features.
The app has 1 to 16 plans. An unknown key is an error.

Run `spinup g billing` after each change. The command writes `api/internal/billing/billing.gen.go` and `web/src/lib/billing.gen.ts`.
See [generate billing](../commands/generate-billing.md).

```console
$ printf '\n[billing]\ndefault_plan = "free"\n\n[[billing.plans]]\nname = "free"\nfeatures = ["basic"]\n\n[[billing.plans]]\nname = "pro"\nprices = ["pro_monthly", "pro_yearly"]\nfeatures = ["basic", "export"]\n' >> spinup.toml
$ spinup g billing
Created 0, updated 2 files
$ grep -c 'Plan[A-Z]' api/internal/billing/billing.gen.go
2
```

A bad declaration fails with the rule and a `Try:` line, and changes no file.

## Set up Stripe

Do these steps in the Stripe Dashboard. Do them first in test mode.

1. Make a product for each paid plan, for example "Pro".
2. Make a recurring price for each lookup key in `prices`. Set the lookup key of the price to the same value, for example `pro_monthly`.
3. With a `meter`, make a meter with that event name, for example `api_calls`. Add a metered price on that meter to the plan, and declare its lookup key in `prices`. Give it the same interval, interval count, and currency as the licensed price. See [Price roles](#price-roles).
4. Add a webhook endpoint at `https://<your app>/api/billing/webhook` with API version `2026-10-28.endive`. Select these events:
   `checkout.session.completed`, `checkout.session.async_payment_succeeded`, `customer.subscription.created`, `customer.subscription.updated`,
   `customer.subscription.deleted`, `customer.subscription.paused`, `customer.subscription.resumed`, `invoice.paid`, and `invoice.payment_failed`.
5. Turn on the Customer Portal. Choose the plans and prices that a user can change to, and allow a cancel.

Checkout disables Managed Payments by default, even when the Stripe account enables it.
To use the account default, pass `billing.WithManagedPayments()` to `billing.New`.
If the account enables Managed Payments, set an eligible tax code on each product in the Stripe Dashboard.

The API answers 200 to other event types. It stores an event of another type only when a handler of the app reads that type. See [Run code when a payment fails](#run-code-when-a-payment-fails).
Then run the check command from the `api/` folder. It checks the key, each lookup key, the price roles of each plan, each meter, and the webhook secret.

<!-- doctest: skip -->
```console
$ go run ./cmd/api billing check
ok    Stripe key
ok    price pro_monthly (price_1Q..., every 1 month, licensed)
ok    price pro_overage (price_1Q..., every 1 month, metered)
ok    meter api_calls (mtr_test_...)
ok    webhook secret (1 set)
```

A line that starts with `FAIL` names the problem. The command exits with a non-zero status when a check fails.
A line that starts with `warn` names a problem that does not fail the check, for example `warn  plan team: has a metered price but no meter, so no usage is reported`.

## Price roles

Stripe tells the module if a price is licensed or metered. A plan with a `meter` has both:

```toml
[[billing.plans]]
name = "api"
prices = ["api_monthly", "api_calls_overage"]
meter = "api_calls"
```

- The licensed price (`api_monthly`) is the base fee. A user buys the plan through this price.
- The metered price (`api_calls_overage`) bills the usage that the module reports to the meter. A user does not buy it alone.

When a user buys `api_monthly`, Checkout has two line items: `api_monthly` with quantity 1, and `api_calls_overage` with no quantity. The subscription then has both items, and Stripe bills the usage at the end of each period.
The sync reads the plan from the licensed item, so the tenant has one plan.

If the checkout route gets the metered lookup key of a plan that also has a licensed price, it answers 400. Use the licensed lookup key.
A plan whose declared prices are all metered, and all active in Stripe, is a pure usage plan. A user buys it through its metered price, and there is no base fee.
If Stripe does not return a declared licensed price, the route does not treat the plan as a pure usage plan. It answers 503 for the metered key.

Stripe needs one interval and one currency for all items of a subscription.
The route adds only the metered prices that match the licensed price. If a plan has metered prices and none match the licensed price, the route answers 503 with a `Try:` line.
Add a metered price for each interval you sell, for example a yearly one for `pro_yearly`.

`billing check` fails a plan if no metered price matches any licensed price, and warns about each licensed price without a match.
`billing check` fails a plan with a `meter` and no metered price. It warns about a plan with a metered price and no `meter`, because the module then reports no usage.

## Secrets

The API and the worker read two secrets with `kit/config`. The `_FILE` form works, as for every secret.

| Variable | What it holds |
| --- | --- |
| `STRIPE_SECRET_KEY` | The secret key or a restricted key (`sk_...` or `rk_...`). |
| `STRIPE_WEBHOOK_SECRET` | The signing secret of the webhook endpoint (`whsec_...`). During a rotation, give a comma list of the old and the new secret. |
| `STRIPE_API_BASE` | Only for tests. It points the client at a fake Stripe API. |

The API does not start without the two secrets. Commands of the app binary, such as `spinup db migrate`, also need them in the environment.
For production, store them with [secrets](../deploy/secrets.md):

<!-- doctest: skip -->
```console
$ spinup secrets set STRIPE_SECRET_KEY --env production < stripe-key.txt
$ spinup secrets set STRIPE_WEBHOOK_SECRET --env production < stripe-webhook.txt
```

A Stripe error in a log or an answer has the Stripe request ID. It never has the key.

## Work on your computer

Use a test mode key. The Stripe CLI forwards the test events to the dev server, and prints the webhook secret to use.

<!-- doctest: skip -->
```console
$ stripe listen --forward-to localhost:5173/api/billing/webhook
> Ready! Your webhook signing secret is whsec_...
```

Put the key and the printed secret in `.env` as `STRIPE_SECRET_KEY` and `STRIPE_WEBHOOK_SECRET`, and run `spinup dev`.
The `jobs` worker must run, because the worker syncs the plan after each event.

This example makes an account and prints the billing state of its personal tenant. It needs an empty database in `DATABASE_URL`. These commands do not call Stripe, so they need no Stripe secrets. Without `STRIPE_SECRET_KEY`, the API starts, logs a warning, and the billing routes that need Stripe answer 503:

<!-- doctest: requires-env DATABASE_URL -->
```console
$ spinup db migrate up
...
$ cd api
$ printf 'docs password 1\n' | go run ./cmd/api user create --email ada@example.com --role staff --password-stdin
...
$ go run ./cmd/api user list | awk -F '\t' '$1 == "ada@example.com" && $4 == "ada@example.com" { print $3 }' > ada.tenant
...
$ go run ./cmd/api billing status --tenant "$(cat ada.tenant)"
...
customer	none
entitlement	free	status=-	features=basic
```

## The plan of a tenant

The effective plan is the highest-ranked plan of a subscription with the status `active`, `trialing`, or `past_due`.
With no such subscription, the plan is `default_plan`. The statuses `incomplete`, `incomplete_expired`, `unpaid`, `canceled`, and `paused` give no plan.
A subscription gets the plan of its first price whose lookup key a plan declares.

When the plan of a tenant changes, the sync does these things in one transaction:

- It writes the plan and its features to the table `billing_entitlements`.
- With the apikeys module, it sets the apikeys plan of the tenant to `apikeys_plan`, or to the default apikeys plan when the plan has none.
- With the [audit module](../audit.md), it records the event `billing.plan_changed` with the old and the new plan. The event has the tenant.

The sync never changes a role or a membership.

## Gate a feature

In Go, wrap a handler with `Require`. It reads the plan of the active tenant of the request.
A request whose tenant does not have the feature gets 402 with the problem type `plan_required` and the missing feature.
A request without a user or without a tenant gets 401. `Require` reads the plan one time for each request.

```go
app.WithRoutes(func(mux *http.ServeMux) {
	mux.Handle("GET /api/reports/export", billingSvc.Require("export")(exportHandler))
}),
```

```json
{"type":"plan_required","title":"Plan required","status":402,"detail":"Your plan does not include the feature \"export\". Try: upgrade the plan on /pricing.","feature":"export"}
```

Inside a handler, `billingSvc.Has(ctx, "export")` returns the same answer as a boolean.
In Svelte, the root layout loads the billing summary for a signed-in user. Use `hasFeature` from the generated file:

```svelte
<script lang="ts">
	import { hasFeature } from '#lib/billing.gen.js';
	let { data } = $props();
</script>

{#if hasFeature(data.billing, 'export')}
	<a href="/reports/export">Export</a>
{:else}
	<a href="/pricing">Upgrade to export</a>
{/if}
```

The `Feature` type of `billing.gen.ts` lists the declared features, so a wrong name fails `bun --bun run check`.
A gate in the web app only hides a link. Always gate the API route too.

## Bill for API calls

A plan with `meter` reports the API key calls of each tenant to that Stripe meter. The module needs the apikeys module for this.
The worker runs one usage pass every 15 minutes. One pass does this for each tenant on a metered plan that has a Stripe customer:

1. It adds up the calls of all keys of the tenant for each UTC day of the last 30 days.
2. It compares each day with the number that it sent before, and skips a day with no increase.
3. It sends one meter event with the increase. The event identifier is `apikeys:tenant:<tenant id>:<day>:<total>`, so Stripe drops a repeated event.

A day that the pass reported before the move to the tenant keeps the old identifier `apikeys:<user id>:<day>:<total>`. So Stripe does not count a retry of that day two times.
A failed send stops the pass for that tenant. The job then fails, and River tries it again.
Calls that the API has not written to the database yet go in the next pass. See the flush interval in [API keys](api-keys.md#limits-to-know).
To run one pass now, use the command:

<!-- doctest: skip -->
```console
$ go run ./cmd/api billing report-usage
sent 3 meter events
```

Stripe marks Billing Meters "Not Recommended" for new integrations, and points to Metronome. Meters still work. The module sends usage through a `Reporter` interface, so a later reporter can replace the meter.

## Bill a one-time item

A plan can add a one-time item to the first invoice of a tenant, for example a setup fee.
Give the plan the key `setup_price` with the lookup key of a one-time price:

```toml
[[billing.plans]]
name = "pro"
prices = ["pro_monthly"]
setup_price = "pro_setup"
```

In the Stripe Dashboard, make a price with the type `one_time` and the lookup key `pro_setup`. Give it the currency of the prices of the plan.

Only a tenant that never had a subscription pays the item. A tenant that comes back after a cancel does not pay it again.
A tenant that paid the item one time does not pay it again, also when its first Checkout gave no subscription.
The Checkout session of a new tenant holds the item, and its metadata key `setup_price` names the item. Stripe puts the item on the first invoice only.

The page `/pricing` does not show the item. The Stripe Checkout page shows each line before the payment. If you want the text on your own page, write it there.

`billing check` prints one line for each setup price. The check fails when the price is not active, is not `one_time`, or has another currency than a price of the plan:

<!-- doctest: skip -->
```console
$ go run ./cmd/api billing check
...
ok    setup price pro_setup of plan pro (price_1Q..., one_time, usd)
```

A tenant has at most one open Checkout session. A second click on the same price opens the same session.
When a person selects another price, the API ends the first session at Stripe and makes a new one. A session ends after 1 hour.

In a rare case a tenant can pay the item two times, for example when a payment is in progress while the API ends its session.
The kit then writes one error log line with the tenant ID, the two session IDs, and the event ID. The kit makes no refund.
Refund the second payment in the Stripe Dashboard. To run your own code for this case, register a handler with `OnSetupPaidTwice` in `api/internal/billing/hooks.go`.

## Bill what a tenant uses

The app can bill its own use, for example the pages of a report. Declare each meter name in `meters`:

```toml
[billing]
default_plan = "free"
meters = ["report_pages"]
```

In the Stripe Dashboard, make a meter with that event name, and add a metered price on the meter to a plan.
`billing check` checks that each meter exists and is active. It warns about a meter with no metered price in a plan, because Stripe then counts the use and bills nothing.
Included units are a first tier of the price at Stripe, with the amount zero. The kit sends each unit, and Stripe applies the tiers.

Record each use with `RecordUsageTx` in the transaction of the work. The use then exists only when the work commits:

```go
_, err := billingSvc.RecordUsageTx(ctx, tx, kitbilling.Usage{
	TenantID: tenantID,
	Meter:    "report_pages",
	Quantity: pages,
	Key:      fmt.Sprintf("report:%d", reportID),
	At:       report.FinishedAt,
})
```

- Take the key from a row of the app, for example the ID of the report. A second record with the same key adds nothing, so a retry is safe. The same key with another quantity gives an error that wraps `ErrUsageKeyReused`.
- `At` is the time of the use. Store it with the work, and pass the same value at each retry. The kit refuses an `At` that is more than 60 days old or more than 5 minutes ahead.
- The key stays in the database. It never goes to Stripe.
- Do not send use to Stripe from the code of the app. The worker sends it in the usage pass every 15 minutes.

`RecordUsage` does the same record in its own transaction.

**Use is billed in the period of the send.** The kit gives each meter event the time of the send, not the time of the use.
So a use in the last minutes of a period goes on the invoice of the next period. A use in the last minutes before the end of a subscription is not billed.

**Use with no live subscription is free.** A use is billable when the tenant has a subscription with the status `active`, `trialing`, or `past_due` at the time of the record.
The kit records each other use with `Billable: false` and never sends it, also when the tenant subscribes later.
If such use must not be free, check `Entitlement` before the work.

The pass sends the total of each tenant and meter, and Stripe drops a repeated send for 24 hours.
If the pass cannot confirm a send within 23 hours, it does not send the units again. It adds them to the column `unconfirmed` of the table `billing_usage_totals`, and the job fails with an error that names the tenant, the meter, and the number.
Then compare the meter events of the customer in the Stripe Dashboard with that number, and bill the missing units by hand.

To test the bill, record use and move the clock of the Stripe fake with `Advance` of `stripefake`. `Advance` does the period change and makes the invoice:

```go
// Run a usage pass first. Then move the fake past the end of the period.
if err := fake.Advance(periodEnd.Add(time.Minute)); err != nil {
	t.Fatal(err)
}
invoices := fake.Invoices(customerID) // the metered line holds the quantity and the amount
```

## Run code when a payment fails

The file `api/internal/billing/hooks.go` is yours. The API and the worker call its function `Hooks` after `kitbilling.New`.
Register a handler there for each event of Stripe that your app reads.
The kit stores each event of a registered type with its tenant, and a job calls the handler.

```go
func Hooks(s *kitbilling.Service) {
	s.OnPaymentFailed(func(ctx context.Context, e kitbilling.InvoiceEvent) error {
		if e.Invoice.AttemptCount == 1 {
			// The first failure: tell the admins of the tenant one time for e.ID.
			return notifyAdmins(ctx, e.TenantID, e.ID)
		}
		if e.Invoice.NextPaymentAttempt.IsZero() {
			// Stripe plans no more tries: set a flag of the app.
			return setPaymentFlag(ctx, e.TenantID, e.ID)
		}
		return nil
	})
}
```

`OnInvoicePaid` and `OnPaymentFailed` get the parsed invoice. `OnEvent` takes each other event type of Stripe and gets the raw object. `OnSetupPaidTwice` gets the second payment of a one-time item.
The kit removes no access at a failed payment. The plan follows the status of the subscription, so `past_due` keeps the plan. The grace time is the code of your handler.

**A handler can run two times.** The kit calls a handler at least one time for each event of a tenant, not exactly one time. A stop of the worker after the handler and before the commit calls it again with the same event. Use `Event.ID` to do the work one time, for example with a unique column.

**The kit promises no order.** Two events can arrive in each order, and the sync of the plan can run before or after the handler. If the handler needs the plan of the tenant, call `Entitlement` and accept each answer.

**The object holds data of the payer.** The object of an event can hold the name and the email address of the payer. The kit keeps it in the database until the delivery, and 9 days at most. It puts the object in no log line and no job argument. Put no text of the object into an error of your handler, because the job table stores the error text.

**Enable each type at Stripe.** Select each event type of a handler at the webhook endpoint in the Stripe Dashboard. `billing check` cannot see that setting.

A handler error makes the job try again. Return `jobs.Cancel(err)` to stop the tries. The kit then ends the event and writes one error log line with the event ID.

## The pages

The module adds the pages `/pricing` and `/settings/billing`.
The pages call the API from the browser on the same origin. The Go API checks the session on each call.
A button starts Checkout and the Customer Portal. The page then opens the Stripe page. It never posts a form to Stripe.

The page `/settings/billing` posts the `session_id` to the sync one time.
After a good answer, the page removes `session_id` from the address and shows the new plan.
After a server error or a lost connection, the address keeps `session_id`. The page shows the error and a `Try again` button.
A reload of that address also runs the sync again.

## The routes

| Route | Who calls it | Answer |
| --- | --- | --- |
| `GET /api/billing/plans` | Anyone | The plans with their Stripe prices. The API keeps the prices for 5 minutes. |
| `GET /api/me/billing` | A member of the tenant | The plan, the features, the status, the period end, whether the tenant has a customer, and `can_manage`. |
| `POST /api/me/billing/checkout` | An admin of the tenant | `{"url": ...}` of a Checkout session for a declared lookup key. |
| `POST /api/me/billing/portal` | An admin of the tenant | `{"url": ...}` of a Customer Portal session. |
| `POST /api/me/billing/sync` | An admin of the tenant | The same body as `GET /api/me/billing`, after a sync for the Checkout session. |
| `POST /api/billing/webhook` | Stripe | 200 for a good signature, 400 for a bad one. |

The routes under `/api/me/billing` need a cookie session. An API key gets 403.
A session without a tenant gets 401. A member who is not an admin gets 403 from checkout, the portal, and the sync.
The sync refuses a Checkout session of another tenant.
Checkout takes a licensed lookup key, and adds the metered prices of the plan. A metered key of a plan with a licensed price gets 400.
A tenant with a live subscription gets 409 from checkout, with the line `Try: open the billing portal to change the plan.`
The portal answers 409 when the tenant has no Stripe customer.
These routes are not in the OpenAPI document of the app. The web pages call them through `web/src/lib/billing.ts`.

## The operator command

Run the command from the `api/` folder.

| Action | What it does |
| --- | --- |
| `billing check` | Checks the key, the lookup keys, the meters, the metered price of each metered plan, and the webhook secret. |
| `billing status --tenant ID` | Prints the tenant, the customer, the subscriptions, and the plan of a tenant. |
| `billing sync --tenant ID` | Reads the subscriptions of the tenant from Stripe now. |
| `billing report-usage` | Runs one usage pass now, and prints the number of meter events sent. |

Run `user list` to see the tenant IDs. An email in place of `--tenant` fails, and the error names the flag.

## The audit trail

With the [audit module](../audit.md), changes to the tables `billing_customers`, `billing_subscriptions`, and `billing_entitlements` write events.
The tables `billing_events` and `billing_usage_reports` have no audit trigger. The tables `billing_usage_keys`, `billing_usage_totals`, `billing_hook_events`, and `billing_checkout_sessions` have none either.

Each event gets the tenant from the column `tenant_id` of the row.
If you add the audit module after the billing module, the billing tables have no triggers.
The doctor check `billing-wired` warns about this case and prints the statements. Run `spinup db new audit_billing`, and paste the statements into the new file:

```sql
-- +goose Up
CREATE TRIGGER billing_customers_audit AFTER INSERT OR UPDATE OR DELETE ON public.billing_customers
    FOR EACH ROW EXECUTE FUNCTION audit_row_change('', 'tenant_id');
CREATE TRIGGER billing_customers_audit_truncate AFTER TRUNCATE ON public.billing_customers
    FOR EACH STATEMENT EXECUTE FUNCTION audit_truncate();
CREATE TRIGGER billing_subscriptions_audit AFTER INSERT OR UPDATE OR DELETE ON public.billing_subscriptions
    FOR EACH ROW EXECUTE FUNCTION audit_row_change('', 'id');
CREATE TRIGGER billing_subscriptions_audit_truncate AFTER TRUNCATE ON public.billing_subscriptions
    FOR EACH STATEMENT EXECUTE FUNCTION audit_truncate();
CREATE TRIGGER billing_entitlements_audit AFTER INSERT OR UPDATE OR DELETE ON public.billing_entitlements
    FOR EACH ROW EXECUTE FUNCTION audit_row_change('', 'tenant_id');
CREATE TRIGGER billing_entitlements_audit_truncate AFTER TRUNCATE ON public.billing_entitlements
    FOR EACH STATEMENT EXECUTE FUNCTION audit_truncate();

-- +goose Down
DROP TRIGGER billing_entitlements_audit_truncate ON public.billing_entitlements;
DROP TRIGGER billing_entitlements_audit ON public.billing_entitlements;
DROP TRIGGER billing_subscriptions_audit_truncate ON public.billing_subscriptions;
DROP TRIGGER billing_subscriptions_audit ON public.billing_subscriptions;
DROP TRIGGER billing_customers_audit_truncate ON public.billing_customers;
DROP TRIGGER billing_customers_audit ON public.billing_customers;
```

Then run `spinup db migrate up`.
These statements are for an app that has the migration `00017_billing_tenant.sql`. An app from before that migration gets the old arguments from the check.

## Limits to know

- The billing entity is the tenant. A member cannot buy a plan for the member alone.
- When you delete a tenant, the database deletes the billing rows of the tenant. The Stripe customer stays in Stripe. Delete it in the Dashboard if you must.
- A plan grants no role. Guard a paid route with `Require`, not with a role.
- Checkout is the hosted Stripe page. The module has no embedded Checkout and no Stripe Elements.
- The module sells subscriptions. It has one kind of one-time payment: the `setup_price` item on the first invoice of a tenant.
- The app records its use with `RecordUsageTx`. The kit sends it to Stripe. The app does not send meter events itself.
- The kit promises no order between two events.
- The kit calls a handler at least one time, not exactly one time.
- An event that the worker cannot deliver within 9 days ends with an error log line. The kit does not call its handler after that.
- `OnInvoicePaid` and `OnPaymentFailed` are not called for an event of another Stripe API version than `2026-10-28.endive`. The event ends with an error log line. A handler of `OnEvent` gets that event, with the version in `Event.APIVersion`.
- The module does not make products and prices for you. Make them in the Dashboard.
- The module has no admin page for billing. Use `billing status` and the Stripe Dashboard.
- The module does not use the Stripe Entitlements API or thin events.

## See also

- [generate billing](../commands/generate-billing.md): the generator
- [API keys and plans](api-keys.md): the plans that a billing plan can set
- [Roles](roles.md): tenants, memberships, and the admin role that manages billing
- [Background jobs](jobs.md): the worker that runs the sync
- [ADR 0032](https://github.com/stopyellingatme/spinup/blob/main/docs/adr/0032-billing.md): the decisions

## Troubleshooting

| Problem | Action |
|---|---|
| Checkout reports a Managed Payments tax code error. | Turn off the Managed Payments default in the Stripe Dashboard, or set an eligible tax code on each product. |

## Tenant removal

With both auth and jobs, `/settings/data` lets an admin request removal.
A renewing subscription blocks an admin mark.
Cancel the subscription in the portal before marking the tenant.
An operator mark bypasses this check.
The hook `billing.customer` deletes the vendor customer before the other cleanup hooks run.
The vendor cancels its subscriptions. Vendor invoices remain under vendor rules.

See [Tenant lifecycle](tenant-lifecycle.md) for the routes and hook wiring.
See [Retention](retention.md#mark-after-a-subscription-ends) for an optional rule that marks tenants after their subscriptions end.
