package tenantfilter

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/stopyellingatme/spinup/internal/doctor"
	"github.com/stopyellingatme/spinup/internal/doctor/tenantschema"
	"github.com/stopyellingatme/spinup/internal/tenancy"
)

func init() {
	doctor.Register(doctor.Check{ID: "tenant-filter", Title: "Tenant query filters", Scope: doctor.Local, Run: runCheck})
}

var statementName = regexp.MustCompile(`^--[\t ]*name:[\t ]*(\w+)[^\r\n]*\r?$`)
var annotationLine = regexp.MustCompile(`^--[\t ]*spinup:tenant-scope\b`)
var annotation = regexp.MustCompile(`^-- spinup:tenant-scope (resolver|operator):\s*(.*?)\s*$`)

func runCheck(_ context.Context, c *doctor.Context) doctor.Result {
	list, result := tenantschema.Prepare(c.Root)
	if result != nil {
		return *result
	}
	schema, err := tenantschema.Read(c.Root)
	if err != nil {
		return doctor.Result{Status: doctor.Fail, Message: err.Error(), Try: "check the app migrations and their permissions"}
	}
	scopes := map[string]tenancy.Scope{}
	for _, table := range list.Tables {
		scopes[table.Name] = table.Scope
	}
	for name, table := range schema.Tables {
		if _, hasTenant := table.Columns["tenant_id"]; hasTenant {
			scopes[name] = tenancy.ScopeTenant
		}
	}
	files, err := filepath.Glob(filepath.Join(c.Root, "api/db/queries/*.sql"))
	if err != nil {
		return doctor.Result{Status: doctor.Fail, Message: err.Error(), Try: "check the query path"}
	}
	var failures []string
	warnings := slices.Clone(schema.Warnings)
	annotated := 0
	for _, path := range files {
		data, err := os.ReadFile(path)
		if err != nil {
			return doctor.Result{Status: doctor.Fail, Message: "cannot read " + path + ": " + err.Error(), Try: "check the query file permissions"}
		}
		source := string(data)
		_, comments, fileComplete := tenantschema.Scan(source)
		var names []tenantschema.LineComment
		for _, comment := range comments {
			if statementName.MatchString(comment.Text) {
				names = append(names, comment)
			}
		}
		rel, _ := filepath.Rel(c.Root, path)
		prefixEnd := len(source)
		if len(names) > 0 {
			prefixEnd = names[0].Start
		}
		prefixTokens, _, prefixComplete := tenantschema.Scan(source[:prefixEnd])
		if len(prefixTokens) > 0 || !prefixComplete || !fileComplete && len(names) == 0 {
			failures = append(failures, filepath.ToSlash(rel)+": unnamed: cannot check this statement: missing -- name: line or unfinished SQL")
		}
		for i, named := range names {
			end := len(source)
			if i+1 < len(names) {
				end = names[i+1].Start
			}
			body := source[named.End:end]
			label := filepath.ToSlash(rel) + ": " + statementName.FindStringSubmatch(named.Text)[1]
			tokens, bodyComments, complete := tenantschema.Scan(body)
			mode := ""
			invalidAnnotation := false
			for _, comment := range bodyComments {
				if !annotationLine.MatchString(comment.Text) {
					continue
				}
				parts := annotation.FindStringSubmatch(strings.TrimSpace(comment.Text))
				if comment.Line == 2 && parts != nil && utf8.RuneCountInString(strings.TrimSpace(parts[2])) >= 10 {
					mode = parts[1]
					annotated++
				} else {
					invalidAnnotation = true
				}
			}
			refs, known := references(tokens)
			if invalidAnnotation {
				var tables []string
				for _, ref := range refs {
					tables = append(tables, ref.table)
				}
				failures = append(failures, label+": "+strings.Join(tables, ", ")+": invalid tenant annotation or placement")
			}
			if mode == "" && (!complete || !known) {
				failures = append(failures, label+": cannot check this statement: unsupported or unfinished SQL")
			}
			bound := predicates(tokens, refs)
			for j, ref := range refs {
				scope := scopes[ref.table]
				prefix := label + ": " + ref.table
				entry, listed := list.Find(ref.table)
				if listed && entry.Scope == tenancy.ScopeManual {
					warnings = append(warnings, prefix+" has the manual scope")
					continue
				}
				if listed && entry.Scope == tenancy.ScopeShared && ref.write != "" && mode != "operator" {
					failures = append(failures, prefix+" write needs an operator annotation")
				}
				if scope == tenancy.ScopeTenant {
					if mode != "" {
						continue
					}
					if ref.write == "insert" {
						if !ref.insertTenant {
							failures = append(failures, prefix+" insert has no tenant_id column")
						}
					} else if !bound[j] {
						failures = append(failures, prefix+" has no tenant predicate with a bound argument")
					}
					if ref.conflict && !ref.conflictTenant {
						failures = append(failures, prefix+" conflict target has no tenant_id column")
					}
					if ref.setTenant {
						failures = append(failures, prefix+" update changes tenant_id")
					}
				}
			}
		}
	}
	slices.Sort(warnings)
	if len(failures) > 0 {
		failures = append(failures, warnings...)
		slices.Sort(failures)
		return doctor.Result{Status: doctor.Fail, Message: strings.Join(failures, "\n"), Try: "add the tenant_id filter or use simpler SQL. Or add -- spinup:tenant-scope operator: <reason> directly after -- name:. Use at least 10 characters."}
	}
	if len(warnings) > 0 {
		return doctor.Result{Status: doctor.Warn, Message: strings.Join(warnings, "\n"), Try: "review the named tables and migrations. Use simpler SQL or verify the schema with testkit.AssertTenantSchema."}
	}
	return doctor.Result{Status: doctor.OK, Message: fmt.Sprintf("tenant filters checked, %d annotated statements", annotated)}
}

