package sms

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/stopyellingatme/spinup/kit/db"
)

// SetNumber gives a number to a tenant: it starts one allocation (7.4). A call
// for a number that the tenant already holds keeps the row and its start. A
// number of another tenant is refused. A number with a live number order gives
// ErrNumberHasOrder, except for the tenant that holds the bought number: that
// call is a success with no write (ADR 0054 section 3.12). The start is the time of the clock of
// the service, the clock that the webhooks module uses for the arrival of a reply.
//
// SetNumber takes the lock of the number, and then waits for each open
// transaction that removes the row of the number. It reads the start after
// these waits. So a reply that arrived while the old allocation was still open
// never belongs to the new one. When q is a pool, SetNumber runs in a
// transaction of its own. When q is a transaction, the lock stays until q ends.
func (s *Service) SetNumber(ctx context.Context, q Execer, tenantID int64, number string) error {
	if err := checkTenant(tenantID); err != nil {
		return err
	}
	if err := checkNumber("number", number); err != nil {
		return err
	}
	err := withNumberLock(ctx, q, number, func(e Execer) error {
		held, err := checkNumberOrder(ctx, e, tenantID, number, trySetOrder)
		if err != nil || held {
			return err
		}
		// The removal of the tenant deletes the row with no lock of the number, so wait for the row as well.
		if _, err := e.Exec(ctx, `SELECT 1 FROM sms_numbers WHERE number = $1 FOR UPDATE`, number); err != nil {
			return err
		}
		// The update of a row of the same tenant changes no value, so the start stays.
		tag, err := e.Exec(ctx, `INSERT INTO sms_numbers (number, tenant_id, created_at) VALUES ($1, $2, $3)
ON CONFLICT (number) DO UPDATE SET tenant_id = EXCLUDED.tenant_id WHERE sms_numbers.tenant_id = EXCLUDED.tenant_id`,
			number, tenantID, s.now())
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return invalid("sms: the number belongs to another tenant, and a number belongs to one tenant.\nTry: call RemoveNumber in the tenant that holds the number first, or use another number")
		}
		return nil
	})
	if err != nil && !ownError(err) {
		return dbError("give the number to the tenant", err)
	}
	return err
}

// RemoveNumber ends the allocation of a number in a tenant (7.4). A number that
// the tenant does not hold is no error. It takes the lock of the number, as
// SetNumber does. A number with a live number order gives ErrNumberHasOrder:
// only ReleaseNumber ends the allocation of a bought number (ADR 0054 section 3.12).
func (s *Service) RemoveNumber(ctx context.Context, q Execer, tenantID int64, number string) error {
	if err := checkTenant(tenantID); err != nil {
		return err
	}
	if err := checkNumber("number", number); err != nil {
		return err
	}
	err := withNumberLock(ctx, q, number, func(e Execer) error {
		// A read with Exec: the count of a SELECT is the number of its rows.
		tag, err := e.Exec(ctx, `SELECT 1 FROM sms_number_orders WHERE number = $1 AND `+liveStatuses, number)
		if err != nil {
			return err
		}
		if tag.RowsAffected() > 0 {
			return withTry(ErrNumberHasOrder, tryRemoveOrder)
		}
		_, err = e.Exec(ctx, `DELETE FROM sms_numbers WHERE tenant_id = $1 AND number = $2`, tenantID, number)
		return err
	})
	if err != nil && !ownError(err) {
		return dbError("remove the number of the tenant", err)
	}
	return err
}

// checkNumberOrder is the check of SetNumber (ADR 0054 section 3.12). It runs in
// the Execer of the call, after the lock of the number. held is true when the
// tenant holds the number through its bought order: then SetNumber writes nothing.
func checkNumberOrder(ctx context.Context, e Execer, tenantID int64, number, try string) (held bool, err error) {
	// The orders of each tenant hold a number, so the read has no tenant predicate.
	tag, err := e.Exec(ctx, `SELECT 1 FROM sms_number_orders WHERE number = $1 AND `+liveStatuses+`
AND NOT (tenant_id = $2 AND status = 'bought')`, number, tenantID)
	if err != nil {
		return false, err
	}
	if tag.RowsAffected() > 0 {
		return false, withTry(ErrNumberHasOrder, try)
	}
	tag, err = e.Exec(ctx, `SELECT 1 FROM sms_number_orders WHERE number = $1 AND tenant_id = $2 AND status = 'bought'`, number, tenantID)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

// numberKey is the text of the lock of one number (7.4).
func numberKey(number string) string { return "sms-number:" + number }

// withNumberLock runs fn with the transaction lock of the number. When q can
// begin a transaction (a pool, or a transaction, which starts a savepoint), fn
// runs in that transaction. The lock stays until the outer transaction ends.
func withNumberLock(ctx context.Context, q Execer, number string, fn func(Execer) error) error {
	run := func(e Execer) error {
		if _, err := e.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, numberKey(number)); err != nil {
			return err
		}
		return fn(e)
	}
	if b, ok := q.(interface {
		Begin(context.Context) (pgx.Tx, error)
	}); ok {
		return pgx.BeginFunc(ctx, b, func(tx pgx.Tx) error { return run(tx) })
	}
	return run(q)
}

// Numbers lists the numbers of a tenant in byte order.
func (s *Service) Numbers(ctx context.Context, q Querier, tenantID int64) ([]string, error) {
	if err := checkTenant(tenantID); err != nil {
		return nil, err
	}
	rows, err := q.Query(ctx, `SELECT number FROM sms_numbers WHERE tenant_id = $1 ORDER BY number COLLATE "C"`, tenantID)
	if err != nil {
		return nil, dbError("list the numbers of the tenant", err)
	}
	list, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, dbError("list the numbers of the tenant", err)
	}
	return list, nil
}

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

// PurchaseGuard is an optional part of a NumberProvider.
// CanBuy returns nil, or an error that says why a purchase is not allowed in this process.
type PurchaseGuard interface {
	CanBuy() error
}

