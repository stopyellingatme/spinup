# ADR 0054: Phone numbers through the texts adapter, and a docs recipe for a flow with steps

Status: accepted (owner, 2026-12-12).
Date: 2026-12-10
Extends: ADR 0050 (texts), sections 3, 4, 7, 8, 9, 10, 12, and 13, and ADR 0046 (the voice provider), sections 2, 3, 4, and 6
Related: ADR 0044 (signed webhooks), ADR 0045 (the outbound HTTP client), ADR 0039 (the embed layout), ADR 0043 (tenancy)

## Context

ADR 0050 section 7.3 says that the kit buys no number. The owner gets each number in the console of the vendor and gives it to a tenant with `SetNumber`.
That is manual work for each new tenant. An app whose tenants sign up by themselves needs the number in its setup flow.

A purchase is not like each other call of the kit. It costs money each month, and a second purchase by mistake costs it two times.
So this ADR is mostly about the guard around one request.

The owner fixed these points before this ADR. They are not open here.

- A purchase needs an explicit call with a tenant and an idempotency key.
- No retry of the kit buys a number.
- No dev run and no test buys a number at the real vendor.

The owner also ruled that one number serves the calls and the texts of a tenant. A second number costs money each month, and it confuses a caller.

Part 1 is an amendment of ADR 0050. Part 2 is a docs page with no kit code. Part 3 is an amendment of ADR 0046 and of ADR 0050: it gives a bought number to the voice vendor. Section 1.6 lists each statement of an older ADR that this ADR replaces.

## Decisions

### Part 1: Phone numbers

### 1. Promise and limits

1.1 One order key of a tenant makes at most one purchase request, for ever. A second call with the key returns the state of the order. It never sends the purchase a second time.

1.2 The transport boundary. `NumberProvider.BuyNumber` of the adapter is one `httpc.Do` call. The request is a `POST` with no idempotency header, so the standard transport of Go does not send it a second time after a byte left the process (ADR 0045 section 2.7). No code of the kit calls `BuyNumber` of the adapter except step 3 of section 3.2.

1.3 The promise depends on the vendor in one point: the kit cannot know what the vendor did when no complete answer arrived. The order then has the state `unknown`.
A read at the vendor can prove a purchase: the account has the number, and the number holds the claim tag and the inbound address of this order (4.2). No read can prove that the vendor did not buy, because the vendor can finish the work later. So a read can set `bought`, and only a person can close an `unknown` order as `failed` (4.7). Until then the order keeps its reservation (4.3).

1.4 Statement 7.3 of ADR 0050 is replaced by: "A tenant with no number can send no text and gets no reply. The app gives a number to a tenant with `SetNumber`, for a number that the owner got in the console of the vendor, or with `BuyNumber` of ADR 0054." The entry "no purchase of a number" in the section "Not done" of ADR 0050 is removed. The other parts of that entry stay.

1.5 The purchase is for texts. It sets no voice address on the number. Part 3 gives a bought number to the voice vendor with separate calls after the purchase (section 11).

1.6 The statements of older ADRs that this ADR replaces. No file of an older ADR changes. The notes of the lane list the same points for the main loop.

| Older statement | Replaced by |
|---|---|
| ADR 0050 section 7.3, "The kit buys no number", and the part "no purchase of a number" of its section "Not done" | 1.4 |
| ADR 0050 sections 4 and 7.4: `SetNumber` and `RemoveNumber` work for each number | 3.12: both refuse a number with a live order |
| ADR 0050 section 8.10: `PurgeTenant` works for each tenant | 3.12: it refuses a tenant with a live order |
| ADR 0050 section 7.4: the start of an allocation is the time of its insert, and "A replay of that event gives the same result" | 3.13, for a bought number only |
| ADR 0050 section 9.1: the fields of `twilio.Env` | 11.4: one more field |
| ADR 0050 section 10.6: the question of a number with a phone trunk | 11.9: it stays not verified, with the facts that the pages give |
| ADR 0046 section 2: the methods of `voice.Provider` | 11.5: two more methods |
| ADR 0046 sections 3.1 and 4: the fields of `retell.Env` and the variables | 11.5: three more |
| ADR 0046 section 6: the methods, the routes, and the entries of `retellfake` | 11.7 |
| ADR 0046 section "Not done": "No purchase and no import of a phone number" | 11.5: the adapter imports a number. It still buys none at the voice vendor. |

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
	// Tag is the label that the purchase gave the number. It is empty for a number that a person bought.
	Tag string
	// InboundURL is the address that the vendor calls for a text to the number.
	InboundURL string
}

// ErrNumberNotOwned marks a number that the account at the vendor does not have.
var ErrNumberNotOwned = errors.New("sms: the account at the vendor does not have the number")

// NumberProvider is the number side of an adapter.
type NumberProvider interface {
	// SearchNumbers returns numbers that can send and get texts and that need no address record.
	SearchNumbers(ctx context.Context, q NumberSearch) ([]AvailableNumber, error)
	// BuyNumber buys one number, sets inboundURL as the address for texts to it, and stores tag as its label.
	// tag has at most 64 characters. It sends one request and never a second one. Each error is a *BuyError.
	BuyNumber(ctx context.Context, number, inboundURL, tag string) (OwnedNumber, error)
	// FindNumber returns the number of the account with its tag and its inbound address,
	// or ErrNumberNotOwned. It is a read.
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
	OrderStarted   OrderStatus = "started"   // the row exists, and no result is stored yet
	OrderBought    OrderStatus = "bought"    // the tenant has the number
	OrderFailed    OrderStatus = "failed"    // no purchase: the vendor refused, the kit sent no request, or a person closed the order. The key is used up.
	OrderUnknown   OrderStatus = "unknown"   // a request left, and no answer proves what the vendor did. The order keeps its reservation.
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
	// CallsRoutedAt is the time of the first RouteCalls call (section 11). Zero means that no call was made.
	CallsRoutedAt time.Time
	CreatedAt     time.Time
	UpdatedAt     time.Time
}
```

2.1 `BuyError.Error` holds the code and no text of the vendor. An order row and a log line hold the code, the order ID, and the tenant ID.

2.2 No type holds a vendor word. The test of ADR 0050 for neutral names covers the new names.

### 3. The service

```go
// WithNumbers gives the service the number side of the adapter.
func WithNumbers(p NumberProvider) Option

// UseInboundURL sets the address that a bought number gets for its texts. A program calls it one time
// at its start, after the webhooks module exists (9.3). It refuses a value that is not an absolute
// https URL. For a loopback host, http is also correct.
func (s *Service) UseInboundURL(url string) error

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

// FailNumberOrder closes an unknown order as failed. It is the function of the operator command (4.7).
func (s *Service) FailNumberOrder(ctx context.Context, orderID int64, owned bool) error