type reference struct {
	table, alias, write      string
	depth, start             int
	insertTenant, setTenant  bool
	conflict, conflictTenant bool
}

func word(tokens []tenantschema.Token, i int) string {
	if i >= 0 && i < len(tokens) {
		return tokens[i].Text
	}
	return ""
}
func tableName(tokens []tenantschema.Token, i int) (string, int) {
	value := word(tokens, i)
	i++
	for word(tokens, i) == "." {
		value = word(tokens, i+1)
		i += 2
	}
	return value, i
}

// queryScopes separates subqueries from parentheses that group an expression.
func queryScopes(tokens []tenantschema.Token) []int {
	scopes := make([]int, len(tokens))
	stack := []int{0}
	next := 0
	for i, token := range tokens {
		if token.Quoted {
			scopes[i] = stack[len(stack)-1]
			continue
		}
		if token.Text == "update" && word(tokens, i-1) == "do" {
			next++
			stack[len(stack)-1] = next
		}
		if token.Text == "(" {
			scope := stack[len(stack)-1]
			if slices.Contains([]string{"select", "with", "update", "insert", "delete", "values"}, word(tokens, i+1)) {
				next++
				scope = next
			}
			stack = append(stack, scope)
		}
		scopes[i] = stack[len(stack)-1]
		if token.Text == ")" && len(stack) > 1 {
			stack = stack[:len(stack)-1]
		}
	}
	return scopes
}

