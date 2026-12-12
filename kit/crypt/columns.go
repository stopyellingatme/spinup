package crypt

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// batchSize is the number of rows in one transaction of Columns.Rotate.
const batchSize = 100

// Rotator seals the values of one owner again. The owner is a kit module or the app.
type Rotator interface {
	// Name names the owner in the output, for example "connect".
	Name() string
	// Count returns the number of sealed values for each key ID.
	Count(ctx context.Context) (map[string]int64, error)
	// Rotate seals each value that does not use the primary key again. It returns the number of values
	// that it changed and the number of values that did not open.
	Rotate(ctx context.Context, k *Keyring) (changed, failed int64, err error)
}

// Columns is a Rotator for the sealed columns of one table with a bigint primary key "id".
// A Columns value and a pointer to it are both a Rotator.
type Columns struct {
	Owner string
	Pool  *pgxpool.Pool
	// Table and each name of Sealed match the pattern of ADR 0048 section 4.2.
	Table  string
	Sealed []string
	// Tenant is the tenant column. Empty means a table with no tenant.
	Tenant string
	// Row is an SQL expression over the row that gives Context.Row, for example "id::text".
	// It is code of the program. It is never input.
	Row string
}

// Name returns Owner, or the table name when Owner is empty.
func (c Columns) Name() string {
	if c.Owner != "" {
		return c.Owner
	}
	return c.Table
}

// check refuses a Columns with a name outside the pattern. The error never holds a name that it refuses.
func (c Columns) check() error {
	var why string
	switch {
	case c.Pool == nil:
		why = "the pool is nil"
	case !namePattern.MatchString(c.Table):
		why = "the table name must match " + namePattern.String()
	case c.Tenant != "" && !namePattern.MatchString(c.Tenant):
		why = "the tenant column must match " + namePattern.String()
	case len(c.Sealed) == 0:
		why = "it names no sealed column"
	case strings.TrimSpace(c.Row) == "":
		why = "the Row expression is empty"
	}
	for i, col := range c.Sealed {
		if why != "" {
			break
		}
		switch {
		case !namePattern.MatchString(col):
			why = fmt.Sprintf("sealed column %d must match %s", i+1, namePattern.String())
		case col == c.Tenant:
			why = fmt.Sprintf("sealed column %d is the tenant column", i+1)
		}
		for j := range i {
			if why == "" && c.Sealed[j] == col {
				why = fmt.Sprintf("sealed column %d is sealed column %d again", i+1, j+1)
			}
		}
	}
	if why == "" {
		return nil
	}
	return fmt.Errorf("crypt: the rotator %s is not valid: %s.\nTry: correct the crypt.Columns value in the code that mounts the crypt command", c.Name(), why)
}

func ident(name string) string { return pgx.Identifier{name}.Sanitize() }

// Count returns the number of values for each key ID, over each sealed column. A NULL is not counted.
// A value that does not have the form of a sealed value counts under the empty ID.
func (c Columns) Count(ctx context.Context) (map[string]int64, error) {
	if err := c.check(); err != nil {
		return nil, err
	}
	out := map[string]int64{}
	for _, name := range c.Sealed {
		col := ident(name)
		sql := `SELECT CASE WHEN ` + col + ` ~ '^sc1[.][a-z0-9]{1,16}[.][^.]+$' THEN split_part(` + col + `, '.', 2) ELSE '' END AS id, count(*)
FROM ` + ident(c.Table) + ` WHERE ` + col + ` IS NOT NULL GROUP BY 1`
		rows, err := c.Pool.Query(ctx, sql)
		if err != nil {
			return nil, c.dbError("count", []string{name}, err)
		}
		for rows.Next() {
			var id string
			var n int64
			if err := rows.Scan(&id, &n); err != nil {
				rows.Close()
				return nil, c.dbError("count", []string{name}, err)
			}
			out[id] += n
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, c.dbError("count", []string{name}, err)
		}
	}
	return out, nil
}

// dbError names the table, the columns, and the SQLSTATE of a database error. It never
// holds the text of the database, because that text can hold a value of the row
// (ADR 0048 section 9.1). It keeps no cause, apart from a context error.
func (c Columns) dbError(action string, cols []string, err error) error {
	noun := "column"
	if len(cols) > 1 {
		noun = "columns"
	}
	place := fmt.Sprintf("%s, %s %s", c.Table, noun, strings.Join(cols, ", "))
	var pg *pgconn.PgError
	switch {
	case errors.As(err, &pg):
		return fmt.Errorf("crypt: cannot %s the values of %s: the database answered with SQLSTATE %s.\nTry: check DATABASE_URL, the table, the columns, and the Row expression of the rotator, then run the command again", action, place, pg.Code)
	case errors.Is(err, context.Canceled):
		return fmt.Errorf("crypt: cannot %s the values of %s: %w.\nTry: run the command again", action, place, context.Canceled)
	case errors.Is(err, context.DeadlineExceeded):
		return fmt.Errorf("crypt: cannot %s the values of %s: %w.\nTry: run the command again with more time", action, place, context.DeadlineExceeded)
	}
	return fmt.Errorf("crypt: cannot %s the values of %s: the database call failed (%T).\nTry: check DATABASE_URL and that the table exists, then run the command again", action, place, err)
}

