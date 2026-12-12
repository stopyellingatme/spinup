package billing

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

// The limits of a use (ADR 0052 sections 9 to 11).
const (
	// maxUsageQuantity is the largest quantity of one use.
	maxUsageQuantity = 1_000_000_000
	// maxUsageKeyBytes is the largest key of one use.
	maxUsageKeyBytes = 200
	// usageMaxAge is the oldest At that a record accepts.
	usageMaxAge = 60 * 24 * time.Hour
	// usageMaxAhead is the latest At that a record accepts, after the clock of the service.
	usageMaxAhead = 5 * time.Minute
	// usageKeyRetention is the age of a key row that the usage pass deletes.
	usageKeyRetention = 90 * 24 * time.Hour
	// usageKeyDeleteLimit is the largest number of key rows that one pass deletes.
	usageKeyDeleteLimit = 5000
	// usageResendWindow is the oldest pending target that the pass sends again.
	// The vendor drops a repeat of an identifier for 24 hours only.
	usageResendWindow = 23 * time.Hour
	// usageIdentifierMax is the longest identifier of a meter event at the vendor.
	usageIdentifierMax = 100
)

// Usage is one use of a tenant that the app bills by a meter.
type Usage struct {
	// TenantID is the tenant that used the app.
	TenantID int64
	// Meter is a name of [billing] meters.
	Meter string
	// Quantity is the number of units. It is 1 to 1,000,000,000.
	Quantity int64
	// Key names this use. A second record with the same tenant, meter, and key adds nothing.
	// It is 1 to 200 bytes of printable ASCII. It never goes to the vendor, and no
	// log line and no error of the kit holds it.
	Key string
	// At is the time of the use. It is required, and each retry passes the same value.
	// The kit deletes a key after 90 days, and it refuses an At that is more than
	// 60 days old. So a retry of a use whose key was deleted is refused, and it
	// cannot add the quantity again. A default of the current time would switch
	// that guard off in silence. The vendor gets the time of the send, not At.
	At time.Time
}

// UsageResult says what a record did.
type UsageResult struct {
	// Recorded is false when the key was recorded before.
	Recorded bool
	// Billable is true when the kit sends the quantity to the vendor. A use is
	// billable when the tenant has a subscription with the status active,
	// trialing, or past_due at the time of the first record of the key.
	Billable bool
}

// ErrUsageKeyReused marks a record whose key exists with another quantity.
var ErrUsageKeyReused = errors.New("billing: the usage key exists with another quantity")

