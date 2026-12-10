package migrate

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/stopyellingatme/spinup/internal/doctor/tenantschema"
	"github.com/stopyellingatme/spinup/internal/tenancy"
)

// tenancyReserved holds the reserved key words of PostgreSQL 18 (appendix C of its manual,
// the categories "reserved" and "reserved (can be function or type)"). A table, column,
// index, or constraint with such a name needs quotes in SQL.
var tenancyReserved = map[string]bool{}

func init() {
	for _, word := range strings.Fields(`all analyse analyze and any array as asc asymmetric
		authorization binary both case cast check collate collation column concurrently
		constraint create cross current_catalog current_date current_role current_schema
		current_time current_timestamp current_user default deferrable desc distinct do else
		end except false fetch for foreign freeze from full grant group having ilike in
		initially inner intersect into is isnull join lateral leading left like limit
		localtime localtimestamp natural not notnull null offset on only or order outer
		overlaps placing primary references returning right select session_user similar some
		symmetric system_user table tablesample then to trailing true union unique user using
		variadic verbose when where window with`) {
		tenancyReserved[word] = true
	}
}

// tenancyIdent returns name as an SQL identifier. It quotes the name when PostgreSQL needs
// quotes for it: an upper-case letter, a character outside [a-z0-9_], a leading digit, or a
// reserved word. A quoted name keeps its case. A plain lower-case name stays as it is.
func tenancyIdent(name string) string {
	plain := name != "" && !tenancyReserved[name]
	for i := 0; plain && i < len(name); i++ {
		ch := name[i]
		plain = ch >= 'a' && ch <= 'z' || ch == '_' || i > 0 && ch >= '0' && ch <= '9'
	}
	if plain {
		return name
	}
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

// tenancyLiteral returns name for the text of a RAISE statement in single quotes: it
// doubles each quote and each percent sign.
func tenancyLiteral(name string) string {
	return strings.NewReplacer("'", "''", "%", "%%").Replace(name)
}

// tenancyNameLimit is the length limit of a PostgreSQL name in bytes (NAMEDATALEN - 1).
// PostgreSQL cuts a longer name to this length.
const tenancyNameLimit = 63

// tenancyPGName returns name as PostgreSQL stores it: cut to tenancyNameLimit bytes at a
// character boundary.
func tenancyPGName(name string) string {
	if len(name) <= tenancyNameLimit {
		return name
	}
	cut := tenancyNameLimit
	for cut > 0 && !utf8.RuneStart(name[cut]) {
		cut--
	}
	return name[:cut]
}

// tenancyRelation is an object in the name space of tables and indexes of the app schema.
type tenancyRelation struct {
	// kind is "table", "view", "sequence", "index", or "constraint".
	kind, name string
	// table is the table of an index or a constraint.
	table string
	// columns are the plain columns of an index. They are nil for an index with an
	// expression, an operator class, an order, INCLUDE columns, or a WHERE clause.
	columns []string
}

func (r tenancyRelation) describe() string {
	switch r.kind {
	case "index", "constraint":
		columns := "an expression or a condition"
		if r.columns != nil {
			columns = strings.Join(r.columns, ", ")
		}
		return fmt.Sprintf("the %s %s on %s (%s)", r.kind, r.name, r.table, columns)
	}
	return "the " + r.kind + " " + r.name
}

// tenancyRelations holds the relations that the Up parts of the app migrations make, by the
// name that PostgreSQL stores.
type tenancyRelations map[string]tenancyRelation

// readTenancyRelations reads the tables, indexes, unique constraints, views, and sequences of
// the Up parts of the app migrations in file order. The schema gives the named unique
// constraints of each table.
func readTenancyRelations(root string, schema tenantschema.Schema) (tenancyRelations, error) {
	names := tenancyRelations{}
	files, err := filepath.Glob(filepath.Join(root, "api/db/migrations/*.sql"))
	if err != nil {
		return nil, tenancyError(err)
	}
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			return nil, tenancyError(err)
		}
		source := string(data)
		_, comments, _ := tenantschema.Scan(source)
		for _, comment := range comments {
			if strings.TrimSpace(comment.Text) == "-- +goose Down" {
				source = source[:comment.Start]
				break
			}
		}
		tokens, _, _ := tenantschema.Scan(source)
		for len(tokens) > 0 {
			end := slices.IndexFunc(tokens, func(t tenantschema.Token) bool { return t.Text == ";" && !t.Quoted })
			if end < 0 {
				end = len(tokens)
			}
			names.apply(tokens[:end])
			if end == len(tokens) {
				break
			}
			tokens = tokens[end+1:]
		}
	}
	// The named unique constraints of each table that is still there. Each one has an index
	// with its name.
	for table, def := range schema.Tables {
		for key, constraint := range def.Constraints {
			if !constraint.Unique || strings.HasPrefix(key, "@") || strings.HasPrefix(key, "index:") {
				continue
			}
			names[tenancyPGName(key)] = tenancyRelation{kind: "constraint", name: key, table: table, columns: constraint.Columns}
		}
	}
	return names, nil
}