// BuyError is the result of a purchase request that did not buy.
type BuyError struct {
	// Refused is true when the vendor answered that it did not buy. False means that no answer says what the vendor did.
	Refused bool
	// Code is a short code of the vendor or of the adapter. It matches ^[a-z0-9][a-z0-9_]{0,63}$.
	Code string
}

// Error holds the code and no text of the vendor (ADR 0054 section 2.1).
func (e *BuyError) Error() string {
	if e.Refused {
		return "sms: the vendor refused the purchase of the number: " + e.Code
	}
	return "sms: the result of the purchase of the number is not known: " + e.Code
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

var (
	// ErrOrderKeyReused marks a key that exists with another number.
	ErrOrderKeyReused = errors.New("sms: the order key exists with another number")
	// ErrPurchaseRefused marks a purchase that the guard of section 5 refused.
	ErrPurchaseRefused = errors.New("sms: a purchase is not allowed here")
	// ErrNumberHasOrder marks a number with a live order. Only ReleaseNumber ends its allocation (3.12).
	ErrNumberHasOrder = errors.New("sms: the number has a live number order")
)

// The limits of the number orders (ADR 0054 sections 4 and 5.6).
const (
	defaultMaxNumbers = 1
	maxMaxNumbers     = 100
	// orderSettleAge is the age under which a started order is returned as it is (4.4),
	// and the age of a releasing order that the worker finishes (4.8).
	orderSettleAge = 2 * time.Minute
	// orderAlertAge is the age of an unknown order that gets the alert (4.6).
	orderAlertAge = time.Hour
	// orderAlertEvery is the time between two alerts of one order (4.6).
	orderAlertEvery = 24 * time.Hour
	// orderFailAge is the age under which the operator command refuses an order (4.7).
	orderFailAge = time.Hour
	// settleEvery is the interval of the settle job (4.5).
	settleEvery = 15 * time.Minute
	// kindSettleOrders is the kind of the settle job (4.5).
	kindSettleOrders = "sms.settle_orders"
	defaultSearch    = 10
	maxSearch        = 50
)

// The codes that the service sets on an order.
const (
	codeAlreadyOwned       = "already_owned"
	codePrecheckFailed     = "precheck_failed"
	codeNotSent            = "not_sent"
	codeNoAnswer           = "no_answer"
	codeClaimMismatch      = "claim_mismatch"
	codeNotFoundYet        = "not_found_yet"
	codeAllocationConflict = "allocation_conflict"
	codeClosedByOperator   = "closed_by_operator"
)

// liveStatuses is the SQL condition of a live order (5.6, 6.1).
const liveStatuses = `status IN ('started', 'bought', 'unknown', 'releasing')`

// The start states of the writes of the table of ADR 0054 section 3.3.
const (
	fromNotSent  = `status = 'started' AND sent_at IS NULL`
	fromSent     = `status = 'started' AND sent_at IS NOT NULL`
	fromAnswered = `((status = 'started' AND sent_at IS NOT NULL) OR status = 'unknown')`
	fromUnknown  = `status = 'unknown'`
)

// The Try: lines of the number orders.
const (
	trySetOrder     = "wait until the order of the number is released (ReleaseNumber), or use another number. Only ReleaseNumber ends the allocation of a number with an order"
	tryRemoveOrder  = "call ReleaseNumber in the tenant of the order: it gives the number back to the vendor and ends the allocation"
	tryKeyReused    = "use one key for each number order, and a new key for another number"
	tryNoNumbers    = "pass sms.WithNumbers with the number side of the adapter to sms.New"
	tryNoInbound    = "call UseInboundURL with the address that webhooks urls prints for the receiver of the texts, and read its error"
	tryNotAllowed   = "use the fake in dev (SPINUP_DEV_FAKES with a loopback address), or run the purchase in production"
	tryLateSuccess  = "release the number in the console of the vendor, or give it to a tenant with SetNumber."
	tryOrderUnknown = "check the number in the console of the vendor, then run \"sms numbers fail %d\"."
)

var (
	countryPattern = regexp.MustCompile(`^[A-Z]{2}$`)
	digitsPattern  = regexp.MustCompile(`^[0-9]{0,15}$`)
)

// WithNumbers gives the service the number side of the adapter.
func WithNumbers(p NumberProvider) Option { return func(s *Service) { s.numbers = p } }

// WithMaxNumbers sets the maximum number of live orders of one tenant. The default is 1.
// The range is 1 to 100. An unknown order is a live order (ADR 0054 section 5.6).
func WithMaxNumbers(n int) Option { return func(s *Service) { s.maxNumbers = n } }

// UseInboundURL sets the address that a bought number gets for its texts. A program calls it one time
// at its start, after the webhooks module exists (9.3). It refuses a value that is not an absolute
// https URL. For a loopback host, http is also correct. A refused value also removes the address
// of an earlier call, so BuyNumber then returns ErrPurchaseRefused.
func (s *Service) UseInboundURL(raw string) error {
	s.inbound.Store(nil)
	if err := checkInboundURL(raw); err != nil {
		return err
	}
	s.inbound.Store(&raw)
	return nil
}

// checkInboundURL is the rule of UseInboundURL (ADR 0054 section 5.5). The error does not hold the value.
func checkInboundURL(raw string) error {
	const try = "\nTry: pass the address that webhooks urls prints for the receiver of the texts (Module.URL): an absolute https URL, or an http URL of a loopback host in dev"
	if raw == "" {
		return errors.New("sms: the inbound address is empty, so a bought number would get no reply." + try)
	}
	u, err := url.Parse(raw)
	if err != nil || !u.IsAbs() || u.Host == "" || u.Opaque != "" {
		return errors.New("sms: the inbound address is not an absolute URL, so the vendor cannot call it." + try)
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
		return nil
	case "http":
		if loopbackHost(u.Hostname()) {
			return nil
		}
		return errors.New("sms: the inbound address is an http URL of a host that is not a loopback host, and only a loopback host can use http." + try)
	default:
		return errors.New("sms: the inbound address is not an http or https URL." + try)
	}
}

// loopbackHost reports whether host is localhost, an address in 127.0.0.0/8, or ::1. It does no name lookup.
func loopbackHost(host string) bool {
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	if host == "localhost" {
		return true
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.IsLoopback()
}

// SearchNumbers returns numbers that the vendor offers. It costs no money and stores nothing.
// The tenant ID is for the log line only (ADR 0054 section 3.7).
func (s *Service) SearchNumbers(ctx context.Context, tenantID int64, q NumberSearch) ([]AvailableNumber, error) {
	if err := checkTenant(tenantID); err != nil {
		return nil, err
	}
	if s.numbers == nil {
		return nil, withTry(ErrNotConfigured, tryNoNumbers)
	}
	switch {
	case !countryPattern.MatchString(q.Country):
		return nil, invalid("sms: the country of the search is not an ISO 3166-1 code with two capital letters.\nTry: pass a code such as US in NumberSearch.Country")
	case !digitsPattern.MatchString(q.AreaCode) || !digitsPattern.MatchString(q.Contains):
		return nil, invalid("sms: the area code or the part of the search holds a character that is not a digit, or more than 15 digits.\nTry: pass digits only in NumberSearch.AreaCode and NumberSearch.Contains")
	case q.Limit < 0 || q.Limit > maxSearch:
		return nil, invalid("sms: the limit of the search (NumberSearch.Limit) is outside the range 0 to %d.\nTry: pass a limit from 1 to %d, or zero for %d", maxSearch, maxSearch, defaultSearch)
	}
	if q.Limit == 0 {
		q.Limit = defaultSearch
	}
	list, err := s.numbers.SearchNumbers(ctx, q)
	if err != nil {
		s.logger.WarnContext(ctx, "sms: the search for numbers at the vendor failed", "tenant_id", tenantID, "code", "search")
		return nil, &tryError{err: errSearch, detail: "tenant " + strconv.FormatInt(tenantID, 10), cause: err,
			try: "try the search again later, and check the credentials of the adapter"}
	}
	return list, nil
}

var (
	errSearch       = errors.New("sms: the search for numbers at the vendor failed")
	errRead         = errors.New("sms: the read of the number at the vendor failed")
	errRelease      = errors.New("sms: the release of the number at the vendor failed")
	errOrderUnknown = errors.New("sms: a number order of the tenant is unknown")
)

// orderRow is one row of sms_number_orders.
type orderRow struct {
	NumberOrder
	claimTag, inboundURL string
	sentAt, alertedAt    *time.Time
}

const orderColumns = `id, tenant_id, key, number, status, code, provider_id, claim_tag, inbound_url, sent_at, alerted_at, calls_routed_at, created_at, updated_at`

func scanOrder(row interface{ Scan(...any) error }) (orderRow, error) {
	var (
		o      orderRow
		status string
		routed *time.Time
	)
	err := row.Scan(&o.ID, &o.TenantID, &o.Key, &o.Number, &status, &o.Code, &o.ProviderID, &o.claimTag, &o.inboundURL,
		&o.sentAt, &o.alertedAt, &routed, &o.CreatedAt, &o.UpdatedAt)
	o.Status = OrderStatus(status)
	if routed != nil {
		o.CallsRoutedAt = *routed
	}
	return o, err
}

// readOrder reads one order by its ID.
func (s *Service) readOrder(ctx context.Context, id int64) (orderRow, error) {
	// The ID names one order, so the read has no tenant predicate.
	return scanOrder(s.pool.QueryRow(ctx, `SELECT `+orderColumns+` FROM sms_number_orders WHERE id = $1`, id))
}

// orderResult reads the order after a write and returns it to the caller.
func (s *Service) orderResult(ctx context.Context, id int64) (NumberOrder, error) {
	o, err := s.readOrder(ctx, id)
	if err != nil {
		return NumberOrder{}, dbError(fmt.Sprintf("read the number order %d", id), err)
	}
	return o.NumberOrder, nil
}

// ownError reports whether err is a refusal of the package, not a database failure.
func ownError(err error) bool {
	var ie *invalidError
	var te *tryError
	return errors.As(err, &ie) || errors.As(err, &te)
}

// uniqueViolation reports whether err is a failure of the unique rule constraint.
func uniqueViolation(err error, constraint string) bool {
	var pe *pgconn.PgError
	return errors.As(err, &pe) && pe.Code == "23505" && pe.ConstraintName == constraint
}

// checkOrderKey refuses a key that is not 1 to 200 bytes of printable ASCII. The error does not hold the key.
func checkOrderKey(key string) error {
	ok := len(key) >= 1 && len(key) <= maxKeyBytes
	for i := 0; ok && i < len(key); i++ {
		ok = key[i] >= 0x20 && key[i] <= 0x7e
	}
	if !ok {
		return invalid("sms: the order key has %d bytes or holds a byte that is not printable ASCII, and a key has 1 to %d bytes of printable ASCII.\nTry: build the key from a row of the app that exists before the call, for example \"setup-<tenant id>-<counter>\"", len(key), maxKeyBytes)
	}
	return nil
}

// newClaimTag returns a claim tag: 128 random bits in the form order-<32 hexadecimal digits> (3.11).
func newClaimTag() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("sms: cannot make the claim tag of the order: %w\nTry: check the random source of the system", err)
	}
	return "order-" + hex.EncodeToString(b[:]), nil
}

