package testkit

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// TenantSchemaOption changes the rules of AssertTenantSchema.
type TenantSchemaOption func(*tenantSchema)

type tenantSchema struct {
	shared map[string]bool
	skip   map[string]bool
	errs   []string
}

// SharedTables names the tables that have no tenant on purpose. A shared table
// must not have a column tenant_id. A name with no table is ignored.
func SharedTables(names ...string) TenantSchemaOption {
	return func(s *tenantSchema) {
		for _, name := range names {
			s.shared[name] = true
		}
	}
}

// SkipTablesOf skips each table that a migration of fsys creates (the kit
// migrations of the app). It reads the CREATE TABLE statements of each *.sql
// file of fsys, also in a subdirectory.
func SkipTablesOf(fsys fs.FS) TenantSchemaOption {
	return func(s *tenantSchema) {
		err := fs.WalkDir(fsys, ".", func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".sql") {
				return err
			}
			data, err := fs.ReadFile(fsys, path)
			if err != nil {
				return err
			}
			for _, m := range createTablePattern.FindAllStringSubmatch(string(data), -1) {
				s.skip[strings.ToLower(m[1])] = true
			}
			return nil
		})
		if err != nil {
			s.errs = append(s.errs, fmt.Sprintf("testkit: AssertTenantSchema: SkipTablesOf cannot read the migrations: %v\nTry: pass the FS of the package api/db/kit of the app", err))
		}
	}
}

// createTablePattern finds the table name of a CREATE TABLE statement.
var createTablePattern = regexp.MustCompile(`(?im)\bCREATE\s+(?:(?:GLOBAL|LOCAL)\s+)?(?:(?:TEMP|TEMPORARY|UNLOGGED)\s+)?TABLE\s+(?:IF\s+NOT\s+EXISTS\s+)?(?:"?public"?\.)?"?([A-Za-z_][A-Za-z0-9_]*)"?`)

// alwaysSkipped reports whether the assertion skips a table in each app: the
// tables of goose, the kit migration space, and River.
func alwaysSkipped(table string) bool {
	return table == "goose_db_version" || table == "spinup_kit_version" || strings.HasPrefix(table, "river_")
}

// AssertTenantSchema fails t when a table of the schema public breaks a rule of
// ADR 0043 section 8.4. It reads the catalog of the database behind pool, so it
// does not depend on the form of a migration statement. Each table that it does
// not skip must be a tenant table, or SharedTables must name it.
//
// A tenant table has a column tenant_id bigint NOT NULL with a foreign key to
// tenants(id), and a unique index or constraint on exactly (tenant_id, id). A
// foreign key from a tenant table to another tenant table holds tenant_id on
// both sides, such as FOREIGN KEY (project_id, tenant_id) REFERENCES projects
// (id, tenant_id). Each of these foreign keys must be validated: a key added
// NOT VALID fails until ALTER TABLE ... VALIDATE CONSTRAINT runs. A shared table
// has no column tenant_id.
//
// It always skips goose_db_version, spinup_kit_version, and each table with the
// prefix river_. Use SkipTablesOf for the kit tables of the app. Each failure
// names the table and the rule, and ends with a Try: line.
func AssertTenantSchema(t testing.TB, pool *pgxpool.Pool, opts ...TenantSchemaOption) {
	t.Helper()
	s := &tenantSchema{shared: map[string]bool{}, skip: map[string]bool{}}
	for _, opt := range opts {
		opt(s)
	}
	for _, e := range s.errs {
		t.Errorf("%s", e)
	}
	if len(s.errs) > 0 {
		return
	}
	cat, err := readCatalog(context.Background(), pool)
	if err != nil {
		t.Fatalf("testkit: AssertTenantSchema: read the catalog: %v\nTry: pass the pool of a test database, such as testkit.DBWithMigrations", err)
		return
	}
	tenantTables := map[string]bool{}
	var checked []string
	for _, table := range cat.tables {
		if alwaysSkipped(table) || s.skip[table] {
			continue
		}
		checked = append(checked, table)
		if !s.shared[table] {
			tenantTables[table] = true
		}
	}
	for _, table := range checked {
		for _, failure := range s.check(cat, table, tenantTables) {
			t.Errorf("testkit: AssertTenantSchema: %s", failure)
		}
	}
}

