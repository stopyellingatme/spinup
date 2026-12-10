package resource

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// The schema reader applies the Up section of each migration of an app, in
// the order that goose runs them, to one table. It reads the statements that
// the generator, the kit, and codemod 0009_tenancy write: CREATE TABLE, ALTER
// TABLE, CREATE UNIQUE INDEX, DROP INDEX, and the audit triggers. So a parent
// that a later migration moves to tenants has the tenant key of the move
// (ADR 0043 section 5.3), and a key that a later migration drops is gone.

// uniqueKey is a unique constraint or a unique index of a table.
type uniqueKey struct {
	// Name is the name of the constraint or the index.
	Name string
	// Columns are the columns of the key, in their order.
	Columns []string
}

var (
	createTableRE   = regexp.MustCompile(`(?is)^CREATE\s+(?:UNLOGGED\s+)?TABLE\s+(?:IF\s+NOT\s+EXISTS\s+)?(?:"?public"?\.)?"?(\w+)"?\s*\(`)
	alterTableRE    = regexp.MustCompile(`(?is)^ALTER\s+TABLE\s+(?:IF\s+EXISTS\s+)?(?:ONLY\s+)?(?:"?public"?\.)?"?(\w+)"?\s+(.*)$`)
	uniqueIndexRE   = regexp.MustCompile(`(?is)^CREATE\s+UNIQUE\s+INDEX\s+(?:CONCURRENTLY\s+)?(?:IF\s+NOT\s+EXISTS\s+)?(?:"?(\w+)"?\s+)?ON\s+(?:ONLY\s+)?(?:"?public"?\.)?"?(\w+)"?\s*(?:USING\s+\w+\s*)?\(([^)]*)\)(.*)$`)
	dropIndexRE     = regexp.MustCompile(`(?is)^DROP\s+INDEX\s+(?:CONCURRENTLY\s+)?(?:IF\s+EXISTS\s+)?(.*)$`)
	auditTriggerRE  = regexp.MustCompile(`(?is)^CREATE\s+(?:OR\s+REPLACE\s+)?TRIGGER\s+"?(\w+)"?\s.*?\bON\s+(?:"?public"?\.)?"?(\w+)"?\s.*?\bEXECUTE\s+(?:FUNCTION|PROCEDURE)\s+(?:public\.)?audit_row_change\s*\((.*)\)\s*$`)
	dropTriggerRE   = regexp.MustCompile(`(?is)^DROP\s+TRIGGER\s+(?:IF\s+EXISTS\s+)?"?(\w+)"?\s+ON\s+(?:"?public"?\.)?"?(\w+)"?`)
	inlineUniqueRE  = regexp.MustCompile(`(?is)(?:\bCONSTRAINT\s+"?(\w+)"?\s+)?\bUNIQUE\s*\(([^)]*)\)`)
	inlineRefRE     = regexp.MustCompile(`(?is)\s+REFERENCES\s+(?:"?public"?\.)?"?\w+"?\s*(?:\([^)]*\))?(?:\s+ON\s+(?:DELETE|UPDATE)\s+(?:CASCADE|RESTRICT|SET\s+NULL|SET\s+DEFAULT|NO\s+ACTION))*`)
	defaultClauseRE = regexp.MustCompile(`(?is)\s+DEFAULT\s+(?:'[^']*'|[\w.]+(?:\([^)]*\))?)`)
	notNullRE       = regexp.MustCompile(`(?i)\s+NOT\s+NULL\b`)
	dollarTagRE     = regexp.MustCompile(`^\$(?:[A-Za-z_][A-Za-z0-9_]*)?\$`)
	dropTableRE     = regexp.MustCompile(`(?is)^DROP\s+TABLE\s+(?:IF\s+EXISTS\s+)?([^;]*?)(?:\s+(?:CASCADE|RESTRICT))?\s*$`)
	whereRE         = regexp.MustCompile(`(?i)\bWHERE\b`)
	ifNotExistsRE   = regexp.MustCompile(`(?i)^IF\s+NOT\s+EXISTS\s+`)
	uniqueColumnRE  = regexp.MustCompile(`(?i)\bUNIQUE\b\s*(?:$|[^(\s])`)
	parenListRE     = regexp.MustCompile(`\(([^)]*)\)`)
	sqlStringRE     = regexp.MustCompile(`'((?:[^']|'')*)'`)
	uniqueDefRE     = regexp.MustCompile(`(?is)^UNIQUE\s*\(([^)]*)\)`)
	foreignDefRE    = regexp.MustCompile(`(?is)^FOREIGN\s+KEY\s*\(([^)]*)\)`)
)