// references reads simple relations. It rejects relation forms that can hide tables.
func references(tokens []tenantschema.Token) ([]reference, bool) {
	var refs []reference
	scopes := queryScopes(tokens)
	known := slices.Contains([]string{"select", "with", "insert", "update", "delete"}, word(tokens, 0))
	level := 0
	lists := map[int]int{}
	levels := map[int]int{}
	for i, token := range tokens {
		depth := scopes[i]
		if token.Quoted {
			continue
		}
		if token.Text == "(" {
			level++
		}
		if token.Text == ")" {
			level--
			if level < 0 {
				known = false
			}
		}
		if _, exists := levels[depth]; !exists {
			levels[depth] = level
		}
		if level != levels[depth] && slices.Contains([]string{"from", "join", "using"}, token.Text) {
			continue
		}
		start, write := -1, ""
		switch token.Text {
		case ";":
			if i != len(tokens)-1 {
				known = false
			}
		case "union", "intersect", "except", "merge", "table":
			known = false
		case "where", "set", "returning", "order", "group", "limit", "offset", "having":
			delete(lists, depth)
		case "from":
			start = i + 1
			lists[depth] = level
			if word(tokens, i-1) == "delete" {
				write = "delete"
			}
		case "using":
			if word(tokens, i+1) != "(" {
				start = i + 1
				lists[depth] = level
			}
		case "join":
			start = i + 1
			lists[depth] = level
		case ",":
			if listLevel, exists := lists[depth]; exists && listLevel == level {
				start = i + 1
			}
		case "update":
			if word(tokens, i-1) == "for" || word(tokens, i-1) == "key" {
				continue
			}
			if word(tokens, i-1) == "do" {
				found := false
				for j := len(refs) - 1; j >= 0; j-- {
					insert := refs[j]
					if insert.write != "insert" || insert.depth != scopes[i-1] {
						continue
					}
					ref := reference{table: insert.table, alias: insert.alias, write: "update", depth: depth, start: i, conflict: true}
					target, readable := conflictTarget(tokens, scopes, insert.start, i)
					ref.conflictTenant = target
					ref.setTenant = assignsTenant(tokens[i+1:])
					known = known && readable
					refs = append(refs, ref)
					found = true
					break
				}
				known = known && found
				continue
			}
			start, write = i+1, "update"
		case "insert":
			if word(tokens, i+1) == "into" {
				start, write = i+2, "insert"
			} else {
				known = false
			}
		}
		if start < 0 {
			continue
		}
		if word(tokens, start) == "lateral" {
			known = false
			continue
		}
		if word(tokens, start) == "only" {
			start++
		}
		if word(tokens, start) == "(" {
			if !slices.Contains([]string{"select", "with"}, word(tokens, start+1)) {
				known = false
			}
			continue
		}
		table, next := tableName(tokens, start)
		if !identifier(table) || word(tokens, next) == "(" && write != "insert" {
			known = false
			continue
		}
		ref := reference{table: table, write: write, depth: depth, start: i}
		if word(tokens, next) == "*" {
			next++
		}
		if word(tokens, next) == "as" {
			ref.alias = word(tokens, next+1)
			next += 2
		} else if candidate := word(tokens, next); identifier(candidate) && !slices.Contains([]string{"where", "join", "inner", "left", "right", "full", "cross", "natural", "on", "set", "returning", "order", "group", "limit", "offset", "having", "union", "for", "using", "values", "select", "default", "tablesample"}, candidate) {
			ref.alias = candidate
			next++
		}
		if write == "insert" {
			if word(tokens, next) == "(" {
				for k := next + 1; k < len(tokens) && word(tokens, k) != ")"; k++ {
					if word(tokens, k) == "tenant_id" {
						ref.insertTenant = true
					}
				}
			}
		}
		if write == "update" {
			ref.setTenant = assignsTenant(tokens[next:])
		}
		refs = append(refs, ref)
	}
	return refs, known && level == 0
}

// assignsTenant reads each assignment target, including a tuple of columns.
func assignsTenant(tokens []tenantschema.Token) bool {
	inSet, target := false, false
	level := 0
	for _, token := range tokens {
		if token.Quoted {
			if token.Text == "tenant_id" && inSet && target {
				return true
			}
			continue
		}
		switch token.Text {
		case "where", "from", "returning", ";":
			if level == 0 {
				return false
			}
		case "set":
			if level == 0 {
				inSet, target = true, true
			}
		case "(":
			level++
		case ")":
			if level == 0 {
				return false
			}
			level--
		case "=":
			target = false
		case ",":
			if level == 0 {
				target = true
			}
		case "tenant_id":
			if inSet && target {
				return true
			}
		}
	}
	return false
}

