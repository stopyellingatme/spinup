package tenantschema

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/stopyellingatme/spinup/internal/tenancy"
)

// Column holds the column properties that the tenant rules need.
type Column struct {
	Type    string
	NotNull bool
}

// Constraint holds a unique key or a foreign key.
type Constraint struct {
	Columns, References []string
	Target              string
	Unique              bool
}

// Table holds the effective schema of one app table.
type Table struct {
	Columns     map[string]Column
	Constraints map[string]Constraint
}

// Schema holds app tables and statements that need manual review.
type Schema struct {
	Tables   map[string]*Table
	Warnings []string
}

func (t *Table) tenantReference() bool {
	for _, key := range t.Constraints {
		if key.Target == "tenants" && slices.Equal(key.Columns, []string{"tenant_id"}) && slices.Equal(key.References, []string{"id"}) {
			return true
		}
	}
	return false
}
func (t *Table) tenantKey() bool {
	for _, key := range t.Constraints {
		if key.Unique && slices.Equal(key.Columns, []string{"tenant_id", "id"}) {
			return true
		}
	}
	return false
}

// Read applies the supported Up statements of app migrations in numeric order.
// It does not read kit tables into the app schema.
func Read(root string) (Schema, error) {
	schema := Schema{Tables: map[string]*Table{}}
	files, err := filepath.Glob(filepath.Join(root, "api/db/migrations/*.sql"))
	if err != nil {
		return schema, err
	}
	slices.SortFunc(files, tenancy.CompareMigrationNames)
	indexes := map[string]string{}
	for _, path := range files {
		data, err := os.ReadFile(path)
		if err != nil {
			return schema, fmt.Errorf("cannot read %s: %w", path, err)
		}
		source := string(data)
		_, comments, _ := Scan(source)
		for _, comment := range comments {
			if strings.TrimSpace(comment.Text) == "-- +goose Down" {
				source = source[:comment.Start]
				break
			}
		}
		tokens, _, complete := Scan(source)
		if !complete {
			rel, _ := filepath.Rel(root, path)
			schema.Warnings = append(schema.Warnings, fmt.Sprintf("%s:%d: cannot read unfinished SQL", filepath.ToSlash(rel), strings.Count(source, "\n")+1))
		}
		for len(tokens) > 0 {
			end := 0
			for end < len(tokens) && tokens[end].Text != ";" {
				end++
			}
			if end > 0 {
				words := make([]string, end)
				for i := range words {
					words[i] = tokens[i].Text
				}
				if !schema.apply(words, indexes) {
					rel, _ := filepath.Rel(root, path)
					form := "constraint change"
					if words[0] == "create" && slices.Contains(words[:min(5, len(words))], "table") {
						form = "table declaration"
					}
					schema.Warnings = append(schema.Warnings, fmt.Sprintf("%s:%d: cannot read the %s", filepath.ToSlash(rel), tokens[0].Line, form))
				}
			}
			if end == len(tokens) {
				break
			}
			tokens = tokens[end+1:]
		}
	}
	return schema, nil
}

func at(words []string, i int) string {
	if i >= 0 && i < len(words) {
		return words[i]
	}
	return ""
}
func sequence(words []string, pattern ...string) int {
	for i := 0; i+len(pattern) <= len(words); i++ {
		if slices.Equal(words[i:i+len(pattern)], pattern) {
			return i
		}
	}
	return -1
}
func name(words []string, i int) (string, int) {
	value := at(words, i)
	i++
	for at(words, i) == "." {
		value = at(words, i+1)
		i += 2
	}
	return value, i
}
func parens(words []string, i int) ([]string, int) {
	if at(words, i) != "(" {
		return nil, i
	}
	start := i + 1
	depth := 1
	for i++; i < len(words); i++ {
		if words[i] == "(" {
			depth++
		}
		if words[i] == ")" {
			depth--
			if depth == 0 {
				return words[start:i], i + 1
			}
		}
	}
	return nil, len(words)
}
func parts(words []string) [][]string {
	var out [][]string
	start, depth := 0, 0
	for i, word := range words {
		switch word {
		case "(":
			depth++
		case ")":
			depth--
		case ",":
			if depth == 0 {
				out = append(out, words[start:i])
				start = i + 1
			}
		}
	}
	if start < len(words) {
		out = append(out, words[start:])
	}
	return out
}
func columns(words []string) []string {
	var out []string
	for _, word := range words {
		if word != "," {
			out = append(out, word)
		}
	}
	return out
}

func (t *Table) definition(words []string) bool {
	if len(words) == 0 {
		return false
	}
	keyName := ""
	if words[0] == "constraint" {
		keyName = at(words, 1)
		words = words[min(2, len(words)):]
	}
	if len(words) == 0 {
		return false
	}
	column := ""
	switch words[0] {
	case "unique", "foreign", "primary", "check", "exclude":
	default:
		if keyName != "" {
			return false
		}
		column = words[0]
		t.Columns[column] = Column{Type: at(words, 1), NotNull: sequence(words, "not", "null") >= 0 || sequence(words, "primary", "key") >= 0}
	}
	if keyName == "" {
		keyName = "@" + strings.Join(words, " ")
	}
	if i := sequence(words, "unique"); i >= 0 && column == "" {
		values, _ := parens(words, i+1)
		if len(values) == 0 {
			return false
		}
		t.Constraints[keyName] = Constraint{Unique: true, Columns: columns(values)}
	}
	if i := sequence(words, "references"); i >= 0 {
		target, next := name(words, i+1)
		refs, _ := parens(words, next)
		var cols []string
		if column != "" {
			cols = []string{column}
		} else if fk := sequence(words, "foreign", "key"); fk >= 0 {
			values, _ := parens(words, fk+2)
			cols = columns(values)
		}
		if len(cols) == 0 || len(refs) == 0 {
			return false
		}
		t.Constraints[keyName] = Constraint{Columns: cols, Target: target, References: columns(refs)}
	}
	return true
}