// findTable returns the table after each migration of root, or false when no
// migration creates it. Only the Up section of each file counts.
func findTable(root, table string) (tableDef, bool, error) {
	paths, err := migrationPaths(root)
	if err != nil {
		return tableDef{}, false, err
	}
	r := tableReader{table: table}
	for _, path := range paths {
		data, err := os.ReadFile(filepath.Join(root, path))
		if err != nil {
			return tableDef{}, false, fmt.Errorf("read %s: %w\nTry: check the file permissions", path, err)
		}
		r.read(path, string(data))
	}
	def, ok := r.result()
	return def, ok, nil
}

// tableIn returns the table after the one migration sql, or false when sql
// does not create it.
func tableIn(path, sql, table string) (tableDef, bool) {
	r := tableReader{table: table}
	r.read(path, sql)
	return r.result()
}

// tableReader applies migrations to one table.
type tableReader struct {
	table string
	def   tableDef
	found bool
}

// read applies the Up section of the migration path with the text sql.
func (r *tableReader) read(path, sql string) {
	for _, stmt := range statements(upSection(sql)) {
		if r.found {
			if m := dropTableRE.FindStringSubmatch(stmt); m != nil && slices.Contains(columnList(m[1]), r.table) {
				r.found, r.def = false, tableDef{}
				continue
			}
			r.def.apply(r.table, stmt)
			continue
		}
		m := createTableRE.FindStringSubmatchIndex(stmt)
		if m == nil || !strings.EqualFold(stmt[m[2]:m[3]], r.table) {
			continue
		}
		r.found = true
		r.def = tableDef{File: filepath.Base(path), Kit: filepath.ToSlash(filepath.Dir(path)) == "api/db/kit"}
		r.def.defs = trimmed(splitTopLevel(parenBody(stmt[m[1]:])))
		for _, d := range r.def.defs {
			r.def.addInlineKeys(r.table, d)
		}
	}
}

// result returns the table, or false when no migration created it. Body
// lists the column tenant_id directly after id, where the generator writes
// it, also when ALTER TABLE added it at the end (ADR 0043 section 15.5).
func (r *tableReader) result() (tableDef, bool) {
	if !r.found {
		return tableDef{}, false
	}
	def := r.def
	defs := slices.Clone(def.defs)
	if at := def.column("tenant_id"); at >= 0 {
		if id := def.column("id"); id >= 0 && at != id+1 {
			col := defs[at]
			defs = slices.Delete(defs, at, at+1)
			if at < id {
				id--
			}
			defs = slices.Insert(defs, id+1, col)
		}
	}
	def.Body = strings.Join(defs, ",\n    ")
	return def, true
}

