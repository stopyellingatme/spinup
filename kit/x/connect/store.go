package connect

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/stopyellingatme/spinup/kit/audit"
	"github.com/stopyellingatme/spinup/kit/auth"
)

// The audit actions of ADR 0049 section 10.
const (
	actionConnected      = "connect.connected"
	actionReconnected    = "connect.reconnected"
	actionNeedsReconnect = "connect.needs_reconnect"
	actionRemoved        = "connect.removed"
)

// The statuses of a connection (ADR 0049 section 2.5).
const (
	statusActive         = "active"
	statusNeedsReconnect = "needs_reconnect"
	statusRevoked        = "revoked"
)

// querier is a pool or a transaction.
type querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// row is one connection with its sealed tokens.
type row struct {
	id, tenantID      int64
	provider, account string
	status            string
	access, refresh   *string
	expires, retry    *time.Time
	generation        int64
}

func readRow(ctx context.Context, q querier, tenantID, id int64, lock bool) (row, error) {
	sql := `SELECT id, tenant_id, provider, account_id, status, access_token, refresh_token, expires_at, retry_at, generation
FROM connect_connections WHERE tenant_id = $1 AND id = $2`
	if lock {
		sql += ` FOR UPDATE`
	}
	var r row
	err := q.QueryRow(ctx, sql, tenantID, id).Scan(&r.id, &r.tenantID, &r.provider, &r.account, &r.status, &r.access, &r.refresh, &r.expires, &r.retry, &r.generation)
	if errors.Is(err, pgx.ErrNoRows) {
		return row{}, notFound(id)
	}
	if err != nil {
		return row{}, dbError("read the connection", err)
	}
	return r, nil
}

// open returns the plaintext of one token column of r.
func (s *Service) open(r row, column string, sealed *string) (string, error) {
	if sealed == nil {
		return "", fmt.Errorf("connect: connection %d has no %s\nTry: connect the account again", r.id, column)
	}
	plain, err := s.keys.Open(sealContext(column, r.tenantID, r.provider, r.account), *sealed)
	if err != nil {
		return "", fmt.Errorf("connect: cannot open the %s of connection %d: %w", column, r.id, err)
	}
	return string(plain), nil
}

// lockKey is the key of the account lock (ADR 0049 section 9.2): a stable hash of the
// revocation scope and the account ID, with no tenant.
func lockKey(scope, accountID string) int64 {
	sum := sha256.Sum256([]byte("connect\x00" + scope + "\x00" + accountID))
	return int64(binary.BigEndian.Uint64(sum[:8]))
}

// lockAccount sets the lock timeout of 9.2 and takes the account lock for the transaction.
func (s *Service) lockAccount(ctx context.Context, tx pgx.Tx, provider, accountID string) error {
	if _, err := tx.Exec(ctx, `SET LOCAL lock_timeout = '20s'`); err != nil {
		return dbError("set the lock timeout", err)
	}
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, lockKey(s.scopeOf(provider), accountID)); err != nil {
		return dbError("take the account lock", err)
	}
	return nil
}

// event writes one audit event in tx when the service has WithAudit (ADR 0049 section 10).
// It holds no token, no sealed value, no account ID, and no account label.
func (s *Service) event(ctx context.Context, tx pgx.Tx, action string, tenantID, id int64, provider, status, reason string) error {
	if !s.audit {
		return nil
	}
	changes, _ := json.Marshal(map[string]string{"provider": provider, "status": status, "reason": reason})
	e := audit.Event{Action: action, Table: table, RecordID: strconv.FormatInt(id, 10), TenantID: tenantID, Changes: changes}
	if _, ok := audit.ActorFrom(ctx); !ok {
		e.Actor = audit.System(audit.SourceAPI, "connect")
	}
	if err := audit.Record(ctx, tx, e); err != nil {
		return fmt.Errorf("connect: cannot write the audit event %s: %w", action, err)
	}
	return nil
}

// withUserActor puts the signed-in user as the audit actor when the context has none.
func withUserActor(ctx context.Context, u auth.User, requestID string) context.Context {
	if _, ok := audit.ActorFrom(ctx); ok {
		return ctx
	}
	return audit.WithActor(ctx, audit.Actor{Kind: audit.KindUser, ID: u.ID, Email: u.Email, Role: u.Role, Source: audit.SourceAPI, RequestID: requestID})
}

func nullTime(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}