func (s *Schema) apply(words []string, indexes map[string]string) bool {
	if at(words, 0) == "create" && slices.Contains(words[:min(5, len(words))], "table") {
		i := 1
		if at(words, i) == "global" || at(words, i) == "local" {
			i++
		}
		if at(words, i) == "temp" || at(words, i) == "temporary" {
			return true
		}
		i = 1
		if at(words, i) == "unlogged" {
			i++
		}
		if at(words, i) != "table" {
			return false
		}
		i++
		if sequence(words[i:], "if", "not", "exists") == 0 {
			i += 3
		}
		tableName, next := name(words, i)
		if tableName == "" || tableName == "(" || tableName == "if" {
			return false
		}
		body, end := parens(words, next)
		table := &Table{Columns: map[string]Column{}, Constraints: map[string]Constraint{}}
		s.Tables[tableName] = table
		known := len(body) > 0 && end == len(words) && at(words, end-1) == ")"
		for _, part := range parts(body) {
			if at(part, 0) == "like" || !table.definition(part) {
				known = false
			}
		}
		return known
	}
	if sequence(words, "drop", "table") == 0 {
		i := 2
		if at(words, i) == "if" {
			i += 2
		}
		for _, part := range parts(words[i:]) {
			tableName, _ := name(part, 0)
			delete(s.Tables, tableName)
		}
		return true
	}
	if sequence(words, "create", "unique", "index") == 0 {
		i := 3
		if at(words, i) == "concurrently" {
			i++
		}
		if at(words, i) == "if" {
			i += 3
		}
		indexName, _ := name(words, i)
		on := sequence(words, "on")
		if on < 0 {
			return false
		}
		tableName, next := name(words, on+1)
		table := s.Tables[tableName]
		if table == nil {
			return true
		}
		if at(words, next) == "using" {
			next += 2
		}
		cols, end := parens(words, next)
		if len(cols) == 0 || end != len(words) {
			return false
		}
		table.Constraints["index:"+indexName] = Constraint{Unique: true, Columns: columns(cols)}
		indexes[indexName] = tableName
		return true
	}
	if sequence(words, "drop", "index") == 0 {
		i := 2
		if at(words, i) == "concurrently" {
			i++
		}
		if at(words, i) == "if" {
			i += 2
		}
		for _, part := range parts(words[i:]) {
			indexName, _ := name(part, 0)
			if table := s.Tables[indexes[indexName]]; table != nil {
				delete(table.Constraints, "index:"+indexName)
			}
			delete(indexes, indexName)
		}
		return true
	}
	if sequence(words, "alter", "table") != 0 {
		return true
	}
	i := 2
	if at(words, i) == "if" {
		i += 2
	}
	if at(words, i) == "only" {
		i++
	}
	tableName, next := name(words, i)
	table := s.Tables[tableName]
	if table == nil {
		return true
	}
	known := true
	for _, action := range parts(words[next:]) {
		switch at(action, 0) {
		case "add":
			start := 1
			if at(action, start) == "column" {
				start++
			}
			if at(action, start) == "if" {
				start += 3
			}
			if !table.definition(action[start:]) {
				known = false
			}
		case "drop":
			start := 2
			if at(action, start) == "if" {
				start += 2
			}
			switch at(action, 1) {
			case "constraint":
				keyName := at(action, start)
				guard := at(action, 2) != "if" || at(action, 3) == "exists"
				end := start + 1
				if at(action, end) == "cascade" || at(action, end) == "restrict" {
					end++
				}
				if !guard || keyName == "" || end != len(action) {
					known = false
					continue
				}
				delete(table.Constraints, keyName)
			case "column":
				col := at(action, start)
				delete(table.Columns, col)
				for keyName, key := range table.Constraints {
					if slices.Contains(key.Columns, col) {
						delete(table.Constraints, keyName)
					}
				}
			default:
				known = false
			}
		case "validate":
			if len(action) != 3 || at(action, 1) != "constraint" {
				known = false
			}
		case "alter":
			start := 1
			if at(action, start) == "column" {
				start++
			}
			col := at(action, start)
			value, exists := table.Columns[col]
			switch {
			case exists && slices.Equal(action[start+1:], []string{"set", "not", "null"}):
				value.NotNull = true
				table.Columns[col] = value
			case exists && slices.Equal(action[start+1:], []string{"drop", "not", "null"}):
				value.NotNull = false
				table.Columns[col] = value
			case exists && (at(action, start+1) == "set" || at(action, start+1) == "drop") && at(action, start+2) == "default":
				// A column default changes no key and no foreign key.
			case exists && at(action, start+1) == "type":
				value.Type = at(action, start+2)
				table.Columns[col] = value
			default:
				known = false
			}
		case "enable", "disable":
			if at(action, 1) != "trigger" {
				known = false
			}
		default:
			known = false
		}
	}
	return known
}