// purchaseAddress is the guard of step 1 (ADR 0054 section 5.1). It returns the inbound address.
func (s *Service) purchaseAddress() (string, error) {
	if s.numbers == nil {
		return "", &tryError{err: ErrPurchaseRefused, detail: "the service has no number provider", try: tryNoNumbers}
	}
	addr := s.inbound.Load()
	if addr == nil {
		return "", &tryError{err: ErrPurchaseRefused, detail: "the service has no inbound address", try: tryNoInbound}
	}
	if g, ok := s.numbers.(PurchaseGuard); ok {
		if err := g.CanBuy(); err != nil {
			return "", &tryError{err: ErrPurchaseRefused, detail: "the adapter does not allow a purchase in this process", cause: err, try: tryNotAllowed}
		}
	}
	return *addr, nil
}

// lockOrders takes the transaction lock of the number orders of a tenant (3.2 step 2).
func lockOrders(ctx context.Context, tx pgx.Tx, tenantID int64) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "sms-orders:"+strconv.FormatInt(tenantID, 10))
	return err
}

// lockNumber takes the transaction lock of a number, the lock of SetNumber and RemoveNumber (7.4).
func lockNumber(ctx context.Context, tx pgx.Tx, number string) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, numberKey(number))
	return err
}

// BuyNumber buys number for the tenant, or returns the order that key made before.
// key is the idempotency key of the app: 1 to 200 bytes of printable ASCII.
//
// It returns a nil error with the order for each state, and the caller reads
// Status. An error means that the service could not make or read the order: a
// bad value, the guard, the maximum of the tenant, a number that a tenant holds
// or that another order holds, or the database (ADR 0054 section 3.1). A key
// with another number gives ErrOrderKeyReused. A failed order uses up its key.
//
// The steps are those of ADR 0054 section 3.2. Only step 5 sends the purchase,
// one time, and no transaction is open during a call to the vendor.
func (s *Service) BuyNumber(ctx context.Context, tenantID int64, number, key string) (NumberOrder, error) {
	// Step 1: the values and the guard.
	if err := checkTenant(tenantID); err != nil {
		return NumberOrder{}, err
	}
	if err := checkNumber("number", number); err != nil {
		return NumberOrder{}, err
	}
	if err := checkOrderKey(key); err != nil {
		return NumberOrder{}, err
	}
	inbound, err := s.purchaseAddress()
	if err != nil {
		return NumberOrder{}, err
	}
	// Step 2: the order row, or the order of the key.
	o, created, err := s.claimOrder(ctx, tenantID, number, key, inbound)
	if err != nil {
		return NumberOrder{}, err
	}
	if !created {
		if o.Number != number {
			return NumberOrder{}, &tryError{err: ErrOrderKeyReused, detail: fmt.Sprintf("order %d, tenant %d", o.ID, o.TenantID), try: tryKeyReused}
		}
		if o.Status == OrderStarted || o.Status == OrderUnknown {
			o, err = s.settle(ctx, o, true)
			if err != nil {
				return NumberOrder{}, err
			}
		}
		return o.NumberOrder, nil
	}
	// Step 3: the read before the purchase.
	if _, err := s.numbers.FindNumber(ctx, number); !errors.Is(err, ErrNumberNotOwned) {
		code := codeAlreadyOwned
		if err != nil {
			code = codePrecheckFailed
		}
		if _, err := s.pool.Exec(ctx, `UPDATE sms_number_orders SET status = 'failed', code = $2, updated_at = $3
WHERE id = $1 AND `+fromNotSent, o.ID, code, s.now()); err != nil {
			return NumberOrder{}, dbError(fmt.Sprintf("store the result of the number order %d", o.ID), err)
		}
		s.logger.WarnContext(ctx, "sms: the number order sent no purchase", "order_id", o.ID, "tenant_id", o.TenantID, "code", code)
		return s.orderResult(ctx, o.ID)
	}
	// Step 4: the mark that a request can be on its way.
	tag, err := s.pool.Exec(ctx, `UPDATE sms_number_orders SET sent_at = $2, updated_at = $2 WHERE id = $1 AND `+fromNotSent, o.ID, s.now())
	if err != nil {
		return NumberOrder{}, dbError(fmt.Sprintf("mark the number order %d as sent", o.ID), err)
	}
	if tag.RowsAffected() != 1 {
		return s.orderResult(ctx, o.ID)
	}
	// Step 5: the only call of NumberProvider.BuyNumber in the kit (ADR 0054 section 1.2).
	owned, buyErr := s.numbers.BuyNumber(ctx, number, o.inboundURL, o.claimTag)
	// Step 6: the result, also when the context of the caller ended.
	store, cancel := context.WithTimeout(context.WithoutCancel(ctx), storeTimeout)
	defer cancel()
	return s.storePurchase(store, o, owned, buyErr)
}