var (
	// ErrOrderKeyReused marks a key that exists with another number.
	ErrOrderKeyReused = errors.New("sms: the order key exists with another number")
	// ErrPurchaseRefused marks a purchase that the guard of section 5 refused.
	ErrPurchaseRefused = errors.New("sms: a purchase is not allowed here")
	// ErrNumberHasOrder marks a number with a live order. Only ReleaseNumber ends its allocation (3.12).
	ErrNumberHasOrder = errors.New("sms: the number has a live number order")
)
```

3.1 `BuyNumber` returns a nil error with the order for each state. The caller reads `Status`. An error means that the service could not make or read the order: a bad value, a guard of section 5, or the database.
Reason: `failed` and `unknown` are results that the app must store and show. They are not faults of the call.

3.2 The steps of `BuyNumber`.

1. It checks the tenant ID, the E.164 form of the number, and the form of the key. It checks the guard of section 5.
2. In one transaction it takes a transaction advisory lock for the tenant, and it inserts the order row with the state `started`, a new claim tag (3.11), and the inbound address of the service, with `ON CONFLICT (tenant_id, key) DO NOTHING`.
   - When a row with the key exists: another number gives `ErrOrderKeyReused`. A state of `bought`, `failed`, `releasing`, or `released` returns the row. A state of `started` or `unknown` goes to section 4. In no case does the call reach step 3.
   - Before the insert it counts the live orders of the tenant (`started`, `unknown`, `bought`, `releasing`). At the maximum of `WithMaxNumbers` it returns an error with a `Try:` line and inserts nothing.
   - Before the insert it reads `sms_numbers`. A number that a tenant holds, this tenant included, gives an error with a `Try:` line, and no row. Reason: the account has that number already, and the allocation of the order could not start (3.13).
   - A live order of another key or tenant for the same number fails the insert on the index of 6.1, and the call returns an error with a `Try:` line.
3. After the commit it reads the number at the vendor with `NumberProvider.FindNumber`. When the account has the number, the order gets `failed` with the code `already_owned`. When the read fails, the order gets `failed` with the code `precheck_failed`. In both cases the call sends no purchase.
   Reason: this order did not buy a number that the account had before. The vendor would refuse that purchase. But if its answer got lost, a read that checks only the account would take the old number for a new purchase.
4. It sets `sent_at` of the row to `now()`, with `WHERE status = 'started' AND sent_at IS NULL`. With no changed row it returns the row as it is, and it sends no purchase.
   Reason: `sent_at` is the proof that a request can be on its way. A row with no `sent_at` sent none, so the settle can close it with no read (4.1).
5. It calls `NumberProvider.BuyNumber` one time, with the inbound address and the claim tag of the row.
6. In a second transaction it stores the result by the table of 3.3. A bought number sets `bought` and the provider ID. A `BuyError` with `Refused` sets `failed` and the code. Each other error sets `unknown` and the code.

3.3 The state changes. Each write names its start states in its `WHERE` clause, and the writer reads the count of changed rows. With no changed row the writer does no more work: it inserts no row of `sms_numbers`, and it deletes none.
Reason: two writers can read the same order and decide at different times, and the database must refuse the later one. Without this rule, a settle that read "the account has the number" before a release ended could set `bought` again. It would then make a new allocation for a number that the vendor took back.

| Change | Writer | Start states in the `WHERE` clause | In the same transaction |
|---|---|---|---|
| to `started` | Step 2 | none: an insert | none |
| `sent_at` gets a value | Step 4 | `started` with no `sent_at` | none |
| to `failed` (`already_owned`, `precheck_failed`) | Step 3 | `started` with no `sent_at` | none |
| to `failed` (`not_sent`) | The settle (4.1) | `started` with no `sent_at` | none |
| to `bought` | Step 6, after a success answer | `started` with `sent_at`, and `unknown` | The insert into `sms_numbers` (3.13) |
| to `failed` (a code of the vendor) | Step 6, after a refusal | `started` with `sent_at`, and `unknown` | none |
| to `unknown` | Step 6, after each other error, and the settle (4.1) | `started` with `sent_at` | none |
| to `bought` | The settle, after a read with a match (4.2) | `unknown` | The insert into `sms_numbers` (3.13) |
| to `failed` (`closed_by_operator`) | The operator command (4.7) | `unknown` | none |
| to `releasing` | `ReleaseNumber` (3.9) | `bought` | The delete of the row of `sms_numbers` |
| to `released` | `ReleaseNumber`, and the worker (4.8) | `releasing` | none |

No other change exists. `failed` and `released` are final. A stop of the process after step 2, step 4, or step 5 leaves the row in `started`, and section 4 settles it.

3.4 A success answer of the purchase is a proof. It sets `bought` from `started` and from `unknown`. It does not change a `failed` order. When step 6 changes no row and the order is not `bought`, the service writes one log line with the level error. The line holds the order ID, the tenant ID, and the provider ID, and it ends with `Try: release the number in the console of the vendor, or give it to a tenant with SetNumber.`
Reason: after `sent_at`, only two paths set `failed`. One is a refusal of the vendor. The other is the operator command, which needs an order of 1 hour and a read that does not find the number (4.7). A success answer after one of them means that the vendor did work that it said it did not do. The kit cannot repair that by itself, and a quiet change of a final state would hide it.

3.5 A `failed` order uses up its key. The app starts a new purchase with a new key, and that is a new decision of a person or of the flow.
Reason: a key that could buy again after a failure would let a retry loop buy with no person in it.

3.6 The docs page tells the app where the key comes from: a row of the app that exists before the call, for example the setup row of the tenant with a counter that a person raises with a button. A job that runs again then sends the same key.

3.7 `SearchNumbers` costs no money in the kit and stores nothing. The service passes the filter to the adapter. The tenant ID is for the log line only.

3.8 `ReleaseNumber` works only for a number with a `bought` order of the tenant. For a number that the owner gave with `SetNumber` it returns an error whose `Try:` line names `RemoveNumber` and the console of the vendor.
Reason: the kit releases what the kit bought. It does not delete a number that a person bought by hand.

3.9 The steps of `ReleaseNumber`. In one transaction it sets `releasing` from `bought`, and it deletes the row of `sms_numbers`. After the commit it runs the function of `BeforeRelease` when the calls of the number are routed (11.6), and then it calls `NumberProvider.ReleaseNumber`. In a second transaction it sets `released` from `releasing`. A call for an order in `releasing` starts after the first commit. A repeat is safe, because a number that the account does not have is a success of the adapter.
Reason for the delete in the first transaction: a tenant must send no text from a number that is on its way back to the vendor.

3.10 A release cannot be undone. The vendor can give the number to another customer. The docs page says so, and it tells the app to ask the person before the call.

3.11 The claim tag. Step 2 makes a random value of 128 bits for each new order and stores it in the row in the form `order-<32 hexadecimal digits>`. The purchase sends it as the label of the number at the vendor. The tag holds no tenant ID and no key, so the vendor learns no fact from it. It is not a secret. Rule 4.2 uses it.

3.12 `SetNumber`, `RemoveNumber`, and `PurgeTenant` of ADR 0050 respect an order. This amends ADR 0050 sections 4, 7.4, and 8.10.

- `SetNumber` for a number with a live order returns `ErrNumberHasOrder`. One case is a success with no write: the tenant of the call holds the number already.
- `RemoveNumber` for a number with a live order returns `ErrNumberHasOrder`. Its `Try:` line names `ReleaseNumber`.
- `PurgeTenant` for a tenant with a live order returns an error. Its `Try:` line names `ReleaseTenantNumbers`.

Reason: a number of a `bought` order costs money, and the order row is the only record of that. If `RemoveNumber` and `SetNumber` moved the number to a second tenant, a later `ReleaseNumber` of the first tenant would take the number of the second tenant away at the vendor. So `ReleaseNumber` is the only function that ends the allocation of a bought number.

Each check is a read in the `Execer` of the call. Two calls at the same moment can both pass their checks. The insert into `sms_numbers` of the later call then fails on the unique rule of that table. When that insert is the insert of step 6 or of a settle, the order gets `unknown` (or keeps it) with the code `allocation_conflict` and with the provider ID, and rule 4.6 tells the operator.
Reason: the account then has a paid number, and another tenant has a row for it. A person must decide. This case needs a `SetNumber` call for a number that the account did not have some seconds before, so the kit takes no lock for it.

3.13 The allocation of a bought number starts at the claim time. The row of `sms_numbers` of a bought number gets the `created_at` value of its order, which is the time of step 2. This amends ADR 0050 section 7.4, where the start of an allocation is the time of its insert.
Reason: the purchase gives the number its inbound address, so a reply can arrive before step 6 stores the allocation. The resolver of ADR 0050 section 7.4 takes a reply only when the allocation started before the reply arrived. Step 2 refuses a number that `sms_numbers` holds, and step 3 refuses a number that the account had. So no other tenant had the number after the claim time, and the claim time is a correct start.

A reply that arrives before the row exists is stored as `unresolved`, as ADR 0050 says. The sentence "A replay of that event gives the same result" of ADR 0050 section 7.4 does not hold for this reply. After the order is `bought`, the command `webhooks replay <id>` of ADR 0044 resolves it to the tenant of the order. The kit does not replay it by itself, and the docs page says so.
Reason: this case needs a person who texts a number in the seconds after its purchase. An automatic replay of each `unresolved` event would also run the events that ADR 0050 keeps unresolved on purpose.

### 4. An order that is not settled

4.1 The settle of an order in `started`. An order that is younger than 2 minutes is returned as it is (4.4). An older order with no `sent_at` gets `failed` with the code `not_sent`: the kit sent no purchase for it (step 4 of 3.2). An older order with `sent_at` gets `unknown` with the code `no_answer`, and rule 4.2 goes on.

4.2 The settle of an order in `unknown` is a read: `NumberProvider.FindNumber`.

| Result of the read | Order |
|---|---|
| The account has the number, its tag is the claim tag of the order, and its inbound address is the address of the order | `bought` with the provider ID, and `sms_numbers` gets the row (3.13) |
| The account has the number, and the tag or the address differs | It stays `unknown`, with the code `claim_mismatch` |
| The account does not have the number | It stays `unknown`, with the code `not_found_yet` |
| The read fails | No change. The job fails, so that River tries again. The error holds the order ID and no number. |

Reason for the first row: a number in the account is no proof that this order bought it. A person can buy the same number in the console of the vendor in the same minute. The tag is a value that only this order has, and the vendor stores it only when it does the request of this order. The address check proves that a reply to the number reaches the receiver.
Reason for the third row: an empty read does not prove that the vendor did not buy. The vendor can finish a request after the client stopped its wait, and no page states how fast a new number shows in a read (8.6). A `failed` order would let the tenant buy a second number, and the first number would then cost money with no row that names it.

4.3 An `unknown` order keeps its reservation. It counts as a live order of the tenant (5.6), and the index of 6.1 keeps its number away from each other order. It never becomes `failed` by itself.

4.4 An order in `started` that is younger than 2 minutes is returned as it is, with no read and no write.
Reason: the purchase request of another process can still run. Its time limit is 30 seconds.

4.5 Two callers settle. `BuyNumber` with the key of the order does it in the call. The worker does it each 15 minutes for each open order, with the periodic job `sms.settle_orders` that `Service.Work` adds.
Reason for the worker: an app that never calls again must not leave an order with no check. Each purchase that the vendor did reaches `bought` with no act of a person.

4.6 The alert. For an `unknown` order that is older than 1 hour, the worker writes one log line with the level error. The line holds the order ID, the tenant ID, and the code. It ends with `Try: check the number in the console of the vendor, then run "sms numbers fail <order id>".` The worker stores the time in `alerted_at`, and it writes the line again after 24 hours.
Reason: an order that no read can settle needs a person. One line each day is enough to see it, and it does not fill the log.

4.7 The operator command `sms numbers fail <order id> [--owned]` closes an `unknown` order as `failed`, with the code `closed_by_operator`. Except for a late refusal of the vendor, it is the only path from `unknown` to `failed`.

- It refuses an order that is not `unknown`, and an order that is younger than 1 hour. Reason for the hour: the vendor had time to finish.
- It reads the number at the vendor first. A read that fails stops the command.
- With no flag it needs a read that does not find the number. When the account has the number, the command stops, and it prints the tag and the address that the vendor has.
- With `--owned` it needs a read that finds the number. With the flag the operator states that a person takes care of the number. The command prints the two paths: release the number in the console of the vendor, or give it to a tenant with `SetNumber`.

Each refusal ends with a `Try:` line.
Reason for the flag: an order with the code `claim_mismatch` or `allocation_conflict` would else hold the reservation of the tenant for ever. The kit does not take the number for the order by itself, because no value ties the two.

4.8 The settle never sends a purchase. Its read is a `GET`, and the adapter can try it again. The worker also finishes each order in `releasing` that is older than 2 minutes: it does the steps of 3.9 after the first commit again, and it stores `released`.

### 5. The guard

5.1 The service refuses `BuyNumber` with `ErrPurchaseRefused`, and makes no row and no request, in each of these cases:

- no `WithNumbers` option,
- no inbound address: the program did not call `UseInboundURL`, or the call returned an error,
- the adapter says that a purchase is not allowed (5.2).

5.2 The rule of the adapter. `Provider.BuyNumber` checks one value that `New` computed, before it builds a request. `New` reads the destination that the adapter uses. It does not read which variable gave the destination. The first row that fits decides.

| Destination of the adapter | Environment | Purchase |
|---|---|---|
| A transport of `WithTransport` | each value | allowed: the target is the transport of a test |
| A base URL whose host is a loopback host: `localhost`, an address in `127.0.0.0/8`, or `::1` | each value except `production` | allowed: the target is a fake on this machine |
| `https://api.twilio.com`, from the credentials and with no value of `TWILIO_API_BASE` | `production` | allowed |
| Each other case | each value | refused |

