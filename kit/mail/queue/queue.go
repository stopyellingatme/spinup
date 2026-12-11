package queue

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	netmail "net/mail"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/stopyellingatme/spinup/kit/jobs"
	"github.com/stopyellingatme/spinup/kit/mail"
)

// Queue stores tenant submissions and inserts their delivery jobs.
// It is safe for concurrent use. The mail and auth migrations must exist.
type Queue struct {
	pool   *pgxpool.Pool
	client *jobs.Client
}

// New creates a queue on pool. It rejects a nil pool.
func New(pool *pgxpool.Pool) (*Queue, error) {
	if pool == nil {
		return nil, failure("create the queue", "the database pool is nil", "pass the database pool.")
	}
	client, err := jobs.New(pool)
	if err != nil {
		return nil, failure("create the queue", "the job client could not be created", "check the jobs configuration.")
	}
	return &Queue{pool: pool, client: client}, nil
}

var keyPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/-]{0,199}$`)

// Enqueue atomically stores a submission key and its tenant delivery job.
// A repeated key succeeds only when the message matches the original message.
// Keep personal data, recipients, and tokens out of keys. Keys remain until tenant deletion.
// A discarded job needs an operator retry. A repeated enqueue does not replace it.
func (q *Queue) Enqueue(ctx context.Context, tenantID int64, key string, message mail.Message) error {
	tx, err := q.pool.Begin(ctx)
	if err != nil {
		return databaseError("queue the message")
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if err := lockTenant(ctx, tx, tenantID); err != nil {
		return err
	}
	if !keyPattern.MatchString(key) {
		return failure("queue the message", "the submission key is invalid", "use 1 to 200 ASCII letters, digits, dots, underscores, colons, slashes, or hyphens, starting with a letter or digit.")
	}
	if err := validate(message); err != nil {
		return err
	}
	data, err := json.Marshal(message)
	if err != nil {
		return failure("queue the message", "the message could not be encoded", "provide a valid mail message.")
	}
	hash := sha256.Sum256(data)
	inserted, err := tx.Exec(ctx, `INSERT INTO mail_submissions(tenant_id,key,message_sha256) VALUES($1,$2,$3) ON CONFLICT(tenant_id,key) DO NOTHING`, tenantID, key, hash[:])
	if err != nil {
		return databaseError("queue the message")
	}
	if inserted.RowsAffected() == 0 {
		var original []byte
		if err := tx.QueryRow(ctx, `SELECT message_sha256 FROM mail_submissions WHERE tenant_id=$1 AND key=$2 FOR UPDATE`, tenantID, key).Scan(&original); err != nil {
			return databaseError("queue the message")
		}
		if !bytes.Equal(original, hash[:]) {
			return failure("queue the message", "the submission key already identifies another message", "reuse the original message, or use a key for a different submission.")
		}
	} else {
		id, err := q.client.InsertTx(ctx, tx, sendArgs{TenantID: tenantID, Key: key, Message: message}, jobs.Queue("mail"), jobs.MaxAttempts(10))
		if err != nil {
			return failure("queue the message", "the delivery job could not be inserted", "check the River migrations and the job payload limit.")
		}
		if _, err := tx.Exec(ctx, `UPDATE mail_submissions SET job_id=$3 WHERE tenant_id=$1 AND key=$2`, tenantID, key, id); err != nil {
			return databaseError("queue the message")
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return databaseError("queue the message")
	}
	return nil
}

// lockTenant is always called before accessing a submission row.
// FOR SHARE prevents a removal transition until the transaction ends.
func lockTenant(ctx context.Context, tx pgx.Tx, id int64) error {
	var state string
	err := tx.QueryRow(ctx, `SELECT state FROM tenants WHERE id=$1 FOR SHARE`, id).Scan(&state)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && state == "removing") {
		return failure("use the tenant mail queue", "the tenant is missing or is removing", "select an existing tenant that is active or marked.")
	}
	if err != nil {
		return databaseError("read the tenant")
	}
	return nil
}

func validate(m mail.Message) error {
	if strings.TrimSpace(m.Subject) == "" || strings.ContainsAny(m.Subject, "\r\n") || strings.TrimSpace(m.Text) == "" {
		return failure("queue the message", "a single-line subject and a plain-text body are required", "provide a subject and a plain-text body.")
	}
	for _, address := range []string{m.From, m.To} {
		if strings.ContainsAny(address, "\r\n") {
			return failure("queue the message", "an address contains a line break", "provide one valid sender and recipient.")
		}
		if _, err := netmail.ParseAddress(address); err != nil {
			return failure("queue the message", "a sender or recipient address is invalid", "provide one valid sender and recipient.")
		}
	}
	return nil
}

func databaseError(operation string) error {
	return failure(operation, "the database operation failed", "check the database connection and the mail, auth, and River migrations, then retry.")
}

// failure excludes database details and transport errors because they can contain message data.
func failure(operation, reason, try string) error {
	return errors.New("mail: cannot " + operation + " because " + reason + "\nTry: " + try)
}
