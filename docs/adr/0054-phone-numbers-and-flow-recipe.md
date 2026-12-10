# ADR 0054: Phone numbers through the texts adapter, and a docs recipe for a flow with steps

Status: proposed (lane ARCH4, 2026-12-10). The lanes build from it, and the owner reviews it after.
Date: 2026-12-10
Extends: ADR 0050 (texts), sections 3, 4, 7, 8, 9, 10, 12, and 13
Related: ADR 0045 (the outbound HTTP client), ADR 0046 (the voice provider and the fake rules), ADR 0039 (the embed layout), ADR 0043 (tenancy)

## Context

ADR 0050 section 7.3 says that the kit buys no number. The owner gets each number in the console of the vendor and gives it to a tenant with `SetNumber`.
That is manual work for each new tenant. An app whose tenants sign up by themselves needs the number in its setup flow.

A purchase is not like each other call of the kit. It costs money each month, and a second purchase by mistake costs it two times.
So this ADR is mostly about the guard around one request.

The owner fixed these points before this ADR. They are not open here.

- A purchase needs an explicit call with a tenant and an idempotency key.
- No retry of the kit buys a number.
- No dev run and no test buys a number at the real vendor.

Part 1 is an amendment of ADR 0050. It names each statement that it replaces. Part 2 is a docs page with no kit code.

## Decisions

### Part 1: Phone numbers

### 1. Promise and limits

1.1 One order key of a tenant makes at most one purchase request, for ever. A second call with the key returns the state of the order. It never sends the purchase a second time.

1.2 The transport boundary. `NumberProvider.BuyNumber` of the adapter is one `httpc.Do` call. The request is a `POST` with no idempotency header, so the standard transport of Go does not send it a second time after a byte left the process (ADR 0045 section 2.7). No code of the kit calls `BuyNumber` of the adapter except step 3 of section 3.2.

1.3 The promise depends on the vendor in one point: the kit cannot know what the vendor did when no complete answer arrived. The order then has the state `unknown`, and a read at the vendor settles it (section 4). A number is unique, so that read is a proof. No guess is involved.

1.4 Statement 7.3 of ADR 0050 is replaced by: "A tenant with no number can send no text and gets no reply. The app gives a number to a tenant with `SetNumber`, for a number that the owner got in the console of the vendor, or with `BuyNumber` of ADR 0054." The entry "no purchase of a number" in the section "Not done" of ADR 0050 is removed. The other parts of that entry stay.

1.5 The kit buys a number for texts. It sets no voice address on the number, and it tells no voice vendor about it (see "Not done").

### 2. The neutral types

The file is new: `kit/x/sms/numbers.go`. The package is the package of ADR 0050 (new: `kit/x/sms/`).

```go
// NumberSearch is the filter of a search for numbers that the vendor offers.
type NumberSearch struct {
	// Country is the ISO 3166-1 code with two letters, for example "US". Required.
	Country string
	// AreaCode is an area code in digits. Optional.
	AreaCode string
	// Contains is a part of the number in digits. Optional.
	Contains string
	// Limit is the maximum number of results: 1 to 50. Zero means 10.
	Limit int
}

// AvailableNumber is one number that the vendor offers.
type AvailableNumber struct {
	// Number is in E.164 form.
	Number                    string
	Locality, Region, Country string
	SMS, MMS, Voice           bool
}

// OwnedNumber is a number of the account at the vendor.
type OwnedNumber struct {
	// ProviderID is the ID of the number at the vendor.
	ProviderID string
	Number     string
}

// ErrNumberNotOwned marks a number that the account at the vendor does not have.
var ErrNumberNotOwned = errors.New("sms: the account at the vendor does not have the number")

// NumberProvider is the number side of an adapter.
type NumberProvider interface {
	// SearchNumbers returns numbers that can send and get texts and that need no address record.
	SearchNumbers(ctx context.Context, q NumberSearch) ([]AvailableNumber, error)
	// BuyNumber buys one number and sets inboundURL as the address for texts to it.
	// It sends one request and never a second one. Each error is a *BuyError.
	BuyNumber(ctx context.Context, number, inboundURL string) (OwnedNumber, error)
	// FindNumber returns the number of the account, or ErrNumberNotOwned. It is a read.
	FindNumber(ctx context.Context, number string) (OwnedNumber, error)
	// ReleaseNumber gives the number back to the vendor. A number that the account
	// does not have is a success.
	ReleaseNumber(ctx context.Context, providerID string) error
}

// BuyError is the result of a purchase request that did not buy.
type BuyError struct {
	// Refused is true when the vendor answered that it did not buy. False means that no answer says what the vendor did.
	Refused bool
	// Code is a short code of the vendor or of the adapter. It matches ^[a-z0-9][a-z0-9_]{0,63}$.
	Code string
}

// OrderStatus is the state of an order.
type OrderStatus string

const (
	OrderStarted   OrderStatus = "started"   // the row exists, and the result of the request is not stored yet
	OrderBought    OrderStatus = "bought"    // the tenant has the number
	OrderFailed    OrderStatus = "failed"    // the vendor did not buy. The key is used up.
	OrderUnknown   OrderStatus = "unknown"   // no answer says what the vendor did
	OrderReleasing OrderStatus = "releasing" // a release started
	OrderReleased  OrderStatus = "released"  // the number is back at the vendor
)

// NumberOrder is one order of a tenant.
type NumberOrder struct {
	ID         int64
	TenantID   int64
	Key        string
	Number     string
	Status     OrderStatus
	Code       string
	ProviderID string
	CreatedAt  time.Time
	UpdatedAt  time.Time
}
```

