package billing

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/stopyellingatme/spinup/kit/x/billing/stripe"
)

// usageDays is the number of UTC days, today included, that a pass reads.
const usageDays = 30

// ReportUsage runs one pass of the usage job (ADR 0032 section 13, ADR 0043
// section 12.6, ADR 0052 section 11). For each tenant whose plan has a meter
// and that has a customer, it sends the new API key calls of the keys of the
// tenant for each of the last 30 UTC days. Then it sends the new billable use
// that the app recorded with [Service.RecordUsage], for each meter of
// [billing] meters. A failed send stops the pass for that tenant, and
// ReportUsage returns the error after the other tenants. The pass also deletes
// the usage keys that are older than 90 days, at most 5,000 in one pass, and
// it sweeps the hook events of ADR 0052 section 13.5.
func (s *Service) ReportUsage(ctx context.Context) error {
	_, err := s.reportUsage(ctx)
	return err
}

type meteredTenant struct {
	id              int64
	meter, customer string
}

// usageTenant is the work of one tenant in a pass: the API key part when keys
// is set, and the meters of the app when app is true.
type usageTenant struct {
	id   int64
	keys *meteredTenant
	app  bool
}

// reportUsage returns the number of meter events sent.
func (s *Service) reportUsage(ctx context.Context) (int, error) {
	keysPart := s.hasMeter()
	if keysPart && s.keys == nil {
		if len(s.cfg.Meters) == 0 && !s.hasHooks() {
			return 0, errors.New("billing: cannot report usage: the apikeys store is not set.\nTry: pass billing.WithAPIKeys(keyStore)")
		}
		// The pass skips the API key part and does the meters of the app (ADR 0052 section 11.1).
		s.warnOnce(ctx, "usage:no-keys", "billing: a plan has a meter, and the apikeys store is not set, so no API key calls are reported. Try: pass billing.WithAPIKeys(keyStore).")
		keysPart = false
	}
	var failures []error
	if len(s.cfg.Meters) > 0 || keysPart {
		if err := s.deleteUsageKeys(ctx); err != nil {
			failures = append(failures, err)
		}
	}
	var keyTenants []meteredTenant
	if keysPart {
		var err error
		if keyTenants, err = s.keyTenants(ctx); err != nil {
			return 0, err
		}
	}
	appTenants, err := s.appTenants(ctx)
	if err != nil {
		return 0, err
	}
	tenants := mergeUsageTenants(keyTenants, appTenants)
	now := s.now().UTC()
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	from := today.AddDate(0, 0, -(usageDays - 1))
	sent := 0
	for _, t := range tenants {
		n, err := s.reportTenant(ctx, t, from, today, now)
		sent += n
		if err != nil {
			failures = append(failures, err)
		}
	}
	// The sweep of the hook events runs after the meters, outside the lock of a tenant (ADR 0052 section 13.5).
	if err := s.sweepHooks(ctx); err != nil {
		failures = append(failures, err)
	}
	return sent, errors.Join(failures...)
}

// keyTenants returns the tenants of the API key part, in tenant order.
func (s *Service) keyTenants(ctx context.Context) ([]meteredTenant, error) {
	var plans, meters []string
	for _, p := range s.cfg.Plans {
		if p.Meter != "" {
			plans, meters = append(plans, p.Name), append(meters, p.Meter)
		}
	}
	rows, err := s.pool.Query(ctx, `SELECT e.tenant_id, m.meter, c.customer_id
FROM billing_entitlements e
JOIN billing_customers c ON c.tenant_id = e.tenant_id
JOIN unnest($1::text[], $2::text[]) AS m(plan, meter) ON m.plan = e.plan
ORDER BY e.tenant_id`, plans, meters)
	if err != nil {
		return nil, usageError(err)
	}
	tenants, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (meteredTenant, error) {
		var t meteredTenant
		err := row.Scan(&t.id, &t.meter, &t.customer)
		return t, err
	})
	if err != nil {
		return nil, usageError(err)
	}
	return tenants, nil
}

