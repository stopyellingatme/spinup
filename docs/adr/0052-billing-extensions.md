# ADR 0052: Billing extensions: a better fake, a one-time item, usage of the app, and hooks

Status: accepted (owner, 2026-12-12).
Revised: 2026-12-10, after the review REV-ADR4 (finding 1: sections 1.5, 3.5 to 3.7, and 8. Finding 4: section 10.1. Finding 5: sections 12 and 13. Finding 9: section 11.4. Finding 10: sections 10.2 and 11.6).
Date: 2026-12-10
Extends: ADR 0032 (billing), in the tenant form of ADR 0043 section 12
Related: ADR 0046 section 6.4 and ADR 0049 section 13 (the provenance of a fake), ADR 0047 (tenant jobs), ADR 0051 (the schedule by the calendar)

## Context

The billing module sells a plan with a subscription, and it meters the calls of API keys.
An app that bills what its tenants use needs four more things.

- A test that proves a tiered amount and a period change. The fake of ADR 0032 knows no tier, no invoice, and no clock of its own.
- One item that is billed one time, with the first subscription.
- A way to record use that is not an API key call.
- A function of the app that runs when a payment fails or an invoice is paid.

The owner fixed these points before this ADR. They are not open here.

- The fake comes first, and each new behavior of it names its source or says that it has none.
- The kit does not decide when a tenant with a failed payment loses access. That is policy of the app.
- The metering of API key calls keeps its behavior.

This ADR is an amendment. Each part names the statements of ADR 0032 that it replaces. Each other statement of ADR 0032 and of ADR 0043 section 12 holds.

## Decisions

### Part 1: The fake

### 1. Types of the client package

1.1 `kit/x/billing/stripe` gets these names in `kit/x/billing/stripe/types.go`.

```go
// Price gets four fields.
type Price struct {
	// ... the fields of ADR 0032 section 4 ...

	// Type is "recurring" or "one_time".
	Type string `json:"type"`
	// BillingScheme is "per_unit" or "tiered".
	BillingScheme string `json:"billing_scheme"`
	// TiersMode is "graduated" or "volume". It is empty for a price that is not tiered.
	TiersMode string `json:"tiers_mode"`
	// Tiers are the tiers of a tiered price in the catalog of the fake.
	// The client never asks the vendor for tiers, so a price from the vendor has none.
	Tiers []Tier `json:"-"`
}

// Tier is one tier of a tiered price.
type Tier struct {
	// UpTo is the last unit of the tier. Zero marks the last tier, which has no upper limit.
	UpTo int64
	// UnitAmount is the amount for each unit in the tier, in the minor unit of the currency.
	UnitAmount int64
	// FlatAmount is the amount that is added one time when the tier is reached.
	FlatAmount int64
}

// Invoice is the part of an invoice that the kit reads.
type Invoice struct {
	ID, Customer, Subscription string
	// Status is "draft", "open", "paid", "uncollectible", or "void".
	Status string
	// BillingReason is "subscription_create", "subscription_cycle", or another value of the vendor.
	BillingReason string
	Currency      string
	Total, AmountDue, AmountPaid, AmountRemaining int64
	AttemptCount       int
	NextPaymentAttempt time.Time // zero when the vendor plans no try
	PeriodStart, PeriodEnd time.Time
	Lines []InvoiceLine
}

// InvoiceLine is one line of an invoice.
type InvoiceLine struct {
	ID, Description, Currency string
	// Price is the ID of the price of the line, or "".
	Price    string
	Amount   int64
	Quantity int64
	PeriodStart, PeriodEnd time.Time
}

// Invoice returns the invoice of an event whose object is an invoice.
func (e Event) Invoice() (Invoice, error)
```

1.2 `Tier` has no JSON form. Reason: the vendor returns tiers only on request, and no code of the kit makes that request. A JSON form would be a claim about the vendor with no reader.

1.3 `Event.Invoice` reads the places of the pinned API version: the subscription at `parent.subscription_details.subscription`, the lines at `lines.data`, the price of a line at `pricing.price_details.price`, and the period of a line at `period.start` and `period.end`. A line with no price place gives an empty `Price`.

1.4 `Event.Invoice` returns an error when the object is not an invoice, and when `api_version` of the event is not `stripe.APIVersion`. The second error names both versions and ends with `Try: set the API version of the webhook endpoint at the vendor to the version of the kit.` No error holds text of the object.
Reason: the places of 1.3 changed between API versions of the vendor. A parser that reads the wrong place would return an invoice with no subscription and no error.

1.5 The client gets these changes. Section 8 uses each one.

- `CheckoutParams.OneTimePrices []string`. Each entry is the ID of a one-time price. The request sends each one as a line item with the quantity 1.
- `CheckoutParams.ExpiresAt time.Time`. A value that is not zero goes into the request as `expires_at`, in seconds of Unix time.
- `CheckoutSession.ExpiresAt int64`, with the JSON name `expires_at`, in seconds of Unix time.
- `func (c *Client) ExpireCheckoutSession(ctx context.Context, id string) (*CheckoutSession, error)`. It sends `POST /v1/checkout/sessions/{id}/expire` and returns the session of the answer.

### 2. Tiers in the fake

2.1 The catalog `Options.Prices` of the fake accepts a price with `BillingScheme` `tiered`, `TiersMode` `graduated`, and 1 to 20 tiers in ascending order, with `UpTo` zero only in the last one. `New` panics on a tiered price that breaks a rule, and on the mode `volume`.
Reason for no volume mode: the first user needs included units, which the graduated mode gives. A mode with no user would be an unchecked claim.

2.2 The amount of a quantity. For each tier that the quantity reaches, the fake adds the units in that tier times `UnitAmount`, and it adds `FlatAmount` one time. For the quantity zero it adds the `FlatAmount` of the first tier.

2.3 Included units are a first tier with the amounts zero. Example with neutral numbers: tier 1 holds the units 1 to 100 with the unit amount 0, and tier 2 has the unit amount 2. The quantity 130 gives 60.

2.4 A price answer of the fake holds `type`, `billing_scheme`, and `tiers_mode`. It holds no `tiers`.

### 3. A one-time item in Checkout

3.1 The fake accepts a Checkout session in the mode `subscription` with line items of one-time prices. It refuses more than 20 recurring items, more than 20 one-time items, a one-time item with no quantity, and a session with only one-time items.

3.2 `CompleteCheckout` now makes the first invoice. It has the reason `subscription_create`, one line for each licensed price of the subscription, and one line for each one-time item. It has no line for a metered price. Its status is `paid`. After the events that it sends today, the fake sends `invoice.paid` with that invoice.