// apply changes the names for one statement. It ignores each form that it does not know.
func (n tenancyRelations) apply(tokens []tenantschema.Token) {
	word := func(i int) string {
		if i < 0 || i >= len(tokens) || tokens[i].Quoted {
			return ""
		}
		return tokens[i].Text
	}
	// name reads a name at i, with an optional schema prefix, and returns the index after it.
	name := func(i int) (string, int) {
		if i >= len(tokens) {
			return "", i
		}
		value := tokens[i].Text
		if i+2 < len(tokens) && tokens[i+1].Text == "." && !tokens[i+1].Quoted {
			return tokens[i+2].Text, i + 3
		}
		return value, i + 1
	}
	skip := func(i int, words ...string) int {
		for j, w := range words {
			if word(i+j) != w {
				return i
			}
		}
		return i + len(words)
	}
	switch {
	case word(0) == "create" && (word(1) == "index" || word(1) == "unique" && word(2) == "index"):
		n.createIndex(tokens, word, name, skip)
	case word(0) == "create":
		i := 1
		i = skip(i, "or", "replace")
		for _, w := range []string{"global", "local", "temp", "temporary", "unlogged", "materialized"} {
			if word(i) == w {
				if w == "temp" || w == "temporary" {
					return
				}
				i++
			}
		}
		kind := word(i)
		if kind != "table" && kind != "view" && kind != "sequence" {
			return
		}
		i = skip(i+1, "if", "not", "exists")
		if table, _ := name(i); table != "" {
			n[tenancyPGName(table)] = tenancyRelation{kind: kind, name: table}
		}
	case word(0) == "drop" && word(1) == "index":
		i := skip(2, "concurrently")
		i = skip(i, "if", "exists")
		for i < len(tokens) {
			index, next := name(i)
			delete(n, tenancyPGName(index))
			if word(next) != "," {
				break
			}
			i = next + 1
		}
	case word(0) == "drop" && (word(1) == "table" || word(1) == "view" || word(1) == "sequence" || word(1) == "materialized"):
		i := skip(2, "view")
		i = skip(i, "if", "exists")
		for i < len(tokens) {
			table, next := name(i)
			n.dropTable(table)
			if word(next) != "," {
				break
			}
			i = next + 1
		}
	case word(0) == "alter" && word(1) == "index":
		i := skip(2, "if", "exists")
		index, next := name(i)
		if word(next) == "rename" && word(next+1) == "to" {
			if r, ok := n[tenancyPGName(index)]; ok {
				delete(n, tenancyPGName(index))
				r.name, _ = name(next + 2)
				n[tenancyPGName(r.name)] = r
			}
		}
	case word(0) == "alter" && word(1) == "table":
		i := skip(2, "if", "exists")
		i = skip(i, "only")
		table, next := name(i)
		switch {
		case word(next) == "rename" && word(next+1) == "to":
			renamed, _ := name(next + 2)
			if r, ok := n[tenancyPGName(table)]; ok && r.kind == "table" {
				delete(n, tenancyPGName(table))
				r.name = renamed
				n[tenancyPGName(renamed)] = r
			}
			for key, r := range n {
				if r.table == table {
					r.table = renamed
					n[key] = r
				}
			}
		case word(next) == "drop" && word(next+1) == "column":
			column, _ := name(skip(next+2, "if", "exists"))
			for key, r := range n {
				if r.kind == "index" && r.table == table && (r.columns == nil || slices.Contains(r.columns, column)) {
					delete(n, key)
				}
			}
		}
	}
}