2.1 `BuyError.Error` holds the code and no text of the vendor. An order row and a log line hold the code, the order ID, and the tenant ID.

2.2 No type holds a vendor word. The test of ADR 0050 for neutral names covers the new names.

### 3. The service

```go
// WithNumbers gives the service the number side of the adapter and the address for texts to a bought number.
func WithNumbers(p NumberProvider, inboundURL string) Option

// WithMaxNumbers sets the maximum number of live orders of one tenant. The default is 1.
func WithMaxNumbers(n int) Option

// SearchNumbers returns numbers that the vendor offers.
func (s *Service) SearchNumbers(ctx context.Context, tenantID int64, q NumberSearch) ([]AvailableNumber, error)

// BuyNumber buys number for the tenant, or returns the order that key made before.
// key is the idempotency key of the app: 1 to 200 bytes of printable ASCII.
func (s *Service) BuyNumber(ctx context.Context, tenantID int64, number, key string) (NumberOrder, error)

// ReleaseNumber gives a number that the kit bought back to the vendor and removes it from the tenant.
func (s *Service) ReleaseNumber(ctx context.Context, tenantID int64, number string) error

// NumberOrders returns the orders of a tenant, the newest first.
func (s *Service) NumberOrders(ctx context.Context, q Querier, tenantID int64) ([]NumberOrder, error)

// ReleaseTenantNumbers settles and releases each order of a tenant and deletes the order rows.
// It returns the number of released numbers. It is the hook for the later ADR of tenant removal.
func (s *Service) ReleaseTenantNumbers(ctx context.Context, tenantID int64) (int, error)

var (
	// ErrOrderKeyReused marks a key that exists with another number.
	ErrOrderKeyReused = errors.New("sms: the order key exists with another number")
	// ErrPurchaseRefused marks a purchase that the guard of section 5 refused.
	ErrPurchaseRefused = errors.New("sms: a purchase is not allowed here")
)
```

3.1 `BuyNumber` returns a nil error with the order for each state. The caller reads `Status`. An error means that the service could not make or read the order: a bad value, a guard of section 5, or the database.
Reason: `failed` and `unknown` are results that the app must store and show. They are not faults of the call.

3.2 The steps of `BuyNumber`.

1. It checks the tenant ID, the E.164 form of the number, and the form of the key. It checks the guard of section 5.
2. In one transaction it takes a transaction advisory lock for the tenant, and it inserts the order row with the state `started` and `ON CONFLICT (tenant_id, key) DO NOTHING`.
   - When a row with the key exists: another number gives `ErrOrderKeyReused`. A state of `bought`, `failed`, `releasing`, or `released` returns the row. A state of `started` or `unknown` goes to section 4. In no case does the call reach step 3.
   - Before the insert it counts the live orders of the tenant (`started`, `unknown`, `bought`, `releasing`). At the maximum of `WithMaxNumbers` it returns an error with a `Try:` line and inserts nothing.
   - A live order of another key or tenant for the same number fails the insert on the index of 6.1, and the call returns an error with a `Try:` line.
3. After the commit it calls `NumberProvider.BuyNumber` one time.
4. In a second transaction it stores the result. A bought number sets `bought` and the provider ID, and inserts the number into `sms_numbers` for the tenant. A `BuyError` with `Refused` sets `failed` and the code. Each other error sets `unknown` and the code.

