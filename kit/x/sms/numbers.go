package sms

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

// SetNumber gives a number to a tenant: it starts one allocation (7.4). A call
// for a number that the tenant already holds keeps the row and its start. A
// number of another tenant is refused. The start is the time of the clock of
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
	var ie *invalidError
	if err != nil && !errors.As(err, &ie) {
		return dbError("give the number to the tenant", err)
	}
	return err
}

// RemoveNumber ends the allocation of a number in a tenant (7.4). A number that
// the tenant does not hold is no error. It takes the lock of the number, as
// SetNumber does.
func (s *Service) RemoveNumber(ctx context.Context, q Execer, tenantID int64, number string) error {
	if err := checkTenant(tenantID); err != nil {
		return err
	}
	if err := checkNumber("number", number); err != nil {
		return err
	}
	err := withNumberLock(ctx, q, number, func(e Execer) error {
		_, err := e.Exec(ctx, `DELETE FROM sms_numbers WHERE tenant_id = $1 AND number = $2`, tenantID, number)
		return err
	})
	if err != nil {
		return dbError("remove the number of the tenant", err)
	}
	return nil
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
