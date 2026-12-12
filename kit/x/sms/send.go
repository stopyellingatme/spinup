package sms

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/stopyellingatme/spinup/kit/db"
)

// The statuses of a text (8.1).
const (
	statusSending = "sending"
	statusSent    = "sent"
	statusFailed  = "failed"
	statusUnknown = "unknown"
)

// The codes that the service sets itself.
const (
	codeLost         = "lost"
	codeOptedOut     = "opted_out"
	codeAdapterError = "adapter_error"
	codeInvalidCode  = "invalid_code"
)

// storeTimeout limits the second transaction of Send (step 10).
const storeTimeout = 10 * time.Second

// The Try: lines of the results of Send.
const (
	tryNoConsent     = "record the consent of the person with OptIn before the send. After a stop, only a new opt-in or a START text of the person opens the number"
	tryRejected      = "read the code of the text with the command sms list, fix the text, and send it under a new key"
	tryUnknown       = "look for the text in the console of the vendor (sms list --status unknown). Send it again only under a new key"
	tryInProgress    = "try again in a few minutes with the same key. A job that returns the error does this"
	tryNotSent       = "try again later with the same key. A job that returns the error does this"
	tryKeyReuse      = "use one key for each logical text, and a new key for a text to another number"
	tryFrom          = "call SetNumber for the number in this tenant, or pass a number of Numbers as Message.From"
	tryLimit         = "send the text later, or raise SMS_MAX_PER_DAY when the tenant needs more texts in 24 hours"
	tryNoSender      = "pass a sender to sms.New: set the credentials of the adapter, or SPINUP_DEV_FAKES in dev"
	tryNoStoragePlan = "set SMS_VENDOR_STORAGE to keep or remove (sms.WithVendorStorage) before the first text goes out"
)

// Result is a text that the vendor accepted.
type Result struct {
	// ID is the ID of the row in sms_messages.
	ID int64
	// ProviderID is the message ID of the vendor.
	ProviderID string
	// Duplicate is true when an earlier call with the same key sent the text.
	Duplicate bool
}

// Send sends one text of a tenant by the rules of section 5. The first
// transaction claims the key and commits before the request to the vendor. A
// second transaction stores the result. No transaction is open during the request.
func (s *Service) Send(ctx context.Context, tenantID int64, m Message) (Result, error) {
	if err := checkMessage(tenantID, m); err != nil {
		return Result{}, err
	}
	if s.sender == nil {
		return Result{}, withTry(ErrNotConfigured, tryNoSender)
	}
	if s.storage == "" {
		return Result{}, withTry(ErrNotConfigured, tryNoStoragePlan)
	}
	id, res, err := s.claim(ctx, tenantID, m)
	if id == 0 {
		return res, err
	}
	providerID, sendErr := s.sender.Send(ctx, Outbound{To: m.To, From: m.From, Body: m.Body})
	return s.store(ctx, tenantID, id, m.To, providerID, sendErr)
}

// lockTenant takes the transaction lock of the tenant for texts (5.1 step 3).
func lockTenant(ctx context.Context, tx pgx.Tx, tenantID int64) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "sms:"+strconv.FormatInt(tenantID, 10))
	return err
}

