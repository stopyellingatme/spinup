package connect

import (
	"context"
	"errors"
)

// RemoveTenantStrict removes the connections of a tenant during its removal.
// A failed revoke keeps the row and its sealed tokens for the next attempt.
// Shared accounts, empty tokens, and ErrNoRevoke allow deletion without a confirmed revoke.
func (s *Service) RemoveTenantStrict(ctx context.Context, tenantID int64) (int, error) {
	list, err := s.List(ctx, tenantID)
	if err != nil {
		return 0, strictRemovalError("the database could not list the connections")
	}
	deleted := 0
	for _, c := range list {
		ok, err := s.removeStrict(ctx, tenantID, c.ID)
		if err != nil {
			return deleted, err
		}
		if ok {
			deleted++
		}
	}
	return deleted, nil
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
	if err := s.event(ctx, tx, actionRemoved, tenantID, id, r.provider, statusRevoked, ""); err != nil {
		return false, strictRemovalError("the database could not record the removal")
	}
	if _, err := tx.Exec(ctx, `DELETE FROM connect_connections WHERE tenant_id=$1 AND id=$2`, tenantID, id); err != nil {
		return false, strictRemovalError("the database could not delete the connection")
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
