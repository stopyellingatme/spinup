package db_test

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stopyellingatme/spinup/kit/db"
	"github.com/stopyellingatme/spinup/kit/testkit"
)

func TestTenantActive(t *testing.T) {
	if os.Getenv("DATABASE_URL") == "" {
		t.Skip()
	}
	pool := testkit.DB(t)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `CREATE TABLE tenants (id bigint PRIMARY KEY, state text NOT NULL);
 INSERT INTO tenants VALUES (1, 'active'), (2, 'marked'), (3, 'removing')`); err != nil {
		t.Fatal(err)
	}
	for _, id := range []int64{1, 2, 3, 4} {
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		err = db.TenantActive(ctx, tx, id)
		if id == 1 {
			if err != nil {
				t.Fatal(err)
			}
		} else if !errors.Is(err, db.ErrTenantNotActive) || !strings.HasSuffix(err.Error(), "Try: cancel the removal of the tenant first.") {
			t.Errorf("tenant %d: %v", id, err)
		}
		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
	}
}

func TestTenantActiveLocksState(t *testing.T) {
	if os.Getenv("DATABASE_URL") == "" {
		t.Skip()
	}
	pool := testkit.DB(t)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `CREATE TABLE tenants (id bigint PRIMARY KEY, state text NOT NULL);
 INSERT INTO tenants VALUES (1, 'active')`); err != nil {
		t.Fatal(err)
	}
	admission, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = admission.Rollback(ctx) }()
	if err := db.TenantActive(ctx, admission, 1); err != nil {
		t.Fatal(err)
	}
	update, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = update.Rollback(ctx) }()
	if _, err := update.Exec(ctx, `SET LOCAL lock_timeout = '150ms'`); err != nil {
		t.Fatal(err)
	}
	_, err = update.Exec(ctx, `UPDATE tenants SET state = 'marked' WHERE id = 1`)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "55P03" {
		t.Fatalf("update did not wait for the admission lock: %v", err)
	}
	if err := update.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := admission.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	deadline, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	if _, err := pool.Exec(deadline, `UPDATE tenants SET state = 'marked' WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
}