// appTenants returns the tenants with use of the app that is not reported, in
// tenant order. A totals row with use above zero belongs to a tenant with a
// customer, because a billable use needs a subscription row.
func (s *Service) appTenants(ctx context.Context) ([]int64, error) {
	if len(s.cfg.Meters) == 0 {
		return nil, nil
	}
	rows, err := s.pool.Query(ctx, `SELECT DISTINCT u.tenant_id FROM billing_usage_totals u
JOIN billing_customers c ON c.tenant_id = u.tenant_id
WHERE u.meter = ANY($1::text[]) AND u.total > u.reported
ORDER BY u.tenant_id`, s.cfg.Meters)
	if err != nil {
		return nil, usageError(err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return nil, usageError(err)
	}
	return ids, nil
}

// mergeUsageTenants joins the two lists, which are in tenant order, into one list in tenant order.
func mergeUsageTenants(keys []meteredTenant, app []int64) []usageTenant {
	out := make([]usageTenant, 0, len(keys)+len(app))
	i, j := 0, 0
	for i < len(keys) || j < len(app) {
		switch {
		case j == len(app) || (i < len(keys) && keys[i].id < app[j]):
			out = append(out, usageTenant{id: keys[i].id, keys: &keys[i]})
			i++
		case i == len(keys) || app[j] < keys[i].id:
			out = append(out, usageTenant{id: app[j], app: true})
			j++
		default:
			out = append(out, usageTenant{id: app[j], keys: &keys[i], app: true})
			i++
			j++
		}
	}
	return out
}

// deleteUsageKeys deletes the key rows that are older than 90 days, at most
// 5,000 rows (ADR 0052 section 10.4). The age rule of a record refuses a retry
// of a deleted key, so the delete cannot open a key again.
func (s *Service) deleteUsageKeys(ctx context.Context) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM billing_usage_keys WHERE (tenant_id, meter, key) IN (
  SELECT tenant_id, meter, key FROM billing_usage_keys WHERE created_at < $1 ORDER BY created_at LIMIT $2)`,
		s.now().Add(-usageKeyRetention), usageKeyDeleteLimit)
	if err != nil {
		return usageError(err)
	}
	return nil
}

func usageError(err error) error {
	return fmt.Errorf("billing: cannot read the usage: %w\nTry: check the database connection and run spinup db migrate up, then retry", err)
}

// meterIdentifier returns the identifier of a meter event (ADR 0043 section
// 12.6). A report row with a user ID is a row from before the move to tenants:
// each send for it keeps the old form with that user ID, so a retry of a send
// that passed before the move has the identifier of the first try. A row with
// no user ID uses the tenant form. The two forms never match.
func meterIdentifier(tenantID int64, userID *int64, day string, target int64) string {
	if userID != nil {
		return fmt.Sprintf("apikeys:%d:%s:%d", *userID, day, target)
	}
	return fmt.Sprintf("apikeys:tenant:%d:%s:%d", tenantID, day, target)
}

// reportTenant does the work of one tenant under the advisory lock of the
// tenant: first the API key part, then the meters of the app (ADR 0052 section
// 11.1). A failed send stops the work of the tenant.
//
// Each send has a checkpoint. The pass first commits the target total as
// pending, then sends the delta with an identifier that names the target, and
// then commits the target as reported. When the pass stops between the send and
// the second commit, the next pass sends the same event again, and Stripe
// dedupes it by its identifier. A session advisory lock for each tenant keeps
// two passes (the periodic job and billing report-usage) from sending the same delta.
func (s *Service) reportTenant(ctx context.Context, t usageTenant, from, today, now time.Time) (int, error) {
	conn, err := s.pool.Acquire(ctx)
	if err != nil {
		return 0, usageError(err)
	}
	defer conn.Release()
	var locked bool
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock(hashtext('billing-usage:tenant:' || $1::bigint))`, t.id).Scan(&locked); err != nil {
		return 0, usageError(err)
	}
	if !locked {
		s.logger.InfoContext(ctx, "billing: another usage pass is sending the usage of this tenant", "tenant_id", t.id)
		return 0, nil
	}
	defer func() {
		if _, err := conn.Exec(context.WithoutCancel(ctx), `SELECT pg_advisory_unlock(hashtext('billing-usage:tenant:' || $1::bigint))`, t.id); err != nil {
			s.logger.WarnContext(ctx, "billing: cannot release the usage lock", "tenant_id", t.id, "error", err)
		}
	}()
	sent := 0
	if t.keys != nil {
		n, err := s.reportKeys(ctx, conn, *t.keys, from, today, now)
		sent += n
		if err != nil {
			return sent, err
		}
	}
	if t.app {
		n, err := s.reportApp(ctx, conn, t.id)
		sent += n
		if err != nil {
			return sent, err
		}
	}
	return sent, nil
}