// RecordUsage records one use in its own transaction. It makes no request to
// the vendor: the usage pass sends the totals. See [Service.RecordUsageTx].
func (s *Service) RecordUsage(ctx context.Context, u Usage) (UsageResult, error) {
	if err := s.checkUsage(u); err != nil {
		return UsageResult{}, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return UsageResult{}, recordError(u, err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	res, err := s.RecordUsageTx(ctx, tx, u)
	if err != nil {
		return UsageResult{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return UsageResult{}, recordError(u, err)
	}
	return res, nil
}

// RecordUsageTx records one use in tx. The use exists only when tx commits.
// Call it in the transaction of the work, so that the work and its use commit
// together.
//
// A second record with the same tenant, meter, key, and quantity returns
// Recorded false and the Billable value of the first record. With another
// quantity it returns an error that wraps [ErrUsageKeyReused], and it changes
// nothing. A use of a tenant with no live subscription is recorded as not
// billable, and the kit never sends it.
func (s *Service) RecordUsageTx(ctx context.Context, tx pgx.Tx, u Usage) (UsageResult, error) {
	if err := s.checkUsage(u); err != nil {
		return UsageResult{}, err
	}
	var exists, billable bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM tenants WHERE id = $1),
  EXISTS(SELECT 1 FROM billing_subscriptions WHERE tenant_id = $1 AND status = ANY($2::text[]))`, u.TenantID, liveStatuses).Scan(&exists, &billable); err != nil {
		return UsageResult{}, recordError(u, err)
	}
	if !exists {
		return UsageResult{}, usageRefusal("the tenant %d does not exist", "pass the ID of an existing tenant", u.TenantID)
	}
	now := s.now()
	tag, err := tx.Exec(ctx, `INSERT INTO billing_usage_keys(tenant_id, meter, key, quantity, billable, used_at, created_at)
VALUES($1, $2, $3, $4, $5, $6, $7) ON CONFLICT (tenant_id, meter, key) DO NOTHING`, u.TenantID, u.Meter, u.Key, u.Quantity, billable, u.At, now)
	if err != nil {
		return UsageResult{}, recordError(u, err)
	}
	if tag.RowsAffected() == 1 {
		total, unbilled := u.Quantity, int64(0)
		if !billable {
			total, unbilled = 0, u.Quantity
		}
		if _, err := tx.Exec(ctx, `INSERT INTO billing_usage_totals(tenant_id, meter, total, unbilled, updated_at) VALUES($1, $2, $3, $4, $5)
ON CONFLICT (tenant_id, meter) DO UPDATE SET total = billing_usage_totals.total + excluded.total,
  unbilled = billing_usage_totals.unbilled + excluded.unbilled, updated_at = excluded.updated_at`, u.TenantID, u.Meter, total, unbilled, now); err != nil {
			return UsageResult{}, recordError(u, err)
		}
		return UsageResult{Recorded: true, Billable: billable}, nil
	}
	var quantity int64
	var first bool
	err = tx.QueryRow(ctx, `SELECT quantity, billable FROM billing_usage_keys WHERE tenant_id = $1 AND meter = $2 AND key = $3`, u.TenantID, u.Meter, u.Key).Scan(&quantity, &first)
	if errors.Is(err, pgx.ErrNoRows) {
		return UsageResult{}, fmt.Errorf("billing: cannot record the usage of tenant %d on the meter %q: the key was deleted while the record ran\nTry: record the use again", u.TenantID, u.Meter)
	}
	if err != nil {
		return UsageResult{}, recordError(u, err)
	}
	if quantity != u.Quantity {
		return UsageResult{}, fmt.Errorf("%w: tenant %d, meter %q: the first record has the quantity %d, and this record has %d\nTry: use a new key for another use, or pass the quantity of the first record in a retry",
			ErrUsageKeyReused, u.TenantID, u.Meter, quantity, u.Quantity)
	}
	return UsageResult{Recorded: false, Billable: first}, nil
}

// checkUsage applies the refusals of ADR 0052 section 9.2. No error holds the key.
func (s *Service) checkUsage(u Usage) error {
	now := s.now()
	switch {
	case u.TenantID <= 0:
		return usageRefusal("the tenant ID %d is not positive", "pass the ID of the tenant of the work", u.TenantID)
	case !slices.Contains(s.cfg.Meters, u.Meter):
		return usageRefusal("the meter %q is not in [billing] meters", "add the meter to meters in [billing] of spinup.toml and run spinup g billing, or correct the name", u.Meter)
	case u.Quantity < 1 || u.Quantity > maxUsageQuantity:
		return usageRefusal("the quantity %d is not 1 to %d", "pass a quantity in the range, or split the use into more records", u.Quantity, int64(maxUsageQuantity))
	case len(u.Key) < 1 || len(u.Key) > maxUsageKeyBytes:
		return usageRefusal("the key has %d bytes, and a key has 1 to %d bytes", "use a short ID of the work as the key, such as work:1001", len(u.Key), maxUsageKeyBytes)
	case !printableASCII(u.Key):
		return usageRefusal("the key holds a byte that is not printable ASCII", "use only the bytes from space to tilde in the key")
	case u.At.IsZero():
		return usageRefusal("At is zero. A record needs the time of the use", "set At to the time of the use, and pass the same value in each retry")
	case now.Sub(u.At) > usageMaxAge:
		return usageRefusal("At (%s) is more than 60 days before the clock of the service", "record a use soon after it happens. An older use cannot be billed",
			u.At.UTC().Format(time.RFC3339))
	case u.At.Sub(now) > usageMaxAhead:
		return usageRefusal("At (%s) is more than 5 minutes after the clock of the service", "set At to the time of the use, and check the clock of the host",
			u.At.UTC().Format(time.RFC3339))
	}
	return nil
}

func usageRefusal(format, try string, args ...any) error {
	return fmt.Errorf("billing: cannot record the usage: "+format+"\nTry: "+try, args...)
}

// recordError wraps a database error of a record. It names the tenant and the meter, not the key.
func recordError(u Usage, err error) error {
	return fmt.Errorf("billing: cannot record the usage of tenant %d on the meter %q: %w\nTry: check the database connection and run spinup db migrate up, then retry with the same key", u.TenantID, u.Meter, err)
}

func printableASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] > 0x7e {
			return false
		}
	}
	return true
}

// usageIdentifier returns the identifier of a meter event of the app (ADR 0052
// section 11.4): usage:<tenant id>:<target>:<meter name>. When that text is
// longer than 100 bytes, the last part is sha256: and the first 32 hex
// characters of the SHA-256 of the meter name. It holds no key.
func usageIdentifier(tenantID, target int64, meter string) string {
	id := fmt.Sprintf("usage:%d:%d:%s", tenantID, target, meter)
	if len(id) <= usageIdentifierMax {
		return id
	}
	sum := sha256.Sum256([]byte(meter))
	return fmt.Sprintf("usage:%d:%d:sha256:%s", tenantID, target, hex.EncodeToString(sum[:16]))
}