// Rotate seals each value that does not use the primary key again, in batches of 100
// rows. Each batch is one transaction that locks its rows with FOR UPDATE SKIP LOCKED.
// A row that another transaction holds is skipped, and a later run rotates it.
// A value that does not open is not changed. It counts as failed.
func (c Columns) Rotate(ctx context.Context, k *Keyring) (changed, failed int64, err error) {
	if k.state() == nil {
		return 0, 0, noKeys()
	}
	if err := c.check(); err != nil {
		return 0, 0, err
	}
	prefix := version + "." + k.Primary() + "."
	tenant := "0::bigint"
	if c.Tenant != "" {
		tenant = "COALESCE(" + ident(c.Tenant) + ", 0)::bigint"
	}
	cols := make([]string, len(c.Sealed))
	stale := make([]string, len(c.Sealed))
	for i, name := range c.Sealed {
		cols[i] = ident(name)
		stale[i] = "(" + cols[i] + " IS NOT NULL AND NOT starts_with(" + cols[i] + ", $1))"
	}
	// The first batch has no lower bound, so a row with the ID 0 or a negative ID rotates too.
	query := func(bound string) string {
		return `SELECT id, ` + tenant + `, (` + c.Row + `)::text, ` + strings.Join(cols, ", ") + `
FROM ` + ident(c.Table) + ` WHERE ` + bound + `(` + strings.Join(stale, " OR ") + `)
ORDER BY id LIMIT ` + fmt.Sprint(batchSize) + ` FOR UPDATE SKIP LOCKED`
	}
	first, next := query(""), query("id > $2 AND ")
	args := []any{prefix}
	sql := first
	for {
		n, last, ch, fl, err := c.batch(ctx, k, sql, args, prefix)
		changed += ch
		failed += fl
		if err != nil {
			return changed, failed, c.dbError("rotate", c.Sealed, err)
		}
		if n < batchSize {
			return changed, failed, nil
		}
		sql, args = next, []any{prefix, last}
	}
}

type staleRow struct {
	id     int64
	tenant int64
	row    *string
	values []*string
}

// batch rotates one batch in one transaction. It returns the number of rows, the last row ID,
// and the counts. A failed commit counts no change.
func (c Columns) batch(ctx context.Context, k *Keyring, sql string, args []any, prefix string) (n int, last, changed, failed int64, err error) {
	tx, err := c.Pool.Begin(ctx)
	if err != nil {
		return 0, 0, 0, 0, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		return 0, 0, 0, 0, err
	}
	var list []staleRow
	for rows.Next() {
		r := staleRow{values: make([]*string, len(c.Sealed))}
		dest := []any{&r.id, &r.tenant, &r.row}
		for i := range r.values {
			dest = append(dest, &r.values[i])
		}
		if err := rows.Scan(dest...); err != nil {
			rows.Close()
			return 0, 0, 0, 0, err
		}
		list = append(list, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, 0, 0, 0, err
	}
	for _, r := range list {
		var sets []string
		var vals []any
		for i, v := range r.values {
			if v == nil || strings.HasPrefix(*v, prefix) {
				continue
			}
			place := Context{Table: c.Table, Column: c.Sealed[i], TenantID: r.tenant}
			if r.row != nil {
				place.Row = *r.row
			}
			out, ch, err := k.Reseal(place, *v)
			if err != nil {
				failed++
				report(ctx, "%s row %d, column %s: %s", c.Table, r.id, c.Sealed[i], failure(err, *v))
				continue
			}
			if ch {
				vals = append(vals, out)
				sets = append(sets, fmt.Sprintf("%s = $%d", ident(c.Sealed[i]), len(vals)))
			}
		}
		if len(sets) == 0 {
			continue
		}
		vals = append(vals, r.id)
		if _, err := tx.Exec(ctx, `UPDATE `+ident(c.Table)+` SET `+strings.Join(sets, ", ")+fmt.Sprintf(` WHERE id = $%d`, len(vals)), vals...); err != nil {
			return 0, 0, 0, failed, err
		}
		changed += int64(len(sets))
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, 0, 0, failed, err
	}
	if len(list) > 0 {
		last = list[len(list)-1].id
	}
	return len(list), last, changed, failed, nil
}

// failure names the cause of a value that does not open. It never holds the value.
func failure(err error, sealed string) string {
	if errors.Is(err, ErrUnknownKey) {
		if id, idErr := KeyID(sealed); idErr == nil {
			return "the key " + id + " is not in DATA_KEYS"
		}
	}
	if errors.Is(err, ErrOpen) {
		return "the value does not open"
	}
	return "the row does not give a valid Context"
}

type reportKey struct{}

// withReport sends the lines of report to w. The command crypt uses it to print
// the place of each value that does not open.
func withReport(ctx context.Context, w io.Writer) context.Context {
	return context.WithValue(ctx, reportKey{}, w)
}

// report writes one line to the writer of withReport. It does nothing with no writer.
func report(ctx context.Context, format string, args ...any) {
	if w, ok := ctx.Value(reportKey{}).(io.Writer); ok {
		_, _ = fmt.Fprintf(w, format+"\n", args...)
	}
}
