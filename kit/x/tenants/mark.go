package tenants

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/stopyellingatme/spinup/kit/audit"
)

// ErrNotActive marks a tenant that cannot receive a removal mark.
var ErrNotActive = errors.New("tenants: the tenant is not active\nTry: check the tenant state before marking it")

// ErrNotMarked marks a tenant whose removal cannot be cancelled.
var ErrNotMarked = errors.New("tenants: the tenant is not marked\nTry: cancel only a marked tenant before its removal starts")

// MarkCheck checks the tenant in the transaction of a tenant-admin mark.
// Return a public error that ends with a Try: line.
type MarkCheck func(ctx context.Context, q Querier, tenantID int64) error

// WithMarkCheck adds a check for the tenant route only.
func WithMarkCheck(c MarkCheck) Option { return func(s *Service) { s.markCheck = c } }

func validReason(reason string) bool {
	n := utf8.RuneCountInString(strings.TrimSpace(reason))
	return utf8.ValidString(reason) && n >= 10 && n <= 500
}

func reasonError() error {
	return errors.New("tenants: the reason has an invalid length\nTry: give a reason with 10 to 500 characters after trimming spaces")
}

// Mark marks an active tenant for removal after the wait.
func (s *Service) Mark(ctx context.Context, tenantID int64, by, reason string) (time.Time, error) {
	return s.mark(ctx, tenantID, by, reason, s.wait, "", false)
}

// MarkNow marks an active tenant without a wait. Only the app command uses it.
func (s *Service) MarkNow(ctx context.Context, tenantID int64, by, reason string) error {
	_, err := s.mark(ctx, tenantID, by, reason, 0, "", false)
	return err
}

type nameError struct{}

func (nameError) Error() string {
	return "tenants: the typed name does not match the tenant name\nTry: type the exact tenant name, with the same spaces"
}

func (s *Service) mark(ctx context.Context, id int64, by, reason string, wait time.Duration, typedName string, tenantRoute bool) (time.Time, error) {
	if !validReason(reason) {
		return time.Time{}, reasonError()
	}
	if id <= 0 || by == "" {
		return time.Time{}, errors.New("tenants: the tenant ID or actor is missing\nTry: pass a positive tenant ID and the actor")
	}
	now := s.now().UTC()
	after := now.Add(wait)
	err := s.inTx(ctx, func(tx pgx.Tx) error {
		var name, state string
		if err := tx.QueryRow(ctx, `SELECT name,state FROM tenants WHERE id=$1 FOR UPDATE`, id).Scan(&name, &state); err != nil {
			return err
		}
		if tenantRoute && typedName != name {
			return nameError{}
		}
		if state != "active" {
			return ErrNotActive
		}
		if tenantRoute && s.markCheck != nil {
			if err := s.markCheck(ctx, tx, id); err != nil {
				return &checkError{err}
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE tenants SET state='marked',delete_requested_at=$2,delete_after=$3,delete_requested_by=$4,delete_reason=$5 WHERE id=$1`, id, now, after, by, strings.TrimSpace(reason)); err != nil {
			return err
		}
		return s.event(ctx, tx, id, "tenant.delete_marked", map[string]any{"reason": strings.TrimSpace(reason), "delete_after": after, "by": by})
	})
	return after, publicFailure("mark", err)
}

type checkError struct{ error }

// Cancel restores a marked tenant to active.
func (s *Service) Cancel(ctx context.Context, id int64, by, reason string) error {
	if !validReason(reason) {
		return reasonError()
	}
	if id <= 0 || by == "" {
		return errors.New("tenants: the tenant ID or actor is missing\nTry: pass a positive tenant ID and the actor")
	}
	err := s.inTx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE tenants SET state='active',delete_requested_at=NULL,delete_after=NULL,delete_requested_by=NULL,delete_reason=NULL,removing_at=NULL WHERE id=$1 AND state='marked'`, id)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return ErrNotMarked
		}
		return s.event(ctx, tx, id, "tenant.delete_cancelled", map[string]any{"by": by, "reason": strings.TrimSpace(reason)})
	})
	return publicFailure("cancel", err)
}

func (s *Service) inTx(ctx context.Context, fn func(pgx.Tx) error) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if s.audit {
		if err := audit.Bind(ctx, tx); err != nil {
			return err
		}
	}
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *Service) event(ctx context.Context, q audit.Execer, id int64, action string, fields map[string]any) error {
	if !s.audit {
		return nil
	}
	changes := make(map[string]any, len(fields))
	for k, v := range fields {
		changes[k] = map[string]any{"new": v}
	}
	b, _ := json.Marshal(changes)
	tenantID := id
	if action == "tenant.removed" {
		tenantID = 0
	}
	return audit.Record(ctx, q, audit.Event{Action: action, Table: "tenants", RecordID: strconv.FormatInt(id, 10), TenantID: tenantID, Changes: b})
}

func publicFailure(action string, err error) error {
	if err == nil {
		return nil
	}
	var name nameError
	var check *checkError
	if errors.Is(err, ErrNotActive) || errors.Is(err, ErrNotMarked) || errors.As(err, &name) || errors.As(err, &check) {
		return err
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("tenants: the tenant does not exist\nTry: check the tenant ID")
	}
	return fmt.Errorf("tenants: %s failed because the database operation failed\nTry: check the database connection and migrations", action)
}