// check returns the failures of one table.
func (s *tenantSchema) check(cat *catalog, table string, tenantTables map[string]bool) []string {
	col, hasColumn := cat.tenantColumns[table]
	if s.shared[table] {
		if hasColumn {
			return []string{fmt.Sprintf("table %s: SharedTables names it, but it has a column tenant_id (a shared table has no tenant).\n"+
				"Try: remove %s from testkit.SharedTables and make it a tenant table, or drop its column tenant_id", table, table)}
		}
		return nil
	}
	if !hasColumn {
		return []string{fmt.Sprintf("table %s has no column tenant_id, so it is not a tenant table (ADR 0043 section 8.4).\n"+
			"Try: add the column with ALTER TABLE %s ADD COLUMN tenant_id bigint NOT NULL REFERENCES tenants(id) ON DELETE CASCADE, "+
			"or name the table in testkit.SharedTables when it has no tenant on purpose", table, table)}
	}
	var failures []string
	if col.typ != "bigint" {
		failures = append(failures, fmt.Sprintf("table %s: tenant_id has the type %s, not bigint.\n"+
			"Try: ALTER TABLE %s ALTER COLUMN tenant_id TYPE bigint", table, col.typ, table))
	}
	if !col.notNull {
		failures = append(failures, fmt.Sprintf("table %s: tenant_id can be null, so a row can have no tenant.\n"+
			"Try: ALTER TABLE %s ALTER COLUMN tenant_id SET NOT NULL", table, table))
	}
	fks := cat.foreignKeys[table]
	tenantKey := func(fk foreignKey) bool {
		return fk.target == "tenants" && slices.Equal(fk.columns, []string{"tenant_id"}) && slices.Equal(fk.targetColumns, []string{"id"})
	}
	switch {
	case !slices.ContainsFunc(fks, tenantKey):
		failures = append(failures, fmt.Sprintf("table %s: tenant_id has no foreign key to tenants(id).\n"+
			"Try: ALTER TABLE %s ADD FOREIGN KEY (tenant_id) REFERENCES tenants(id) ON DELETE CASCADE", table, table))
	case !slices.ContainsFunc(fks, func(fk foreignKey) bool { return tenantKey(fk) && fk.valid }):
		for _, fk := range fks {
			if tenantKey(fk) {
				failures = append(failures, notValidFailure(table, fk))
			}
		}
	}
	if !slices.ContainsFunc(cat.uniqueKeys[table], func(cols []string) bool { return slices.Equal(cols, []string{"tenant_id", "id"}) }) {
		failures = append(failures, fmt.Sprintf("table %s has no unique index or constraint on exactly (tenant_id, id), so no composite reference can point at it.\n"+
			"Try: CREATE UNIQUE INDEX %s_tenant_id_id_idx ON %s (tenant_id, id)", table, table, table))
	}
	for _, fk := range fks {
		if !tenantTables[fk.target] {
			continue
		}
		if compositeTenantKey(fk) {
			if !fk.valid {
				failures = append(failures, notValidFailure(table, fk))
			}
			continue
		}
		local, remote := strings.Join(fk.columns, ", "), strings.Join(fk.targetColumns, ", ")
		failures = append(failures, fmt.Sprintf("table %s: the foreign key %s references the tenant table %s without tenant_id, so a row can point into another tenant.\n"+
			"Try: use FOREIGN KEY (%s, tenant_id) REFERENCES %s (%s, tenant_id)", table, fk.name, fk.target, local, fk.target, remote))
	}
	return failures
}

// notValidFailure is the failure of a required foreign key that is NOT VALID.
// PostgreSQL checks such a key only for new rows, so a row that existed before
// it can break the tenant boundary.
func notValidFailure(table string, fk foreignKey) string {
	return fmt.Sprintf("table %s: the foreign key %s is NOT VALID, so PostgreSQL did not check the rows that existed before it, and such a row can break the tenant boundary.\n"+
		"Try: ALTER TABLE %s VALIDATE CONSTRAINT %s (correct the rows that break the key first)", table, fk.name, table, fk.name)
}

// compositeTenantKey reports whether fk pairs tenant_id with tenant_id.
func compositeTenantKey(fk foreignKey) bool {
	for i, col := range fk.columns {
		if col == "tenant_id" && i < len(fk.targetColumns) && fk.targetColumns[i] == "tenant_id" {
			return true
		}
	}
	return false
}

type tenantColumn struct {
	typ     string
	notNull bool
}

type foreignKey struct {
	name, target           string
	columns, targetColumns []string
	valid                  bool // false for a key added NOT VALID and not validated since
}

// catalog is the part of the schema public that the rules read.
type catalog struct {
	tables        []string
	tenantColumns map[string]tenantColumn
	uniqueKeys    map[string][][]string
	foreignKeys   map[string][]foreignKey
}

