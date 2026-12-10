package resource

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/stopyellingatme/spinup/internal/db/ops"
	"github.com/stopyellingatme/spinup/internal/gen/fields"
	"github.com/stopyellingatme/spinup/internal/tenancy"
)

// sqlType returns the column type and constraints of f, without the name.
// A ref column of a tenant reference gets no inline foreign key, because a
// composite key on the table checks it.
func sqlType(f fields.Field, tenantChecked bool) string {
	var b strings.Builder
	if f.Type.Ref != "" {
		b.WriteString("bigint")
	} else {
		b.WriteString(f.Type.SQL)
	}
	if !f.Nullable {
		b.WriteString(" NOT NULL")
	}
	if f.Type.Ref != "" && !tenantChecked {
		parent, _ := fields.ParseName(f.Type.Ref)
		fmt.Fprintf(&b, " REFERENCES %s (id)", parent.Table())
	}
	if len(f.Type.Enum) > 0 {
		fmt.Fprintf(&b, " CHECK (%s IN (%s))", f.Column(), sqlList(f.Type.Enum))
	}
	return b.String()
}

func sqlList(values []string) string {
	quoted := make([]string, len(values))
	for i, v := range values {
		quoted[i] = "'" + v + "'"
	}
	return strings.Join(quoted, ", ")
}

// migrationSQL renders the goose migration that creates the table of spec.
// A tenant table gets the tenant key: a unique index on (tenant_id, id). The
// tenant references of later resources use it (ADR 0043 section 5.2).
func migrationSQL(spec Spec) []byte {
	table := spec.Name.Table()
	var b strings.Builder
	b.WriteString("-- +goose Up\n")
	lines := []string{"id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY"}
	if spec.Owned {
		lines = append(lines,
			"tenant_id bigint NOT NULL REFERENCES tenants(id) ON DELETE CASCADE",
			"user_id bigint NOT NULL REFERENCES users(id) ON DELETE CASCADE")
	}
	for _, f := range spec.Fields {
		_, checked := spec.tenantRefFor(f.Column())
		lines = append(lines, f.Column()+" "+sqlType(f, checked))
	}
	lines = append(lines, "created_at timestamptz NOT NULL DEFAULT now()", "updated_at timestamptz NOT NULL DEFAULT now()")
	for _, r := range spec.tenantRefs {
		if !r.Self {
			lines = append(lines, fmt.Sprintf("CONSTRAINT %s FOREIGN KEY (%s, tenant_id) REFERENCES %s (id, tenant_id)", r.constraint(table), r.Column, r.Table))
		}
	}
	fmt.Fprintf(&b, "CREATE TABLE %s (\n    %s\n);\n", table, strings.Join(lines, ",\n    "))
	if spec.Owned {
		fmt.Fprintf(&b, "CREATE UNIQUE INDEX %s_tenant_id_id_idx ON %s (tenant_id, id);\n", table, table)
		fmt.Fprintf(&b, "CREATE INDEX %s_user_id_idx ON %s (user_id);\n", table, table)
	}
	for _, f := range spec.Fields {
		if f.Type.Ref != "" {
			fmt.Fprintf(&b, "CREATE INDEX %s_%s_idx ON %s (%s);\n", table, f.Column(), table, f.Column())
		}
	}
	for _, r := range spec.tenantRefs {
		// A reference to the table itself needs the tenant key above.
		if r.Self {
			fmt.Fprintf(&b, "ALTER TABLE %s ADD CONSTRAINT %s FOREIGN KEY (%s, tenant_id) REFERENCES %s (id, tenant_id);\n", table, r.constraint(table), r.Column, table)
		}
	}
	if spec.Audit.On {
		up, _ := resourceAuditTriggers(spec)
		b.WriteString(up)
	}
	b.WriteString("\n-- +goose Down\n")
	if spec.Audit.On {
		_, down := resourceAuditTriggers(spec)
		b.WriteString(down)
	}
	fmt.Fprintf(&b, "DROP TABLE %s;\n", table)
	return []byte(b.String())
}

