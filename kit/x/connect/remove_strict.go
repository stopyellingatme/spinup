package connect

import (
	"context"
	"errors"
)

// RemoveTenantStrict clears the credentials of a tenant during its removal.
// A failed revoke keeps the row and its sealed tokens for the next attempt.
// Shared accounts, empty tokens, and ErrNoRevoke permit cleanup without a confirmed revoke.
// It counts newly sanitized connections. The final tenant cascade deletes the retained rows.
func (s *Service) RemoveTenantStrict(ctx context.Context, tenantID int64) (int, error) {
	list, err := s.List(ctx, tenantID)
	if err != nil {
		return 0, strictRemovalError("the database could not list the connections")
	}
	sanitized := 0
	for _, c := range list {
		ok, err := s.removeStrict(ctx, tenantID, c.ID)
		if err != nil {
			return sanitized, err
		}
		if ok {
			sanitized++
		}
	}
	return sanitized, nil
}

// strictRemovalError excludes vendor text, tokens, and account IDs, including through Unwrap.
func strictRemovalError(reason string) error {
	return errors.New("connect: cannot remove the connections because " + reason +
		"\nTry: repair the connection cleanup and retry the tenant removal.")
}

func (s *Service) removeStrict(ctx context.Context, tenantID, id int64) (bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, strictRemovalError("the database could not start the transaction")
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	// Read the account before its lock. Always take the account lock before the row lock.
	r, err := readRow(ctx, tx, tenantID, id, false)
	if errors.Is(err, ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, strictRemovalError("the database could not read the connection")
	}
	if err := s.lockAccount(ctx, tx, r.provider, r.account); err != nil {
		return false, strictRemovalError("the database could not lock the account")
	}
	r, err = readRow(ctx, tx, tenantID, id, true)
	if errors.Is(err, ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, strictRemovalError("the database could not lock the connection")
	}
	if r.access != nil || r.refresh != nil {
		shared, err := s.shared(ctx, tx, r)
		if err != nil {
			return false, strictRemovalError("the database could not check the shared account")
		}
		if !shared {
			if err := s.revokeStrict(ctx, r); err != nil {
				return false, err
			}
		}
	}
	// Retain app references until the tenant cascade. A sanitized row needs no further event or update.
	updated, err := tx.Exec(ctx, `UPDATE connect_connections SET status='revoked',
 access_token=NULL, refresh_token=NULL, expires_at=NULL, retry_at=NULL, refreshed_at=NULL,
 reason='', generation=generation+1, updated_at=$3
 WHERE tenant_id=$1 AND id=$2 AND (status<>'revoked' OR access_token IS NOT NULL
 OR refresh_token IS NOT NULL OR expires_at IS NOT NULL OR retry_at IS NOT NULL
 OR refreshed_at IS NOT NULL OR reason<>'')`, tenantID, id, s.now())
	if err != nil {
		return false, strictRemovalError("the database could not clear the connection credentials")
	}
	if updated.RowsAffected() == 0 {
		return false, nil
	}
	if err := s.event(ctx, tx, actionRemoved, tenantID, id, r.provider, statusRevoked, ""); err != nil {
		return false, strictRemovalError("the database could not record the removal")
	}
	if err := tx.Commit(ctx); err != nil {
		return false, strictRemovalError("the database could not commit the removal")
	}
	return true, nil
}

func (s *Service) revokeStrict(ctx context.Context, r row) error {
	p, known := s.providers[r.provider]
	if !known {
		return strictRemovalError("the provider is unavailable")
	}
	if s.keys == nil {
		return strictRemovalError("the data keys are unavailable")
	}
	var tokens Token
	var err error
	if r.access != nil {
		tokens.Access, err = s.open(r, "access_token", r.access)
		if err != nil {
			return strictRemovalError("the data keys could not open the access token")
		}
	}
	if r.refresh != nil {
		tokens.Refresh, err = s.open(r, "refresh_token", r.refresh)
		if err != nil {
			return strictRemovalError("the data keys could not open the refresh token")
		}
	}
	if tokens.Access == "" && tokens.Refresh == "" {
		return nil
	}
	callCtx, cancel := context.WithTimeout(ctx, revokeTimeout)
	defer cancel()
	if err := p.Revoke(callCtx, tokens); err != nil && !errors.Is(err, ErrNoRevoke) {
		return strictRemovalError("the provider did not confirm the revoke")
	}
	return nil
}