3.3 With trial days, the first invoice holds one line with the amount zero for each licensed price, and the one-time lines. Stripe describes the trial in such lines (https://docs.stripe.com/billing/subscriptions/trials/free-trials, read 2026-12-10). With no one-time item its total is zero, and the fake still sends `invoice.paid`. Review REV-M6c2 finding 4 changed this rule.

3.4 A one-time item is on no later invoice.

3.5 The end time of a session. The fake accepts `expires_at` in the create request. It refuses a value that is less than 30 minutes or more than 24 hours after its clock. With no value, the session ends 24 hours after the clock. A session whose end time passed has the status `expired` and an empty `url` in each read.

3.6 The fake gets the route `POST /v1/checkout/sessions/{id}/expire`. A session with the status `open` gets the status `expired`, and the answer is the session. A session with another status gives an error. The fake sends no event for it.
Reason for no event: no code of the kit reads the event of an expired session.

3.7 `CompleteCheckout` returns an error for a session that is not `open`. The session object of each event holds the metadata of the create request.

### 4. The clock and the period change

```go
// Advance moves the clock of the fake to t and does each period change and each payment try
// that is due at or before t, in the order of their times. It delivers the events of each one.
// It returns an error when t is before the clock, and the first delivery error.
func (f *Fake) Advance(t time.Time) error

// Invoices returns the invoices of a customer. The oldest is first.
func (f *Fake) Invoices(customerID string) []stripe.Invoice

// FailPayments makes each later payment try for the customer fail (true) or pass (false).
func (f *Fake) FailPayments(customerID string, fail bool)
```

4.1 The clock. Before the first `Advance`, the fake reads `Options.Now`. After it, the clock of the fake is the last `t`. A test gives the same clock to the billing service with `billing.WithClock`.

4.2 At the end of a period, the fake does these steps for the subscription.

1. It makes an invoice with the reason `subscription_cycle`.
2. It adds one line for each licensed price, for the new period.
3. It adds one line for each metered price. The quantity is the sum of the meter events of the customer for the meter of the price whose timestamp is in the period that ended. The start is in the period, and the end is not. The amount follows the price: the unit amount, or the rule of 2.2.
4. It moves the period of the subscription ahead by the length that `CompleteCheckout` uses today.
5. It tries the payment (section 5). A subscription with the status `unpaid` gets no try (see below).

A trial is the first period of the subscription, and a new period begins at the trial end. The invoice at the trial end has no line for the usage of the trial. Stripe does not bill that usage (https://docs.stripe.com/billing/subscriptions/trials/free-trials, read 2026-12-10). A payment that passes moves a `trialing` subscription to `active`.

Each period change sends one subscription event with the new `current_period_start` and `current_period_end`. This event is `customer.subscription.updated`, except in one case: if the retries end with the final status `canceled`, the event is `customer.subscription.deleted` (5.4).

After the final status `unpaid`, the fake still makes a new invoice at each period end. That invoice has the status `draft`. The fake does no payment try for it, and it sends no invoice event. It sends only the subscription event of the period change. Stripe continues to make draft invoices in this case (https://docs.stripe.com/billing/revenue-recovery/smart-retries#custom-retry-schedule, read 2026-12-10).

Review REV-M6c2 changed these rules.

4.3 The fake makes the invoice at the instant of the period end. The vendor waits one hour by default before it closes an invoice, and it adds late usage in that hour. The fake has no such wait.
Reason: with the rule of section 11.5, the kit never sends usage for a period that ended. A test that needs the wait would test a path that the kit does not have.

4.4 The fake does not use the test clocks of the vendor, and it copies none of their limits. Its clock is a tool of the fake.

4.5 `Advance` over more than one period does each period in order. A test can move one year in one call.

### 5. A failed payment in the fake

5.1 Two new options, each with a stated default: `Options.PaymentRetries int` (default 3) and `Options.FinalStatus string` (default `canceled`. The other values are `unpaid` and `past_due`). A value that is not one of the three makes `New` panic.
Reason: at the vendor, both are settings of the account. The kit reads neither. The fake needs a value so that a test can reach the end of the tries.

5.2 A try that passes. The invoice gets the status `paid`, `AmountPaid` gets the total, and the fake sends `invoice.paid`. When the subscription was `past_due` or `trialing`, it gets `active`, and the fake sends `customer.subscription.updated` after `invoice.paid`. A try that passes at a period change always sends `customer.subscription.updated`, also when the status does not change, because the period changed (4.2). Each step sends at most one subscription event.

5.3 A try that fails, and is not the last. The invoice stays `open`. `AttemptCount` goes up by one. `NextPaymentAttempt` is one day after the clock. The fake sends `invoice.payment_failed`. Then it sends `customer.subscription.updated`, in two cases: the subscription changes to `past_due`, or the step is a period change. A later failed try of a subscription that is already `past_due` sends no subscription event.

5.4 After `PaymentRetries` more tries failed, the invoice stays `open`, and `NextPaymentAttempt` is zero. The subscription gets `FinalStatus`. The fake sends `invoice.payment_failed`, then one subscription event. For `canceled` this event is `customer.subscription.deleted`. For `unpaid` and `past_due` it is `customer.subscription.updated`. After `unpaid`, the later period changes follow 4.2 (a `draft` invoice and no payment try).

5.5 The first payment of a Checkout session never fails in the fake. Reason: at the vendor, a failed card keeps the person on the Checkout page, and no subscription starts.

5.6 The fake sends the events of one step in the stated order. The kit must not depend on that order (section 13.6), and one test of the kit delivers `invoice.paid` before `checkout.session.completed` with `Resend`.

### 6. The provenance of the new behaviors

6.1 The fake gets `var Provenance []devfakes.Fact` with the entries of 6.3. The test `TestProvenance` calls `devfakes.CheckFacts` with the list and with the one new route of 3.6.
Reason for one route: each other new behavior is on a route of ADR 0032 or is a method of the fake.

6.2 The routes of ADR 0032 get no entries in this step. Reason: that is a review of the full fake against the pages, and it is not a need of the first user. The notes of the lane name it as open work.

6.3 The entries. Each page is under `https://docs.stripe.com/`, and each one was read on 2026-12-10. That day is also the date of each entry with no page.

| ID | Behavior of the fake | Page | Status |
|---|---|---|---|
| S1 | A price has `type` (`one_time`, `recurring`), `billing_scheme` (`per_unit`, `tiered`), and `tiers_mode` (`graduated`, `volume`). | `api/prices/object` | verified |
| S2 | A price answer holds no `tiers`. | `api/prices/object` | verified: the page says that the field needs an expand request. The fake has no expand. |
| S3 | The graduated amount is the units in each tier times its unit amount, plus the flat amount of each tier reached. | `subscriptions/pricing-models/tiered-pricing#add-a-flat-rate` | verified. The graduated flat-rate example of the page adds the units times the unit amount and the flat amount of each tier reached. |
| S4 | The quantity zero bills the flat amount of the first tier. | `subscriptions/pricing-models/tiered-pricing` | verified |
| S5 | A tiered price on a meter uses the sum of the meter events as the quantity of 2.2. | `subscriptions/pricing-models/tiered-pricing` | partly: the page states tiers for usage. No page shows a worked example with a meter and a first tier of zero. |
| S6 | Checkout in the mode `subscription` accepts at most 20 recurring and 20 one-time items. | `api/checkout/sessions/create` | verified |
| S7 | A one-time item is on the first invoice only. | `api/checkout/sessions/create` | verified |
| S8 | A one-time item needs a quantity. | none | assumed. Reason: the page does not say that the field is required for a one-time price. The kit always sends 1, so the stricter fake costs nothing. |
| S9 | A session with only one-time items is refused. | none | assumed. Reason: a subscription needs a recurring price. The status and the error text are a guess. |
| S10 | An invoice has `status`, `currency`, `total`, `amount_due`, `amount_paid`, `amount_remaining`, `attempt_count`, `next_payment_attempt`, `period_start`, `period_end`, and `billing_reason`, and its subscription is at `parent.subscription_details.subscription`. | `api/invoices/object` | verified |
| S11 | A line has `id`, `amount`, `currency`, `description`, `quantity`, a period, and its price at `pricing.price_details.price`. | `api/invoices/line_item` | verified |
| S12 | An invoice has one line for each price. | none | assumed. Reason: no page says if a tiered price gives one line or one line for each tier. A test sums the lines of a price and does not count them. |
| S13 | The first invoice has the reason `subscription_create` and no line for a metered price. | `api/invoices/object` | partly: the page states the reason value. That a metered price adds no line is a guess. |
| S14 | With trial days, the first invoice holds one line with the amount zero for each licensed price, and the one-time lines. A zero invoice still gives `invoice.paid`. | `billing/subscriptions/trials/free-trials` | partly: The page states an immediate invoice with the amount 0 and trial text in the line descriptions, and a charge of one-time items at the trial start. The exact description text and `invoice.paid` for a zero invoice are a guess. |
| S15 | An invoice of a period end has the reason `subscription_cycle` and is made at the period end with no wait. | `billing/subscriptions/usage-based/configure-grace-period` | partly: the page states a default wait of one hour, up to 72 hours by a setting. The fake does not copy the wait (4.3). |
| S16 | The usage of a period is the sum of the meter events whose timestamp is in the period. | `billing/subscriptions/usage-based/recording-usage-api` | partly: the page states that the timestamp places the usage. The exact rule at the two limits of a period is a guess. |
| S17 | A failed payment of a period end gives the subscription the status `past_due` and sends `invoice.payment_failed` with `attempt_count` and `next_payment_attempt`. | `billing/revenue-recovery/smart-retries#webhook-events` | partly: The fake models Smart Retries with no Automations, where `invoice.payment_failed` carries `next_payment_attempt`. With Automations, the vendor sets `next_payment_attempt` in `invoice.updated` and not in `invoice.payment_failed`. The fake does not model Automations. |
| S18 | The number of tries, the time between two tries, and the last status are options of the fake. | `billing/revenue-recovery/smart-retries` | partly: the page states that the account sets the tries and the last status (`canceled`, `unpaid`, `past_due`, and a pause). The defaults of the fake and the one day between tries are a guess. The fake has no pause. |
| S19 | A paid invoice sends `invoice.paid`. A subscription that changes sends `customer.subscription.updated`. | `billing/subscriptions/webhooks` | verified |
| S20 | The period moves ahead also when the payment fails. | none | assumed. Reason: the pages do not state it in one sentence. The status `past_due` of a running subscription implies it. |
| S21 | A meter event is refused when its timestamp is more than 35 days in the past or more than 5 minutes ahead of the clock of the fake. | `api/billing/meter-event/create` | verified. The status and the error code of the refusal are a guess. |
| S22 | `Advance`, `Invoices`, and `FailPayments` are methods of the fake. | none | control. Reason: a test needs a clock, the result, and a failure. They are no HTTP routes. |
| S23 | `expires_at` of a Checkout session is from 30 minutes to 24 hours after the creation, and the default is 24 hours. | `api/checkout/sessions/create` | verified. The status and the error code of the refusal are a guess. |
| S24 | `POST /v1/checkout/sessions/{id}/expire` ends a session with the status `open` and returns it with the status `expired`. Each other status gives an error. | `api/checkout/sessions/expire` | verified. The status and the error code of the error are a guess. |
| S25 | A person cannot complete a session that is expired. | `api/checkout/sessions/expire` | verified for a session that is expired before the person pays. What the vendor does with a payment that is in work at the instant of the expire request is not verified (8.9). |
| S26 | A session that is not `open` has an empty `url`. | `api/checkout/sessions/expire` | partly: the example answer of the page shows `"url": null` for an expired session. No sentence states it for a complete session. |
| S27 | The session object of an event holds the metadata of the create request. | `api/checkout/sessions/create` | partly: the page states that the metadata is on the object. That each event carries it is a guess. |
| S28 | A trial is the first period, and a new period begins at the trial end. The invoice at the trial end bills no usage of the trial. A payment that passes makes a `trialing` subscription `active`, and the fake sends `customer.subscription.updated`. | `billing/subscriptions/trials/free-trials` | partly: The page states the new period at the trial end, that usage in the trial is not billed, and the change to `active`. The fake bills the trial end at once with no wait of one hour, and it adds no metered line for the trial period. Both are a guess. |
| S29 | After the final status `unpaid`, each new period makes an invoice with the status `draft`, with no payment try and no invoice event. | `billing/revenue-recovery/smart-retries#custom-retry-schedule` | partly: The page states that invoices continue to be generated and stay in a draft state. The fake sends `customer.subscription.updated` for the period change and no `invoice.created`. |
| S30 | Each period change sends `customer.subscription.updated` with the new `current_period_start` and `current_period_end` of each item, after the invoice event. | `billing/subscriptions/webhooks` | partly: The page states that a renewal sends `customer.subscription.updated`. The order of the events is a guess, and the kit must not depend on it (ADR 0052 section 13.6). |

6.4 Not verified, and so open in the design:

- Whether the test clocks of the vendor work with meters. The pages on test clocks do not name meters. A real check of a tiered meter price over a period change is therefore manual work of the owner.
- The value of `up_to` for the last tier in an answer of the vendor. No code of the kit reads it (1.2).
- Whether one Checkout session can hold items in two currencies. The kit refuses it before the request (8.3).
- The changelog of the vendor between the pinned version and the current one was not read word for word (section 15).
- Whether the vendor still advises meter events for a usage integration that is new. ADR 0032 uses meter events, and this ADR goes on with them. The guide of the vendor for usage billing was not read again in this lane, so the owner reads it before the first live check.

### Part 2: A one-time item with the first subscription

### 7. Two keys of `[billing]`

This section adds to ADR 0032 section 3. The two keys are known keys for rule 3.4 of that ADR.

```toml
[billing]
meters = ["report_pages"]        # optional: the meter event names that the app records (part 3)

[[billing.plans]]
name = "pro"
prices = ["pro_monthly", "pro_usage"]
setup_price = "pro_setup"        # optional: the lookup key of a one-time price
```

7.1 Rules, checked by `project.BillingDecl.Validate` and by `Config.Validate` of the kit:

- `setup_price` matches the lookup key pattern of ADR 0032 section 3.2. It is not one of the `prices` of a plan, and the default plan has none. Two plans can name the same key.
- `meters` has at most 16 names with no repeats. A name matches the `meter` pattern of ADR 0032 section 3.2. A name must not be the `meter` of a plan.
Reason for the last rule: the `meter` of a plan counts API key calls. Two writers for one meter would bill a call two times.

7.2 `meters` does not need the `apikeys` module.

7.3 The kit types get `Plan.SetupPrice string` and `Config.Meters []string`. The generated file `api/internal/billing/billing.gen.go` writes both. The doctor check `billing-drift` compares that file with a new render, so it covers the two keys with no new code. A test of the check proves it: a changed `setup_price` with no new render fails the check.

7.4 `internal/project/billing.go` is a shared file. It holds the declaration types, the rules, the list of known keys, and the function `RenderBillingFile` that writes the generated file. The main loop adds the two fields, the rules of 7.1, the two known keys, and the two fields of the render before the units start. The notes of the lane hold the text. The render writes a field only when it has a value, so the generated file of an app with no new key does not change.

7.5 `billing check` gets these lines:

- for each `setup_price`: the price exists, is active, and has the type `one_time`, and its currency is the currency of each price of the plan. A difference fails the check.
- for each name of `meters`: the meter exists and is active. A meter with no metered price in a plan gives a `warn` line and no failure, because the vendor then counts the usage and bills nothing.

### 8. The Checkout rule

8.1 The route `POST /api/me/billing/checkout` adds the one-time item of the plan when two conditions hold. The table `billing_subscriptions` holds no row of the tenant, in each status. The column `setup_paid_at` of the tenant in the table of 8.6 is empty. In each other case the session has no one-time item.
Reason: a tenant that comes back after a cancel is not a new tenant, and a Checkout that a person left gives no row. The second condition closes the time between a complete Checkout and the sync that writes the subscription row.
A session with the item holds the metadata key `setup_price` with the lookup key of the price. Rule 8.10 reads it.

8.2 The item is on the first invoice only. That is a rule of the vendor (entry S7), not of the kit.

8.3 Before the request, the route reads the price with the price list of ADR 0032. A price that is not active, not `one_time`, or in another currency than the chosen price gives 503 with a `Try:` line, and the route sends no session. This is the pattern of ADR 0032 section 21.8.

8.4 One open session for each tenant. A tenant has at most one open Checkout session at one time. The route stores the session in the table of 8.6. It gives the same session to a second request for the same items. It ends the old session at the vendor before it makes a session for other items. Rules 8.6 to 8.10 hold the steps.
Reason: the guard of ADR 0032 against a second live subscription runs before the route makes a session. It cannot stop a payment through a session that exists. Two open sessions of one new tenant would each hold the one-time item, and a person could pay both.
This changes ADR 0032 section 10.1 for the tenant form of ADR 0043 section 12. The route of that ADR gave the create request no stated idempotency key, so each request made a new session.

8.5 The pricing page does not show the one-time item. Reason: the Checkout page of the vendor shows each line before the payment. An app that wants the text on its own page writes it there.

8.6 The table of the sessions. It is in the kit migration of 10.1.

```sql
CREATE TABLE billing_checkout_sessions (
    tenant_id bigint PRIMARY KEY REFERENCES tenants(id) ON DELETE CASCADE,
    attempt bigint NOT NULL DEFAULT 0,
    request_digest text NOT NULL DEFAULT '',
    session_id text,
    expires_at timestamptz,
    setup_paid_at timestamptz,
    setup_paid_session text,
    updated_at timestamptz NOT NULL DEFAULT now()
);
```

`attempt` counts the create requests of the tenant. `request_digest` is the SHA-256 of the form of the newest create request, with no `expires_at`. `session_id` is empty while the answer of the newest attempt is not known. `expires_at` is the end time that the newest attempt sent. The table holds no URL of a session.
Reason for no URL: the URL lets each person who has it pay. The vendor returns it in each read of an open session.

8.7 The steps of the route. The checks of ADR 0032 and of 8.3 come first, as before.

1. The route takes a connection and gets the advisory lock of the session with the key `hashtext('billing-checkout:tenant:' || <tenant id>)`. It waits at most 10 seconds. With no lock it answers 409 with `Try: wait some seconds, then send the request again.` It holds the lock until it has an answer.
2. It runs the guard of ADR 0032 against a live subscription again, now under the lock.
3. It builds the form of the create request, with the item rule of 8.1, and the digest of the form.
4. It reads the row of the tenant and the session of the row at the vendor, and it does the first case of this list that applies.
   - The row has a `session_id`, and the vendor gives the status `open`, and the digest is equal: the answer is the URL of that session. The route makes no session.
   - The row has a `session_id`, and the vendor gives the status `open`, and the digest is not equal: the route calls `ExpireCheckoutSession`. When the vendor refuses, the route reads the session again and applies this list to the new status. After the expire it goes to step 5.
   - The row has a `session_id`, and the vendor gives the status `complete`, and `billing_subscriptions` holds no row with the subscription of the session: the payment is complete and its sync did not run yet. The answer is 409 with `Try: open the billing page.` The route makes no session.
   - The row has no `session_id`, and its `expires_at` is not in the past: rule 8.8.
   - Each other case (no row, a session that is expired, a complete session whose subscription the kit knows, an attempt whose end time passed): step 5.
5. In one transaction it adds 1 to `attempt`, writes the digest, clears `session_id`, and writes `expires_at` as the clock plus 1 hour. After the commit it sends the create request with the idempotency key `checkout:<tenant id>:<attempt>` and that `expires_at`. Then it writes `session_id` and answers with the URL.

Reason for the lock: two requests of one tenant must not read the row at one time. The lock has its own key, so the usage pass and the sync do not wait for a person. The wait of 10 seconds lets a second click get the session of the first click.
Reason for the commit before the request: after a stop of the process, the row still names the attempt, so the key of the attempt is not lost.
Reason for 1 hour: an open session that nobody uses must not stay open for a day. The vendor allows 30 minutes to 24 hours (entry S23).
A failed request to the vendor gives 503 with a `Try:` line, as ADR 0032 has it.

8.8 An attempt whose answer is not known. The process stopped, or the request failed, after the commit of step 5 and before the write of `session_id`. The vendor can hold an open session of that attempt.

- A request with the same digest sends the create request again with the key and the `expires_at` of the attempt. The vendor returns the first answer for a known key. The route writes `session_id` and goes on with the list of step 4.
- A request with another digest, and a request that the vendor refuses for the key, get 409. The `Try:` line tells the person to select the first price again, or to wait until the time in `expires_at`.
- After `expires_at` passed, the session of the attempt cannot take a payment, and step 5 starts a new attempt.

Reason: the route must not make a second session while a first one can be open. The wait is at most 1 hour, and it occurs only after a stop of the process in a window of some milliseconds.

8.9 What the kit trusts. An expired session takes no payment (entry S25), and a key that the vendor knows returns the first answer (ADR 0032 section 5.1 has that rule in the fake). The time for which the vendor keeps a key was not read in this lane, so it is not verified. The attempt needs the key for 1 hour. What the vendor does with a payment that is in work at the instant of the expire request is not verified. Rule 8.10 covers that case.

8.10 The second payment of the item. For an event `checkout.session.completed` whose session holds the metadata key `setup_price`, the webhook does one more step in its transaction (13.1).

- When `setup_paid_at` of the tenant is empty, it writes `setup_paid_at` and `setup_paid_session`. It inserts the row when the tenant has none.
- When `setup_paid_session` holds another session, the tenant paid the item two times. The webhook writes one error with the tenant ID, the two session IDs, and the event ID. When a handler of `OnSetupPaidTwice` is registered (section 12), it also stores a hook event of the kit type `billing.setup_paid_twice` with the ID `<event ID>:setup_paid_twice` and the session object. Section 13 delivers it.
- A repeat of the event adds nothing, because the row of `billing_events` exists.

The kit makes no refund.
Reason: a refund is a decision about money, and the owner makes it. The error line and the hook tell the owner. The docs page tells the owner to refund the second payment in the dashboard of the vendor.
The mark is set at the completion of the session, also when the payment of the session is not final yet.
Reason: a mark that comes late can let a second session hold the item. A mark that comes early can only lose the item for a tenant whose payment fails later. The first harm is a second charge, so the early mark is the safe side.

### Part 3: Usage of the app

### 9. The API

```go
// Usage is one use of a tenant that the app bills by a meter.
type Usage struct {
	TenantID int64
	// Meter is a name of [billing] meters.
	Meter string
	// Quantity is the number of units. It is 1 to 1,000,000,000.
	Quantity int64
	// Key names this use. A second record with the same tenant, meter, and key adds nothing.
	// It is 1 to 200 bytes of printable ASCII. It never goes to the vendor.
	Key string
	// At is the time of the use. It is required, and each retry passes the same value.
	At time.Time
}

// UsageResult says what a record did.
type UsageResult struct {
	// Recorded is false when the key was recorded before.
	Recorded bool
	// Billable is true when the kit sends the quantity to the vendor (section 11.6).
	Billable bool
}

// ErrUsageKeyReused marks a record whose key exists with another quantity.
var ErrUsageKeyReused = errors.New("billing: the usage key exists with another quantity")

// RecordUsage records one use in its own transaction.
func (s *Service) RecordUsage(ctx context.Context, u Usage) (UsageResult, error)

// RecordUsageTx records one use in tx. The use exists only when tx commits.
func (s *Service) RecordUsageTx(ctx context.Context, tx pgx.Tx, u Usage) (UsageResult, error)
```

9.1 The record is local. It makes no request to the vendor. The usage pass of section 11 sends it.
Reason: a handler or a job must not wait for the vendor, and a record in the transaction of the work is exact: the use and the work commit together.

9.2 The function refuses, with an error that ends with a `Try:` line: a tenant ID that is not positive, a meter that `Config.Meters` does not hold, a quantity out of range, a key out of form, a zero `At`, and an `At` that is more than 60 days in the past or more than 5 minutes ahead. A tenant that does not exist gives an error that says so.

9.3 A second record with the same tenant, meter, key, and quantity returns `Recorded: false` and the `Billable` value of the first record. With another quantity it returns an error that wraps `ErrUsageKeyReused`.
Reason: a retry is not an error. Another quantity under one key is a bug of the caller, and the first record stays.

9.4 The key is data of the app. It can hold an ID of the work, for example `call:8841`. No log line of the kit holds a key.

9.5 `At` is required. Reason: the guard of 10.4 against a key that comes back after its row is deleted needs the time of the use. A default of "now" would switch that guard off in silence.

### 10. The store

10.1 The kit migration is new: `internal/templates/packs/billing/files/api/db/kit/00023_billing_usage.sql`. The number 00022 belongs to ADR 0054.

```sql
CREATE TABLE billing_usage_keys (
    tenant_id bigint NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    meter text NOT NULL,
    key text NOT NULL CONSTRAINT billing_usage_keys_key_check CHECK (octet_length(key) BETWEEN 1 AND 200),
    quantity bigint NOT NULL CONSTRAINT billing_usage_keys_quantity_check CHECK (quantity > 0),
    billable boolean NOT NULL,
    used_at timestamptz NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, meter, key)
);
CREATE INDEX billing_usage_keys_created_at_idx ON billing_usage_keys (created_at);

CREATE TABLE billing_usage_totals (
    tenant_id bigint NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    meter text NOT NULL,
    total bigint NOT NULL DEFAULT 0,
    unbilled bigint NOT NULL DEFAULT 0,
    pending bigint NOT NULL DEFAULT 0,
    pending_at timestamptz,
    reported bigint NOT NULL DEFAULT 0,
    unconfirmed bigint NOT NULL DEFAULT 0,
    updated_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, meter),
    CONSTRAINT billing_usage_totals_order_check CHECK (reported <= pending AND pending <= total)
);

CREATE TABLE billing_hook_events (
    event_id text PRIMARY KEY,
    type text NOT NULL,
    tenant_id bigint NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    created_at timestamptz NOT NULL,
    received_at timestamptz NOT NULL DEFAULT now(),
    queued_at timestamptz NOT NULL DEFAULT now(),
    api_version text NOT NULL,
    object jsonb,
    delivered_at timestamptz,
    failed_at timestamptz
);
CREATE INDEX billing_hook_events_open_idx ON billing_hook_events (received_at) WHERE delivered_at IS NULL AND failed_at IS NULL;
```

The file also holds the table `billing_checkout_sessions` of 8.6. The four tables are in one file so that the step has one migration. The unit of part 2 writes the file, because the Checkout rule is the first user.

Each of the four tables has the column `tenant_id` with a foreign key to `tenants` and `ON DELETE CASCADE`. The file carries the lint marker and the audit actor line of ADR 0043 section 3.7.

None of the four tables gets an audit trigger, and none gets a truncate trigger. This is an exception to the practice of ADR 0043 section 3.4, in which each new kit table of that ADR gets the row trigger and the truncate trigger. It is the practice of ADR 0050 section 8.9. The reasons:

- `billing_hook_events.object` can hold the name and the email address of the payer (13.7). A row trigger copies each row into `audit_events`, and that table refuses each change. The copy would stay after the delivery clears `object`, so the data of the payer would pass the limit of 9 days.
- `billing_usage_keys.key` is data of the app and can name a person or a piece of work (9.4). A copy would stay after the delete of 10.4.
- `billing_usage_totals` and `billing_checkout_sessions` hold counters and IDs of the vendor that change at each use. The tables `billing_events` and `billing_usage_reports` of ADR 0032 have no trigger for the same reason.

A test of the migration reads `pg_trigger` and proves that none of the four tables has a trigger. A second test writes one row into each table in a database with the `audit` module and proves that `audit_events` gets no row.

10.2 One record is one transaction with two statements. The first inserts the key row with `ON CONFLICT DO NOTHING`. When it inserted a row, the second adds the quantity to `total` of the totals row when the tenant is billable (11.6), and to `unbilled` when it is not. The transaction reads `billing_subscriptions` for that. When it inserted no row, the function reads the row that exists and applies 9.3.

10.3 `total` counts only billable use. `unbilled` counts the rest and is never sent. Both numbers only go up.

10.4 Retention of the keys. The usage pass deletes key rows whose `created_at` is older than 90 days, at most 5,000 rows in one pass.
The delete cannot open a key again. Reason: a retry of a use carries the `At` of that use (9.5). When the row is deleted, `At` is at least 90 days old, and 9.2 refuses each `At` that is older than 60 days.

10.5 A totals row is never deleted while the tenant exists. It is one row for each tenant and meter. The foreign key deletes the rows of a tenant.

10.6 One row takes each write of a tenant and a meter. An app with many writes for one tenant in one second adds the quantities in its own code and records one use.
Reason for no table by day: the vendor gets the send time (11.5), so a day has no meaning at the vendor. One row is the smallest checkpoint.

### 11. The usage pass

This section adds to ADR 0032 section 13. Statement 13.1 of that ADR is replaced: `Register` adds the periodic `UsageArgs` job each 15 minutes when a plan has a meter and `WithAPIKeys` is set, when `Config.Meters` is not empty, or when a hook is registered (section 12). The job stays on its interval. It does not use the calendar schedule of ADR 0051.

11.1 For each tenant, the pass first does the API key part of ADR 0032 with no change. Then it does the meters of the app. Both parts run under the advisory lock of the tenant of ADR 0032 section 13.4. A pass with no `WithAPIKeys` skips the first part and does the second.

11.2 The checkpoint for one tenant and one meter. A totals row with `total` above zero belongs to a tenant with a customer, because a subscription row needs a customer row.

1. When `pending > reported` and `pending_at` is not older than 23 hours, the pass sends the event of that target again (step 3) and commits `reported = pending`.
2. When `total > reported`, the pass commits `pending = total` and `pending_at = now`.
3. It sends one meter event: the meter, the customer, the value `pending - reported`, the identifier of 11.4, and the timestamp of 11.5.
4. It commits `reported = pending`.

When the pass stops between step 3 and step 4, the next pass sends the same event with the same identifier, and the vendor drops the repeat.

11.3 A pending target that is older than 23 hours is not sent again. The pass adds `pending - reported` to `unconfirmed`, commits `reported = pending`, and writes one error with the tenant ID, the meter, and the number.
Reason: the vendor promises to drop a repeat for 24 hours only. A later repeat can bill the use two times. The kit cannot know if the first send arrived, and an amount that is perhaps not billed is the smaller harm. The row does not stay open, and `unconfirmed` shows an operator what to compare with the vendor.

11.4 The identifier is `usage:<tenant id>:<target>:<meter name>`. When that text is longer than 100 bytes, the last part is `sha256:` and the first 32 hex characters of the SHA-256 of the meter name. The identifier holds no key and no text of the app.
Reason: the target only goes up, so one identifier never names two deltas of one meter. The full meter name keeps two meters apart with no chance of a collision. A short digest does not: the names `meter_31026` and `meter_31761` have the same first 8 hex characters, so two meters of one tenant with equal targets got one identifier, and the vendor dropped the second event. Those two names are a case in the tests.
The vendor allows 100 characters for an identifier (appendix A). A meter name has no colon, so the two forms never match. The digest form has at most 85 bytes. With 32 hex characters, a collision of two meter names is not a practical risk.
The key of 9.4 can hold data of a person, and an identifier is visible at the vendor. So the key stays out.

11.5 The timestamp of each event is the clock of the service at the send. It is never the time of the use.
Reason: the period boundary. The vendor adds an event to the open invoice of the period of its timestamp. After the vendor closed that invoice, it can accept the event and bill it on no invoice. With the send time, each use is billed, in the period in which the kit sent it.
The cost: a use in the last minutes of a period is billed in the next period, and a use in the last minutes before the end of a subscription is not billed. The pass interval of 15 minutes and each stop of the worker set how many minutes that is.

11.6 When use is billable. A use is billable when, at the time of the record, `billing_subscriptions` holds a row of the tenant with the status `active`, `trialing`, or `past_due`. These are the live statuses of ADR 0032. In each other case the use is recorded with `Billable: false`, it adds to `unbilled`, and the kit never sends it, also when the tenant gets a subscription later.
Reason: the complete Checkout is the place where a tenant accepts a price, and the subscription row is the proof of it that the kit has. A customer row is no proof. The route makes the customer before the person sees the Checkout page, so a person who leaves the page has a customer and accepted nothing. Use from before the subscription was free by the terms that the tenant saw. An app that must not give free use checks `Entitlement` before the work.
The cost: use in the time between the complete Checkout and the sync that writes the row is not billed. That time is usually some seconds. Use after the end of a subscription is not billed.
Billable use that waits for the pass is sent also when the subscription ended in that time. The vendor then counts it, and it can be on no invoice (11.5).

11.7 A failed send stops the pass for that tenant and fails the job, as ADR 0032 section 13.5 says. The error holds the tenant ID and the meter, and no key.

11.8 The metering of API key calls does not change: its table, its identifier forms, and its timestamps stay. Its tests stay green with no edit.

### Part 4: Hooks of the app

### 12. The API

```go
// Event is one event of the vendor that the kit delivers to the app.
type Event struct {
	// ID is the event ID of the vendor. It is the key for a handler that must run one time.
	ID   string
	Type string
	// TenantID is the tenant of the customer of the event.
	TenantID int64
	// CreatedAt is the time that the vendor gave the event.
	CreatedAt time.Time
	// APIVersion is the API version of the vendor in which the object is written.
	APIVersion string
	// Object is the object of the event, as the vendor sent it.
	Object json.RawMessage
}

// EventHandler handles one event in a job. An error makes the job try again.
type EventHandler func(ctx context.Context, e Event) error

// OnEvent registers h for one event type. It panics on an empty type, on a nil h,
// on a second handler for the type, and after Register or Routes.
func (s *Service) OnEvent(eventType string, h EventHandler)

// InvoiceEvent is an invoice event with the parsed invoice.
type InvoiceEvent struct {
	Event
	Invoice stripe.Invoice
}

// OnInvoicePaid registers h for "invoice.paid".
func (s *Service) OnInvoicePaid(h func(ctx context.Context, e InvoiceEvent) error)

// OnPaymentFailed registers h for "invoice.payment_failed".
func (s *Service) OnPaymentFailed(h func(ctx context.Context, e InvoiceEvent) error)

// OnSetupPaidTwice registers h for the kit event "billing.setup_paid_twice" (section 8.10).
// The object of the event is the Checkout session of the second payment.
func (s *Service) OnSetupPaidTwice(h EventHandler)
```

12.1 This section replaces one statement of ADR 0032 section 8.3: the webhook no longer ignores each type outside its list. It accepts the nine types of that list and each type with a registered handler. It still answers 200 and stores nothing for each other type.

12.2 A type of the list with a handler gets both: the sync of ADR 0032 and the delivery. A type outside the list with a handler gets the delivery and no sync.

12.3 The API program and the worker both register the same handlers. Reason: the API needs the type list to accept an event, and the worker needs the function to run it. The pack gets one scaffold file for it (17.2), and both programs call it.

12.4 The tenant is a field of the event. The context holds no tenant. This is rule 2.1 of ADR 0047.

12.5 An event with no customer, or with a customer that `billing_customers` does not hold, is not delivered. The webhook writes one warning with the event ID and the type.
Reason: a handler with no tenant would have to guess one.

12.6 The typed forms parse the object with `Event.Invoice` of the client package. The job builds the client event from the ID, the type, the `APIVersion`, and the object of the row, so the check of 1.4 reads the version that the vendor sent. A parse error fails the job, and the error holds the event ID and no text of the object (1.4).
A version that is not `stripe.APIVersion` ends the delivery as rule 13.4 does: the handler is not called, the job makes no more tries, and the error holds the two versions and the `Try:` line of 1.4.
Reason for no more tries: the stored object does not change, so each new try gives the same error.
`OnEvent` does no version check. Its handler reads `Event.APIVersion` when the form of the object matters to it.

12.7 A type that starts with `billing.` is a type of the kit. `OnEvent` panics on such a type. The vendor has no type with that start, so the webhook never gets one.

### 13. The delivery

13.1 The webhook does three things in the one transaction of ADR 0032 section 8: the insert into `billing_events`, the sync job when the type is in the list, and, for a type with a handler, the insert into `billing_hook_events` with a job of the kind `billing.deliver_event` and the arguments `{"event_id": "..."}`. The row holds `api_version` of the event, as the vendor sent it. The job has 20 tries, as the sync job has. The step of 8.10 is in the same transaction.
Reason: the event row, the object, and the job exist together or not at all. An event that the vendor sends again finds its row and adds nothing.

13.2 The job does these steps.

1. It reads the row. With no row, or with a row that is delivered or failed, it completes.
2. It calls the handler.
3. On no error it opens a transaction, sets `delivered_at` and `object = NULL`, marks the job as completed with `river.JobCompleteTx`, and commits.

13.3 The promise is at least one call for each event with a tenant, while the worker runs inside 9 days. It is not exactly one call. A stop between step 2 and step 3 gives a second call. A handler uses `Event.ID` to do its work one time, for example with a unique column.

13.4 A handler that returns `jobs.Cancel` ends the delivery. The job sets `failed_at` and `object = NULL` in one transaction with its completion, and it writes one error with the event ID.

13.5 The sweep runs in the usage pass.

- A row that is not delivered and not failed, whose `queued_at` is older than 24 hours and whose `received_at` is not older than 9 days, gets a new delivery job. The same transaction sets `queued_at = now`.
- A row that is not delivered and not failed, whose `received_at` is older than 9 days, gets `failed_at = now` and `object = NULL`. The sweep writes one error with the event ID, the type, and the tenant ID.
- A row whose `received_at` is older than 30 days is deleted.

Reason for the first: the 20 tries of one job cover about 8 days. A job row that an operator removed, or that River discarded, must not leave the event open with no worker. A second job for an event whose first job still waits is harmless under 13.3, and one job for each day bounds the number.
Reason for the second: each row reaches an end state. No row stays open for ever.
Reason for 30 days: the row of `billing_events` keeps the event ID with no end, so a late repeat of the vendor still adds nothing after the delete.

13.6 No order. The kit promises no order between two events, and none between the sync and the handler of one event. A handler that needs the plan of the tenant calls `Entitlement` and accepts each answer.
Reason: the vendor states that events can arrive in each order.

13.7 The object. It can hold the name and the email address of the payer. It is in the row until the delivery, which is usually some seconds, and 9 days at most. It is in no log line, in no job argument, and in no error of the kit. The kit does not seal it with ADR 0048.
Reason for the row and not the job arguments: the arguments of a job are visible in each job tool and stay 24 hours after the job. Reason for no seal: the module would need the key ring of ADR 0048 for a value that lives for seconds.
An error text of the handler is text of the app. River stores it in the job row. The docs page tells the owner to put no object text into an error.

### 14. Policy of the app

14.1 The kit starts no timer at a failed payment, and it removes no access. The entitlement follows the status of the subscription, as ADR 0032 section 9 says.

14.2 The grace time is code of the app in its `OnPaymentFailed` handler. `Invoice.AttemptCount` and `Invoice.NextPaymentAttempt` tell it where the vendor is. The docs page shows one example: tell the admins of the tenant at the first failure, and set a flag of the app after the last one.

14.3 The owner enables each hook type at the webhook endpoint of the vendor. `billing check` cannot see that setting, and the docs page says so.

### Part 5: The rest

### 15. The API version pin

15.1 The pin stays `2026-10-28.endive`.
Reason: no field of this ADR needs a newer version. The pages show `2026-11-18.endive` as the current version, and the changelog marks no breaking change for invoices, prices, Checkout, subscriptions, or meter events between the two. That part of the changelog was not read word for word, so entry 6.4 keeps it open.

15.2 The cost of a later move: the constant `stripe.APIVersion`, the version check of the fake, the parser of 1.3, each test of the fake, the API version of the webhook endpoint of each owner, and one live check by the owner. Rule 1.4 turns a mismatch into an error with a `Try:` line.

### 16. The environment variables

This ADR adds no variable. The module reads the variables of ADR 0032 section 15, with no change of class or default.

### 17. The pack and the install path

17.1 The pack `billing` gets the kit migration of 10.1 with the class `seed`, as each kit migration has.

17.2 The pack gets the scaffold file new: `internal/templates/packs/billing/files/api/internal/billing/hooks.go`. It holds `func Hooks(s *kitbilling.Service)` with an empty body and a comment that shows `OnPaymentFailed`. The branch of the module in `internal/templates/packs/api/files/api/cmd/api/main.go.tmpl` and in `internal/templates/packs/jobs/files/api/cmd/worker/main.go.tmpl` calls it after the constructor and before `Register` and `Routes`.

17.3 An app that has the module gets the change with `spinup upgrade`: a new migration, a new scaffold file, and a merged call in the two programs. It needs no codemod. `packs.digest` gets the value `none`.

17.4 `internal/gen/billing/` calls the render of 7.4 and gets no new flag and no new code. A test of the generator proves that both keys reach the generated file.

### 18. Tests and docs

18.1 The tests of the fake bind no socket. They use `Fake.Transport`. They cover: the amount table of 2.2 with the quantity zero, a quantity on a tier limit, and a quantity in the last tier, each refusal of 2.1 and 3.1, the first invoice with and with no trial, a period change with a metered tiered price, a move over three periods in one call, each step of section 5 with each `FinalStatus`, a meter event outside the time limits of S21, and `TestProvenance`.

18.2 The tests of `Event.Invoice` need no database: an object of the fake, an object that is not an invoice, and an event with another `api_version`.

18.3 The tests of the usage need PostgreSQL and use the fake through `Fake.Transport`. Those that guard a rule of this ADR:

- the same key two times adds one quantity, and another quantity under one key gives `ErrUsageKeyReused`,
- a record in a transaction that rolls back adds nothing,
- each refusal of 9.2, and no key text in an error or a log line,
- a tenant with no subscription: `Billable` is false, `unbilled` goes up, and no pass sends an event, also after the tenant got a subscription,
- a Checkout that the person left: the tenant has a customer row and no subscription row. Its use is not billable. Then the tenant completes a Checkout: the pass sends nothing for the old use, and a new use is billable (11.6),
- two meters with the names `meter_31026` and `meter_31761` and equal totals of one tenant: the identifiers are different, and the fake counts both events. One meter name of 100 characters gives an identifier of at most 100 bytes (11.4),
- none of the four tables has a trigger, and a write into each one adds no row to `audit_events` (10.1),
- a stop between the send and the second commit: the next pass sends the same identifier, and the fake counts the value one time,
- a pending target of 24 hours: no send, `unconfirmed` goes up, and one error (11.3),
- the key delete of 10.4, then a retry with the old `At`: refused,
- the period boundary: a use before the period end with a pass after it is on the invoice of the next period (11.5),
- a full flow with `Advance`: a plan with a setup price and a tiered meter price, use above the included units, a period change, and the line amounts of the two invoices,
- the tests of ADR 0032 for API key metering pass with no edit.

18.4 The tests of the hooks need PostgreSQL:

- a type with no handler stores nothing, and a type outside the list with a handler is stored and delivered with no sync,
- the event row, the hook row, and the job are in one transaction: a failed insert of the job leaves no row,
- a repeat of the event adds no second row and no second job,
- a handler error tries again, and the object is still in the row. After a success the object is `NULL`,
- a test hook stops the job after the handler and before the commit: the handler runs a second time with the same `Event.ID`,
- an event of an unknown customer is not delivered,
- each line of the sweep (13.5) with `WithClock`,
- `jobs.Cancel` from a handler (13.4),
- a failed payment of the fake calls `OnPaymentFailed` with `AttemptCount` 1 and a `NextPaymentAttempt`, and the entitlement of the tenant is not changed by the kit,
- `invoice.paid` before `checkout.session.completed`: both the sync and the handler end with no error,
- an event with another `api_version`, through the full path: the webhook stores the row with that version, the job does not call the handler of `OnInvoicePaid`, the row gets `failed_at`, the job makes no second try, and the error holds both versions and a `Try:` line (12.6). A handler of `OnEvent` for the same type gets the event with that `APIVersion`.

18.5 The tests of the Checkout rule need PostgreSQL and use the fake through `Fake.Transport`:

- the item is in the first session, it is not in a session of a tenant with a cancelled subscription, and each refusal of 8.3 sends no request,
- two requests of one tenant at one time, for the same price: both answers hold the same URL, the fake holds one session, and `attempt` is 1 (8.7),
- a second request for another price: the fake shows the first session as `expired`, `CompleteCheckout` of it fails, and the second session is open,
- a request while the first session is complete and no sync ran: 409, and the fake holds one session,
- a test hook stops the route after the commit of step 5: a request with the same digest returns the session of the same key, and a request with another digest gets 409 until the clock passes `expires_at` (8.8),
- a lock that another connection holds for more than 10 seconds: 409 with a `Try:` line, and no request to the vendor,
- two completions: a test makes two sessions with the item in the fake and completes both. The first writes `setup_paid_at`. The second writes one error, calls the handler of `OnSetupPaidTwice` one time with the second session, and makes no refund request (8.10),
- a tenant with `setup_paid_at` and no subscription row gets a session with no item (8.1).

18.6 `docs/build/billing.md` gets three sections: "Bill a one-time item", "Bill what a tenant uses", and "Run code when a payment fails". The third states 13.3, 13.6, 13.7, 14.2, and 14.3. The second states 11.5 and 11.6 in plain words, because both change what a tenant pays.

## Not done, with the reason

- No volume tiers in the fake (2.1).
- No HTTP route for invoices in the fake, and no list function in the client. Reason: the kit reads an invoice only from an event. A route with no caller in the kit cannot be checked against the client.
- No control route of the fake for the clock in dev. Reason: the dev program of ADR 0046 section 5.2 does not serve this fake today. A person who wants a period change in dev uses a test.
- No provenance entries for the routes of ADR 0032 (6.2).
- No one-time item for a tenant that comes back (8.1), and none on the pricing page (8.5).
- No refund by the kit after a second payment of the item (8.10).
- No audit trigger on the four new tables (10.1).
- No send of use from before the first subscription (11.6).
- No usage time at the vendor (11.5). Reason: a use that the vendor accepts and bills on no invoice is lost income with no error.
- No grace timer and no dunning mail in the kit (section 14).
- No order between events (13.6).
- No replay command for a failed hook event. Reason: the sweep tries for 9 days, and the end state is in the log. A command can follow when an owner needs one.
- No newer API version (section 15).

## Consequences

- A test proves a tiered amount, a one-time item, and a failed payment with no vendor account. Each assumed behavior of the fake is marked, so the owner knows what a live check must cover.
- An app bills use with one call in the transaction of its work.
- Use is billed in the period of the send, not of the use. The docs say so.
- A tenant with no live subscription uses the app for free. The app must gate the work if that is wrong for it.
- A tenant has one open Checkout session. A person who selects another price ends the first session, and a person who waits more than 1 hour on the Checkout page starts again.
- The Checkout route now holds one database connection and one advisory lock for the time of its requests to the vendor.
- The app gets payment events at least one time, in a job, with the tenant.
- The webhook now stores the object of an event for a short time. Before this ADR it stored no payload.
- The usage pass has three duties: API key calls, meters of the app, and the sweep of the hook events.

## Notes on acceptance

- The owner accepts billing of usage at send time (sections 11.5–11.6).
- The owner accepts one-hour sessions (sections 8.7–8.9).
- The owner accepts manual handling of duplicate payments (section 8.10).
- The REV-M6c2 rulings amend trials, period changes, and payment events (sections 3.3, 4.2, and 5.2–5.4).
- ADR 0055 section 7 refuses payment actions during operator entry.

## Appendix A: Verification of the claims

| Claim | Evidence (branch `orch/20261209-231500/integration`, read 2026-12-10) |
|---|---|
| The fake has a `Now` option, `Transport`, `CompleteCheckout`, `SetStatus`, `Resend`, and no provenance list | `kit/x/billing/stripe/stripefake/fake.go` |
| `Price` has no `type` and no tier | `kit/x/billing/stripe/types.go` |
| The webhook ignores a type outside its list of nine | `kit/x/billing/webhook.go` (`handledTypes`) |
| The event row and the sync job are in one transaction, and the row holds no payload | `kit/x/billing/webhook.go` (`recordEvent`) |
| The usage pass returns at once with no API key store | `kit/x/billing/usage.go` (`reportUsage`) |
| The checkpoint commits `pending`, sends, and commits `reported`, under an advisory lock for each tenant | `kit/x/billing/usage.go` (`reportTenant`) |
| The API key identifier forms | `kit/x/billing/usage.go` (`meterIdentifier`) |
| The tenant is the primary key of `billing_customers` | the kit migration 00017 of ADR 0043 section 12.1 |
| `Entitlement(ctx, tenantID)` exists | the file `gate.go` of the package |
| `[billing]` refuses an unknown key | ADR 0032 section 3.4, `internal/project/billing.go` |
| `billing-drift` compares the generated files with a new render | `internal/doctor/billingdrift/` |
| The pinned version | `kit/x/billing/stripe/types.go` (`APIVersion`) |
| A meter event identifier is unique for at least 24 hours, its maximum length is 100 characters, and the timestamp limits are 35 days and 5 minutes | `https://docs.stripe.com/api/billing/meter-event/create` |
| The Checkout route sends the create request with an empty key, and the guard against a live subscription runs before it | `kit/x/billing/routes.go` (`checkout`, `hasLiveSubscription`) |
| The route makes the customer before the session | `kit/x/billing/routes.go` (`ensureCustomer`) |
| A session can be ended only in the status `open`, and a person cannot complete it after that | `https://docs.stripe.com/api/checkout/sessions/expire` |
| `expires_at` is from 30 minutes to 24 hours after the creation | `https://docs.stripe.com/api/checkout/sessions/create` |
| Only `billing_customers`, `billing_subscriptions`, and `billing_entitlements` have audit triggers today | the kit migrations 00010 and 00017 of the pack `billing` |
| The row trigger copies the row into `audit_events`, and that table refuses each update | the kit migration 00006 of the pack `audit`, ADR 0043 section 3 |
| The names `meter_31026` and `meter_31761` have the same first 8 hex characters of the SHA-256 | computed in this lane on 2026-12-10: both digests start with `22cb515c` |
| The vendor can accept late usage and bill it on no invoice | `https://docs.stripe.com/billing/subscriptions/usage-based/configure-grace-period` |
| Events can arrive in each order | `https://docs.stripe.com/billing/subscriptions/webhooks` |

## Appendix B: Units

- M6c-1 is the unit of ADR 0051. It does not depend on this ADR.
- M6c-2: the client types of section 1 and the fake (sections 2 to 6). It depends on no other unit of this step. It needs the check `devfakes.CheckFacts` of ADR 0049 (the unit M3c-2).
- M6c-3: the migration of 10.1, the two keys in the kit (`Plan.SetupPrice`, `Config.Meters`), the Checkout rule with the one open session (section 8), `billing check`, the generator, and the drift test (part 2). After M6c-2 and after the shared-file change of 7.4.
- M6c-4: `RecordUsage` and the usage pass (part 3). After M6c-3.
- M6c-5: the hooks, the delivery, the sweep, the hook event of 8.10, the scaffold file, the two program templates, and the docs sections (part 4, section 17, 18.6). After M6c-4, and after the unit M5c-3 of ADR 0054, which edits the same two program templates.