// queriesSQL renders the sqlc queries of spec. The list query also returns
// the total count of the filtered rows. An uncorrelated subquery computes it
// once, from the index, and the page itself still stops after the limit.
// The count query serves an empty page, which has no row to carry the total.
func queriesSQL(spec Spec) []byte {
	if spec.Owned {
		return tenantQueriesSQL(spec)
	}
	table := spec.Name.Table()
	columns := []string{"id"}
	var writable, placeholders, sets []string
	for i, f := range spec.Fields {
		columns = append(columns, f.Column())
		writable = append(writable, f.Column())
		placeholders = append(placeholders, fmt.Sprintf("$%d", i+1))
		sets = append(sets, fmt.Sprintf("%s = $%d", f.Column(), i+2))
	}
	columns = append(columns, "created_at", "updated_at")
	all := strings.Join(schemaOrder(columns, spec.columnOrder), ", ")
	singular, plural := spec.Name.Pascal(), spec.Name.PluralPascal()
	var b strings.Builder
	queriesHeader(&b, table)
	fmt.Fprintf(&b, "-- name: List%s :many\n", plural)
	fmt.Fprintf(&b, "SELECT sqlc.embed(%s), (SELECT count(*) FROM %s AS counted)::bigint AS total\nFROM %s\nORDER BY id\nLIMIT sqlc.arg(row_limit) OFFSET sqlc.arg(row_offset);\n\n", table, table, table)
	fmt.Fprintf(&b, "-- name: Count%s :one\n", plural)
	fmt.Fprintf(&b, "SELECT count(*) FROM %s;\n\n", table)
	fmt.Fprintf(&b, "-- name: Get%s :one\n", singular)
	fmt.Fprintf(&b, "SELECT %s\nFROM %s\nWHERE id = $1;\n\n", all, table)
	// Each write of a shared table carries the operator annotation of the
	// tenant-filter check (ADR 0043 sections 5.7 and 8.3).
	annotation := ""
	if spec.Shared {
		annotation = sharedWriteAnnotation + "\n"
	}
	fmt.Fprintf(&b, "-- name: Create%s :one\n%s", singular, annotation)
	fmt.Fprintf(&b, "INSERT INTO %s (%s)\nVALUES (%s)\nRETURNING %s;\n\n", table, strings.Join(writable, ", "), strings.Join(placeholders, ", "), all)
	fmt.Fprintf(&b, "-- name: Update%s :one\n%s", singular, annotation)
	fmt.Fprintf(&b, "UPDATE %s\nSET %s, updated_at = now()\nWHERE id = $1\nRETURNING %s;\n\n", table, strings.Join(sets, ", "), all)
	fmt.Fprintf(&b, "-- name: Delete%s :execrows\n%s", singular, annotation)
	fmt.Fprintf(&b, "DELETE FROM %s\nWHERE id = $1;\n", table)
	return []byte(b.String())
}

// schemaOrder returns columns in the order of the migrated table, when order holds exactly
// the same columns. A table that codemod 0009_tenancy moved has tenant_id last (ADR 0043
// section 15.5). sqlc returns the model of the table only when a column list follows the
// order of the table. In each other case, and for a new table, it returns columns as they
// are, so the output for a new app does not change.
func schemaOrder(columns, order []string) []string {
	if len(order) != len(columns) {
		return columns
	}
	for _, c := range columns {
		if !slices.Contains(order, c) {
			return columns
		}
	}
	return slices.Clone(order)
}

// sharedWriteAnnotation marks each write statement of a shared resource.
const sharedWriteAnnotation = "-- spinup:tenant-scope operator: shared table, written by operators only"

// queriesHeader writes the comment at the top of a query file.
func queriesHeader(b *strings.Builder, table string) {
	fmt.Fprintf(b, "-- Queries for the %s table. sqlc turns them into Go code in api/internal/store.\n", table)
	b.WriteString("-- Run `spinup db sqlc` after you change this file or a migration.\n\n")
}