3.3 A stop of the process between step 3 and step 4 leaves the row in `started`. Section 4 settles it.

3.4 A success answer always wins. Step 4 sets `bought` also when the sweep of section 4 set `failed` in the time between.
Reason: the answer of the vendor is the proof that the account has the number. A row that says `failed` for a number that costs money is the worst state.

3.5 A `failed` order uses up its key. The app starts a new purchase with a new key, and that is a new decision of a person or of the flow.
Reason: a key that could buy again after a failure would let a retry loop buy with no person in it.

3.6 The docs page tells the app where the key comes from: a row of the app that exists before the call, for example the setup row of the tenant with a counter that a person raises with a button. A job that runs again then sends the same key.

3.7 `SearchNumbers` costs no money in the kit and stores nothing. The service passes the filter to the adapter. The tenant ID is for the log line only.

3.8 `ReleaseNumber` works only for a number with a `bought` order of the tenant. For a number that the owner gave with `SetNumber` it returns an error whose `Try:` line names `RemoveNumber` and the console of the vendor.
Reason: the kit releases what the kit bought. It does not delete a number that a person bought by hand.

3.9 The steps of `ReleaseNumber`: set `releasing` and commit. Call `NumberProvider.ReleaseNumber`. In a second transaction set `released` and delete the row of `sms_numbers`. A repeat of the call is safe, because a number that the account does not have is a success of the adapter.

3.10 A release cannot be undone. The vendor can give the number to another customer. The docs page says so, and it tells the app to ask the person before the call.

### 4. An order that is not settled

4.1 An order in `started` that is older than 2 minutes, and each order in `unknown`, is settled by a read: `NumberProvider.FindNumber`. When the account has the number, the order gets `bought` with the provider ID, and `sms_numbers` gets the row. When the account does not have it, the order gets `failed` with the code `not_bought`.

4.2 Two callers settle. `BuyNumber` with the key of the order does it in the call. The worker does it each 15 minutes for each open order, with the periodic job `sms.settle_orders` that `Service.Work` adds.
Reason for the worker: an app that never calls again must not leave an order open. Each order reaches `bought` or `failed`.

4.3 An order in `started` that is younger than 2 minutes is returned as it is, with no read.
Reason: the purchase request of another process can still run. Its time limit is 30 seconds. A read in that time could say "not owned" one second before the vendor buys.

4.4 The settle never sends a purchase. It is a `GET`, and the adapter can try it again.

4.5 The worker also finishes each order in `releasing` that is older than 2 minutes: it calls `NumberProvider.ReleaseNumber` again and stores `released`.

4.6 When the read fails, the order keeps its state, and the job fails so that River tries again. The error holds the order ID and no number.

### 5. The guard

5.1 The service refuses `BuyNumber` with `ErrPurchaseRefused`, and makes no row and no request, in each of these cases:

- no `WithNumbers` option,
- an empty inbound address,
- the adapter says that a purchase is not allowed (5.2).

5.2 The rule of the adapter. `Provider.BuyNumber` checks one value that `New` computed, before it builds a request.

| Base URL of the adapter (ADR 0050 section 9.2) | Environment | Purchase |
|---|---|---|
| The real address of the vendor, with the standard transport | `production` | allowed |
| The real address of the vendor, with the standard transport | each other value | refused |
| A value of `TWILIO_API_BASE`, or the dev server of `SPINUP_DEV_FAKES` | each value that reaches this row | allowed: the target is a fake |
| Each address, with `WithTransport` | each value | allowed: the target is the transport of a test |

Reason: `TWILIO_API_BASE` in production fails the start (ADR 0045 section 4.3), so the third row is never production. So a real purchase needs production, and a dev machine with real credentials in its shell cannot buy. The refusal ends with `Try: use the fake in dev (SPINUP_DEV_FAKES), or run the purchase in production.`

How the service knows the answer before it makes a row. The package `sms` has one optional interface.

```go
// PurchaseGuard is an optional part of a NumberProvider.
// CanBuy returns nil, or an error that says why a purchase is not allowed in this process.
type PurchaseGuard interface {
	CanBuy() error
}
```

The service calls `CanBuy` in step 1 of 3.2, before the insert, when the provider implements the interface. An error gives `ErrPurchaseRefused`, with no row and no used key. The adapter implements it with the value of the table. `Provider.BuyNumber` checks the same value again and returns a `BuyError` with `Refused` and the code `not_allowed`, with no request.
Reason for the two checks: the first keeps the key free, so the same key can buy in the correct environment. The second holds for a caller that uses the adapter with no service.