// The catalog queries. Each one reads the tables of the schema public that are
// not a partition. A unique key is a unique index with no predicate and no
// expression. A foreign key to a table in another schema has an empty target.
// convalidated is false for a foreign key added NOT VALID.
const (
	tablesSQL = `SELECT c.relname::text FROM pg_class AS c
		WHERE c.relnamespace = 'public'::regnamespace AND c.relkind IN ('r', 'p') AND NOT c.relispartition
		ORDER BY c.relname`
	tenantColumnsSQL = `SELECT c.relname::text, format_type(a.atttypid, a.atttypmod), a.attnotnull
		FROM pg_attribute AS a JOIN pg_class AS c ON c.oid = a.attrelid
		WHERE c.relnamespace = 'public'::regnamespace AND c.relkind IN ('r', 'p')
			AND a.attname = 'tenant_id' AND a.attnum > 0 AND NOT a.attisdropped`
	uniqueKeysSQL = `SELECT c.relname::text, ARRAY(
			SELECT a.attname::text FROM unnest(i.indkey) WITH ORDINALITY AS k(attnum, ord)
			JOIN pg_attribute AS a ON a.attrelid = i.indrelid AND a.attnum = k.attnum
			WHERE k.ord <= i.indnkeyatts ORDER BY k.ord)
		FROM pg_index AS i JOIN pg_class AS c ON c.oid = i.indrelid
		WHERE c.relnamespace = 'public'::regnamespace AND i.indisunique AND i.indpred IS NULL AND i.indexprs IS NULL`
	foreignKeysSQL = `SELECT c.relname::text, con.conname::text,
			CASE WHEN f.relnamespace = 'public'::regnamespace THEN f.relname::text ELSE '' END,
			ARRAY(SELECT a.attname::text FROM unnest(con.conkey) WITH ORDINALITY AS k(attnum, ord)
				JOIN pg_attribute AS a ON a.attrelid = con.conrelid AND a.attnum = k.attnum ORDER BY k.ord),
			ARRAY(SELECT a.attname::text FROM unnest(con.confkey) WITH ORDINALITY AS k(attnum, ord)
				JOIN pg_attribute AS a ON a.attrelid = con.confrelid AND a.attnum = k.attnum ORDER BY k.ord),
			con.convalidated
		FROM pg_constraint AS con
		JOIN pg_class AS c ON c.oid = con.conrelid
		JOIN pg_class AS f ON f.oid = con.confrelid
		WHERE con.contype = 'f' AND c.relnamespace = 'public'::regnamespace
		ORDER BY c.relname, con.conname`
)

func readCatalog(ctx context.Context, pool *pgxpool.Pool) (*catalog, error) {
	if pool == nil {
		return nil, errors.New("the pool is nil")
	}
	cat := &catalog{tenantColumns: map[string]tenantColumn{}, uniqueKeys: map[string][][]string{}, foreignKeys: map[string][]foreignKey{}}
	rows, err := pool.Query(ctx, tablesSQL)
	if err != nil {
		return nil, err
	}
	if cat.tables, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
		return nil, err
	}
	rows, err = pool.Query(ctx, tenantColumnsSQL)
	if err != nil {
		return nil, err
	}
	var table string
	var col tenantColumn
	if _, err := pgx.ForEachRow(rows, []any{&table, &col.typ, &col.notNull}, func() error {
		cat.tenantColumns[table] = col
		return nil
	}); err != nil {
		return nil, err
	}
	rows, err = pool.Query(ctx, uniqueKeysSQL)
	if err != nil {
		return nil, err
	}
	var cols []string
	if _, err := pgx.ForEachRow(rows, []any{&table, &cols}, func() error {
		cat.uniqueKeys[table] = append(cat.uniqueKeys[table], slices.Clone(cols))
		return nil
	}); err != nil {
		return nil, err
	}
	rows, err = pool.Query(ctx, foreignKeysSQL)
	if err != nil {
		return nil, err
	}
	var fk foreignKey
	if _, err := pgx.ForEachRow(rows, []any{&table, &fk.name, &fk.target, &fk.columns, &fk.targetColumns, &fk.valid}, func() error {
		cat.foreignKeys[table] = append(cat.foreignKeys[table], foreignKey{name: fk.name, target: fk.target,
			columns: slices.Clone(fk.columns), targetColumns: slices.Clone(fk.targetColumns), valid: fk.valid})
		return nil
	}); err != nil {
		return nil, err
	}
	return cat, nil
}