// tenantQueriesSQL renders the queries of a tenant resource (ADR 0043
// section 5.5). Each statement filters on tenant_id. The insert writes
// tenant_id and the maker column user_id. No statement filters on user_id,
// and no update changes it.
func tenantQueriesSQL(spec Spec) []byte {
	table := spec.Name.Table()
	n := len(spec.Fields)
	columns := []string{"id", "tenant_id", "user_id"}
	var writable, placeholders, sets []string
	for i, f := range spec.Fields {
		columns = append(columns, f.Column())
		writable = append(writable, f.Column())
		placeholders = append(placeholders, fmt.Sprintf("$%d", i+1))
		sets = append(sets, fmt.Sprintf("%s = $%d", f.Column(), i+2))
	}
	writable = append(writable, "tenant_id", "user_id")
	placeholders = append(placeholders, fmt.Sprintf("$%d", n+1), fmt.Sprintf("$%d", n+2))
	columns = append(columns, "created_at", "updated_at")
	all := strings.Join(schemaOrder(columns, spec.columnOrder), ", ")
	singular, plural := spec.Name.Pascal(), spec.Name.PluralPascal()
	var b strings.Builder
	queriesHeader(&b, table)
	fmt.Fprintf(&b, "-- name: List%s :many\n", plural)
	fmt.Fprintf(&b, "SELECT sqlc.embed(%s), (SELECT count(*) FROM %s AS counted WHERE counted.tenant_id = sqlc.arg(tenant_id))::bigint AS total\nFROM %s\nWHERE tenant_id = sqlc.arg(tenant_id)\nORDER BY id\nLIMIT sqlc.arg(row_limit) OFFSET sqlc.arg(row_offset);\n\n", table, table, table)
	fmt.Fprintf(&b, "-- name: Count%s :one\n", plural)
	fmt.Fprintf(&b, "SELECT count(*) FROM %s WHERE tenant_id = $1;\n\n", table)
	fmt.Fprintf(&b, "-- name: Get%s :one\n", singular)
	fmt.Fprintf(&b, "SELECT %s FROM %s\nWHERE id = $1 AND tenant_id = $2;\n\n", all, table)
	fmt.Fprintf(&b, "-- name: Create%s :one\n", singular)
	fmt.Fprintf(&b, "INSERT INTO %s (%s) VALUES (%s)\nRETURNING %s;\n\n", table, strings.Join(writable, ", "), strings.Join(placeholders, ", "), all)
	fmt.Fprintf(&b, "-- name: Update%s :one\n", singular)
	fmt.Fprintf(&b, "UPDATE %s SET %s, updated_at = now()\nWHERE id = $1 AND tenant_id = $%d\nRETURNING %s;\n\n", table, strings.Join(sets, ", "), n+2, all)
	fmt.Fprintf(&b, "-- name: Delete%s :execrows\n", singular)
	fmt.Fprintf(&b, "DELETE FROM %s WHERE id = $1 AND tenant_id = $2;\n", table)
	return []byte(b.String())
}

// migrationsDir returns the absolute migrations directory of root.
func migrationsDir(root string) string {
	return filepath.Join(root, filepath.FromSlash(ops.MigrationsDir))
}

// tableDef is a table after each migration of an app (schema.go).
type tableDef struct {
	// File is the name of the migration file that creates the table.
	File string
	// Kit reports whether that file belongs to the kit space.
	Kit bool
	// Body is the column and constraint definitions of the table, one
	// for each line, in the form of the text between the parentheses of a
	// CREATE TABLE statement. A definition that ALTER TABLE adds comes last.
	Body string

	defs         []string
	keys         []uniqueKey
	auditTrigger string
	auditArgs    []string
}

// migrationPaths lists SQL files in kit order, then app order. Each directory is in the
// order of goose: by the numeric prefix of the file name. Missing directories are empty.
func migrationPaths(root string) ([]string, error) {
	var paths []string
	for _, dir := range []string{"api/db/kit", ops.MigrationsDir} {
		entries, err := os.ReadDir(filepath.Join(root, dir))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("read %s: %w\nTry: check the directory permissions", dir, err)
		}
		var names []string
		for _, entry := range entries {
			if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".sql") {
				names = append(names, entry.Name())
			}
		}
		slices.SortFunc(names, tenancy.CompareMigrationNames)
		for _, name := range names {
			paths = append(paths, filepath.Join(dir, name))
		}
	}
	return paths, nil
}

var gooseDown = regexp.MustCompile(`(?m)^--\s*\+goose\s+Down\b`)

// upSection returns the text before the goose Down annotation, without
// line comments.
func upSection(sql string) string {
	if loc := gooseDown.FindStringIndex(sql); loc != nil {
		sql = sql[:loc[0]]
	}
	sql = regexp.MustCompile(`(?s)/\*.*?\*/`).ReplaceAllString(sql, "")
	lines := strings.Split(sql, "\n")
	for i, line := range lines {
		if j := strings.Index(line, "--"); j >= 0 && !strings.Contains(line[:j], "'") {
			lines[i] = line[:j]
		}
	}
	return strings.Join(lines, "\n")
}