5.3 Staging. The generated deploy sets `SPINUP_ENV=production` for staging also (ADR 0045 section 4.3). A staging host with real credentials can therefore buy a number. The docs page tells the owner to give staging no credentials of the vendor, or an account of its own.

5.4 The kit does not use the test credentials of the vendor. Reason: with them the vendor serves only a part of its API, and the search and the release are not in that part.

5.5 An empty inbound address is refused. Reason: a bought number with no address gets no reply, and the stop word of a person would then never reach the ledger of ADR 0050 section 6.

5.6 The maximum of live orders for a tenant is `SMS_MAX_NUMBERS` (default 1).
Reason: the key rule stops a repeat. It does not stop a bug that makes a new key in a loop. The maximum bounds the money of that bug.

### 6. The store

6.1 The kit migration is new: `internal/templates/packs/sms/files/api/db/kit/00022_sms_number_orders.sql`. The pack is the pack of ADR 0050 (new: `internal/templates/packs/sms/`).

```sql
CREATE TABLE sms_number_orders (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    tenant_id bigint NOT NULL REFERENCES tenants(id),
    key text NOT NULL CONSTRAINT sms_number_orders_key_check CHECK (octet_length(key) BETWEEN 1 AND 200),
    number text NOT NULL CONSTRAINT sms_number_orders_number_check CHECK (number ~ '^\+[1-9][0-9]{6,14}$'),
    status text NOT NULL CONSTRAINT sms_number_orders_status_check
        CHECK (status IN ('started', 'bought', 'failed', 'unknown', 'releasing', 'released')),
    code text NOT NULL DEFAULT '',
    provider_id text NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT sms_number_orders_key_unique UNIQUE (tenant_id, key)
);
CREATE UNIQUE INDEX sms_number_orders_live_number_idx ON sms_number_orders (number)
    WHERE status IN ('started', 'bought', 'unknown', 'releasing');
CREATE INDEX sms_number_orders_open_idx ON sms_number_orders (updated_at)
    WHERE status IN ('started', 'unknown', 'releasing');
```

6.2 Where a number is stored. The sender number of a tenant is a row of `sms_numbers`, as in ADR 0050 section 7. The order row holds the same number, the ID of the number at the vendor, and the state of the purchase. A bought number is in both tables. A number of `SetNumber` is only in the first.

6.3 The foreign key of the order table has no `ON DELETE CASCADE`. A delete of a tenant with an order row fails.
Reason: a cascade would delete the only row that names a number that costs money each month. The delete must first release the numbers (6.5).
This differs from the other tenant tables of the kit on purpose, and the table of ADR 0050 section 8.6 gets the two rows of 6.6.

6.4 An order row has no prune by age.
Reason: the row holds the key. A delete of a `failed` or `released` row would let the same key buy again. The rows are few: an order is an act of a person.

6.5 Tenant removal. `ReleaseTenantNumbers` does these steps for a tenant: it settles each open order (section 4) with no wait of 2 minutes, releases each `bought` order (3.9), and then deletes the order rows of the tenant. When a step fails, it stops with the error and deletes nothing, and a second call goes on. The later ADR of tenant removal calls it before `PurgeTenant` and before the delete of the tenant.
The call has no wait of 2 minutes because the removal first stops the requests of the tenant. That stop is a duty of the later ADR, and this ADR states it as a condition.

6.6 Two rows are added to the table of ADR 0050 section 8.6.

| Place | Holds | How long | Tenant removal |
|---|---|---|---|
| `sms_number_orders` | The sender number of the tenant, the ID of the number at the vendor, and the order key | For the life of the tenant (6.4) | `ReleaseTenantNumbers` releases and deletes. The foreign key blocks a delete with no call. |
| The vendor | The number in the account of the owner | Until a release | `ReleaseTenantNumbers` |

6.7 A sender number is a number of a business. It is not the number of a person, so the order table can show it, and the command of section 9 prints it. The order key is text of the app. It is in the row and in no log line.

6.8 The order table is a kit table. The schema assertion of ADR 0043 section 8.6 skips it with `SkipTablesOf`, as ADR 0050 section 8.11 says for the other tables. It gets no audit trigger. Reason: the row is itself the record of the purchase, and the status only moves forward.

### 7. The Twilio adapter

The adapter is the package of ADR 0050 section 9 (new: `kit/x/sms/twilio/`). `*Provider` now also implements `sms.NumberProvider`. Each call uses HTTP Basic, as each call of that section does.