// trimmed returns the parts without surrounding white space and without empty parts.
func trimmed(parts []string) []string {
	var out []string
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// apply changes the table by one statement that follows its CREATE TABLE.
func (d *tableDef) apply(table, stmt string) {
	if m := alterTableRE.FindStringSubmatch(stmt); m != nil && strings.EqualFold(m[1], table) {
		for _, action := range trimmed(splitTopLevel(m[2])) {
			d.alter(table, action)
		}
		return
	}
	if m := uniqueIndexRE.FindStringSubmatch(stmt); m != nil && strings.EqualFold(m[2], table) {
		// A partial index is not a key that a foreign key can use.
		if !whereRE.MatchString(m[4]) {
			d.keys = append(d.keys, uniqueKey{Name: strings.ToLower(m[1]), Columns: columnList(m[3])})
		}
		return
	}
	if m := dropIndexRE.FindStringSubmatch(stmt); m != nil {
		for _, name := range strings.Split(m[1], ",") {
			words := strings.Fields(name)
			if len(words) == 0 {
				continue
			}
			d.dropKey(unqualified(words[0]))
		}
		return
	}
	if m := auditTriggerRE.FindStringSubmatch(stmt); m != nil && strings.EqualFold(m[2], table) {
		d.auditTrigger = strings.ToLower(m[1])
		d.auditArgs = sqlStrings(m[3])
		return
	}
	if m := dropTriggerRE.FindStringSubmatch(stmt); m != nil && strings.EqualFold(m[2], table) && strings.EqualFold(m[1], d.auditTrigger) {
		d.auditTrigger, d.auditArgs = "", nil
	}
}

// alter applies one action of an ALTER TABLE statement.
func (d *tableDef) alter(table, action string) {
	words := strings.Fields(action)
	if len(words) < 2 {
		return
	}
	upper := func(i int) string {
		if i < len(words) {
			return strings.ToUpper(words[i])
		}
		return ""
	}
	switch upper(0) {
	case "ADD":
		rest := strings.TrimSpace(action[len(words[0]):])
		switch upper(1) {
		case "CONSTRAINT", "UNIQUE", "FOREIGN", "PRIMARY", "CHECK", "EXCLUDE":
			def := rest
			if upper(1) != "CONSTRAINT" {
				def = "CONSTRAINT " + d.constraintName(table, rest) + " " + rest
			}
			d.defs = append(d.defs, def)
			d.addInlineKeys(table, def)
			return
		case "COLUMN":
			rest = strings.TrimSpace(rest[len(words[1]):])
		}
		rest = ifNotExistsRE.ReplaceAllString(rest, "")
		if col := firstWord(rest); col != "" && d.column(col) < 0 {
			d.defs = append(d.defs, rest)
			d.addInlineKeys(table, rest)
		}
	case "DROP":
		i := 1
		kind := upper(1)
		if kind == "COLUMN" || kind == "CONSTRAINT" {
			i = 2
		}
		if upper(i) == "IF" && upper(i+1) == "EXISTS" {
			i += 2
		}
		if i >= len(words) {
			return
		}
		name := unqualified(words[i])
		if kind == "CONSTRAINT" {
			d.dropConstraint(table, name)
			return
		}
		d.dropColumn(name)
	case "ALTER":
		i := 1
		if upper(1) == "COLUMN" {
			i = 2
		}
		if i+1 >= len(words) {
			return
		}
		at := d.column(unqualified(words[i]))
		if at < 0 {
			return
		}
		col := d.defs[at]
		switch {
		case upper(i+1) == "SET" && upper(i+2) == "NOT" && upper(i+3) == "NULL":
			if !notNullRE.MatchString(col) {
				col += " NOT NULL"
			}
		case upper(i+1) == "DROP" && upper(i+2) == "NOT" && upper(i+3) == "NULL":
			col = notNullRE.ReplaceAllString(col, "")
		case upper(i+1) == "SET" && upper(i+2) == "DEFAULT":
			col = defaultClauseRE.ReplaceAllString(col, "") + " DEFAULT " + strings.Join(words[i+3:], " ")
		case upper(i+1) == "DROP" && upper(i+2) == "DEFAULT":
			col = defaultClauseRE.ReplaceAllString(col, "")
		case upper(i+1) == "TYPE" || (upper(i+1) == "SET" && upper(i+2) == "DATA" && upper(i+3) == "TYPE"):
			j := i + 2
			if upper(i+1) == "SET" {
				j = i + 4
			}
			if j < len(words) {
				parts := strings.Fields(col)
				parts[1] = words[j]
				col = strings.Join(parts, " ")
			}
		}
		d.defs[at] = col
	case "RENAME":
		if upper(1) == "COLUMN" && len(words) >= 5 && upper(3) == "TO" {
			d.renameColumn(unqualified(words[2]), unqualified(words[4]))
		} else if len(words) >= 4 && upper(2) == "TO" && upper(1) != "TO" && upper(1) != "CONSTRAINT" {
			d.renameColumn(unqualified(words[1]), unqualified(words[3]))
		}
	}
}

// constraintName returns the name that PostgreSQL gives a table constraint
// with no name: <table>_<columns>_key for a unique key and
// <table>_<column>_fkey for a foreign key.
func (d *tableDef) constraintName(table, def string) string {
	if m := uniqueDefRE.FindStringSubmatch(def); m != nil {
		return pgName(table + "_" + strings.Join(columnList(m[1]), "_") + "_key")
	}
	if m := foreignDefRE.FindStringSubmatch(def); m != nil {
		return pgName(table + "_" + columnList(m[1])[0] + "_fkey")
	}
	return pgName(fmt.Sprintf("%s_constraint_%d", table, len(d.defs)))
}

// addInlineKeys records the unique keys of one column or constraint definition.
func (d *tableDef) addInlineKeys(table, def string) {
	for _, m := range inlineUniqueRE.FindAllStringSubmatch(def, -1) {
		cols := columnList(m[2])
		name := strings.ToLower(m[1])
		if name == "" {
			name = pgName(table + "_" + strings.Join(cols, "_") + "_key")
		}
		d.keys = append(d.keys, uniqueKey{Name: name, Columns: cols})
	}
	// A column with an inline UNIQUE has the key of its one column.
	words := strings.Fields(def)
	if len(words) > 1 && !isConstraint(words[0]) && uniqueColumnRE.MatchString(def+" ") {
		col := unqualified(words[0])
		d.keys = append(d.keys, uniqueKey{Name: pgName(table + "_" + col + "_key"), Columns: []string{col}})
	}
}

// dropKey removes the unique key name.
func (d *tableDef) dropKey(name string) {
	d.keys = slices.DeleteFunc(d.keys, func(k uniqueKey) bool { return k.Name == name })
}

// dropConstraint removes the table constraint name, its unique key, and an
// inline reference with the name <table>_<column>_fkey.
func (d *tableDef) dropConstraint(table, name string) {
	d.dropKey(name)
	d.defs = slices.DeleteFunc(d.defs, func(def string) bool {
		words := strings.Fields(def)
		return len(words) > 1 && strings.EqualFold(words[0], "CONSTRAINT") && unqualified(words[1]) == name
	})
	for i, def := range d.defs {
		words := strings.Fields(def)
		if len(words) > 1 && !isConstraint(words[0]) && pgName(table+"_"+unqualified(words[0])+"_fkey") == name {
			d.defs[i] = inlineRefRE.ReplaceAllString(def, "")
		}
	}
}

// dropColumn removes a column, and each key and table constraint that names it.
func (d *tableDef) dropColumn(name string) {
	d.defs = slices.DeleteFunc(d.defs, func(def string) bool {
		words := strings.Fields(def)
		if len(words) == 0 {
			return false
		}
		if !isConstraint(words[0]) {
			return unqualified(words[0]) == name
		}
		m := parenListRE.FindStringSubmatch(def)
		return m != nil && slices.Contains(columnList(m[1]), name)
	})
	d.keys = slices.DeleteFunc(d.keys, func(k uniqueKey) bool { return slices.Contains(k.Columns, name) })
}

// renameColumn gives a column a new name.
func (d *tableDef) renameColumn(from, to string) {
	if at := d.column(from); at >= 0 {
		words := strings.Fields(d.defs[at])
		d.defs[at] = to + strings.TrimPrefix(strings.TrimSpace(d.defs[at]), words[0])
	}
	for i, k := range d.keys {
		for j, c := range k.Columns {
			if c == from {
				d.keys[i].Columns[j] = to
			}
		}
	}
}

// column returns the index of the definition of the column name, or -1.
func (d *tableDef) column(name string) int {
	for i, def := range d.defs {
		words := strings.Fields(def)
		if len(words) > 1 && !isConstraint(words[0]) && unqualified(words[0]) == name {
			return i
		}
	}
	return -1
}

// columnNames returns the columns of the table in the order of the migrated schema. A
// column that ALTER TABLE added comes last, as in the database. Body moves tenant_id, but
// this order does not.
func (d tableDef) columnNames() []string {
	var names []string
	for _, def := range d.defs {
		words := strings.Fields(def)
		if len(words) > 1 && !isConstraint(words[0]) {
			names = append(names, unqualified(words[0]))
		}
	}
	return names
}

// hasColumn reports whether the table has the column name.
func (d tableDef) hasColumn(name string) bool { return d.column(name) >= 0 }

// hasKey reports whether the table has a unique key on exactly columns, in
// this order.
func (d tableDef) hasKey(columns ...string) bool {
	for _, k := range d.keys {
		if slices.Equal(k.Columns, columns) {
			return true
		}
	}
	return false
}

// tenantKey reports whether the table has the tenant key (tenant_id, id) of
// ADR 0043 section 5.2.
func (d tableDef) tenantKey() bool { return d.hasKey("tenant_id", "id") }

// ownerKey reports whether the table has the owner key (user_id, id) of an
// older generator, in either order.
func (d tableDef) ownerKey() bool { return d.hasKey("user_id", "id") || d.hasKey("id", "user_id") }

// isConstraint reports whether a definition that starts with word is a table
// constraint and not a column.
func isConstraint(word string) bool {
	switch strings.ToLower(word) {
	case "constraint", "primary", "unique", "check", "foreign", "exclude", "like":
		return true
	}
	return false
}

// firstWord returns the first word of s without quotes.
func firstWord(s string) string {
	words := strings.Fields(s)
	if len(words) == 0 {
		return ""
	}
	return unqualified(words[0])
}

// unqualified returns a name without a schema, quotes, and a trailing comma,
// in lower case.
func unqualified(name string) string {
	name = strings.TrimRight(name, ",;")
	if i := strings.LastIndex(name, "."); i >= 0 {
		name = name[i+1:]
	}
	return strings.ToLower(strings.Trim(name, `"`))
}

// columnList returns the column names of a list such as "tenant_id, id".
func columnList(list string) []string {
	var cols []string
	for _, c := range strings.Split(list, ",") {
		if c = strings.TrimSpace(c); c != "" {
			cols = append(cols, unqualified(strings.Fields(c)[0]))
		}
	}
	return cols
}

// sqlStrings returns the values of a list of SQL string literals, such as
// the arguments of a trigger function.
func sqlStrings(list string) []string {
	var out []string
	for _, m := range sqlStringRE.FindAllStringSubmatch(list, -1) {
		out = append(out, strings.ReplaceAll(m[1], "''", "'"))
	}
	return out
}

// statements splits SQL at each semicolon outside quotes, parentheses, and
// dollar-quoted bodies, such as the body of a DO block.
func statements(sql string) []string {
	var out []string
	depth, start := 0, 0
	for i := 0; i < len(sql); i++ {
		switch c := sql[i]; {
		case c == '\'':
			j := i + 1
			for j < len(sql) {
				if sql[j] == '\'' {
					if j+1 < len(sql) && sql[j+1] == '\'' {
						j += 2
						continue
					}
					break
				}
				j++
			}
			i = j
		case c == '$':
			tag := dollarTagRE.FindString(sql[i:])
			if tag == "" {
				continue
			}
			end := strings.Index(sql[i+len(tag):], tag)
			if end < 0 {
				i = len(sql)
			} else {
				i += len(tag) + end + len(tag) - 1
			}
		case c == '(':
			depth++
		case c == ')':
			depth--
		case c == ';' && depth <= 0:
			if s := strings.TrimSpace(sql[start:i]); s != "" {
				out = append(out, s)
			}
			start = i + 1
		}
	}
	if start < len(sql) {
		if s := strings.TrimSpace(sql[start:]); s != "" {
			out = append(out, s)
		}
	}
	return out
}