// parenBody returns the text up to the parenthesis that closes an open one.
func parenBody(s string) string {
	depth, quoted := 1, false
	for i, r := range s {
		switch {
		case r == '\'':
			quoted = !quoted
		case quoted:
		case r == '(':
			depth++
		case r == ')':
			depth--
			if depth == 0 {
				return s[:i]
			}
		}
	}
	return s
}

// splitTopLevel splits a column list at the commas outside parentheses and
// quotes.
func splitTopLevel(s string) []string {
	var parts []string
	depth, quoted, start := 0, false, 0
	for i, r := range s {
		switch {
		case r == '\'':
			quoted = !quoted
		case quoted:
		case r == '(':
			depth++
		case r == ')':
			depth--
		case r == ',' && depth == 0:
			parts = append(parts, s[start:i])
			start = i + 1
		}
	}
	return append(parts, s[start:])
}

var (
	referencesRE = regexp.MustCompile(`(?i)\bREFERENCES\s+(?:"?public"?\.)?"?(\w+)"?`)
	checkInRE    = regexp.MustCompile(`(?i)\bCHECK\s*\(\s*"?\w+"?\s+IN\s*\(\s*'([^']*)'`)
	// foreignKeyRE matches a table constraint FOREIGN KEY (a, ...) REFERENCES t.
	// The first column is the reference, such as project_id of an owner key.
	foreignKeyRE = regexp.MustCompile(`(?i)\bFOREIGN\s+KEY\s*\(\s*"?(\w+)"?[^)]*\)\s*REFERENCES\s+(?:"?public"?\.)?"?(\w+)"?`)
)

// requiredColumn is a column that an INSERT must set: NOT NULL, without a
// default, and not an identity.
type requiredColumn struct {
	Name string
	// Value is an SQL literal that suits the column type, or "" for a type
	// that has no sample value.
	Value string
	// Ref is the table that the column references, if any.
	Ref string
}

// tableColumn is a column of a CREATE TABLE body.
type tableColumn struct {
	requiredColumn
	// Type is the first word of the column type in lower case, such as text.
	Type string
	// Enum is the first value of a CHECK (column IN (...)) list, if any.
	Enum string
	// Required reports that an INSERT must set the column.
	Required bool
}

// arg returns the argument kind of a column that a test sets per row:
// "tenant" for the tenant column and "user" for the maker column.
func (c requiredColumn) arg() string {
	switch {
	case c.Name == "tenant_id" && c.Ref == "tenants":
		return "tenant"
	case c.Name == "user_id" && c.Ref == "users":
		return "user"
	}
	return ""
}

// requiredColumns returns the columns of a CREATE TABLE body that an INSERT
// must set.
func requiredColumns(body string) []requiredColumn {
	var cols []requiredColumn
	for _, col := range tableColumns(body) {
		if col.Required {
			cols = append(cols, col.requiredColumn)
		}
	}
	return cols
}

// tableColumns returns the columns of a CREATE TABLE body, without the table
// constraints. A column that a composite foreign key of the body names first
// references the table of that key.
func tableColumns(body string) []tableColumn {
	defs := splitTopLevel(body)
	tableRefs := map[string]string{}
	for _, def := range defs {
		if m := foreignKeyRE.FindStringSubmatch(def); m != nil {
			if _, ok := tableRefs[m[1]]; !ok {
				tableRefs[m[1]] = m[2]
			}
		}
	}
	var cols []tableColumn
	for _, def := range defs {
		words := strings.Fields(def)
		if len(words) < 2 {
			continue
		}
		switch strings.ToLower(words[0]) {
		case "constraint", "primary", "unique", "check", "foreign", "exclude", "like":
			continue
		}
		upper := strings.ToUpper(def)
		col := tableColumn{requiredColumn: requiredColumn{Name: strings.Trim(words[0], `"`)}, Type: strings.ToLower(words[1])}
		col.Required = (strings.Contains(upper, "NOT NULL") || strings.Contains(upper, "PRIMARY KEY")) &&
			!strings.Contains(upper, "DEFAULT") && !strings.Contains(upper, "GENERATED") && !strings.Contains(upper, "SERIAL")
		if m := checkInRE.FindStringSubmatch(def); m != nil {
			col.Enum = m[1]
		}
		if m := referencesRE.FindStringSubmatch(def); m != nil {
			col.Ref = m[1]
		} else if ref, ok := tableRefs[col.Name]; ok {
			col.Ref = ref
		} else if col.Enum != "" {
			col.Value = "'" + col.Enum + "'"
		} else {
			col.Value = sampleSQL(col.Type)
		}
		cols = append(cols, col)
	}
	return cols
}

