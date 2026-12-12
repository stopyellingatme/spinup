package db

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// ErrTenantNotActive is the error of [TenantActive].
var ErrTenantNotActive = errors.New("db: the tenant is not active")

// TenantActive locks the tenant row with FOR SHARE in q.
// It wraps ErrTenantNotActive when the tenant is gone or its state is not active.
func TenantActive(ctx context.Context, q pgx.Tx, tenantID int64) error {
	var state string
	err := q.QueryRow(ctx, `SELECT state FROM tenants WHERE id = $1 FOR SHARE`, tenantID).Scan(&state)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && state != "active") {
		return &userError{what: "db: admit the tenant operation", why: fmt.Sprintf("tenant %d is gone or is not active", tenantID), try: "cancel the removal of the tenant first.", err: ErrTenantNotActive}
	}
	if err != nil {
		return &userError{what: "db: read the tenant state", why: err.Error(), try: "check the database and the kit migrations", err: err}
	}
	return nil
}