| Method | Call |
|---|---|
| `SearchNumbers` | `GET /2010-04-01/Accounts/<account SID>/AvailablePhoneNumbers/<country>/Local.json` with `SmsEnabled=true`, `PageSize`, and `AreaCode` and `Contains` when they are set |
| `BuyNumber` | `POST /2010-04-01/Accounts/<account SID>/IncomingPhoneNumbers.json` with a form body of `PhoneNumber`, `SmsUrl`, and `SmsMethod=POST` |
| `FindNumber` | `GET /2010-04-01/Accounts/<account SID>/IncomingPhoneNumbers.json` with `PhoneNumber` |
| `ReleaseNumber` | `DELETE /2010-04-01/Accounts/<account SID>/IncomingPhoneNumbers/<number SID>.json` |

7.1 `SearchNumbers` drops each result whose `address_requirements` is not `none`, and each result with no `sms` capability. It asks the vendor for three times the limit, at most 150, and returns at most the limit.
Reason: such a number needs an address record or a regulatory record in the purchase. The kit sends none, so the purchase would fail after the person chose the number.

7.2 The purchase names the exact number. It never sends `AreaCode`.
Reason: with an area code the vendor picks a number. A person or the flow must pick it, and the key must name it.

7.3 The purchase sends no voice address, no address record, and no bundle. Its time limit is 30 seconds.

7.4 The result of the purchase.

| Answer | Result |
|---|---|
| A 2xx status with a JSON body that has `sid` and `phone_number` | Bought. The provider ID is the `sid`. |
| A 4xx status | `BuyError` with `Refused`. The code is the code of the vendor as text, for example `21422`, or `http_<status>` with no readable code. |
| A 2xx status with no `sid`, a 3xx status, a 5xx status, a time limit, or each network error | `BuyError` with no `Refused`, and the code `http_<status>`, `timeout`, or `network` |

The adapter does not try to prove that no byte left the process. Each network error is the third row, and the read of section 4 settles it.
Reason for the second row: a 4xx answer says that the vendor did not do the work. This holds for 401, 403, and 429 also, and each one uses up the key (3.5). The cost is one more click of a person after a bad credential, and that is correct for a call that spends money.

7.5 `FindNumber` reads the list with the filter. One entry whose `phone_number` equals the number is the result. An empty list is `ErrNumberNotOwned`. The adapter tries the read up to 3 times with `httpc.Retry` after a network error, a 429, or a 5xx.

7.6 `ReleaseNumber` treats a 2xx status and the status 404 as a success. Each other answer is an error with the status and no body. It is a `DELETE` of one ID, and a repeat is safe, so the adapter tries it up to 3 times as 7.5 does.

7.7 `SearchNumbers` is a read with the same retry rule. An answer of 404 is an error that says that the vendor has no numbers of that kind for the country.

7.8 The log and error rule of ADR 0050 section 9.6 holds. A path of these calls holds the account SID and the number SID, which are IDs. A query of the search and of the find holds a sender number or an area code, which are not data of a person.

### 8. The fake and its provenance

8.1 The fake of ADR 0050 section 10 (new: `kit/x/sms/twilio/twiliofake/`) serves the four calls of section 7. It gets two methods.

```go
// Offer sets the numbers that a search returns and that a purchase accepts.
func (f *Fake) Offer(numbers ...string)

// Owned returns the numbers of the account with their inbound addresses.
func (f *Fake) Owned() []OwnedNumber
```

8.2 With no `Offer` call, the fake offers five numbers of the range that is reserved for fiction: for the area code of the search, or for 555 with no area code, the numbers end in `5550100` to `5550104`. So a setup flow in dev shows numbers with no setup, and no number of a real person is in a test.

8.3 A bought number is a sender number of the fake with the inbound address of `SmsUrl`, as a number of `AddNumber` is. A released number is not. `FailNext` of ADR 0050 works for the new paths.

8.4 The fake gets no new control route. Reason: 8.2 covers dev, and a test uses the methods.

8.5 The new entries of `twiliofake.Provenance`. Each page is under `https://www.twilio.com/docs/`, and each one was read on 2026-12-10. That day is also the date of each entry with no page. The IDs go on from ADR 0050 section 10.5.