// createIndex reads CREATE [UNIQUE] INDEX [CONCURRENTLY] [IF NOT EXISTS] [name] ON [ONLY]
// table [USING method] (columns) [INCLUDE (...)] [WITH (...)] [WHERE ...].
func (n tenancyRelations) createIndex(tokens []tenantschema.Token, word func(int) string, name func(int) (string, int), skip func(int, ...string) int) {
	i := skip(1, "unique") + 1
	i = skip(i, "concurrently")
	i = skip(i, "if", "not", "exists")
	index := ""
	if word(i) != "on" {
		index, i = name(i)
	}
	if word(i) != "on" {
		return
	}
	i = skip(i+1, "only")
	table, i := name(i)
	if word(i) == "using" {
		i += 2
	}
	if i >= len(tokens) || tokens[i].Text != "(" || tokens[i].Quoted {
		return
	}
	// Split the list in parentheses at each comma outside inner parentheses.
	var elements [][]tenantschema.Token
	depth, closing, from := 0, -1, i+1
	for j := i; j < len(tokens) && closing < 0; j++ {
		switch {
		case tokens[j].Quoted:
		case tokens[j].Text == "(":
			depth++
		case tokens[j].Text == ")":
			depth--
			if depth == 0 {
				elements = append(elements, tokens[from:j])
				closing = j
			}
		case tokens[j].Text == "," && depth == 1:
			elements = append(elements, tokens[from:j])
			from = j + 1
		}
	}
	if closing < 0 {
		return
	}
	// The name parts of PostgreSQL use the column of each element, or "expr".
	columns := make([]string, 0, len(elements))
	parts := make([]string, 0, len(elements))
	plain := closing == len(tokens)-1
	for _, element := range elements {
		switch {
		case len(element) == 0:
			return
		case len(element) == 1:
			columns = append(columns, element[0].Text)
			parts = append(parts, element[0].Text)
		case element[0].Text == "(" && !element[0].Quoted, element[1].Text == "(" && !element[1].Quoted:
			plain = false
			parts = append(parts, "expr")
		default:
			plain = false
			parts = append(parts, element[0].Text)
		}
	}
	if !plain {
		columns = nil
	}
	if index == "" {
		// PostgreSQL names an index with no name <table>_<columns>_idx.
		index = table + "_" + strings.Join(parts, "_") + "_idx"
	}
	n[tenancyPGName(index)] = tenancyRelation{kind: "index", name: index, table: table, columns: columns}
}

// dropTable removes a table and the indexes and constraints of the table.
func (n tenancyRelations) dropTable(table string) {
	delete(n, tenancyPGName(table))
	for key, r := range n {
		if r.table == table {
			delete(n, key)
		}
	}
}

// covered reports whether an index on table has exactly the plain columns.
func (n tenancyRelations) covered(table string, columns ...string) bool {
	for _, r := range n {
		if (r.kind == "index" || r.kind == "constraint") && r.table == table && slices.Equal(r.columns, columns) {
			return true
		}
	}
	return false
}

// claim checks the name of an index that the migration makes on table with columns. It
// returns false when an index with that name and these columns exists. It returns an error
// when an object of another shape uses the name. Else it records the new index.
func (n tenancyRelations) claim(name, table string, columns ...string) (bool, error) {
	r, ok := n[tenancyPGName(name)]
	if !ok {
		n[tenancyPGName(name)] = tenancyRelation{kind: "index", name: name, table: table, columns: columns}
		return true, nil
	}
	if (r.kind == "index" || r.kind == "constraint") && r.table == table && slices.Equal(r.columns, columns) {
		return false, nil
	}
	return false, fmt.Errorf("cannot move the table %s to tenants: the migration needs the name %s for an index on %s (%s), and %s of an earlier app migration has that name\nTry: rename that object in a new app migration, or set the scope of %s to manual in %s, then commit the change and run spinup upgrade again", table, name, table, strings.Join(columns, ", "), r.describe(), table, tenancy.ListPath)
}