The last row holds these cases: the real address outside production, a value of `TWILIO_API_BASE` that names the host of the vendor, a value of `TWILIO_API_BASE` or of `SPINUP_DEV_FAKES` with another host that is not a loopback host, and a host name that only a name server maps to a loopback address. The adapter compares the host in lower case, with no port and with no dot at its end, and it does no name lookup.
Reason: the first form of this rule allowed each value of `TWILIO_API_BASE`, because that variable was made for a fake. But a developer can set it to the address of the vendor, and then a dev machine with real credentials buys a number. The destination is the fact that matters, so the rule reads the destination. A loopback host cannot be the vendor. `TWILIO_API_BASE` in production fails the start (ADR 0045 section 4.3), so the second row is never production. The refusal ends with `Try: use the fake in dev (SPINUP_DEV_FAKES with a loopback address), or run the purchase in production.`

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

5.5 A purchase with no inbound address is refused (5.1), and `UseInboundURL` refuses a value that is not an absolute URL. Reason: a bought number with no address gets no reply, and the stop word of a person would then never reach the ledger of ADR 0050 section 6.

5.6 The maximum of live orders for a tenant is `SMS_MAX_NUMBERS` (default 1). An `unknown` order is a live order (4.3).
Reason: the key rule stops a repeat. It does not stop a bug that makes a new key in a loop. The maximum bounds the money of that bug.

5.7 The guard covers the purchase. It does not cover `ReleaseNumber` and `RouteCalls`, because each of them needs an order row that a purchase made. The notes of the lane name a dev machine with real credentials and a copy of production data as an open point.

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
    claim_tag text NOT NULL CONSTRAINT sms_number_orders_claim_tag_check CHECK (claim_tag ~ '^order-[0-9a-f]{32}$'),
    inbound_url text NOT NULL CONSTRAINT sms_number_orders_inbound_url_check CHECK (inbound_url <> ''),
    sent_at timestamptz,
    alerted_at timestamptz,
    calls_routed_at timestamptz,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT sms_number_orders_key_unique UNIQUE (tenant_id, key)
);
CREATE UNIQUE INDEX sms_number_orders_live_number_idx ON sms_number_orders (number)
    WHERE status IN ('started', 'bought', 'unknown', 'releasing');
CREATE INDEX sms_number_orders_open_idx ON sms_number_orders (updated_at)
    WHERE status IN ('started', 'unknown', 'releasing');
