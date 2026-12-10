package connect

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// revokeTimeout is the limit of the revoke call of a removal (ADR 0049 section 9.1).
const revokeTimeout = 15 * time.Second

// Remove removes one connection (ADR 0049 section 9). The tokens leave the database before
// the revoke call, and the row is deleted after it. The result does not say why a revoke
// is not confirmed. One log line of the server holds the case.
func (s *Service) Remove(ctx context.Context, tenantID, id int64) (RemoveResult, error) {
	// Step 1: mark the row, open the tokens into memory, and read the generation.
	var (
		marked row
		tokens Token
	)
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		r, err := readRow(ctx, tx, tenantID, id, true)
		if err != nil {
			return err
		}
		marked = r
		if s.keys != nil {
			if r.access != nil {
				tokens.Access, _ = s.open(r, "access_token", r.access)
			}
			if r.refresh != nil {
				tokens.Refresh, _ = s.open(r, "refresh_token", r.refresh)
			}
		}
		if r.status == statusRevoked {
			return nil
		}
		if _, err := tx.Exec(ctx, `UPDATE connect_connections SET status = 'revoked', reason = '', access_token = NULL, refresh_token = NULL,
    expires_at = NULL, retry_at = NULL, updated_at = $3 WHERE tenant_id = $1 AND id = $2`, tenantID, id, s.now()); err != nil {
			return dbError("mark the connection as revoked", err)
		}
		return s.event(ctx, tx, actionRemoved, tenantID, id, r.provider, statusRevoked, "")
	})
	if err != nil {
		return RemoveResult{}, err
	}
	if s.afterMark != nil {
		s.afterMark()
	}
	result, why, err := s.revokeAndDelete(ctx, marked, tokens)
	if err != nil {
		return RemoveResult{}, err
	}
	// The one log line with the case. It holds no account ID and no label (9.5).
	s.logger.InfoContext(ctx, "connect: the connection is removed", "connection_id", id, "deleted", result.Deleted, "revoke", why)
	return result, nil
}

// revokeAndDelete runs the steps 2 to 4 of ADR 0049 section 9.1 under the account lock.
// why is the case of 9.5: done, failed, no_call, no_token, shared, or superseded.
func (s *Service) revokeAndDelete(ctx context.Context, m row, tokens Token) (RemoveResult, string, error) {
	notConfirmed := RemoveResult{Revoke: revokeNotConfirmed}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return RemoveResult{}, "", dbError("start the removal", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	// Step 2: a newer flow or another removal can own the row now.
	if err := s.lockAccount(ctx, tx, m.provider, m.account); err != nil {
		return RemoveResult{}, "", err
	}
	if s.whileLocked != nil {
		s.whileLocked()
	}
	var (
		status     string
		generation int64
	)
	err = tx.QueryRow(ctx, `SELECT status, generation FROM connect_connections WHERE tenant_id = $1 AND id = $2 FOR UPDATE`,
		m.tenantID, m.id).Scan(&status, &generation)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && (status != statusRevoked || generation != m.generation)) {
		return notConfirmed, "superseded", nil
	}
	if err != nil {
		return RemoveResult{}, "", dbError("read the connection", err)
	}
	// Step 3: the share rule, then one revoke call inside the transaction.
	result, why := notConfirmed, ""
	p, known := s.providers[m.provider]
	switch {
	case tokens.Access == "" && tokens.Refresh == "":
		why = "no_token"
	case !known:
		why = "no_call"
	default:
		shared, err := s.shared(ctx, tx, m)
		if err != nil {
			return RemoveResult{}, "", err
		}
		if shared {
			why = "shared"
			break
		}
		callCtx, cancel := context.WithTimeout(ctx, revokeTimeout)
		err = p.Revoke(callCtx, tokens)
		cancel()
		switch {
		case err == nil:
			result.Revoke, why = revokeDone, revokeDone
		case errors.Is(err, ErrNoRevoke):
			why = "no_call"
		default:
			why = "failed"
			s.logger.WarnContext(ctx, "connect: the revoke call failed", "connection_id", m.id, "error", err)
		}
	}
	// Step 4: delete the row. A row of the app that references it keeps it as revoked (9.4).
	if _, err := tx.Exec(ctx, `DELETE FROM connect_connections WHERE tenant_id = $1 AND id = $2`, m.tenantID, m.id); err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23503" {
			return result, why, nil
		}
		return RemoveResult{}, "", dbError("delete the connection", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return RemoveResult{}, "", dbError("delete the connection", err)
	}
	result.Deleted = true
	return result, why, nil
}

// shared reports whether another active connection holds the same outside account in the
// revocation scope of m (ADR 0049 section 9.3).
//
// This is the one query of the package with no tenant predicate. ADR 0043 lets only an
// operator read across tenants, so it is an exception with these limits: it runs only
// inside Remove, under the account lock, directly before the revoke call. It returns one
// truth value. The value decides the revoke call and goes to one log line of the server.
// It is in no route answer, no audit event, and no error text. A row whose provider is not
// in the service counts as a row of each scope. The check compares account_id, so each
// provider of one scope must give the same ID for the same account.
func (s *Service) shared(ctx context.Context, tx pgx.Tx, m row) (bool, error) {
	scope := s.scopeOf(m.provider)
	var same []string
	for _, name := range s.names {
		if s.scopeOf(name) == scope {
			same = append(same, name)
		}
	}
	var shared bool
	err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM connect_connections
WHERE account_id = $1 AND status = 'active' AND id <> $2 AND (provider = ANY($3) OR NOT provider = ANY($4)))`,
		m.account, m.id, same, s.names).Scan(&shared)
	if err != nil {
		return false, dbError("check the other connections of the account", err)
	}
	return shared, nil
}

// RemoveTenant removes each connection of a tenant (9.6). It returns the number of connections.
func (s *Service) RemoveTenant(ctx context.Context, tenantID int64) (int, error) {
	list, err := s.List(ctx, tenantID)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, c := range list {
		if _, err := s.Remove(ctx, tenantID, c.ID); err != nil && !errors.Is(err, ErrNotFound) {
			return n, err
		}
		n++
	}
	return n, nil
}