| ID | Behavior of the fake | Page | Status |
|---|---|---|---|
| T19 | A search is `GET .../AvailablePhoneNumbers/{CountryCode}/Local.json` with the filters `AreaCode`, `Contains`, `SmsEnabled`, and `PageSize`. The answer has the list `available_phone_numbers`, and an entry has `phone_number`, `locality`, `region`, `iso_country`, `address_requirements`, and `capabilities` with `voice`, `sms`, and `mms`. | `phone-numbers/api/availablephonenumberlocal-resource` | verified |
| T20 | A search with no match answers 200 with an empty list. | none | assumed. Reason: the page does not show the answer of a search with no match. |
| T21 | A purchase is `POST .../IncomingPhoneNumbers.json` with `PhoneNumber`, `SmsUrl`, and `SmsMethod`. The answer is 201 with `sid` (it starts with `PN`), `phone_number`, `capabilities`, and `sms_url`. | `phone-numbers/api/incomingphonenumber-resource` | partly: the page states the call and the fields. The status 201 is a guess. The adapter accepts each 2xx status. |
| T22 | A purchase of a number that the fake does not offer, or that the account has, answers 400 with the code 21422. | `api/errors/21422` | partly: the page states the code and its cause. The status is a guess. |
| T23 | A list with the filter `PhoneNumber` returns the number of the account with that exact value, in the list `incoming_phone_numbers`. | `phone-numbers/api/incomingphonenumber-resource` | partly: the page shows the filter with an exact value. The name of the list is from the example of the page. |
| T24 | A release is `DELETE .../IncomingPhoneNumbers/{Sid}.json` and answers 204. An unknown SID answers 404. | `phone-numbers/api/incomingphonenumber-resource` | partly: the page states the call. Both statuses are from the general table of `usage/twilios-response`. |
| T25 | A text to a bought number goes to its `SmsUrl`. | `phone-numbers/api/incomingphonenumber-resource` | verified: the page states the property `sms_url`. |
| T26 | A bought number is in the list of T23 at once. | none | assumed. Reason: no page states how fast a new number shows in a read. Rule 4.3 waits 2 minutes before a read decides. |
| T27 | A released number sends no text and gets none. | `phone-numbers/api/incomingphonenumber-resource` | partly: the page says that the vendor can give a released number to another customer. |
| T28 | The fake ignores an idempotency header on a purchase. | none | assumed. Reason: the pages that were read name no idempotency value for this call. |
| T29 | The fake offers five fiction numbers by default (8.2), and `Offer` and `Owned` are methods. | none | control. Reason: dev needs numbers with no vendor account, and a test needs the result. They are no HTTP routes. |

8.6 Not verified, and so open in the design:

- The status of each answer of the three write and read calls (T21, T22, T24). The adapter depends only on the class of the status (7.4, 7.6).
- When the vendor starts to bill a number, and whether a release in the first month gives money back.
- Whether a search costs money or has its own rate limit.
- How fast a new number shows in the list (T26).
- The error codes for a number that needs an address record. Rule 7.1 avoids the case, and rule 7.4 covers it as a 4xx answer.
- The registration of a sender number with the carriers. ADR 0050 leaves it to the owner. A number that the kit buys is not registered by the purchase, and the vendor can block its texts until the owner did that work. The docs page says so in its first section.

### 9. The command, the variables, the wiring, and the tests

9.1 The command of ADR 0050 section 12 gets one line.

| Command of the app binary | Output |
|---|---|
| `sms numbers [--tenant <id>]` | One line for each order, newest first: the order ID, the tenant, the number, the status, the code, the provider ID, and the times. It never prints a key. |

9.2 The environment variables. The table of ADR 0050 section 13 gets one row. Each other variable keeps its class and its default. `sms.Env` gets the field `MaxNumbers int` with `env:"SMS_MAX_NUMBERS"` and `default:"1"`, and `Env.Options` returns `WithMaxNumbers`.

| Name | Secret | Default | Meaning |
|---|---|---|---|
| `SMS_MAX_NUMBERS` | no | `1` | The maximum number of live number orders of one tenant. The range is 1 to 100. A value outside it fails the start. |

9.3 The wiring. The branch of the module in the two program templates (ADR 0050 section 11.3) passes `kitsms.WithNumbers(provider, url)` when the adapter and the receiver exist. `url` is the address that the webhooks module gives for the source of the receiver, the same one that `webhooks urls` prints. The unit uses the function of ADR 0044 for it and adds none.

9.4 An app that has the module gets the change with `spinup upgrade`: one new migration and a merged line in the two programs. It needs no codemod. The digest note is `none`.