```

The column `claim_tag` is the tag of 3.11. `inbound_url` is the address that the purchase sent (4.2). `sent_at` is the mark of step 4 of 3.2. `alerted_at` is the time of the last alert (4.6). `calls_routed_at` is the mark of 11.4.

6.2 Where a number is stored. The sender number of a tenant is a row of `sms_numbers`, as in ADR 0050 section 7. The order row holds the same number, the ID of the number at the vendor, and the state of the purchase. A bought number is in both tables, from `bought` until `releasing` (3.9). A number of `SetNumber` is only in the first. Rule 3.12 keeps the two apart: `SetNumber` and `RemoveNumber` do not touch a number with a live order.

6.3 The foreign key of the order table has no `ON DELETE CASCADE`. A delete of a tenant with an order row fails.
Reason: a cascade would delete the only row that names a number that costs money each month. The delete must first release the numbers (6.5).
This differs from the other tenant tables of the kit on purpose, and the table of ADR 0050 section 8.6 gets the two rows of 6.6.

6.4 An order row has no prune by age.
Reason: the row holds the key. A delete of a `failed` or `released` row would let the same key buy again. The rows are few: an order is an act of a person.

6.5 Tenant removal. `ReleaseTenantNumbers` does these steps for a tenant: it settles each open order (section 4) with no wait of 2 minutes, releases each `bought` order (3.9), and then deletes the order rows of the tenant. When a step fails, it stops with the error and deletes nothing, and a second call goes on. An order that stays `unknown` after its read is such a failure: the error names the order ID, and its `Try:` line names the command of 4.7. The later ADR of tenant removal calls the function before `PurgeTenant` (3.12) and before the delete of the tenant.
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
| `BuyNumber` | `POST /2010-04-01/Accounts/<account SID>/IncomingPhoneNumbers.json` with a form body of `PhoneNumber`, `SmsUrl`, `SmsMethod=POST`, and `FriendlyName` (the claim tag) |
| `FindNumber` | `GET /2010-04-01/Accounts/<account SID>/IncomingPhoneNumbers.json` with `PhoneNumber` |
| `ReleaseNumber` | `DELETE /2010-04-01/Accounts/<account SID>/IncomingPhoneNumbers/<number SID>.json` |

7.1 `SearchNumbers` drops each result whose `address_requirements` is not `none`, and each result with no `sms` capability. It asks the vendor for three times the limit, at most 150, and returns at most the limit.
Reason: such a number needs an address record or a regulatory record in the purchase. The kit sends none, so the purchase would fail after the person chose the number.

7.2 The purchase names the exact number. It never sends `AreaCode`.
Reason: with an area code the vendor picks a number. A person or the flow must pick it, and the key must name it.

7.3 The purchase sends no voice address, no trunk, no address record, and no bundle. It sends the claim tag of the order as `FriendlyName`, which the vendor limits to 64 characters. Its time limit is 30 seconds.

7.4 The result of the purchase.

| Answer | Result |
|---|---|
| A 2xx status with a JSON body that has `sid` and `phone_number` | Bought. The provider ID is the `sid`. |
| A 4xx status | `BuyError` with `Refused`. The code is the code of the vendor as text, for example `21422`, or `http_<status>` with no readable code. |
| A 2xx status with no `sid`, a 3xx status, a 5xx status, a time limit, or each network error | `BuyError` with no `Refused`, and the code `http_<status>`, `timeout`, or `network` |

The adapter does not try to prove that no byte left the process. Each network error is the third row, and section 4 handles the order.
Reason for the second row: a 4xx answer says that the vendor did not do the work. This holds for 401, 403, and 429 also, and each one uses up the key (3.5). The cost is one more click of a person after a bad credential, and that is correct for a call that spends money.

7.5 `FindNumber` reads the list with the filter. One entry whose `phone_number` equals the number is the result: its `sid` is the provider ID, its `friendly_name` is the tag, and its `sms_url` is the inbound address. An empty list is `ErrNumberNotOwned`. The adapter tries the read up to 3 times with `httpc.Retry` after a network error, a 429, or a 5xx.

7.6 `ReleaseNumber` treats a 2xx status and the status 404 as a success. Each other answer is an error with the status and no body. It is a `DELETE` of one ID, and a repeat is safe, so the adapter tries it up to 3 times as 7.5 does.

7.7 `SearchNumbers` is a read with the same retry rule. An answer of 404 is an error that says that the vendor has no numbers of that kind for the country.

7.8 The log and error rule of ADR 0050 section 9.6 holds. A path of these calls holds the account SID and the number SID, which are IDs. A query of the search and of the find holds a sender number or an area code, which are not data of a person.

### 8. The fake and its provenance

8.1 The fake of ADR 0050 section 10 (new: `kit/x/sms/twilio/twiliofake/`) serves the four calls of section 7. It gets two methods.

```go
// Offer sets the numbers that a search returns and that a purchase accepts.
func (f *Fake) Offer(numbers ...string)

// Owned returns the numbers of the account with their tags and their inbound addresses.
func (f *Fake) Owned() []OwnedNumber
```

8.2 With no `Offer` call, the fake offers five numbers of the range that is reserved for fiction: for the area code of the search, or for 555 with no area code, the numbers end in `5550100` to `5550104`. So a setup flow in dev shows numbers with no setup, and no number of a real person is in a test.

8.3 A bought number is a sender number of the fake with the inbound address of `SmsUrl` and the label of `FriendlyName`, as a number of `AddNumber` is. A released number is not. A number of `AddNumber` is a number of the account with an empty label: the list of T23 returns it, and a purchase of it answers as T22 says. `FailNext` of ADR 0050 works for the new paths.

8.4 The fake gets no new control route. Reason: 8.2 covers dev, and a test uses the methods.

8.5 The new entries of `twiliofake.Provenance`. Each page is under `https://www.twilio.com/docs/`, and each one was read on 2026-12-10. That day is also the date of each entry with no page. The IDs go on from ADR 0050 section 10.5.

| ID | Behavior of the fake | Page | Status |
|---|---|---|---|
| T19 | A search is `GET .../AvailablePhoneNumbers/{CountryCode}/Local.json` with the filters `AreaCode`, `Contains`, `SmsEnabled`, and `PageSize`. The answer has the list `available_phone_numbers`, and an entry has `phone_number`, `locality`, `region`, `iso_country`, `address_requirements`, and `capabilities` with `voice`, `sms`, and `mms`. | `phone-numbers/api/availablephonenumberlocal-resource` | verified |
| T20 | A search with no match answers 200 with an empty list. | none | assumed. Reason: the page does not show the answer of a search with no match. |
| T21 | A purchase is `POST .../IncomingPhoneNumbers.json` with `PhoneNumber`, `SmsUrl`, `SmsMethod`, and `FriendlyName`. The answer is 201 with `sid` (it starts with `PN`), `phone_number`, `friendly_name`, `capabilities`, and `sms_url`. | `phone-numbers/api/incomingphonenumber-resource` | partly: the page states the call and the fields. The status 201 is a guess. The adapter accepts each 2xx status. |
| T22 | A purchase of a number that the fake does not offer, or that the account has, answers 400 with the code 21422. | `api/errors/21422` | partly: the page states the code and its cause. The status is a guess. |
| T23 | A list with the filter `PhoneNumber` returns the number of the account with that exact value, in the list `incoming_phone_numbers`. The entry has `sid`, `phone_number`, `friendly_name`, and `sms_url`. | `phone-numbers/api/incomingphonenumber-resource` | partly: the page shows the filter with an exact value. The name of the list is from the example of the page. |
| T24 | A release is `DELETE .../IncomingPhoneNumbers/{Sid}.json` and answers 204. An unknown SID answers 404. | `phone-numbers/api/incomingphonenumber-resource` | partly: the page states the call. Both statuses are from the general table of `usage/twilios-response`. |
| T25 | A text to a bought number goes to its `SmsUrl`. | `phone-numbers/api/incomingphonenumber-resource` | verified: the page states the property `sms_url`. |
| T26 | A bought number is in the list of T23 at once. | none | assumed. Reason: no page states how fast a new number shows in a read. Rule 4.2 does not depend on it: an empty read never closes an order. |
| T27 | A released number sends no text and gets none. | `phone-numbers/api/incomingphonenumber-resource` | partly: the page says that the vendor can give a released number to another customer. |
| T28 | The fake ignores an idempotency header on a purchase. | none | assumed. Reason: the pages that were read name no idempotency value for this call. |
| T29 | The fake offers five fiction numbers by default (8.2), and `Offer` and `Owned` are methods. | none | control. Reason: dev needs numbers with no vendor account, and a test needs the result. They are no HTTP routes. |

