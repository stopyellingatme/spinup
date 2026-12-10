package sms

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// SetNumber gives a number to a tenant: it starts one allocation (7.4). A call
// for a number that the tenant already holds keeps the row and its start. A
// number of another tenant is refused. The start is the time of the clock of
// the service, the clock that the webhooks module uses for the arrival of a reply.
func (s *Service) SetNumber(ctx context.Context, q Execer, tenantID int64, number string) error {
	if err := checkTenant(tenantID); err != nil {
		return err
	}
	if err := checkNumber("number", number); err != nil {
		return err
	}
	// The update of a row of the same tenant changes no value, so the start stays.
	tag, err := q.Exec(ctx, `INSERT INTO sms_numbers (number, tenant_id, created_at) VALUES ($1, $2, $3)
ON CONFLICT (number) DO UPDATE SET tenant_id = EXCLUDED.tenant_id WHERE sms_numbers.tenant_id = EXCLUDED.tenant_id`,
		number, tenantID, s.now())
	if err != nil {
		return dbError("give the number to the tenant", err)
	}
	if tag.RowsAffected() == 0 {
		return invalid("sms: the number belongs to another tenant, and a number belongs to one tenant.\nTry: call RemoveNumber in the tenant that holds the number first, or use another number")
	}
	return nil
}

// RemoveNumber ends the allocation of a number in a tenant (7.4). A number that
// the tenant does not hold is no error.
func (s *Service) RemoveNumber(ctx context.Context, q Execer, tenantID int64, number string) error {
	if err := checkTenant(tenantID); err != nil {
		return err
	}
	if err := checkNumber("number", number); err != nil {
		return err
	}
	if _, err := q.Exec(ctx, `DELETE FROM sms_numbers WHERE tenant_id = $1 AND number = $2`, tenantID, number); err != nil {
		return dbError("remove the number of the tenant", err)
	}
	return nil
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
