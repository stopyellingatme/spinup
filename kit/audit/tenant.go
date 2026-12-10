package audit

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// PruneTenant deletes the events of a removed tenant and records the count.
func PruneTenant(ctx context.Context, pool *pgxpool.Pool, tenantID int64, reason string) (int64, error) {
	if tenantID <= 0 {
		return 0, errors.New("audit: prune tenant: the tenant ID is invalid\nTry: pass a positive tenant ID")
	}
	if strings.TrimSpace(reason) == "" {
		return 0, errors.New("audit: prune tenant: a reason is required\nTry: pass a reason for the removal")
	}
	if pool == nil {
		return 0, errors.New("audit: prune tenant: the database pool is nil\nTry: pass the pool from db.Open")
	}
	var count int64
	err := InTx(ctx, pool, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT audit_prune_tenant($1, $2)`, tenantID, reason).Scan(&count)
	})
	if err != nil {
		return 0, wrap("prune tenant", err, "check the tenant and database connection, then retry")
	}
	return count, nil
}

// ExportTenant writes the events of a tenant as JSON Lines in ID order.
func ExportTenant(ctx context.Context, q Querier, tenantID int64, w io.Writer) (int64, error) {
	if tenantID <= 0 {
		return 0, errors.New("audit: export tenant: the tenant ID is invalid\nTry: pass a positive tenant ID")
	}
	if q == nil || w == nil {
		return 0, errors.New("audit: export tenant: the query or writer is nil\nTry: pass a database query and a writer")
	}
	rows, err := q.Query(ctx, `SELECT `+eventColumns+` FROM audit_events WHERE tenant_id = $1 ORDER BY id`, tenantID)
	if err != nil {
		return 0, wrap("export tenant", err, "check the database connection, then retry")
	}
	defer rows.Close()
	var count int64
	enc := json.NewEncoder(w)
	for rows.Next() {
		e, err := scanEvent(rows)
		if err != nil {
			return count, wrap("read tenant event", err, "check the database connection, then retry")
		}
		if err := enc.Encode(e); err != nil {
			return count, wrap("write tenant event", err, "check the output writer, then retry")
		}
		count++
	}
	if err := rows.Err(); err != nil {
		return count, wrap("read tenant events", err, "check the database connection, then retry")
	}
	return count, nil
}