9.5 The tests of the adapter use `Fake.Transport` and bind no socket: each row of the table of 7.4 with the count of requests, a transport that fails before the send and one that fails after it (one request each, and no `Refused`), each row of the table of 5.2, the filter of 7.1, the retry of 7.5, a release of an unknown SID, and no body text in an error. `TestProvenance` covers the four new paths.

9.6 The tests of the service need PostgreSQL. They use a `NumberProvider` of the test that records each call. Those that guard a rule:

- the same key two times: one purchase call, and the same order,
- the same key with another number: `ErrOrderKeyReused`, and no call,
- a `failed` order and the same key again: no call (3.5),
- two goroutines with one key: one purchase call,
- two tenants and one number: one order, and the other call fails on the index,
- the maximum of 5.6: the second order of a tenant is refused with no call,
- a result with no `Refused`: the order is `unknown`. The settle with a provider that has the number gives `bought` and the row of `sms_numbers`. With a provider that does not have it, it gives `failed`,
- a `started` order of one minute is not settled, and one of three minutes is (4.3), with `WithClock`,
- a success answer after the sweep set `failed`: the order is `bought` (3.4),
- each case of 5.1: `ErrPurchaseRefused`, no row, and no call,
- `ReleaseNumber` for a `SetNumber` number is refused, and for a bought number it removes the row of `sms_numbers`. A stop after the vendor call leaves `releasing`, and the worker finishes it,
- a delete of a tenant with an order row fails. After `ReleaseTenantNumbers` it passes,
- no log line and no error holds an order key.

9.7 One flow test needs PostgreSQL and uses the fake through `Fake.Transport`: a search, a purchase, an inbound `STOP` to the bought number that reaches the ledger, and a release.

9.8 The page of ADR 0050 (new: `docs/build/texts.md`) gets a section "Buy a number for a tenant". It states, in this order: the carrier registration of 8.6, the guard of section 5 with the staging rule, where the key comes from (3.6), the states of an order with what the app shows for each, the release and that it cannot be undone, and the dev flow with the fiction numbers.

### Part 2: A docs recipe for a flow with steps

### 10. The page

10.1 The page is new: `docs/build/multi-step-flows.md`, with the title "A flow with steps" and the parent "Build your app". It adds no kit code, no generator, and no template. The unit adds the page to each list that the docs tests demand.
Reason: a flow with steps is a table, some handlers, and one page. Each part exists in the kit. A generator would fix a shape that each app changes.

10.2 The example of the page is neutral: a setup flow of a workspace with three steps, `profile`, `number`, and `done`. It names no product and no business.

10.3 The content, in this order.

1. The rule of the page in two sentences: the server knows the step, and the browser only shows it.
2. The table. One row for each tenant in a table of the app, with the tenant as the primary key, a `step` column with a `CHECK` list, the values of the finished steps in typed columns, and `updated_at`. The migration comes from `spinup g migration`. Each statement has the tenant predicate of ADR 0043.
3. The API. One read route that returns the step and the saved values, and one write route for each step. A write route validates its input, does the work of the step, and moves the step with `UPDATE ... WHERE tenant_id = $1 AND step = $2`, in one transaction. With no updated row it answers 409, and the page loads the state again.
4. Why the compare in the update matters: two tabs, a double click, and a browser "back" cannot skip a step or do one twice.
5. A step with a side effect at a vendor. The example is `BuyNumber` of part 1, with the key `setup:<tenant ID>:number:<counter>`. The counter is a column of the row, and only the button "choose another number" raises it. The step stores the order ID and moves on when the order is `bought`. For `unknown` it shows "we are checking" and reads the order again.
6. The page of the web app, in the embed layout of ADR 0039: one route with a universal `load` in `+page.ts` that reads the state from the API, and one component for each step. The form uses the superforms pattern of the resource pages (ADR 0015).
7. The guard. The layout `load` of the signed-in area sends a tenant whose flow is not `done` to the flow route. It uses the guards of `web/src/lib/auth.ts`. A direct address of a later step shows the step of the server.
8. Resume after sign-out. The page keeps nothing in the browser store. After a new sign-in, the `load` reads the row, and the person is on the same step with the saved values. The page states which values of a half-filled form are lost: those that the person did not submit.
9. Roles. Only the admin role of the tenant can write a step. A member sees a page that says that setup is not complete.
10. One browser test, with its full text: sign up, submit step 1, sign out, sign in, and expect step 2 with the saved value of step 1. Then open the address of step 3 and expect step 2.
11. A Go test of the write route for the 409 case.
12. What the recipe does not cover: a flow for a person with no account, a flow with branches, and a step that waits for a webhook. For the last one it links to the webhooks page.

