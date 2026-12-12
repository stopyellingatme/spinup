package queue

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/stopyellingatme/spinup/kit/jobs"
	"github.com/stopyellingatme/spinup/kit/mail"
)

type sendArgs struct {
	TenantID int64        `json:"tenant_id"`
	Key      string       `json:"key"`
	Message  mail.Message `json:"message"`
}

func (sendArgs) Kind() string    { return "mail.send_tenant" }
func (a sendArgs) Tenant() int64 { return a.TenantID }

// Register registers tenant delivery before w starts.
// It follows jobs.RegisterTenant rules and panics for a nil transport.
// Configure w to consume the mail queue.
func (q *Queue) Register(w *jobs.Worker, transport mail.Mailer) {
	if transport == nil {
		panic(failure("register tenant mail", "the transport is nil", "pass a mail transport."))
	}
	jobs.RegisterTenant(w, func(ctx context.Context, id int64, job jobs.Job[sendArgs]) error {
		return q.deliver(ctx, id, job.Args, transport)
	})
}

func (q *Queue) deliver(ctx context.Context, id int64, args sendArgs, transport mail.Mailer) error {
	tx, err := q.pool.Begin(ctx)
	if err != nil {
		return databaseError("deliver the message")
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if err := lockTenant(ctx, tx, id); err != nil {
		return err
	}
	var sentAt *time.Time
	err = tx.QueryRow(ctx, `SELECT sent_at FROM mail_submissions WHERE tenant_id=$1 AND key=$2 FOR UPDATE`, id, args.Key).Scan(&sentAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return jobs.Cancel(failure("deliver the message", "the submission ledger entry is missing", "inspect the submission ledger and cancel the invalid job."))
	}
	if err != nil {
		return databaseError("read the delivery receipt")
	}
	if sentAt != nil {
		return nil
	}
	// The tenant and submission locks remain held through transport acceptance and receipt commit.
	if err := transport.Send(ctx, args.Message); err != nil {
		return failure("deliver the message", "the mail transport failed", "check the mail transport configuration, then retry the job.")
	}
	if _, err := tx.Exec(ctx, `UPDATE mail_submissions SET sent_at=now() WHERE tenant_id=$1 AND key=$2`, id, args.Key); err != nil {
		return databaseError("store the delivery receipt")
	}
	if err := tx.Commit(ctx); err != nil {
		return databaseError("commit the delivery receipt")
	}
	return nil
}