// claimOrder is step 2 of BuyNumber. created is true when the call inserted the row.
func (s *Service) claimOrder(ctx context.Context, tenantID int64, number, key, inbound string) (o orderRow, created bool, err error) {
	claimTag, err := newClaimTag()
	if err != nil {
		return orderRow{}, false, err
	}
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := lockOrders(ctx, tx, tenantID); err != nil {
			return err
		}
		if err := db.TenantActive(ctx, tx, tenantID); err != nil {
			return err
		}
		var err error
		o, err = scanOrder(tx.QueryRow(ctx, `SELECT `+orderColumns+` FROM sms_number_orders WHERE tenant_id = $1 AND key = $2`, tenantID, key))
		if err == nil || !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		var live int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM sms_number_orders WHERE tenant_id = $1 AND `+liveStatuses, tenantID).Scan(&live); err != nil {
			return err
		}
		if live >= s.maxNumbers {
			return invalid("sms: the tenant %d has %d live number orders, and the maximum is %d. An unknown order counts.\nTry: release a number with ReleaseNumber, close an unknown order with \"sms numbers fail <order id>\", or raise SMS_MAX_NUMBERS", tenantID, live, s.maxNumbers)
		}
		// A number of each tenant blocks the order, so the read has no tenant predicate.
		var held bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM sms_numbers WHERE number = $1)`, number).Scan(&held); err != nil {
			return err
		}
		if held {
			return invalid("sms: a tenant holds the number already, so the account has it and the order cannot start.\nTry: use the number in the tenant that holds it, or pick another number with SearchNumbers")
		}
		now := s.now()
		o, err = scanOrder(tx.QueryRow(ctx, `INSERT INTO sms_number_orders (tenant_id, key, number, status, claim_tag, inbound_url, created_at, updated_at)
VALUES ($1, $2, $3, 'started', $4, $5, $6, $6) ON CONFLICT (tenant_id, key) DO NOTHING RETURNING `+orderColumns,
			tenantID, key, number, claimTag, inbound, now))
		if errors.Is(err, pgx.ErrNoRows) {
			o, err = scanOrder(tx.QueryRow(ctx, `SELECT `+orderColumns+` FROM sms_number_orders WHERE tenant_id = $1 AND key = $2`, tenantID, key))
			return err
		}
		created = err == nil
		return err
	})
	switch {
	case err == nil:
		return o, created, nil
	case uniqueViolation(err, "sms_number_orders_live_number_idx"):
		return orderRow{}, false, invalid("sms: another live number order holds the number, of another key or of another tenant.\nTry: pick another number with SearchNumbers, or wait until the other order ends")
	case ownError(err), errors.Is(err, db.ErrTenantNotActive):
		return orderRow{}, false, err
	default:
		return orderRow{}, false, dbError("start the number order", err)
	}
}