10.4 The runnable blocks. The page has two blocks that `make doctest` runs: the `spinup g migration` command of step 2 and the `spinup g page` command of step 6. Each other `console` block has the mark `<!-- doctest: skip -->`: the browser test needs a browser, and the Go test needs PostgreSQL. The unit checks the exact form of the two commands against the pages under `docs/commands/`.

10.5 The page follows the writing guide of the docs. Its text has no word that `internal/repocheck` refuses, and its commands use `bun --bun run`.

10.6 The page of the index, `docs/build/index.md`, gets one line for the new page.

## Not done, with the reason

- No voice address on a bought number, and no import of the number at the voice vendor. Reason: `voice.Provider.BindNumber` of ADR 0046 needs a number that the voice vendor knows, and ADR 0046 imports none. A number for calls and texts at two vendors needs a phone trunk between them. ADR 0050 section 10.6 lists that question as not verified. The notes of the lane name it as the open point of the first user.
- No purchase by area code only (7.2), no number that needs an address record (7.1), no toll-free number, and no short code. Reason: the first user needs a local number.
- No carrier registration (8.6).
- No move of a number from one tenant to another. Reason: a release and a new purchase is the safe path, and the consent ledger is for each tenant.
- No list of each number of the vendor account, and no check for a number that no row names. Reason: rule 6.3 makes it hard to lose a row. A check command can follow when an owner needs one.
- No purchase from a retry of the kit, and no second request for a key (1.1, 3.5).
- No use of the test credentials of the vendor (5.4).
- No generator and no kit type for a flow with steps (10.1).

## Consequences

- An app can give a new tenant a number in its setup flow, with no work of the owner in the console.
- One key buys at most one number. An order with no clear answer is settled by a read, and no order stays open.
- A purchase at the real vendor needs the production environment.
- A tenant with a number order cannot be deleted before its numbers are released. The later ADR of tenant removal must call the hook.
- The sender registration with the carriers stays manual work of the owner, and a bought number can be blocked until it is done.
- The docs get one recipe that shows the pattern for server state, resume, and a step that spends money.

## Appendix A: Verification of the claims

| Claim | Evidence (read 2026-12-10) |
|---|---|
| ADR 0050 says that the kit buys no number | ADR 0050 section 7.3 and its section "Not done" |
| The service has `SetNumber`, `RemoveNumber`, `Numbers`, `PurgeTenant`, `Work`, and `Command` | ADR 0050 section 4 |
| The adapter has the base URL table, `WithTransport`, and HTTP Basic | ADR 0050 sections 9.1 to 9.3 |
| The fake has `AddNumber`, `FailNext`, `Transport`, and a provenance list that ends at T18 | ADR 0050 section 10 |
| The transport does not send a `POST` with no idempotency header again after a byte left | ADR 0045 section 2.7 |
| `_API_BASE` in production fails the start, and staging is production | ADR 0045 section 4.3 |
| The test credentials of the vendor serve only a part of the API | `https://www.twilio.com/docs/iam/test-credentials` |
| A released number can go to another customer | `https://www.twilio.com/docs/phone-numbers/api/incomingphonenumber-resource` |
| The code 21422 | `https://www.twilio.com/docs/api/errors/21422` |
| `BindNumber` needs a number at the voice vendor | ADR 0046 section 2 |
| The embed layout has a universal `load` and the guards of `web/src/lib/auth.ts` | ADR 0039 section 10 |
| The docs pages of `docs/build/` have a front matter with a parent, and a `console` block runs unless it has the skip mark | `docs/build/jobs.md` |
| The packages and the pack of ADR 0050 are not in the base of this lane | They carry the mark `new:` here for that reason. The units of ADR 0050 make them. |

## Appendix B: Units

- M5c-1: the neutral types, the migration, the service functions, the settle job, the command line, and the variable (sections 2 to 6, 9.1, 9.2, 9.6). It needs PostgreSQL. It depends on the units of ADR 0050.
- M5c-2: the adapter and the fake (sections 5.2, 7, 8, and 9.5). It binds no socket. After M5c-1.
- M5c-3: the wiring in the two program templates, the flow test, and the docs section (9.3, 9.4, 9.7, 9.8). After M5c-2.
- M5c-4: the docs recipe (part 2). After M5c-3, because step 5 of the page names `BuyNumber`.