// reportKeys sends the usage of the keys of one tenant and records each sent day.
func (s *Service) reportKeys(ctx context.Context, conn *pgxpool.Conn, t meteredTenant, from, today, now time.Time) (int, error) {
	rows, err := conn.Query(ctx, `WITH g AS (
  SELECT u.day, sum(u.count)::bigint AS total
  FROM api_key_usage u
  JOIN api_keys k ON k.id = u.key_id
  WHERE k.tenant_id = $1 AND u.day >= $2::date AND u.day <= $3::date
  GROUP BY u.day)
SELECT g.day, g.total, COALESCE(r.reported, 0)::bigint, COALESCE(r.pending, 0)::bigint, r.user_id
FROM g LEFT JOIN billing_usage_reports r ON r.tenant_id = $1 AND r.day = g.day
ORDER BY g.day`, t.id, from.Format(time.DateOnly), today.Format(time.DateOnly))
	if err != nil {
		return 0, usageError(err)
	}
	type dayRow struct {
		day                      time.Time
		total, reported, pending int64
		userID                   *int64
	}
	days, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (dayRow, error) {
		var d dayRow
		err := row.Scan(&d.day, &d.total, &d.reported, &d.pending, &d.userID)
		return d, err
	})
	if err != nil {
		return 0, usageError(err)
	}
	sent := 0
	for _, d := range days {
		day := time.Date(d.day.Year(), d.day.Month(), d.day.Day(), 0, 0, 0, 0, time.UTC)
		stamp := day.Add(24*time.Hour - time.Second)
		if day.Equal(today) {
			stamp = now
		}
		label := day.Format(time.DateOnly)
		send := func(from, target int64) error {
			event := stripe.MeterEvent{EventName: t.meter, Customer: t.customer, Value: target - from,
				Identifier: meterIdentifier(t.id, d.userID, label, target), Timestamp: stamp}
			if err := s.reporter.Report(ctx, event); err != nil {
				return tryLine(fmt.Errorf("billing: cannot report the usage of tenant %d on %s: %w", t.id, label, err), "check the Stripe key and the meter, then run billing report-usage again")
			}
			if _, err := conn.Exec(ctx, `UPDATE billing_usage_reports SET reported = $3 WHERE tenant_id = $1 AND day = $2::date AND reported < $3`, t.id, label, target); err != nil {
				return usageError(err)
			}
			sent++
			return nil
		}
		// A pending target that was not confirmed: send the same event again.
		if d.pending > d.reported {
			if err := send(d.reported, d.pending); err != nil {
				return sent, err
			}
			d.reported = d.pending
		}
		if d.total <= d.reported {
			continue
		}
		if _, err := conn.Exec(ctx, `INSERT INTO billing_usage_reports(tenant_id, day, reported, pending) VALUES($1, $2::date, $3, $4)
ON CONFLICT (tenant_id, day) DO UPDATE SET pending = GREATEST(billing_usage_reports.pending, excluded.pending)`, t.id, label, d.reported, d.total); err != nil {
			return sent, usageError(err)
		}
		if err := send(d.reported, d.total); err != nil {
			return sent, err
		}
	}
	return sent, nil
}

