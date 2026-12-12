package connect

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
)

func needsReconnect(id int64) error {
	return fmt.Errorf("%w: connection %d\nTry: ask an admin of the tenant to connect the account again on the connections page", ErrNeedsReconnect, id)
}

// Token returns an access token of the connection that is valid now (ADR 0049 section 7).
func (s *Service) Token(ctx context.Context, tenantID, id int64) (string, error) {
	if s.keys == nil {
		return "", notConfigured()
	}
	r, err := readRow(ctx, s.pool, tenantID, id, false)
	if err != nil {
		return "", err
	}
	if r.status != statusActive {
		return "", needsReconnect(id)
	}
	if r.expires == nil || r.expires.After(s.now().Add(s.early)) {
		return s.open(r, "access_token", r.access)
	}
	return s.refresh(ctx, tenantID, id, "", false)
}

// Header returns "Authorization: Bearer <token>" for one httpc.Request (section 8).
func (s *Service) Header(ctx context.Context, tenantID, id int64) (http.Header, error) {
	token, err := s.Token(ctx, tenantID, id)
	if err != nil {
		return nil, err
	}
	return http.Header{"Authorization": {"Bearer " + token}}, nil
}

// Renew returns a new access token after the outside service rejected the token rejected with a 401 (7.7).
// When the row holds another token, another caller already refreshed, and Renew returns that token with no call.
func (s *Service) Renew(ctx context.Context, tenantID, id int64, rejected string) (string, error) {
	if s.keys == nil {
		return "", notConfigured()
	}
	return s.refresh(ctx, tenantID, id, rejected, true)
}

// refresh runs the steps of ADR 0049 section 7.2 in one transaction with a row lock.
// With renew it compares the stored access token with rejected (7.7).
func (s *Service) refresh(ctx context.Context, tenantID, id int64, rejected string, renew bool) (string, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return "", dbError("start the refresh", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, `SET LOCAL lock_timeout = '10s'`); err != nil {
		return "", dbError("set the lock timeout", err)
	}
	r, err := readRow(ctx, tx, tenantID, id, true)
	if err != nil {
		return "", err
	}
	if r.status != statusActive {
		return "", needsReconnect(id)
	}
	now := s.now()
	access, accessErr := s.open(r, "access_token", r.access)
	commit := func() error {
		if err := tx.Commit(ctx); err != nil {
			return dbError("store the refresh", err)
		}
		return nil
	}
	// Step 2: another caller already refreshed.
	if renew {
		if accessErr == nil && access != rejected {
			return access, nil
		}
	} else if r.expires == nil || r.expires.After(now.Add(s.early)) {
		return access, accessErr
	}
	// fallback returns the old access token while it still works, and else ErrRefreshFailed (7.6).
	fallback := func(cause error) (string, error) {
		if !renew && accessErr == nil && (r.expires == nil || r.expires.After(now)) {
			return access, nil
		}
		return "", fmt.Errorf("%w: connection %d: %w\nTry: retry after a short wait, and check the status of the provider", ErrRefreshFailed, id, cause)
	}
	// Step 3: a failed refresh waits until retry_at.
	if r.retry != nil && r.retry.After(now) {
		return fallback(errors.New("a refresh failed a short time ago"))
	}
	if r.refresh == nil {
		if renew || !r.expires.After(now) {
			if err := s.markNeedsReconnect(ctx, tx, r, "no_refresh_token"); err != nil {
				return "", err
			}
			if err := commit(); err != nil {
				return "", err
			}
			return "", needsReconnect(id)
		}
		return access, accessErr
	}
	p, ok := s.providers[r.provider]
	if !ok {
		return fallback(fmt.Errorf("%w: the provider %s is not in the service", ErrNotConfigured, r.provider))
	}
	refreshToken, err := s.open(r, "refresh_token", r.refresh)
	if err != nil {
		if err := s.setRetry(ctx, tx, r, now); err != nil {
			return "", err
		}
		if err := commit(); err != nil {
			return "", err
		}
		return fallback(err)
	}
	// Step 4: one call, inside the transaction, so the lock holds until the new token is stored.
	t, err := p.Refresh(ctx, refreshToken)
	if errors.Is(err, ErrInvalidGrant) {
		if err := s.markNeedsReconnect(ctx, tx, r, "invalid_grant"); err != nil {
			return "", err
		}
		if err := commit(); err != nil {
			return "", err
		}
		return "", needsReconnect(id)
	}
	if err != nil {
		if err := s.setRetry(ctx, tx, r, now); err != nil {
			return "", err
		}
		if err := commit(); err != nil {
			return "", err
		}
		return fallback(err)
	}
	// Step 5: store the new tokens in one statement.
	sealedAccess, err := s.keys.Seal(sealContext("access_token", r.tenantID, r.provider, r.account), []byte(t.Access))
	if err != nil {
		return "", err
	}
	var sealedRefresh *string
	if t.Refresh != "" {
		v, err := s.keys.Seal(sealContext("refresh_token", r.tenantID, r.provider, r.account), []byte(t.Refresh))
		if err != nil {
			return "", err
		}
		sealedRefresh = &v
	}
	if _, err := tx.Exec(ctx, `UPDATE connect_connections SET access_token = $3, refresh_token = coalesce($4, refresh_token),
    expires_at = $5, refreshed_at = $6, retry_at = NULL, updated_at = $6
WHERE tenant_id = $1 AND id = $2`, r.tenantID, r.id, sealedAccess, sealedRefresh, nullTime(t.Expiry), now); err != nil {
		return "", dbError("store the new token", err)
	}
	if err := commit(); err != nil {
		return "", err
	}
	return t.Access, nil
}

// setRetry stores retry_at as now plus 30 seconds (7.6). It changes no token and no status.
func (s *Service) setRetry(ctx context.Context, tx pgx.Tx, r row, now time.Time) error {
	if _, err := tx.Exec(ctx, `UPDATE connect_connections SET retry_at = $3 WHERE tenant_id = $1 AND id = $2`, r.tenantID, r.id, now.Add(retryWait)); err != nil {
		return dbError("store the retry time", err)
	}
	return nil
}

// markNeedsReconnect applies 7.4 and 7.5: the status, the reason, no token, and the audit event.
func (s *Service) markNeedsReconnect(ctx context.Context, tx pgx.Tx, r row, reason string) error {
	if _, err := tx.Exec(ctx, `UPDATE connect_connections SET status = 'needs_reconnect', reason = $3, access_token = NULL, refresh_token = NULL,
    expires_at = NULL, retry_at = NULL, updated_at = $4 WHERE tenant_id = $1 AND id = $2`, r.tenantID, r.id, reason, s.now()); err != nil {
		return dbError("mark the connection", err)
	}
	s.logger.WarnContext(ctx, "connect: the connection needs a new sign-in at the provider", "connection_id", r.id, "provider", r.provider, "reason", reason)
	return s.event(ctx, tx, actionNeedsReconnect, r.tenantID, r.id, r.provider, statusNeedsReconnect, reason)
}