8.6 Not verified, and so open in the design:

- The status of each answer of the three write and read calls (T21, T22, T24). The adapter depends only on the class of the status (7.4, 7.6).
- When the vendor starts to bill a number, and whether a release in the first month gives money back.
- Whether a search costs money or has its own rate limit.
- How fast a new number shows in the list (T26). No rule depends on it (4.2).
- Whether the vendor can do a purchase request after the client got a time limit, and how late. Rule 4.3 assumes that it can, with no limit.
- The error codes for a number that needs an address record. Rule 7.1 avoids the case, and rule 7.4 covers it as a 4xx answer.
- The registration of a sender number with the carriers. ADR 0050 leaves it to the owner. A number that the kit buys is not registered by the purchase, and the vendor can block its texts until the owner did that work. The docs page says so in its first section.

### 9. The command, the variables, the wiring, and the tests

9.1 The command of ADR 0050 section 12 gets two lines.

| Command of the app binary | Output |
|---|---|
| `sms numbers [--tenant <id>]` | One line for each order, newest first: the order ID, the tenant, the number, the status, the code, the provider ID, the time of `RouteCalls`, and the times. It never prints a key. |
| `sms numbers fail <order id> [--owned]` | It closes an `unknown` order by the rules of 4.7 and prints the new state, or it prints why it did not. |

9.2 The environment variables. The table of ADR 0050 section 13 gets one row. Each other variable keeps its class and its default. `sms.Env` gets the field `MaxNumbers int` with `env:"SMS_MAX_NUMBERS"` and `default:"1"`, and `Env.Options` returns `WithMaxNumbers`.

| Name | Secret | Default | Meaning |
|---|---|---|---|
| `SMS_MAX_NUMBERS` | no | `1` | The maximum number of live number orders of one tenant. The range is 1 to 100. A value outside it fails the start. |

9.3 The wiring, in the branch of the module in the two program templates (ADR 0050 section 11.3). It has two places.

- Where the branch builds the service, it passes `kitsms.WithNumbers(provider)` when the adapter exists.
- After the program built the webhooks module, a second block of the branch reads the address of the receiver with `Module.URL("twilio_sms")` of ADR 0044 and passes it to `smsSvc.UseInboundURL`. It is the address that `webhooks urls` prints. When one of the two calls returns an error, the block logs one warning with a `Try:` line and goes on. `BuyNumber` then returns `ErrPurchaseRefused` (5.1).

Reason for two places: the webhooks module needs the binding of the service before it is built (ADR 0050 section 11.3), and `Module.URL` needs the module. One option with the address would need each of the two first. The address is a value that only a purchase reads, so the service can get it after its construction.

9.4 An app that has the module gets the change with `spinup upgrade`: one new migration and merged lines in the two programs. It needs no codemod. The digest note is `none`.

9.5 The tests of the adapter use `Fake.Transport` and bind no socket: each row of the table of 7.4 with the count of requests, a transport that fails before the send and one that fails after it (one request each, and no `Refused`), each row of the table of 5.2, the filter of 7.1, the retry of 7.5, a release of an unknown SID, and no body text in an error. The cases of 5.2 include a value of `TWILIO_API_BASE` that names the host of the vendor, in upper case and with a dot at its end also, and a value with another host: each one is refused with no request. A purchase sends the tag as `FriendlyName`, and `FindNumber` returns the tag and the address. `TestProvenance` covers the four new paths.

9.6 The tests of the service need PostgreSQL. They use a `NumberProvider` of the test that records each call. Those that guard a rule:

- the same key two times: one purchase call, and the same order,
- the same key with another number: `ErrOrderKeyReused`, and no call,
- a `failed` order and the same key again: no call (3.5),
- two goroutines with one key: one purchase call,
- two tenants and one number: one order, and the other call fails on the index,
- the maximum of 5.6: the second order of a tenant is refused with no call, also when the first order is `unknown`,
- a number that the account has before the purchase: the order is `failed` with `already_owned`, and no purchase call. A pre-read that fails: `failed` with `precheck_failed`, and no purchase call (step 3 of 3.2),
- a number that `sms_numbers` holds: an error, no row, and no call (step 2 of 3.2),
- the purchase call gets the claim tag and the inbound address of the row, and two orders have two tags (3.11),
- a `started` order with no `sent_at`: at one minute it is not settled, and at three minutes it is `failed` with `not_sent`, with no read. A step 4 after that settle changes no row and sends no purchase (3.3, 4.1), with `WithClock`,
- a result with no `Refused`: the order is `unknown`. Each row of the table of 4.2: a read with the tag and the address of the order gives `bought` and the row of `sms_numbers`. A read with another tag, and one with another address, keep `unknown` with `claim_mismatch`. An empty read keeps `unknown` with `not_found_yet`, also after 10 reads and 10 days. A read that fails changes nothing,
- an empty read and then a read with a match: the order is `bought` (the vendor ended its work late),
- an `unknown` order keeps the tenant at its maximum and keeps the number away from a second tenant (4.3),
- the alert of 4.6: no line before 1 hour, one line after it, no second line in the next 23 hours, and one more after 24 hours,
- `FailNumberOrder` (4.7): refused for an order of 59 minutes, for a `started` order, and for a `bought` order. With no flag it closes an order whose read is empty, and it refuses one whose read finds the number. With the flag it is the other way around. A read that fails closes nothing,
- the settle against the release (3.3): a settle reads "owned", the test then lets a release run to its end, and the write of the settle changes no row and inserts no row of `sms_numbers`. The same for two settles of one order: one insert,
- a success answer for an order that is `failed`: the order stays `failed`, and the log has one error line with the order ID (3.4). A success answer for an order that the settle set to `unknown`: `bought`,
- the allocation start (3.13): the row of `sms_numbers` of a bought number has the `created_at` of its order. An inbound text that arrives between step 2 and step 6 is `unresolved`, and `Module.Replay` of that event after `bought` reaches the handler with the tenant of the order,
- an insert into `sms_numbers` that fails on the unique rule in step 6: the order is `unknown` with `allocation_conflict` and the provider ID (3.12),
- `SetNumber` for a number with a live order of another tenant, and of the same tenant before `bought`: `ErrNumberHasOrder`. `SetNumber` by the tenant that holds the bought number: a success with no write. `RemoveNumber` for a bought number: `ErrNumberHasOrder`, and the row stays. `PurgeTenant` for a tenant with a live order: an error. Each one works again after `released` (3.12),
- each case of 5.1: `ErrPurchaseRefused`, no row, and no call. `UseInboundURL` refuses an empty value, a relative value, and an `http` URL of a host that is not a loopback host,
- `ReleaseNumber` for a `SetNumber` number is refused. For a bought number it removes the row of `sms_numbers` in its first transaction. A stop after the vendor call leaves `releasing`, and the worker finishes it,
- a delete of a tenant with an order row fails. After `ReleaseTenantNumbers` it passes. With an order that stays `unknown`, `ReleaseTenantNumbers` returns an error and deletes nothing (6.5),
- no log line and no error holds an order key.

9.7 One flow test needs PostgreSQL and uses the fake through `Fake.Transport`: a search, a purchase, an inbound `STOP` to the bought number that reaches the ledger, and a release.