// storePurchase is step 6 of BuyNumber: it stores the result of the purchase by the table of 3.3.
func (s *Service) storePurchase(ctx context.Context, o orderRow, owned OwnedNumber, buyErr error) (NumberOrder, error) {
	if buyErr == nil {
		res, err := s.markBought(ctx, o, owned.ProviderID, fromAnswered)
		if err != nil {
			return NumberOrder{}, err
		}
		if res == boughtNoChange {
			cur, err := s.readOrder(ctx, o.ID)
			if err != nil {
				return NumberOrder{}, dbError(fmt.Sprintf("read the number order %d", o.ID), err)
			}
			if cur.Status != OrderBought {
				// 3.4: a success answer after a final state. A person must decide.
				s.logger.ErrorContext(ctx, fmt.Sprintf("sms: the vendor bought the number of the number order %d, and the order is %s. Try: %s", o.ID, cur.Status, tryLateSuccess),
					"order_id", o.ID, "tenant_id", o.TenantID, "provider_id", owned.ProviderID, "code", cur.Code)
			}
			return cur.NumberOrder, nil
		}
		return s.orderResult(ctx, o.ID)
	}
	var be *BuyError
	isBuy := errors.As(buyErr, &be)
	if isBuy && be.Refused {
		code := cleanCode(be.Code)
		if _, err := s.pool.Exec(ctx, `UPDATE sms_number_orders SET status = 'failed', code = $2, updated_at = $3
WHERE id = $1 AND `+fromAnswered, o.ID, code, s.now()); err != nil {
			return NumberOrder{}, dbError(fmt.Sprintf("store the result of the number order %d", o.ID), err)
		}
		s.logger.WarnContext(ctx, "sms: the vendor refused the purchase of the number order", "order_id", o.ID, "tenant_id", o.TenantID, "code", code)
		return s.orderResult(ctx, o.ID)
	}
	code := codeAdapterError
	if isBuy {
		code = cleanCode(be.Code)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE sms_number_orders SET status = 'unknown', code = $2, updated_at = $3
WHERE id = $1 AND `+fromSent, o.ID, code, s.now()); err != nil {
		return NumberOrder{}, dbError(fmt.Sprintf("store the result of the number order %d", o.ID), err)
	}
	s.logger.WarnContext(ctx, "sms: the result of the purchase of the number order is not known, and a read at the vendor settles it later",
		"order_id", o.ID, "tenant_id", o.TenantID, "code", code)
	return s.orderResult(ctx, o.ID)
}

// The results of markBought.
type boughtResult int

const (
	boughtNoChange boughtResult = iota
	boughtNow
	boughtConflict
)

// markBought sets bought from the start states from and inserts the row of
// sms_numbers with the created_at of the order (3.3, 3.13), in one transaction.
// When the write changes no row, it inserts nothing. When the insert fails on
// the unique rule of sms_numbers, the order stays unknown with the code
// allocation_conflict and the provider ID (3.12).
func (s *Service) markBought(ctx context.Context, o orderRow, providerID, from string) (boughtResult, error) {
	res := boughtNoChange
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := lockNumber(ctx, tx, o.Number); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `UPDATE sms_number_orders SET status = 'bought', code = '', provider_id = $2, updated_at = $3
WHERE id = $1 AND `+from, o.ID, providerID, s.now())
		if err != nil || tag.RowsAffected() != 1 {
			return err
		}
		res = boughtNow
		_, err = tx.Exec(ctx, `INSERT INTO sms_numbers (number, tenant_id, created_at) VALUES ($1, $2, $3)`, o.Number, o.TenantID, o.CreatedAt)
		return err
	})
	if err == nil {
		return res, nil
	}
	if !uniqueViolation(err, "sms_numbers_pkey") {
		return boughtNoChange, dbError(fmt.Sprintf("store the bought number of the number order %d", o.ID), err)
	}
	tag, err := s.pool.Exec(ctx, `UPDATE sms_number_orders SET status = 'unknown', code = $2, provider_id = $3, updated_at = $4
WHERE id = $1 AND `+from, o.ID, codeAllocationConflict, providerID, s.now())
	if err != nil {
		return boughtNoChange, dbError(fmt.Sprintf("store the allocation conflict of the number order %d", o.ID), err)
	}
	if tag.RowsAffected() == 1 {
		s.logger.ErrorContext(ctx, fmt.Sprintf("sms: the account has the number of the number order %d, and another tenant holds the number. Try: %s", o.ID, fmt.Sprintf(tryOrderUnknown, o.ID)),
			"order_id", o.ID, "tenant_id", o.TenantID, "provider_id", providerID, "code", codeAllocationConflict)
	}
	return boughtConflict, nil
}

// settle is section 4 for one order in started or unknown. With wait, a
// started order that is younger than 2 minutes is returned as it is (4.4). It
// never sends a purchase, and it never sets failed after a read (4.2, 4.3).
func (s *Service) settle(ctx context.Context, o orderRow, wait bool) (orderRow, error) {
	if o.Status == OrderStarted {
		if wait && s.now().Sub(o.CreatedAt) < orderSettleAge {
			return o, nil
		}
		code, to, from := codeNotSent, OrderFailed, fromNotSent
		if o.sentAt != nil {
			code, to, from = codeNoAnswer, OrderUnknown, fromSent
		}
		if _, err := s.pool.Exec(ctx, `UPDATE sms_number_orders SET status = $2, code = $3, updated_at = $4 WHERE id = $1 AND `+from,
			o.ID, string(to), code, s.now()); err != nil {
			return o, dbError(fmt.Sprintf("settle the number order %d", o.ID), err)
		}
		cur, err := s.readOrder(ctx, o.ID)
		if err != nil {
			return o, dbError(fmt.Sprintf("read the number order %d", o.ID), err)
		}
		o = cur
	}
	if o.Status != OrderUnknown {
		return o, nil
	}
	return s.readAtVendor(ctx, o)
}

// readAtVendor is rule 4.2 for one unknown order.
func (s *Service) readAtVendor(ctx context.Context, o orderRow) (orderRow, error) {
	if s.numbers == nil {
		return o, &tryError{err: ErrNotConfigured, detail: fmt.Sprintf("order %d, tenant %d: the service has no number provider", o.ID, o.TenantID), try: tryNoNumbers}
	}
	owned, err := s.numbers.FindNumber(ctx, o.Number)
	switch {
	case errors.Is(err, ErrNumberNotOwned):
		err = s.setOrderCode(ctx, o, codeNotFoundYet)
	case err != nil:
		s.logger.WarnContext(ctx, "sms: the read of the number of an unknown number order failed", "order_id", o.ID, "tenant_id", o.TenantID, "code", "read")
		return o, &tryError{err: errRead, detail: fmt.Sprintf("order %d, tenant %d", o.ID, o.TenantID), cause: err,
			try: "the order stays unknown, and the worker job sms.settle_orders reads it again. Check the credentials of the adapter"}
	case owned.Tag == o.claimTag && owned.InboundURL == o.inboundURL:
		_, err = s.markBought(ctx, o, owned.ProviderID, fromUnknown)
	default:
		err = s.setOrderCode(ctx, o, codeClaimMismatch)
	}
	if err != nil {
		return o, err
	}
	cur, err := s.readOrder(ctx, o.ID)
	if err != nil {
		return o, dbError(fmt.Sprintf("read the number order %d", o.ID), err)
	}
	return cur, nil
}

// setOrderCode sets the code of an unknown order. The status stays.
func (s *Service) setOrderCode(ctx context.Context, o orderRow, code string) error {
	if _, err := s.pool.Exec(ctx, `UPDATE sms_number_orders SET code = $2, updated_at = $3 WHERE id = $1 AND `+fromUnknown+` AND code <> $2`,
		o.ID, code, s.now()); err != nil {
		return dbError(fmt.Sprintf("store the read of the number order %d", o.ID), err)
	}
	return nil
}

// alert is rule 4.6 for one unknown order: one error line after 1 hour, and one more each 24 hours.
func (s *Service) alert(ctx context.Context, o orderRow) error {
	now := s.now()
	if now.Sub(o.CreatedAt) < orderAlertAge {
		return nil
	}
	tag, err := s.pool.Exec(ctx, `UPDATE sms_number_orders SET alerted_at = $2
WHERE id = $1 AND `+fromUnknown+` AND (alerted_at IS NULL OR alerted_at <= $3)`, o.ID, now, now.Add(-orderAlertEvery))
	if err != nil {
		return dbError(fmt.Sprintf("store the alert of the number order %d", o.ID), err)
	}
	if tag.RowsAffected() == 1 {
		s.logger.ErrorContext(ctx, fmt.Sprintf("sms: the number order %d has no clear result after 1 hour, and it keeps its reservation. Try: %s", o.ID, fmt.Sprintf(tryOrderUnknown, o.ID)),
			"order_id", o.ID, "tenant_id", o.TenantID, "code", o.Code)
	}
	return nil
}

// settleArgs are the arguments of the settle job. The job works the orders of
// each tenant, so it is not a tenant job.
type settleArgs struct{}

func (settleArgs) Kind() string { return kindSettleOrders }

// settleOrders is one run of the job sms.settle_orders (ADR 0054 sections 4.5,
// 4.6, and 4.8). It settles each open order of each tenant, writes the alert of
// each old unknown order, and finishes each release that is older than 2
// minutes. It goes on after a failure and returns each error, so that River
// tries again.
func (s *Service) settleOrders(ctx context.Context) error {
	// The job works the orders of each tenant, so the query has no tenant predicate.
	rows, err := s.pool.Query(ctx, `SELECT `+orderColumns+` FROM sms_number_orders
WHERE status IN ('started', 'unknown', 'releasing') ORDER BY id`)
	if err != nil {
		return dbError("list the open number orders", err)
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (orderRow, error) { return scanOrder(r) })
	if err != nil {
		return dbError("list the open number orders", err)
	}
	var errs []error
	for _, o := range list {
		switch o.Status {
		case OrderReleasing:
			if s.routedWithNoHook(o) != nil {
				// 11.6: the worker does not touch the order, and it writes one error line in each run.
				s.logger.ErrorContext(ctx, fmt.Sprintf("sms: the number order %d is releasing, its calls go to the voice trunk, and the service has no function of BeforeRelease, so the worker does not release it. Try: %s", o.ID, tryNoHook),
					"order_id", o.ID, "tenant_id", o.TenantID, "code", "no_before_release")
				continue
			}
			if s.now().Sub(o.UpdatedAt) >= orderSettleAge {
				if err := s.finishRelease(ctx, o); err != nil {
					errs = append(errs, err)
				}
			}
			continue
		default:
			cur, err := s.settle(ctx, o, true)
			if err != nil {
				errs = append(errs, err)
			} else {
				o = cur
			}
		}
		if o.Status == OrderUnknown {
			if err := s.alert(ctx, o); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

// ReleaseNumber gives a number that the kit bought back to the vendor and removes it from the tenant.
//
// It works only for a number with a bought order of the tenant. A number of
// SetNumber is refused: the kit releases only what the kit bought. The first
// transaction sets releasing and removes the row of sms_numbers. Then the
// adapter releases the number, and a second transaction sets released. When the
// adapter fails, the order stays releasing: a new call, or the worker job
// sms.settle_orders, finishes it. A release cannot be undone (ADR 0054 section 3.10).
//
// For an order whose calls go to the voice trunk (RouteCalls), the function of
// BeforeRelease runs after the first transaction and before the release at the
// vendor. With no function, the call is refused before the first transaction
// (ADR 0054 section 11.6).
func (s *Service) ReleaseNumber(ctx context.Context, tenantID int64, number string) error {
	if err := checkTenant(tenantID); err != nil {
		return err
	}
	if err := checkNumber("number", number); err != nil {
		return err
	}
	if s.numbers == nil {
		return withTry(ErrNotConfigured, tryNoNumbers)
	}
	o, err := scanOrder(s.pool.QueryRow(ctx, `SELECT `+orderColumns+` FROM sms_number_orders
WHERE tenant_id = $1 AND number = $2 AND status IN ('bought', 'releasing')`, tenantID, number))
	if errors.Is(err, pgx.ErrNoRows) {
		var held bool
		if err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM sms_numbers WHERE tenant_id = $1 AND number = $2)`, tenantID, number).Scan(&held); err != nil {
			return dbError("read the numbers of the tenant", err)
		}
		if held {
			return invalid("sms: the tenant %d holds the number with no bought order, so the kit did not buy it and does not release it.\nTry: end the allocation with RemoveNumber, and release the number in the console of the vendor", tenantID)
		}
		return invalid("sms: the tenant %d has no bought order for the number, so no number goes back to the vendor.\nTry: list the orders of the tenant with \"sms numbers --tenant %d\"", tenantID, tenantID)
	}
	if err != nil {
		return dbError("read the number order of the tenant", err)
	}
	return s.releaseOrder(ctx, o)
}