func conflictTarget(tokens []tenantschema.Token, scopes []int, start, end int) (bool, bool) {
	for i := start; i+2 < end; i++ {
		if scopes[i] != scopes[start] || word(tokens, i) != "on" || word(tokens, i+1) != "conflict" {
			continue
		}
		if word(tokens, i+2) != "(" {
			return false, false
		}
		tenant := false
		expectColumn := true
		for j := i + 3; j < end; j++ {
			value := word(tokens, j)
			if value == ")" {
				return tenant, !expectColumn
			}
			if expectColumn {
				if !identifier(value) {
					return false, false
				}
				tenant = tenant || value == "tenant_id"
			} else if value != "," {
				return false, false
			}
			expectColumn = !expectColumn
		}
	}
	return false, false
}

func identifier(s string) bool {
	if s == "" {
		return false
	}
	for i, ch := range s {
		if ch != '_' && (ch < 'a' || ch > 'z') && (i == 0 || ch < '0' || ch > '9') {
			return false
		}
	}
	return true
}

type operand struct {
	qualifier        string
	column, argument bool
	next             int
}

func readOperand(tokens []tenantschema.Token, i int) operand {
	value := word(tokens, i)
	quoted := i >= 0 && i < len(tokens) && tokens[i].Quoted
	if word(tokens, i-1) == "." {
		return operand{next: i + 1}
	}
	switch {
	case value == "tenant_id":
		return operand{column: true, next: i + 1}
	case identifier(value) && word(tokens, i+1) == "." && word(tokens, i+2) == "tenant_id":
		return operand{qualifier: value, column: true, next: i + 3}
	case !quoted && strings.HasPrefix(value, "$") && len(value) > 1 && strings.Trim(value[1:], "0123456789") == "":
		return operand{argument: true, next: i + 1}
	case !quoted && value == "@tenant_id":
		return operand{argument: true, next: i + 1}
	case !quoted && value == "sqlc" && word(tokens, i+1) == "." && (word(tokens, i+2) == "arg" || word(tokens, i+2) == "narg") && word(tokens, i+3) == "(" && word(tokens, i+4) == "tenant_id" && word(tokens, i+5) == ")":
		return operand{argument: true, next: i + 6}
	}
	return operand{next: i + 1}
}

func predicates(tokens []tenantschema.Token, refs []reference) []bool {
	bound := make([]bool, len(refs))
	type edge struct{ a, b int }
	var edges []edge
	resolve := func(op operand, depth int) int {
		found := -1
		for i, ref := range refs {
			if ref.depth != depth || ref.write == "insert" {
				continue
			}
			if op.qualifier != "" {
				if ref.alias == op.qualifier || ref.alias == "" && ref.table == op.qualifier {
					return i
				}
			} else if ref.alias == "" {
				if found >= 0 {
					return -1
				}
				found = i
			}
		}
		return found
	}
	scopes := queryScopes(tokens)
	clauses := map[int]bool{}
	conflictTargets := map[int]bool{}
	for i, token := range tokens {
		depth := scopes[i]
		if !token.Quoted {
			if token.Text == "on" && word(tokens, i+1) == "conflict" {
				conflictTargets[depth] = true
			}
			switch token.Text {
			case "where", "on":
				clauses[depth] = true
			case "select", "from", "join", "set", "returning", "order", "group", "limit", "offset", "having", "union", ";":
				clauses[depth] = false
			}
		}
		if !clauses[depth] || conflictTargets[depth] {
			continue
		}
		left := readOperand(tokens, i)
		if word(tokens, left.next) != "=" || word(tokens, left.next+1) == "=" {
			continue
		}
		right := readOperand(tokens, left.next+1)
		if left.column && right.argument {
			if index := resolve(left, depth); index >= 0 {
				bound[index] = true
			}
		}
		if right.column && left.argument {
			if index := resolve(right, depth); index >= 0 {
				bound[index] = true
			}
		}
		if left.column && right.column {
			a, b := resolve(left, depth), resolve(right, depth)
			if a >= 0 && b >= 0 {
				edges = append(edges, edge{a, b})
			}
		}
	}
	for changed := true; changed; {
		changed = false
		for _, edge := range edges {
			if bound[edge.a] != bound[edge.b] {
				bound[edge.a], bound[edge.b] = true, true
				changed = true
			}
		}
	}
	return bound
}