// sampleSQL returns a sample literal for a column type, or "".
func sampleSQL(typ string) string {
	typ = strings.TrimRight(strings.SplitN(typ, "(", 2)[0], "[]")
	switch typ {
	case "text", "varchar", "character", "char", "citext", "name":
		return "'sample'"
	case "integer", "int", "int2", "int4", "int8", "smallint", "bigint", "double", "real", "float4", "float8", "numeric", "decimal":
		return "1"
	case "boolean", "bool":
		return "true"
	case "timestamptz", "timestamp":
		return "'2026-01-02T03:04:05Z'"
	case "date":
		return "'2026-01-02'"
	case "uuid":
		return "'00000000-0000-4000-8000-000000000001'"
	case "jsonb", "json":
		return "'{}'"
	}
	return ""
}

// parentInsert is one INSERT statement that a test runs before it creates a
// row with references.
type parentInsert struct {
	Table string
	SQL   string
	// Args are the arguments of SQL in order: "tenant" for the tenant of the
	// row and "user" for its maker.
	Args []string
}

// Tenant reports whether the row of p belongs to a tenant.
func (p parentInsert) Tenant() bool { return slices.Contains(p.Args, "tenant") }

// parentInserts returns the INSERT statements that create one row in each
// table that the ref fields of spec need, dependencies first.
func parentInserts(root string, spec Spec) ([]parentInsert, error) {
	var tables []string
	for _, f := range spec.Fields {
		if f.Type.Ref == "" {
			continue
		}
		parent, _ := fields.ParseName(f.Type.Ref)
		tables = append(tables, parent.Table())
	}
	return insertChain(root, spec.Name.Table(), tables)
}

// insertChain returns the INSERT statements that create one row in each of
// tables, and first in each table that their required columns reference. A
// table whose migration it cannot read gets an INSERT with default values.
// The tenant column of a tenant table and the maker column take arguments,
// so that a test can give all rows of one chain to the same tenant, as the
// tenant keys require. The table self gets no row.
func insertChain(root, self string, tables []string) ([]parentInsert, error) {
	var out []parentInsert
	done := map[string]bool{self: true}
	var visit func(table string, depth int) error
	visit = func(table string, depth int) error {
		if done[table] {
			return nil
		}
		done[table] = true
		def, ok, err := findTable(root, table)
		if err != nil {
			return err
		}
		var cols []requiredColumn
		if ok {
			cols = requiredColumns(def.Body)
		}
		for _, col := range cols {
			if col.Ref != "" && col.arg() == "" && depth < 5 {
				if err := visit(col.Ref, depth+1); err != nil {
					return err
				}
			}
		}
		p := parentInsert{Table: table}
		p.SQL = insertSQL(table, cols, func(col requiredColumn) string {
			if col.Ref == "" {
				return col.Value
			}
			if arg := col.arg(); arg != "" {
				p.Args = append(p.Args, arg)
				return fmt.Sprintf("$%d", len(p.Args))
			}
			return fmt.Sprintf("(SELECT max(id) FROM %s)", col.Ref)
		})
		out = append(out, p)
		return nil
	}
	for _, table := range tables {
		if err := visit(table, 0); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// insertSQL returns an INSERT statement for table that sets each column of
// cols to its value. A column with the value "" stays out.
func insertSQL(table string, cols []requiredColumn, value func(requiredColumn) string) string {
	var names, values []string
	for _, col := range cols {
		v := value(col)
		if v == "" {
			continue
		}
		names = append(names, col.Name)
		values = append(values, v)
	}
	if len(names) == 0 {
		return fmt.Sprintf("INSERT INTO %s DEFAULT VALUES", table)
	}
	return fmt.Sprintf("INSERT INTO %s (%s) VALUES (%s)", table, strings.Join(names, ", "), strings.Join(values, ", "))
}