// releaseOrder is ADR 0054 section 3.9 for an order in bought or in releasing.
func (s *Service) releaseOrder(ctx context.Context, o orderRow) error {
	// A process with no function of BeforeRelease refuses an order with routed calls before its first transaction (11.6).
	if err := s.routedWithNoHook(o); err != nil {
		return err
	}
	if o.Status == OrderBought {
		err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
			if err := lockNumber(ctx, tx, o.Number); err != nil {
				return err
			}
			tag, err := tx.Exec(ctx, `UPDATE sms_number_orders SET status = 'releasing', updated_at = $2 WHERE id = $1 AND status = 'bought'`, o.ID, s.now())
			if err != nil || tag.RowsAffected() != 1 {
				return err
			}
			_, err = tx.Exec(ctx, `DELETE FROM sms_numbers WHERE number = $1 AND tenant_id = $2`, o.Number, o.TenantID)
			return err
		})
		if err != nil {
			return dbError(fmt.Sprintf("start the release of the number order %d", o.ID), err)
		}
		cur, err := s.readOrder(ctx, o.ID)
		if err != nil {
			return dbError(fmt.Sprintf("read the number order %d", o.ID), err)
		}
		o = cur
	}
	switch o.Status {
	case OrderReleased:
		return nil
	case OrderReleasing:
		return s.finishRelease(ctx, o)
	default:
		return invalid("sms: the number order %d of the tenant %d is %s, so it has no number to release.\nTry: list the orders of the tenant with \"sms numbers --tenant %d\"", o.ID, o.TenantID, o.Status, o.TenantID)
	}
}