9.8 The page of ADR 0050 (new: `docs/build/texts.md`) gets a section "Buy a number for a tenant". It states, in this order: the carrier registration of 8.6, the guard of section 5 with the staging rule, where the key comes from (3.6), the states of an order with what the app shows for each, the release and that it cannot be undone, and the dev flow with the fiction numbers. The part on the states also holds: what `unknown` means and that it keeps the reservation (4.3), the alert and the operator command (4.6, 4.7), that `SetNumber` and `RemoveNumber` refuse a bought number (3.12), and the replay of a reply that arrived in the first seconds (3.13).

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
5. A step with a side effect at a vendor. The example is `BuyNumber` of part 1, with the key `setup:<tenant ID>:number:<counter>`. The counter is a column of the row, and only the button "choose another number" raises it. The step stores the order ID and moves on when the order is `bought`. For `unknown` it shows "we are checking" and reads the order again. It shows no button that buys another number, because the order can stay `unknown` until an operator closes it (4.3, 4.7).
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

### Part 3: One number for calls and texts

### 11. The hand-over of a bought number to the voice vendor

11.1 The goal and the path. One number of a tenant gets texts through the texts vendor and calls through the voice vendor. The public pages of both vendors describe one path for that. A phone trunk in the account at the texts vendor sends each call to the voice vendor, and the voice vendor imports the number. The texts vendor names the trunk an elastic SIP trunk.
Each step for one number has an API call on a public page, and the kit makes those calls. The guide of the voice vendor gives no API call for the trunk itself. The owner makes the trunk one time for the account, by hand (11.2).
Reason for the manual step: a trunk is made one time, it holds a credential or an allowlist, and the guide gives only console steps for it. The kit must not make an account object that takes calls with a request that no page of the guide confirms.

11.2 The manual step of the owner, one time for the account. The source is the guide `https://docs.retellai.com/deploy/twilio`, read on 2026-12-10. The docs page repeats these steps and links to the guide.

1. Make one elastic SIP trunk in the console of the texts vendor.
2. Termination: give the trunk a termination address, and let the voice vendor use it. The guide names two ways: an allowlist with the address range of the voice vendor, or a credential list with a user name and a password.
3. Origination: add the SIP address of the voice vendor that the guide names.
4. Give the app the values: the ID of the trunk as `TWILIO_TRUNK_SID`, the termination address as `RETELL_SIP_TERMINATION_URI`, and, with a credential list, `RETELL_SIP_USERNAME` and `RETELL_SIP_PASSWORD`.

The kit holds no address range and no SIP address of a vendor. Reason: the guide is the source of both, and a copy in the kit would go out of date.

11.3 The steps for one number. The app does them in this order, after the order is `bought`.

| Step | Call | Effect |
|---|---|---|
| 1 | `sms.Service.RouteCalls(ctx, tenantID, number)` | The texts vendor sends each call to the number to the trunk. |
| 2 | `voice.Provider.ImportNumber(ctx, number)` | The voice vendor knows the number and the trunk. |
| 3 | `voice.Provider.BindNumber(ctx, number, ref)` of ADR 0046 | The voice vendor sends each call to the agent of the tenant. |

Each step is safe to do again. The kit has no function that does the three steps together. The app does them in a step of its flow, and it stores in its own row which step is done (part 2).
Reason: the packages `sms` and `voice` do not import each other, and an app can have one of them only. Voice has no pack (ADR 0046 section 1.4), so no template can hold the calls.

11.4 The texts side. The file is new: `kit/x/sms/calls.go`.

```go
// CallRouter is an optional part of a NumberProvider. It sends the calls of a number to the voice trunk of the account.
type CallRouter interface {
	// CheckTrunk returns nil when the adapter has a trunk. With no trunk it returns
	// an error that wraps ErrCallsNotConfigured. It sends no request.
	CheckTrunk() error
	// RouteCalls sends each inbound call of the number with providerID to the trunk. A repeat is safe.
	RouteCalls(ctx context.Context, providerID string) error
}

// ErrCallsNotConfigured marks a provider that is no CallRouter, or that has no trunk.
var ErrCallsNotConfigured = errors.New("sms: no voice trunk is configured")

// RouteCalls sends the calls of a number that the tenant bought to the voice trunk of the account.
func (s *Service) RouteCalls(ctx context.Context, tenantID int64, number string) error
```

- `RouteCalls` works only for a number with a `bought` order of the tenant. Each other case is an error with a `Try:` line.
- With a provider that is no `CallRouter`, or when `CheckTrunk` fails, it returns `ErrCallsNotConfigured` with a `Try:` line. It does this before a read, a write, and a request.
- The first transaction locks the order row with `SELECT ... FOR UPDATE`. It checks `bought` and the tenant. It sets `calls_routed_at` to `now()` when the column is empty, and commits.
  Reason for this order: the column means that a route request can be at the vendor. The release reads it (11.6), so the service stores it before the request.
- The second transaction locks the order row again and checks `bought` again. It calls `CallRouter.RouteCalls` with the provider ID while it holds the lock, and commits after the answer.
  Reason: the first transaction of a release (3.9) updates the same row. So a release waits for the request, or the request sees `releasing` and is refused with a `Try:` line. The lock and one pool connection last at most the 30-second limit of the request.
- The service never removes the value of `calls_routed_at`. A value with no successful route only makes the release run the function of `BeforeRelease` one more time.
  Reason: a rollback of the value could remove the value that a parallel successful route used. Then the release would skip the function.
- The adapter. `Provider.CheckTrunk` returns an error that wraps `sms.ErrCallsNotConfigured` when `TWILIO_TRUNK_SID` is empty. `Provider.RouteCalls` makes the same check before its request. It is one request: `POST /2010-04-01/Accounts/<account SID>/IncomingPhoneNumbers/<number SID>.json` with the form body `TrunkSid=<trunk ID>`. It is one `httpc.Do` call with no retry policy and a time limit of 30 seconds. A 2xx status is a success. Each other answer is an error with the status and no body. The request sets one value, so a repeat by the app is safe.
- `twilio.Env` of ADR 0050 section 9.1 gets the field `TrunkSID string` with `env:"TWILIO_TRUNK_SID"`. An empty value means no trunk. A value that is not 1 to 64 letters and digits fails the start. Reason for the loose check: the exact form of a trunk ID is not verified.
- The purchase does not send the trunk (7.3). Reason: the purchase request stays small, and an app with no voice vendor sets no trunk.

11.5 The voice side. This amends ADR 0046 section 2: `voice.Provider` gets two methods.

```go
	// ImportNumber makes number known at the vendor, so that BindNumber can use it. number is in E.164 form.
	// A number that the vendor has from an earlier import is a success.
	ImportNumber(ctx context.Context, number string) error
	// ForgetNumber removes an imported number at the vendor. A number that the vendor does not have is a success.
	ForgetNumber(ctx context.Context, number string) error
```

```go
// ErrTrunkNotConfigured marks an adapter that has no phone trunk for an import.
var ErrTrunkNotConfigured = errors.New("voice: no phone trunk is configured")
```

The Retell adapter. `retell.Env` of ADR 0046 section 3.1 gets three fields: `SIPTerminationURI string` with `env:"RETELL_SIP_TERMINATION_URI"`, `SIPUsername string` with `env:"RETELL_SIP_USERNAME"`, and `SIPPassword string` with `env:"RETELL_SIP_PASSWORD"`. The table of ADR 0046 section 3.4 gets two rows.

| Method of the interface | Vendor calls |
|---|---|
| `ImportNumber` | `GET /get-phone-number/{number}`. A 200 answer with the type `custom` ends the work. A 200 answer with another type is an error with a `Try:` line: the voice vendor sold that number. A 4xx answer that is not 401, 403, or 429 means that the vendor does not have the number: the adapter sends `POST /import-phone-number` with `phone_number`, `termination_uri`, and, when they are set, `sip_trunk_auth_username` and `sip_trunk_auth_password`. |
| `ForgetNumber` | `GET /get-phone-number/{number}`. A 4xx answer that is not 401, 403, or 429 ends the work. A 200 answer with the type `custom` gives `DELETE /delete-phone-number/{number}`. A 200 answer with another type is an error with a `Try:` line. |

