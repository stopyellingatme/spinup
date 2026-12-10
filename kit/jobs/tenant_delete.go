package jobs

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
)

// ErrTenantJobRunning marks a job of the tenant that runs now.
var ErrTenantJobRunning = errors.New("jobs: a job of the tenant is running")

// DeleteTenantJobs deletes each River row of tenantID apart from keep, in each state.
// It matches the metadata tenant_id or the argument tenant_id at the top level.
// It returns ErrTenantJobRunning and deletes nothing when a matching row is running.
func (c *Client) DeleteTenantJobs(ctx context.Context, tx pgx.Tx, tenantID, keep int64) (int, error) {
	if tx == nil || tenantID <= 0 {
		return 0, tenantDeleteError(errors.New("the transaction is nil or the tenant ID is not positive"))
	}
	// A savepoint restores earlier pages if a later page has a running row.
	save, err := tx.Begin(ctx)
	if err != nil {
		return 0, tenantDeleteError(err)
	}
	defer func() { _ = save.Rollback(context.WithoutCancel(ctx)) }()
	fragment := fmt.Sprintf(`{"tenant_id":%d}`, tenantID)
	base := river.NewJobListParams().First(1000).Where("id <> @keep", river.NamedArgs{"keep": keep})
	filters := []*river.JobListParams{
		base.Metadata(fragment),
		base.Where("args @> @tenant::jsonb", river.NamedArgs{"tenant": fragment}),
	}
	total := 0
	for _, filter := range filters {
		for {
			page, err := c.river.JobListTx(ctx, save, filter)
			if err != nil {
				return 0, tenantDeleteError(err)
			}
			if len(page.Jobs) == 0 {
				break
			}
			ids := make([]int64, 0, len(page.Jobs))
			for _, row := range page.Jobs {
				if row.State == rivertype.JobStateRunning {
					return 0, tenantDeleteError(ErrTenantJobRunning)
				}
				ids = append(ids, row.ID)
			}
			deleted, err := c.river.JobDeleteManyTx(ctx, save, river.NewJobDeleteManyParams().IDs(ids...).First(1000))
			if err != nil {
				return 0, tenantDeleteError(err)
			}
			// River skips a row that starts running between the list and delete.
			if len(deleted.Jobs) != len(ids) {
				return 0, tenantDeleteError(ErrTenantJobRunning)
			}
			total += len(deleted.Jobs)
			filter = filter.After(page.LastCursor)
		}
	}
	if err := save.Commit(ctx); err != nil {
		return 0, tenantDeleteError(err)
	}
	return total, nil
}

func tenantDeleteError(err error) error {
	return &userError{what: "jobs: delete the tenant jobs", why: err.Error(), try: "wait for running jobs to finish, then retry the removal", err: err}
}