// claim runs steps 3 to 8 of Send. It returns the ID of the new row, or 0 and the result of the call.
func (s *Service) claim(ctx context.Context, tenantID int64, m Message) (int64, Result, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, Result{}, dbError("begin the transaction of the send", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if err := lockTenant(ctx, tx, tenantID); err != nil {
		return 0, Result{}, dbError("lock the texts of the tenant", err)
	}
	if err := db.TenantActive(ctx, tx, tenantID); err != nil {
		return 0, Result{}, err
	}
	now := s.now()
	var (
		id                       int64
		to                       *string
		status, code, providerID string
		claimed                  time.Time
	)
	err = tx.QueryRow(ctx, `SELECT id, to_number, status, error_code, provider_id, claimed_at
FROM sms_messages WHERE tenant_id = $1 AND idempotency_key = $2`, tenantID, m.Key).Scan(&id, &to, &status, &code, &providerID, &claimed)
	switch {
	case err == nil:
		res, err := s.existing(ctx, tx, tenantID, m, id, to, status, code, providerID, claimed, now)
		return 0, res, err
	case !errors.Is(err, pgx.ErrNoRows):
		return 0, Result{}, dbError("read the text of the key", err)
	}
	var own bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM sms_numbers WHERE tenant_id = $1 AND number = $2)`, tenantID, m.From).Scan(&own); err != nil {
		return 0, Result{}, dbError("read the numbers of the tenant", err)
	}
	if !own {
		s.logger.WarnContext(ctx, "sms: the sender number is not a number of the tenant, so no text goes out", "tenant_id", tenantID, "code", "from")
		return 0, Result{}, withTry(ErrFrom, tryFrom)
	}
	state, err := s.state(ctx, tx, tenantID, m.To)
	if err != nil {
		return 0, Result{}, err
	}
	if !state.Allowed {
		s.logger.InfoContext(ctx, "sms: the tenant has no consent for the number, so no text goes out", "tenant_id", tenantID, "code", "no_consent")
		return 0, Result{}, withTry(ErrNoConsent, tryNoConsent)
	}
	var sent int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM sms_messages
WHERE tenant_id = $1 AND created_at > $2 AND status IN ('sending', 'sent', 'unknown')`, tenantID, now.Add(-windowDay)).Scan(&sent); err != nil {
		return 0, Result{}, dbError("count the texts of the tenant", err)
	}
	if sent >= s.maxPerDay {
		s.logger.WarnContext(ctx, "sms: the tenant is at its send limit, so no text goes out", "tenant_id", tenantID, "limit", s.maxPerDay, "code", "limit")
		return 0, Result{}, &tryError{err: ErrLimit, detail: fmt.Sprintf("%d texts in 24 hours", s.maxPerDay), try: tryLimit}
	}
	if err := tx.QueryRow(ctx, `INSERT INTO sms_messages (tenant_id, idempotency_key, to_number, from_number, body, status, provider, created_at, claimed_at)
VALUES ($1, $2, $3, $4, $5, 'sending', $6, $7, $7) RETURNING id`, tenantID, m.Key, m.To, m.From, m.Body, s.sender.Name(), now).Scan(&id); err != nil {
		return 0, Result{}, dbError("claim the key of the text", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, Result{}, dbError("commit the claim of the text", err)
	}
	return id, Result{}, nil
}