// appMeter is the totals row of one tenant and one meter of the app.
type appMeter struct {
	meter, customer          string
	total, pending, reported int64
	pendingAt                *time.Time
}

// reportApp sends the billable use of the app of one tenant, one meter at a
// time in name order (ADR 0052 section 11.2). The caller holds the lock of the
// tenant. A failed send stops the tenant. A pending target that is older than
// 23 hours is not sent again (section 11.3): it moves to unconfirmed, and the
// pass returns an error for it after the other meters of the tenant.
func (s *Service) reportApp(ctx context.Context, conn *pgxpool.Conn, tenantID int64) (int, error) {
	rows, err := conn.Query(ctx, `SELECT u.meter, c.customer_id, u.total, u.pending, u.reported, u.pending_at
FROM billing_usage_totals u JOIN billing_customers c ON c.tenant_id = u.tenant_id
WHERE u.tenant_id = $1 AND u.meter = ANY($2::text[]) AND u.total > u.reported
ORDER BY u.meter`, tenantID, s.cfg.Meters)
	if err != nil {
		return 0, usageError(err)
	}
	meters, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (appMeter, error) {
		var m appMeter
		err := row.Scan(&m.meter, &m.customer, &m.total, &m.pending, &m.reported, &m.pendingAt)
		return m, err
	})
	if err != nil {
		return 0, usageError(err)
	}
	sent := 0
	var unconfirmed []error
	send := func(m appMeter, target int64) error {
		event := stripe.MeterEvent{EventName: m.meter, Customer: m.customer, Value: target - m.reported,
			Identifier: usageIdentifier(tenantID, target, m.meter), Timestamp: s.now().UTC()}
		if err := s.reporter.Report(ctx, event); err != nil {
			return tryLine(fmt.Errorf("billing: cannot report the usage of tenant %d on the meter %q: %w", tenantID, m.meter, err), "check the Stripe key and the meter, then run billing report-usage again")
		}
		if _, err := conn.Exec(ctx, `UPDATE billing_usage_totals SET reported = $3, updated_at = $4 WHERE tenant_id = $1 AND meter = $2 AND reported < $3`,
			tenantID, m.meter, target, s.now()); err != nil {
			return usageError(err)
		}
		sent++
		return nil
	}
	for _, m := range meters {
		if m.pending > m.reported {
			if m.pendingAt == nil || s.now().Sub(*m.pendingAt) > usageResendWindow {
				open := m.pending - m.reported
				if _, err := conn.Exec(ctx, `UPDATE billing_usage_totals SET unconfirmed = unconfirmed + (pending - reported), reported = pending, updated_at = $4
WHERE tenant_id = $1 AND meter = $2 AND reported = $3`, tenantID, m.meter, m.reported, s.now()); err != nil {
					return sent, errors.Join(append(unconfirmed, usageError(err))...)
				}
				unconfirmed = append(unconfirmed, fmt.Errorf("billing: tenant %d, meter %q: the send of %d units was not confirmed within 23 hours, so the kit does not send it again and adds it to unconfirmed\nTry: compare the meter events of the customer at Stripe with billing_usage_totals.unconfirmed, and bill the units by hand when they are missing",
					tenantID, m.meter, open))
			} else if err := send(m, m.pending); err != nil {
				return sent, errors.Join(append(unconfirmed, err)...)
			}
			m.reported = m.pending
		}
		if m.total <= m.reported {
			continue
		}
		if _, err := conn.Exec(ctx, `UPDATE billing_usage_totals SET pending = $3, pending_at = $4, updated_at = $4 WHERE tenant_id = $1 AND meter = $2 AND pending < $3`,
			tenantID, m.meter, m.total, s.now()); err != nil {
			return sent, errors.Join(append(unconfirmed, usageError(err))...)
		}
		if err := send(m, m.total); err != nil {
			return sent, errors.Join(append(unconfirmed, err)...)
		}
	}
	return sent, errors.Join(unconfirmed...)
}