// finishRelease is the part of 3.9 after the first commit: the function of
// BeforeRelease for an order with routed calls (11.6), the release at the vendor, and released.
func (s *Service) finishRelease(ctx context.Context, o orderRow) error {
	if s.numbers == nil {
		return &tryError{err: ErrNotConfigured, detail: fmt.Sprintf("order %d, tenant %d: the service has no number provider", o.ID, o.TenantID), try: tryNoNumbers}
	}
	if err := s.runBeforeRelease(ctx, o); err != nil {
		return err
	}
	if err := s.numbers.ReleaseNumber(ctx, o.ProviderID); err != nil {
		s.logger.WarnContext(ctx, "sms: the release of the number of a number order failed, and the order stays releasing", "order_id", o.ID, "tenant_id", o.TenantID, "code", "release")
		return &tryError{err: errRelease, detail: fmt.Sprintf("order %d, tenant %d", o.ID, o.TenantID), cause: err,
			try: "call ReleaseNumber again later. The worker job sms.settle_orders also finishes the release"}
	}
	if _, err := s.pool.Exec(ctx, `UPDATE sms_number_orders SET status = 'released', updated_at = $2 WHERE id = $1 AND status = 'releasing'`, o.ID, s.now()); err != nil {
		return dbError(fmt.Sprintf("store the release of the number order %d", o.ID), err)
	}
	s.logger.InfoContext(ctx, "sms: released the number of a number order", "order_id", o.ID, "tenant_id", o.TenantID, "provider_id", o.ProviderID)
	return nil
}

// NumberOrders returns the orders of a tenant, the newest first.
func (s *Service) NumberOrders(ctx context.Context, q Querier, tenantID int64) ([]NumberOrder, error) {
	if err := checkTenant(tenantID); err != nil {
		return nil, err
	}
	list, err := s.listOrders(ctx, q, tenantID)
	if err != nil {
		return nil, err
	}
	out := make([]NumberOrder, len(list))
	for i, o := range list {
		out[i] = o.NumberOrder
	}
	return out, nil
}

// listOrders returns the orders of a tenant, or of each tenant for tenant 0, the newest first.
func (s *Service) listOrders(ctx context.Context, q Querier, tenantID int64) ([]orderRow, error) {
	// With tenant 0 the operator command lists the orders of each tenant.
	rows, err := q.Query(ctx, `SELECT `+orderColumns+` FROM sms_number_orders WHERE ($1 = 0 OR tenant_id = $1)
ORDER BY created_at DESC, id DESC`, tenantID)
	if err != nil {
		return nil, dbError("list the number orders", err)
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (orderRow, error) { return scanOrder(r) })
	if err != nil {
		return nil, dbError("list the number orders", err)
	}
	return list, nil
}

