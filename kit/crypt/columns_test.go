package crypt

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/stopyellingatme/spinup/kit/testkit"
)

// testDB returns a pool on a new, empty database. It skips with no DATABASE_URL:
// the tests never start a database server.
func testDB(t *testing.T) *pgxpool.Pool {
	t.Helper()
	url := os.Getenv("DATABASE_URL")
	if url == "" {
		t.Skip("DATABASE_URL is empty")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Skipf("PostgreSQL is unavailable: %v", err)
	}
	_ = conn.Close(ctx)
	return testkit.DB(t)
}

func exec(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

// accountsTable makes a tenant table with two sealed columns. Row r has the
// tenant 100+r%3 and the row key "acct-<r>". The refresh column of each fifth row is NULL.
func accountsTable(t *testing.T, pool *pgxpool.Pool, k *Keyring, rows int) {
	t.Helper()
	exec(t, pool, `CREATE TABLE accounts (id bigserial PRIMARY KEY, tenant_id bigint NOT NULL, ext text NOT NULL, token text, "order" text)`)
	for r := 1; r <= rows; r++ {
		tenant := int64(100 + r%3)
		ext := fmt.Sprintf("acct-%d", r)
		token, err := k.Seal(Context{Table: "accounts", Column: "token", TenantID: tenant, Row: ext}, []byte("token-"+ext))
		if err != nil {
			t.Fatal(err)
		}
		var refresh *string
		if r%5 != 0 {
			v, err := k.Seal(Context{Table: "accounts", Column: "order", TenantID: tenant, Row: ext}, []byte("refresh-"+ext))
			if err != nil {
				t.Fatal(err)
			}
			refresh = &v
		}
		exec(t, pool, `INSERT INTO accounts (tenant_id, ext, token, "order") VALUES ($1, $2, $3, $4)`, tenant, ext, token, refresh)
	}
}

func accounts(pool *pgxpool.Pool) *Columns {
	return &Columns{Owner: "accounts", Pool: pool, Table: "accounts", Sealed: []string{"token", "order"}, Tenant: "tenant_id", Row: "ext"}
}

// checkOpens opens each value of the table with k and the place of its row, and
// returns the count of values for each key ID.
func checkOpens(t *testing.T, pool *pgxpool.Pool, k *Keyring) map[string]int64 {
	t.Helper()
	rows, err := pool.Query(t.Context(), `SELECT tenant_id, ext, token, "order" FROM accounts ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	ids := map[string]int64{}
	for rows.Next() {
		var tenant int64
		var ext string
		var token, refresh *string
		if err := rows.Scan(&tenant, &ext, &token, &refresh); err != nil {
			t.Fatal(err)
		}
		for col, v := range map[string]*string{"token": token, "order": refresh} {
			if v == nil {
				continue
			}
			id, _ := KeyID(*v)
			ids[id]++
			want := "token-" + ext
			if col == "order" {
				want = "refresh-" + ext
			}
			got, err := k.Open(Context{Table: "accounts", Column: col, TenantID: tenant, Row: ext}, *v)
			if err != nil || string(got) != want {
				t.Fatalf("row %s column %s: Open = %q, %v", ext, col, got, err)
			}
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return ids
}

func TestColumnsRotate(t *testing.T) {
	pool := testDB(t)
	old := mustParse(t, "k1:"+testKey(1))
	// 230 rows need three batches. 46 rows have a NULL refresh value.
	accountsTable(t, pool, old, 230)
	r := accounts(pool)
	if r.Name() != "accounts" {
		t.Fatalf("Name = %q", r.Name())
	}
	counts, err := r.Count(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string]int64{"k1": 230 + 184}; !maps.Equal(counts, want) {
		t.Fatalf("Count = %v, want %v", counts, want)
	}
	both := mustParse(t, "k2:"+testKey(2)+",k1:"+testKey(1))
	changed, failed, err := r.Rotate(t.Context(), both)
	if err != nil || changed != 414 || failed != 0 {
		t.Fatalf("Rotate = %d, %d, %v, want 414, 0", changed, failed, err)
	}
	if got := checkOpens(t, pool, both); !maps.Equal(got, map[string]int64{"k2": 414}) {
		t.Fatalf("key IDs after Rotate = %v", got)
	}
	if got := checkOpens(t, pool, mustParse(t, "k2:"+testKey(2))); got["k2"] != 414 {
		t.Fatalf("the values do not open with k2 only: %v", got)
	}
	counts, err = r.Count(t.Context())
	if err != nil || !maps.Equal(counts, map[string]int64{"k2": 414}) {
		t.Fatalf("Count after Rotate = %v, %v", counts, err)
	}
	changed, failed, err = r.Rotate(t.Context(), both)
	if err != nil || changed != 0 || failed != 0 {
		t.Fatalf("second Rotate = %d, %d, %v, want 0, 0", changed, failed, err)
	}
	if n := countWhere(t, pool, `"order" IS NULL`); n != 46 {
		t.Fatalf("%d NULL values after Rotate, want 46", n)
	}
}

func countWhere(t *testing.T, pool *pgxpool.Pool, where string) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(t.Context(), `SELECT count(*) FROM accounts WHERE `+where).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestColumnsRotateDamagedValue(t *testing.T) {
	pool := testDB(t)
	old := mustParse(t, "k1:"+testKey(1))
	accountsTable(t, pool, old, 6)
	var damaged string
	if err := pool.QueryRow(t.Context(), `SELECT token FROM accounts WHERE ext = 'acct-2'`).Scan(&damaged); err != nil {
		t.Fatal(err)
	}
	damaged = damaged[:len(damaged)-4] + "AAAA"
	exec(t, pool, `UPDATE accounts SET token = $1 WHERE ext = 'acct-2'`, damaged)
	// A value of a removed key, and a value that is not sealed text.
	gone, err := mustParse(t, "k0:"+testKey(9)).Seal(Context{Table: "accounts", Column: "token", TenantID: 101, Row: "acct-4"}, []byte("x"))
	if err != nil {
		t.Fatal(err)
	}
	exec(t, pool, `UPDATE accounts SET token = $1 WHERE ext = 'acct-4'`, gone)
	exec(t, pool, `UPDATE accounts SET "order" = 'plain text' WHERE ext = 'acct-3'`)
	r := accounts(pool)
	counts, err := r.Count(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	// Rows 1 to 6: 6 token values, 5 refresh values (row 5 has NULL). Row 4 has k0, row 3 has a plain value.
	if want := map[string]int64{"k1": 9, "k0": 1, "": 1}; !maps.Equal(counts, want) {
		t.Fatalf("Count = %v, want %v", counts, want)
	}
	both := mustParse(t, "k2:"+testKey(2)+",k1:"+testKey(1))
	var out bytes.Buffer
	ctx := withReport(t.Context(), &out)
	changed, failed, err := r.Rotate(ctx, both)
	if err != nil || changed != 8 || failed != 3 {
		t.Fatalf("Rotate = %d, %d, %v, want 8, 3", changed, failed, err)
	}
	var still string
	if err := pool.QueryRow(t.Context(), `SELECT token FROM accounts WHERE ext = 'acct-2'`).Scan(&still); err != nil || still != damaged {
		t.Fatalf("the damaged value changed: %v", err)
	}
	report := out.String()
	for _, want := range []string{"accounts row 2, column token: the value does not open", "accounts row 4, column token: the key k0 is not in DATA_KEYS", "accounts row 3, column order: the value does not open"} {
		if !strings.Contains(report, want) {
			t.Errorf("report has no %q:\n%s", want, report)
		}
	}
	if strings.Contains(report, damaged) || strings.Contains(report, "acct-") || strings.Contains(report, "plain text") {
		t.Errorf("report holds a value or a Row:\n%s", report)
	}
	changed, failed, err = r.Rotate(t.Context(), both)
	if err != nil || changed != 0 || failed != 3 {
		t.Fatalf("second Rotate = %d, %d, %v, want 0, 3", changed, failed, err)
	}
}

func TestColumnsRotateSkipsLockedRow(t *testing.T) {
	pool := testDB(t)
	old := mustParse(t, "k1:"+testKey(1))
	accountsTable(t, pool, old, 4)
	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(t.Context(), `SELECT id FROM accounts WHERE ext = 'acct-3' FOR UPDATE`); err != nil {
		t.Fatal(err)
	}
	both := mustParse(t, "k2:"+testKey(2)+",k1:"+testKey(1))
	r := accounts(pool)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	changed, failed, err := r.Rotate(ctx, both)
	if err != nil || changed != 6 || failed != 0 {
		t.Fatalf("Rotate with a locked row = %d, %d, %v, want 6, 0", changed, failed, err)
	}
	if n := countWhere(t, pool, `starts_with(token, 'sc1.k1.')`); n != 1 {
		t.Fatalf("%d token values still use k1, want the locked one", n)
	}
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	changed, failed, err = r.Rotate(t.Context(), both)
	if err != nil || changed != 2 || failed != 0 {
		t.Fatalf("Rotate after the release = %d, %d, %v, want 2, 0", changed, failed, err)
	}
	if got := checkOpens(t, pool, both); !maps.Equal(got, map[string]int64{"k2": 8}) {
		t.Fatalf("key IDs = %v", got)
	}
}

func TestColumnsNoTenant(t *testing.T) {
	pool := testDB(t)
	exec(t, pool, `CREATE TABLE settings (id bigserial PRIMARY KEY, name text NOT NULL UNIQUE, secret text)`)
	old := mustParse(t, "k1:"+testKey(1))
	for _, name := range []string{"one", "two"} {
		v, err := old.Seal(Context{Table: "settings", Column: "secret", Row: name}, []byte("value-"+name))
		if err != nil {
			t.Fatal(err)
		}
		exec(t, pool, `INSERT INTO settings (name, secret) VALUES ($1, $2)`, name, v)
	}
	exec(t, pool, `INSERT INTO settings (name) VALUES ('three')`)
	r := &Columns{Owner: "settings", Pool: pool, Table: "settings", Sealed: []string{"secret"}, Row: "name"}
	both := mustParse(t, "k2:"+testKey(2)+",k1:"+testKey(1))
	changed, failed, err := r.Rotate(t.Context(), both)
	if err != nil || changed != 2 || failed != 0 {
		t.Fatalf("Rotate = %d, %d, %v, want 2, 0", changed, failed, err)
	}
	counts, err := r.Count(t.Context())
	if err != nil || !maps.Equal(counts, map[string]int64{"k2": 2}) {
		t.Fatalf("Count = %v, %v", counts, err)
	}
	var v string
	if err := pool.QueryRow(t.Context(), `SELECT secret FROM settings WHERE name = 'two'`).Scan(&v); err != nil {
		t.Fatal(err)
	}
	if got, err := both.Open(Context{Table: "settings", Column: "secret", Row: "two"}, v); err != nil || string(got) != "value-two" {
		t.Fatalf("Open = %q, %v", got, err)
	}
}

func TestColumnsRefusals(t *testing.T) {
	k := mustParse(t, "k1:"+testKey(1))
	pool := &pgxpool.Pool{}
	good := Columns{Owner: "x", Pool: pool, Table: "accounts", Sealed: []string{"token"}, Tenant: "tenant_id", Row: "id::text"}
	cases := map[string]func(c *Columns){
		"table":         func(c *Columns) { c.Table = "accounts; DROP TABLE users" },
		"qualified":     func(c *Columns) { c.Table = "public.accounts" },
		"sealed":        func(c *Columns) { c.Sealed = []string{"token", "Token"} },
		"no sealed":     func(c *Columns) { c.Sealed = nil },
		"same column":   func(c *Columns) { c.Sealed = []string{"token", "token"} },
		"tenant":        func(c *Columns) { c.Tenant = "tenant id" },
		"no row":        func(c *Columns) { c.Row = "" },
		"no pool":       func(c *Columns) { c.Pool = nil },
		"sealed tenant": func(c *Columns) { c.Sealed = []string{"tenant_id"} },
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			c := good
			c.Sealed = append([]string(nil), good.Sealed...)
			change(&c)
			_, err := c.Count(t.Context())
			hasTry(t, err)
			_, _, err = c.Rotate(t.Context(), k)
			hasTry(t, err)
		})
	}
	c := good
	_, _, err := c.Rotate(t.Context(), nil)
	if !errors.Is(err, ErrNoKeys) {
		t.Fatalf("Rotate with a nil keyring = %v, want ErrNoKeys", err)
	}
	if (&Columns{Table: "accounts"}).Name() != "accounts" {
		t.Fatal("Name with no Owner is not the table name")
	}
}

// A Columns value and a pointer to it are both a Rotator.
var (
	_ Rotator = Columns{}
	_ Rotator = (*Columns)(nil)
)