- Each request is one `httpc` call. The read uses `httpc.Retry` with at most 3 tries after a network error, a 429, or a 5xx. The import and the delete have no retry policy. Each other answer is an error with the status and no body.
- The import sends no agent and no label. Reason: `BindNumber` sets the agent, and a label would give the voice vendor a fact of a tenant.
- Reason for the type check in `ForgetNumber`: the page of the delete call says that the delete releases a number that the voice vendor sold. That cannot be undone, and this ADR did not make that number. So the adapter deletes only an imported number. The voice vendor has no access to the account at the texts vendor, so its delete of an imported number cannot release the number there.
- With no `RETELL_SIP_TERMINATION_URI`, `ImportNumber` returns `voice.ErrTrunkNotConfigured` with a `Try:` line, before a request. `ForgetNumber` needs no trunk value.
- A user name with no password, a password with no user name, and a termination address that is not a host name fail the start.
- The password is a secret. It is in the body of the import request, and in no path, no query, no error, and no log line (ADR 0045 section 3.2).
- The entry "No purchase and no import of a phone number" of the section "Not done" of ADR 0046 is replaced by: "No purchase of a phone number at the voice vendor. Reason: the owner does that in the dashboard of the vendor. ADR 0054 section 11 has the import."

11.6 The release of a number with routed calls.

```go
// BeforeRelease sets a function that runs before the release of a number whose calls are routed.
// A program calls it one time at its start. fn must be safe to run again.
func (s *Service) BeforeRelease(fn func(ctx context.Context, tenantID int64, number string) error)
```

- `ReleaseNumber` and `ReleaseTenantNumbers` run the function for each order with a value in `calls_routed_at`. It runs after the first commit of 3.9 and before the release at the vendor. An error of the function stops the release. The order stays `releasing`, and the worker tries again (4.8).
- The function must be safe for a number that the texts vendor never routed and that the voice vendor never imported. `RouteCalls` sets `calls_routed_at` before its request, and the service never removes the value. So a failed route, or a route that a release refused, also makes the function run. `ForgetNumber` of 11.5 is a success for a number that the voice vendor does not have, so the function of the docs page obeys this rule.
- The function of the app calls `voice.Provider.ForgetNumber`. The docs page shows the lines for both programs.
- A process with no function refuses `ReleaseNumber` for an order with a value in `calls_routed_at`, before its first transaction, with a `Try:` line. The worker of such a process does not touch a `releasing` order with that value, and it writes one error line in each run.

Reason: without the function, the voice vendor would keep a number that the account gave back. Whether the voice vendor bills an imported number is not verified (11.9). So the safe order is: the voice vendor forgets the number first.

11.7 The fakes.

`twiliofake` serves the update call of 11.4, and it gets one method.

```go
// Trunk returns the trunk ID that the number has after an update with TrunkSid.
func (f *Fake) Trunk(number string) (trunkSID string, ok bool)
```

`retellfake` of ADR 0046 section 6 serves the three calls of 11.5, and it gets one method. A number of `AddNumber` has the type `retell-twilio`, and an imported number has the type `custom`. `Number` and `Call` work for both.

```go
// Imported returns the termination address and the user name of an imported number.
// hasPassword says whether the import sent a password. The fake does not return the password.
func (f *Fake) Imported(number string) (terminationURI, username string, hasPassword, ok bool)
```

The fakes get no new control route. Reason: the app makes the calls of 11.3 in dev as in production, and each fake answers them.

11.8 The new provenance entries. The rules of an entry are in ADR 0046 section 6.4. Each page was read on 2026-12-10, and that day is also the date of each entry with no page.

The entries of `twiliofake.Provenance`, with pages under `https://www.twilio.com/docs/`:

| ID | Behavior of the fake | Page | Status |
|---|---|---|---|
| T30 | An update is `POST .../IncomingPhoneNumbers/{Sid}.json`. With `TrunkSid` the fake stores the trunk of the number and answers 200 with the number. | `phone-numbers/api/incomingphonenumber-resource` | partly: the page states the call and the parameter, and that the trunk then handles each call to the number. The status is a guess. |
| T31 | An update of an unknown SID answers 404. | `usage/twilios-response` | partly: the status is from the general table. The page of the call states no error. |
| T32 | A number with a trunk sends and gets texts as before. | `sip-trunking/api/phonenumber-resource` | partly: the page lists `sms_url` as the address that the vendor calls for a text to a number of a trunk. No page says in a sentence that a send works for such a number. |
| T33 | `Trunk` is a method of the fake. | none | control. Reason: a test needs the result. It is no HTTP route. |

The entries of `retellfake.Provenance`, with pages under `https://docs.retellai.com/`. The IDs go on from ADR 0049 section T4.2.

| ID | Behavior of the fake | Page | Status |
|---|---|---|---|
| F29 | An import is `POST /import-phone-number` with `phone_number` and `termination_uri`, and with `sip_trunk_auth_username` and `sip_trunk_auth_password` as optional fields. The answer is 201 with the number, and its `phone_number_type` is `custom`. | `api-references/import-phone-number` | partly: the page states the call, the fields, and the status. The type of an imported number is from the list of values on the page of the read call. |
| F30 | An import with no `phone_number` or with no `termination_uri` answers 400. | `api-references/import-phone-number` | partly: the page lists the status 400 and the two required fields. That this status is the answer to a missing field is a guess. |
| F31 | An import of a number that the fake has answers 400. | none | assumed. Reason: no page states this answer. The adapter reads first, so it does not depend on it. |
| F32 | A read is `GET /get-phone-number/{number}`. It answers 200 with `phone_number` and `phone_number_type`. | `api-references/get-phone-number` | verified |
| F33 | A read of a number that the fake does not have answers 404. | none | assumed. Reason: the page lists the statuses 400, 401, 422, and 500, and it does not say which one is the answer for such a number. The adapter takes each 4xx status that is not 401, 403, or 429. |
| F34 | A delete is `DELETE /delete-phone-number/{number}`. It answers 204, and the fake then does not have the number. | `api-references/delete-phone-number` | partly: the page states the call and the status. It states the effect only for a number that the vendor sold. |
| F35 | A delete of a number that the fake does not have answers 404. | none | assumed. Reason: as F33. The adapter reads first, so it does not depend on it. |
| F36 | `PATCH /update-phone-number/{number}` works for an imported number as for each other number. | none | assumed. Reason: the page of the update call names no type of number. |
| F37 | `Imported` is a method of the fake, and a number of `AddNumber` has the type `retell-twilio`. | none | control. Reason: a test needs the result, and a number of the control route of F20 must differ from an imported one. |

11.9 Not verified, and so open in the design. The first smoke at the real vendors must answer the first point before each other point.

- That a number whose calls go to a trunk still sends and gets texts through the API of the texts vendor (T32). The pages give a part of the answer, and no page states it in full. ADR 0050 section 10.6 lists the same question. If the answer is no, a tenant needs two numbers, and steps 1 to 3 of 11.3 are then for the second one.
- The status of an update with `TrunkSid`, and the form of a trunk ID (T30).
- The status of a read and of a delete for a number that the voice vendor does not have (F33, F35). The rule of 11.5 takes each 4xx status that is not 401, 403, or 429. The smoke must record the real status, and the adapter then takes only that status.
- What the delete does with an imported number (F34), and the answer of a second import of one number (F31).
- Whether the voice vendor bills an imported number, and what the texts vendor bills for a trunk and its calls.
- Which of the two ways of 11.2 the voice vendor needs for calls in each direction. The guide names both and does not say which one each direction needs.
- A call from the agent to a person through the trunk. This ADR covers inbound calls only.
- Whether the purchase call can take `TrunkSid`. The kit does not send it (11.4).

11.10 The variables. The first row is a row for the table of ADR 0050 section 13, and the other rows are rows for the table of ADR 0046 section 4. For a production value of a variable that is not a secret, the rule of that ADR holds.