// ReleaseTenantNumbers settles and releases each order of a tenant and deletes the order rows.
// It returns the number of released numbers. It is the hook for the later ADR of tenant removal.
//
// It settles each open order with no wait of 2 minutes, releases each bought
// order, and then deletes the order rows of the tenant. When a step fails, it
// stops with the error and deletes nothing, and a second call goes on. An order
// that stays unknown after its read is such a failure. The caller first stops
// the requests of the tenant (ADR 0054 section 6.5).
func (s *Service) ReleaseTenantNumbers(ctx context.Context, tenantID int64) (int, error) {
	if err := checkTenant(tenantID); err != nil {
		return 0, err
	}
	list, err := s.listOrders(ctx, s.pool, tenantID)
	if err != nil {
		return 0, err
	}
	slices.Reverse(list)
	for i, o := range list {
		if o.Status != OrderStarted && o.Status != OrderUnknown {
			continue
		}
		if list[i], err = s.settle(ctx, o, false); err != nil {
			return 0, err
		}
		if list[i].Status == OrderUnknown {
			return 0, &tryError{err: errOrderUnknown, detail: fmt.Sprintf("order %d, tenant %d, code %s", o.ID, o.TenantID, list[i].Code),
				try: fmt.Sprintf("check the number in the console of the vendor, then run \"sms numbers fail %d\" (with --owned when the account has the number), and call ReleaseTenantNumbers again", o.ID)}
		}
	}
	released := 0
	for _, o := range list {
		if o.Status != OrderBought && o.Status != OrderReleasing {
			continue
		}
		if err := s.releaseOrder(ctx, o); err != nil {
			return released, err
		}
		released++
	}
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := lockOrders(ctx, tx, tenantID); err != nil {
			return err
		}
		var live int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM sms_number_orders WHERE tenant_id = $1 AND status NOT IN ('failed', 'released')`, tenantID).Scan(&live); err != nil {
			return err
		}
		if live > 0 {
			return invalid("sms: the tenant %d has %d number orders that are not final, because an order started during the call.\nTry: stop the requests of the tenant, then call ReleaseTenantNumbers again", tenantID, live)
		}
		_, err := tx.Exec(ctx, `DELETE FROM sms_number_orders WHERE tenant_id = $1`, tenantID)
		return err
	})
	if err != nil && !ownError(err) {
		return released, dbError("delete the number orders of the tenant", err)
	}
	return released, err
}

// FailNumberOrder closes an unknown order as failed. It is the function of the operator command (4.7).
//
// It refuses an order that is not unknown, and an order that is younger than 1
// hour. It reads the number at the vendor first, and a read that fails closes
// nothing. With owned false it needs a read that does not find the number.
// With owned true it needs a read that finds the number: the operator states
// that a person takes care of the number. Each refusal ends with a Try: line.
func (s *Service) FailNumberOrder(ctx context.Context, orderID int64, owned bool) error {
	if orderID <= 0 {
		return invalid("sms: the order ID is not a positive number.\nTry: pass the ID that \"sms numbers\" prints")
	}
	if s.numbers == nil {
		return withTry(ErrNotConfigured, tryNoNumbers)
	}
	o, err := s.readOrder(ctx, orderID)
	if errors.Is(err, pgx.ErrNoRows) {
		return invalid("sms: no number order has the ID %d.\nTry: list the orders with \"sms numbers\"", orderID)
	}
	if err != nil {
		return dbError(fmt.Sprintf("read the number order %d", orderID), err)
	}
	if o.Status != OrderUnknown {
		return invalid("sms: the number order %d is %s, and the command closes only an unknown order.\nTry: list the orders with \"sms numbers\". A started order settles by itself, and a bought order ends with ReleaseNumber", o.ID, o.Status)
	}
	if age := s.now().Sub(o.CreatedAt); age < orderFailAge {
		return invalid("sms: the number order %d is %s old, and the vendor can still finish the purchase in its first hour.\nTry: run the command again after %s", o.ID, age.Truncate(time.Second), o.CreatedAt.Add(orderFailAge).UTC().Format(time.RFC3339))
	}
	found, err := s.numbers.FindNumber(ctx, o.Number)
	switch {
	case errors.Is(err, ErrNumberNotOwned):
		if owned {
			return invalid("sms: the account at the vendor does not have the number of the number order %d, so --owned does not fit.\nTry: run \"sms numbers fail %d\" with no --owned", o.ID, o.ID)
		}
	case err != nil:
		return &tryError{err: errRead, detail: fmt.Sprintf("order %d, tenant %d: the command closed no order", o.ID, o.TenantID), cause: err,
			try: "run the command again later, and check the credentials of the adapter"}
	case !owned:
		return &ownedNumberError{orderID: o.ID, tag: found.Tag, inboundURL: found.InboundURL}
	}
	tag, err := s.pool.Exec(ctx, `UPDATE sms_number_orders SET status = 'failed', code = $2, updated_at = $3 WHERE id = $1 AND `+fromUnknown,
		o.ID, codeClosedByOperator, s.now())
	if err != nil {
		return dbError(fmt.Sprintf("close the number order %d", o.ID), err)
	}
	if tag.RowsAffected() != 1 {
		return invalid("sms: the number order %d changed while the command ran.\nTry: list the orders with \"sms numbers\", and run the command again when the order is unknown", o.ID)
	}
	s.logger.WarnContext(ctx, "sms: an operator closed an unknown number order", "order_id", o.ID, "tenant_id", o.TenantID, "code", codeClosedByOperator)
	return nil
}

// ownedNumberError is the refusal of FailNumberOrder with no flag for a number that
// the account at the vendor has. Its text holds no tag and no address of the
// vendor, because either can hold a phone number (ADR 0050 section 4.3). The
// command prints the two values in its own output (ADR 0054 section 4.7).
type ownedNumberError struct {
	orderID         int64
	tag, inboundURL string
}

func (e *ownedNumberError) Error() string {
	return fmt.Sprintf("sms: the account at the vendor has the number of the number order %d, so the order can have bought it.\n"+
		"Try: compare the tag and the inbound address that \"sms numbers fail %d\" prints with the order, and check the number in the console of the vendor. "+
		"When a person takes care of the number, run \"sms numbers fail %d --owned\"", e.orderID, e.orderID, e.orderID)
}
