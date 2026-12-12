package sms

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/stopyellingatme/spinup/kit/audit"
	"github.com/stopyellingatme/spinup/kit/jobs"
)

// kindUpkeep is the kind of the upkeep job (8.5).
const kindUpkeep = "sms_upkeep"

// upkeepEvery is the interval of the upkeep job.
const upkeepEvery = time.Hour

// upkeepArgs are the arguments of the upkeep job. The job works the texts of
// each tenant, so it is not a tenant job.
type upkeepArgs struct{}

func (upkeepArgs) Kind() string { return kindUpkeep }

// Work registers the upkeep job of the module on the worker (8.5). The job runs
// when the worker starts and then each hour. When the service has a
// NumberProvider, Work also registers the job sms.settle_orders, which runs
// each 15 minutes (ADR 0054 section 4.5).
func (s *Service) Work(w *jobs.Worker) { s.work(w, w.PeriodicOnStart, w.Periodic) }

func (s *Service) work(w *jobs.Worker, onStart, periodic func(time.Duration, jobs.Args)) {
	jobs.Register(w, func(ctx context.Context, _ jobs.Job[upkeepArgs]) error { return s.upkeep(ctx) })
	onStart(upkeepEvery, upkeepArgs{})
	if s.numbers == nil {
		return
	}
	jobs.Register(w, func(ctx context.Context, _ jobs.Job[settleArgs]) error { return s.settleOrders(ctx) })
	periodic(settleEvery, settleArgs{})
}

// upkeep is one run of the job sms_upkeep. It marks each lost claim as unknown,
// then prunes by the retention when the retention is not zero.
func (s *Service) upkeep(ctx context.Context) error {
	ctx = audit.WithActor(ctx, audit.System(audit.SourceJob, kindUpkeep))
	now := s.now()
	// The upkeep job works the texts of each tenant, so this statement has no
	// tenant predicate (8.5).
	tag, err := s.pool.Exec(ctx, `UPDATE sms_messages SET status = 'unknown', error_code = $2, finished_at = $1
WHERE status = 'sending' AND claimed_at <= $3`, now, codeLost, now.Add(-claimTimeout))
	if err != nil {
		return dbError("mark the lost texts as unknown", err)
	}
	if n := tag.RowsAffected(); n > 0 {
		s.logger.WarnContext(ctx, "sms: marked the texts with a lost claim as unknown", "texts", n, "outcome", string(Unknown), "code", codeLost)
	}
	if s.retention == 0 {
		return nil
	}
	n, err := s.Prune(ctx, now.Add(-s.retention))
	if err != nil {
		return err
	}
	if n > 0 {
		s.logger.InfoContext(ctx, "sms: removed the body and the number of old texts", "texts", n)
	}
	return nil
}

// Prune runs the retention step of 8.2 for each text that finished before the cutoff. It returns the number of texts.
// It sets the body and the recipient number to NULL and keeps the row. With RemoveAtVendor it then removes at the
// vendor the body of each pruned text with a provider ID, at most 500 in one run (8.4).
func (s *Service) Prune(ctx context.Context, before time.Time) (int64, error) {
	now := s.now()
	// The retention covers the texts of each tenant, so this statement has no
	// tenant predicate (8.5).
	tag, err := s.pool.Exec(ctx, `UPDATE sms_messages SET body = NULL, to_number = NULL, pruned_at = $2
WHERE pruned_at IS NULL AND status <> 'sending' AND finished_at < $1`, before, now)
	if err != nil {
		return 0, dbError("remove the body and the number of old texts", err)
	}
	if s.storage != RemoveAtVendor || s.sender == nil {
		return tag.RowsAffected(), nil
	}
	// The same rule as above: the redact step covers each tenant.
	rows, err := s.pool.Query(ctx, `SELECT id, tenant_id, provider_id FROM sms_messages
WHERE pruned_at IS NOT NULL AND provider_id <> '' AND vendor_redacted_at IS NULL ORDER BY id LIMIT $1`, redactBatch)
	if err != nil {
		return tag.RowsAffected(), dbError("list the texts to remove at the vendor", err)
	}
	list, err := collectRedacts(rows)
	if err != nil {
		return tag.RowsAffected(), dbError("list the texts to remove at the vendor", err)
	}
	s.redact(ctx, list)
	return tag.RowsAffected(), nil
}

// PurgeTenant removes at the vendor the body of each text of a tenant that the policy covers (8.6, 8.10).
// With RemoveAtVendor it calls Redact for each text of the tenant with a provider ID that is not removed yet.
// With KeepAtVendor, or with no policy, it does nothing and returns 0. It returns the number of removed bodies.
// A tenant with a live number order gives ErrNumberHasOrder (ADR 0054 section 3.12).
// Call ReleaseTenantNumbers first.
func (s *Service) PurgeTenant(ctx context.Context, tenantID int64) (int, error) {
	if err := checkTenant(tenantID); err != nil {
		return 0, err
	}
	var live bool
	if err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM sms_number_orders WHERE tenant_id = $1 AND `+liveStatuses+`)`, tenantID).Scan(&live); err != nil {
		return 0, dbError("read the number orders of the tenant", err)
	}
	if live {
		return 0, &tryError{err: ErrNumberHasOrder, detail: "tenant " + strconv.FormatInt(tenantID, 10),
			try: "call ReleaseTenantNumbers for the tenant first: it releases the numbers that the kit bought. Then call PurgeTenant again"}
	}
	if s.storage != RemoveAtVendor {
		return 0, nil
	}
	if s.sender == nil {
		return 0, withTry(ErrNotConfigured, tryNoSender)
	}
	rows, err := s.pool.Query(ctx, `SELECT id, tenant_id, provider_id FROM sms_messages
WHERE tenant_id = $1 AND provider_id <> '' AND vendor_redacted_at IS NULL ORDER BY id`, tenantID)
	if err != nil {
		return 0, dbError("list the texts of the tenant", err)
	}
	list, err := collectRedacts(rows)
	if err != nil {
		return 0, dbError("list the texts of the tenant", err)
	}
	done, failed := s.redact(ctx, list)
	if failed > 0 {
		return done, fmt.Errorf("sms: the vendor did not remove the body of %d texts of the tenant %d.\nTry: run PurgeTenant again later. The log holds the ID of each text", failed, tenantID)
	}
	return done, nil
}

// redactRow is one text to remove at the vendor.
type redactRow struct {
	id, tenantID int64
	providerID   string
}

func collectRedacts(rows pgx.Rows) ([]redactRow, error) {
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (redactRow, error) {
		var x redactRow
		err := r.Scan(&x.id, &x.tenantID, &x.providerID)
		return x, err
	})
}

// redact calls Sender.Redact for each row and sets vendor_redacted_at after a
// success. A failed call leaves the column empty for the next run.
func (s *Service) redact(ctx context.Context, list []redactRow) (done, failed int) {
	for _, x := range list {
		if err := s.sender.Redact(ctx, x.providerID); err != nil {
			failed++
			s.logger.WarnContext(ctx, "sms: the vendor did not remove the body of a text", "tenant_id", x.tenantID, "message_id", x.id, "code", "redact")
			continue
		}
		if _, err := s.pool.Exec(ctx, `UPDATE sms_messages SET vendor_redacted_at = $3 WHERE id = $1 AND tenant_id = $2`,
			x.id, x.tenantID, s.now()); err != nil {
			failed++
			s.logger.ErrorContext(ctx, "sms: cannot store the removal at the vendor", "tenant_id", x.tenantID, "message_id", x.id, "code", "store")
			continue
		}
		done++
	}
	return done, failed
}