| Name | Secret | Default | Meaning |
|---|---|---|---|
| `TWILIO_TRUNK_SID` | no | empty | The ID of the phone trunk at the texts vendor. Empty means no trunk: `RouteCalls` returns `ErrCallsNotConfigured`. |
| `RETELL_SIP_TERMINATION_URI` | no | empty | The termination address of the trunk, as a host name. Empty means no trunk: `ImportNumber` returns `ErrTrunkNotConfigured`. |
| `RETELL_SIP_USERNAME` | no | empty | The user name of the credential list of the trunk. Empty with an allowlist. |
| `RETELL_SIP_PASSWORD` | yes | none | The password of the credential list of the trunk. It needs the user name, and the user name needs it. |

11.11 The tests and the docs.

- The service, with PostgreSQL and a provider of the test. `RouteCalls` for a `bought` order: one call with the provider ID, and a value in `calls_routed_at`. A second call: one more call, and the same value. A number with no order, a number of `SetNumber`, an order of another tenant, and an order that is not `bought`: an error, no write, and no call. A provider that is no `CallRouter`: `ErrCallsNotConfigured`, no write.
- The release, with PostgreSQL. With routed calls, the function runs after the first commit and before the vendor release. An error of the function leaves `releasing` and makes no vendor release, and the worker then finishes the order. With no function, `ReleaseNumber` is refused with no write. For an order with no routed calls, the function does not run.
- The Twilio adapter, with `Fake.Transport`. The body of the update holds `TrunkSid` and no other field. A 500 is one request and an error. No trunk: `ErrCallsNotConfigured` and no request. A trunk value with a space fails `New`. After the update, a text to the number still reaches its `SmsUrl` (T32).
- The Retell adapter, with `Fake.Transport`. `ImportNumber` for an unknown number: one read and one import, with the four fields. For an imported number: one read and no import. For a number of `AddNumber`: an error and no import. With no termination address: `ErrTrunkNotConfigured` and no request. `ForgetNumber` for an unknown number: one read, and a success. For an imported number: one read and one delete. For a number of `AddNumber`: an error and no delete. `BindNumber` works after an import. A 401 of the read is an error in both methods. No error holds the password.
- One flow test with both fakes and PostgreSQL: a purchase, `RouteCalls`, `ImportNumber`, `BindNumber`, a synthetic call to the number that reaches the handler with the tenant of the agent, an inbound `STOP` to the number that still reaches the ledger, and a release that runs `ForgetNumber` first. After it, no fake has the number.
- `TestProvenance` of each fake passes with the new entries and the new routes.
- The page of ADR 0046 (new: `docs/build/voice.md`) gets a section "One number for calls and texts": the manual step of 11.2 with the link to the guide, the four variables, the three calls of 11.3 in a step of a flow, the two lines of `BeforeRelease` for both programs, and the list of 11.9 with the smoke that the owner must do first. The page of ADR 0050 (new: `docs/build/texts.md`) gets one paragraph that links to it.

## Not done, with the reason

- No API call that makes the phone trunk (11.2), and no outbound call setup for the number. Reason: the guide of the voice vendor gives console steps only, and the trunk is made one time.
- No function that takes a number of the account for an `unknown` order (4.7). Reason: no value ties the two, and a wrong guess gives a tenant a number of another use.
- No automatic replay of an `unresolved` reply (3.13).
- No guard for a release from a dev machine (5.7).
- No purchase by area code only (7.2), no number that needs an address record (7.1), no toll-free number, and no short code. Reason: the first user needs a local number.
- No carrier registration (8.6).
- No move of a number from one tenant to another. Reason: a release and a new purchase is the safe path, and the consent ledger is for each tenant.
- No list of each number of the vendor account, and no check for a number that no row names. Reason: rule 6.3 makes it hard to lose a row. A check command can follow when an owner needs one.
- No purchase from a retry of the kit, and no second request for a key (1.1, 3.5).
- No use of the test credentials of the vendor (5.4).
- No generator and no kit type for a flow with steps (10.1).

## Consequences

- An app can give a new tenant a number in its setup flow, with no work of the owner in the console.
- One key buys at most one number. A read can prove a purchase, and it never proves the opposite. So an order with no clear answer can stay `unknown` until an operator closes it, and the tenant can buy no other number in that time. That is the price of the rule that no paid number is without a row.
- `SetNumber`, `RemoveNumber`, and `PurgeTenant` of ADR 0050 now refuse a number or a tenant with a live order.
- One number can serve calls and texts. The owner makes one phone trunk by hand, and the app does three calls for each number. Whether texts still work on such a number is not verified, and the first smoke at the real vendors must prove it.
- A purchase at the real vendor needs the production environment.
- A tenant with a number order cannot be deleted before its numbers are released. The later ADR of tenant removal must call the hook.
- The sender registration with the carriers stays manual work of the owner, and a bought number can be blocked until it is done.
- The docs get one recipe that shows the pattern for server state, resume, and a step that spends money.

## Notes on acceptance

- The live check of one number for calls and texts remains open (section 11.9).
- ADR 0056 section 2.6 adds active-tenant admission before purchase.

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
| The purchase call takes `FriendlyName` with at most 64 characters, and a read returns `friendly_name` and `sms_url` | `https://www.twilio.com/docs/phone-numbers/api/incomingphonenumber-resource` |
| An update of a number takes `TrunkSid`, and the trunk then handles each call to the number | the same page |
| A number of a trunk has an `sms_url` that the vendor calls for a text | `https://www.twilio.com/docs/sip-trunking/api/phonenumber-resource` |
| The trunk between the two vendors, its termination and origination, and the import | `https://docs.retellai.com/deploy/twilio`, `https://docs.retellai.com/deploy/custom-telephony` |
| The import, read, and delete calls of the voice vendor with their fields and statuses | `https://docs.retellai.com/api-references/import-phone-number`, `get-phone-number`, and `delete-phone-number` under the same path |
| `Module.URL` needs the module, `Module.Replay` and `webhooks replay <id>` exist, and both processes build the module | ADR 0044 sections 4.6 and 4.7 (text of the integration branch) |
| The resolver compares `created_at` of the allocation with `received_at`, and the receiver source is `twilio_sms` | ADR 0050 sections 7.4 and 9.1 (text of the integration branch) |
| `retellfake` has entries up to F28 after ADR 0049, and `twiliofake` up to T18 | ADR 0049 section T4.2, ADR 0050 section 10.5 |
| The embed layout has a universal `load` and the guards of `web/src/lib/auth.ts` | ADR 0039 section 10 |
| The docs pages of `docs/build/` have a front matter with a parent, and a `console` block runs unless it has the skip mark | `docs/build/jobs.md` |
| The packages and the pack of ADR 0050 are not in the base of this lane | They carry the mark `new:` here for that reason. The units of ADR 0050 make them. |

## Appendix B: Units

- M5c-1: the neutral types, the migration, the service functions, the settle job with the alert, the two command lines, the variable, and the order checks in `SetNumber`, `RemoveNumber`, and `PurgeTenant` (sections 2 to 6, 9.1, 9.2, 9.6). It needs PostgreSQL. It depends on the units of ADR 0050.
- M5c-2: the adapter and the fake (sections 5.2, 7, 8, and 9.5). It binds no socket. After M5c-1.
- M5c-3: the wiring in the two program templates, the flow test, and the docs section (9.3, 9.4, 9.7, 9.8). After M5c-2.
- M5c-4: the docs recipe (part 2). After M5c-3, because step 5 of the page names `BuyNumber`.
- M5c-5: the texts side of the hand-over (11.4, 11.6, the entries T30 to T33). After M5c-3.
- M5c-6: the voice side of the hand-over, the flow test with both fakes, and the docs section (11.5, 11.7, 11.11, the entries F29 to F37). After M5c-5, and after the units M2c-7 and M3c-4 that own the voice packages.