// existing decides a call whose key has a row (5.3). It makes no request.
func (s *Service) existing(ctx context.Context, tx pgx.Tx, tenantID int64, m Message, id int64, to *string,
	status, code, providerID string, claimed, now time.Time) (Result, error) {
	detail := "text " + strconv.FormatInt(id, 10)
	switch {
	case to != nil && *to != m.To:
		s.logger.WarnContext(ctx, "sms: the key belongs to a text to another number", "tenant_id", tenantID, "message_id", id, "code", "key_reuse")
		return Result{}, &tryError{err: ErrKeyReuse, detail: detail, try: tryKeyReuse}
	case status == statusSent:
		return Result{ID: id, ProviderID: providerID, Duplicate: true}, nil
	case status == statusFailed && code == codeOptedOut:
		return Result{}, &tryError{err: ErrNoConsent, detail: detail + ", code " + code, try: tryNoConsent}
	case status == statusFailed:
		return Result{}, &tryError{err: ErrRejected, detail: detail + ", code " + code, try: tryRejected}
	case status == statusUnknown:
		return Result{}, &tryError{err: ErrUnknownOutcome, detail: detail + ", code " + code, try: tryUnknown}
	case now.Sub(claimed) < claimTimeout:
		return Result{}, &tryError{err: ErrInProgress, detail: detail, try: tryInProgress}
	}
	// The process that made the claim stopped between steps 8 and 10 (5.3).
	if _, err := tx.Exec(ctx, `UPDATE sms_messages SET status = 'unknown', error_code = $3, finished_at = $4
WHERE id = $1 AND tenant_id = $2 AND status = 'sending'`, id, tenantID, codeLost, now); err != nil {
		return Result{}, dbError("mark the lost text as unknown", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return Result{}, dbError("commit the lost text", err)
	}
	s.logger.WarnContext(ctx, "sms: a claim of a text is older than 2 minutes, so the text is unknown", "tenant_id", tenantID, "message_id", id,
		"outcome", string(Unknown), "code", codeLost)
	return Result{}, &tryError{err: ErrUnknownOutcome, detail: detail + ", code " + codeLost, try: tryUnknown}
}

// cleanCode returns code when it matches the code pattern, and invalid_code in each other case.
func cleanCode(code string) string {
	if codePattern.MatchString(code) {
		return code
	}
	return codeInvalidCode
}

// store is step 10 of Send: it stores the result of the sender by 5.4.
func (s *Service) store(ctx context.Context, tenantID, id int64, to, providerID string, sendErr error) (Result, error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), storeTimeout)
	defer cancel()
	now := s.now()
	detail := "text " + strconv.FormatInt(id, 10)
	if sendErr == nil {
		stored := providerID
		if len(stored) > maxRefBytes || !checkText(stored) {
			s.logger.WarnContext(ctx, "sms: the message ID of the vendor is too long or not valid text, so the row keeps no ID", "tenant_id", tenantID, "message_id", id, "code", "provider_id")
			stored = ""
		}
		if _, err := s.pool.Exec(ctx, `UPDATE sms_messages SET status = 'sent', provider_id = $3, finished_at = $4
WHERE id = $1 AND tenant_id = $2`, id, tenantID, stored, now); err != nil {
			return Result{}, s.storeError(ctx, tenantID, id, err)
		}
		s.logger.InfoContext(ctx, "sms: the vendor accepted a text", "tenant_id", tenantID, "message_id", id)
		return Result{ID: id, ProviderID: providerID}, nil
	}
	var se *SendError
	if !errors.As(sendErr, &se) {
		se = &SendError{Outcome: Unknown, Code: codeAdapterError, Err: sendErr}
	}
	outcome, code := se.Outcome, cleanCode(se.Code)
	if se.Code == "" {
		code = ""
	}
	if se.Adapter == "" {
		copied := *se
		copied.Adapter = s.sender.Name()
		se = &copied
	}
	s.logger.WarnContext(ctx, "sms: the vendor did not accept a text", "tenant_id", tenantID, "message_id", id, "outcome", string(outcome), "code", code)
	switch outcome {
	case Rejected:
		if _, err := s.pool.Exec(ctx, `UPDATE sms_messages SET status = 'failed', error_code = $3, finished_at = $4
WHERE id = $1 AND tenant_id = $2`, id, tenantID, code, now); err != nil {
			return Result{}, s.storeError(ctx, tenantID, id, err)
		}
		return Result{}, &tryError{err: ErrRejected, detail: detail + ", code " + code, cause: se, try: tryRejected}
	case OptedOut:
		err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `UPDATE sms_messages SET status = 'failed', error_code = $3, finished_at = $4
WHERE id = $1 AND tenant_id = $2`, id, tenantID, codeOptedOut, now); err != nil {
				return err
			}
			ref := se.Code
			if len(ref) > maxRefBytes || !checkText(ref) {
				ref = codeInvalidCode
			}
			_, err := tx.Exec(ctx, `INSERT INTO sms_consent (tenant_id, number, kind, source, source_ref, event_at)
VALUES ($1, $2, 'stop', 'provider', $3, $4)`, tenantID, to, ref, now)
			return err
		})
		if err != nil {
			return Result{}, s.storeError(ctx, tenantID, id, err)
		}
		return Result{}, &tryError{err: ErrNoConsent, detail: detail + ", code " + codeOptedOut, cause: se, try: tryNoConsent}
	case NotSent:
		// The vendor did no work, so the key is free for the next try (5.4).
		if _, err := s.pool.Exec(ctx, `DELETE FROM sms_messages WHERE id = $1 AND tenant_id = $2`, id, tenantID); err != nil {
			return Result{}, s.storeError(ctx, tenantID, id, err)
		}
		return Result{}, &tryError{err: ErrNotSent, detail: "code " + code, cause: se, try: tryNotSent}
	default:
		if outcome != Unknown && code == "" {
			code = codeAdapterError
		}
		if _, err := s.pool.Exec(ctx, `UPDATE sms_messages SET status = 'unknown', error_code = $3, finished_at = $4
WHERE id = $1 AND tenant_id = $2`, id, tenantID, code, now); err != nil {
			return Result{}, s.storeError(ctx, tenantID, id, err)
		}
		return Result{}, &tryError{err: ErrUnknownOutcome, detail: detail + ", code " + code, cause: se, try: tryUnknown}
	}
}

// storeError is a failed step 10. The row stays sending, and the upkeep job or
// the next call marks it as unknown after 2 minutes (5.3).
func (s *Service) storeError(ctx context.Context, tenantID, id int64, err error) error {
	s.logger.ErrorContext(ctx, "sms: cannot store the result of a text", "tenant_id", tenantID, "message_id", id, "code", "store")
	return fmt.Errorf("sms: cannot store the result of the text %d: %w\nTry: check the database connection. After 2 minutes the text is unknown, and a call with its key returns ErrUnknownOutcome", id, err)
}

// validRef reports whether a reference fits the column source_ref.
func validRef(ref string) bool {
	return len(ref) <= maxRefBytes && checkText(ref)
}
