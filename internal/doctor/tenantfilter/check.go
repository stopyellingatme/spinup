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

var statementName = regexp.MustCompile(`(?m)^[\t ]*--[\t ]*name:[\t ]*(\w+)[^\r\n]*\r?$`)
var annotationLine = regexp.MustCompile(`(?m)^[\t ]*--[\t ]*spinup:tenant-scope\b`)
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
	var failures, warnings []string
	annotated := 0
	for _, path := range files {
		data, err := os.ReadFile(path)
		if err != nil {
			return doctor.Result{Status: doctor.Fail, Message: "cannot read " + path + ": " + err.Error(), Try: "check the query file permissions"}
		}
		source := string(data)
		matches := statementName.FindAllStringSubmatchIndex(source, -1)
		rel, _ := filepath.Rel(c.Root, path)
		for i, match := range matches {
			end := len(source)
			if i+1 < len(matches) {
				end = matches[i+1][0]
			}
			body := source[match[1]:end]
			label := filepath.ToSlash(rel) + ": " + source[match[2]:match[3]]
			lines := strings.Split(strings.TrimPrefix(body, "\n"), "\n")
			first := strings.TrimSpace(lines[0])
			mode := ""
			if parts := annotation.FindStringSubmatch(first); parts != nil && utf8.RuneCountInString(strings.TrimSpace(parts[2])) >= 10 {
				mode = parts[1]
				annotated++
			}
			tokens := tenantschema.Tokens(body)
			refs := references(tokens)
			if annotationLine.MatchString(body) && mode == "" {
				tables := []string{}
				for _, ref := range refs {
					tables = append(tables, ref.table)
				}
				failures = append(failures, label+": "+strings.Join(tables, ", ")+": invalid tenant annotation or placement")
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
					if ref.setTenant {
						failures = append(failures, prefix+" update changes tenant_id")
					}
				}
			}
		}
	}
	if len(failures) > 0 {
		return doctor.Result{Status: doctor.Fail, Message: strings.Join(append(failures, warnings...), "\n"), Try: "add the tenant_id filter, or add -- spinup:tenant-scope operator: <reason> directly after -- name:. Use at least 10 characters."}
	}
	if len(warnings) > 0 {
		return doctor.Result{Status: doctor.Warn, Message: strings.Join(warnings, "\n"), Try: "review the manual tables in spinup.resources.toml"}
	}
	return doctor.Result{Status: doctor.OK, Message: fmt.Sprintf("tenant filters checked, %d annotated statements", annotated)}
}

type reference struct {
	table, alias, write     string
	depth                   int
	insertTenant, setTenant bool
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
	if word(tokens, i) == "." {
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
		if token.Text == "(" {
			scope := stack[len(stack)-1]
			if word(tokens, i+1) == "select" || word(tokens, i+1) == "with" {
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

func references(tokens []tenantschema.Token) []reference {
	var refs []reference
	scopes := queryScopes(tokens)
	for i, token := range tokens {
		depth := scopes[i]
		start, write := -1, ""
		switch token.Text {
		case "from":
			start = i + 1
			if word(tokens, i-1) == "delete" {
				write = "delete"
			}
		case "join":
			start = i + 1
		case "update":
			if word(tokens, i-1) == "for" || word(tokens, i-1) == "do" {
				continue
			}
			start, write = i+1, "update"
		case "insert":
			if word(tokens, i+1) == "into" {
				start, write = i+2, "insert"
			}
		}
		if start < 0 || word(tokens, start) == "(" {
			continue
		}
		table, next := tableName(tokens, start)
		ref := reference{table: table, write: write, depth: depth}
		if word(tokens, next) == "as" {
			ref.alias = word(tokens, next+1)
		} else if candidate := word(tokens, next); identifier(candidate) && !slices.Contains([]string{"where", "join", "inner", "left", "right", "full", "cross", "on", "set", "returning", "order", "group", "limit", "offset", "having", "union", "for", "using", "values"}, candidate) {
			ref.alias = candidate
		}
		if write == "insert" && word(tokens, next) == "(" {
			for k := next + 1; k < len(tokens) && word(tokens, k) != ")"; k++ {
				if word(tokens, k) == "tenant_id" {
					ref.insertTenant = true
				}
			}
		}
		if write == "update" {
			for k := next; k < len(tokens) && word(tokens, k) != "where" && word(tokens, k) != "returning"; k++ {
				if word(tokens, k) == "tenant_id" && word(tokens, k+1) == "=" {
					ref.setTenant = true
				}
			}
		}
		refs = append(refs, ref)
	}
	return refs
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
	if word(tokens, i-1) == "." {
		return operand{next: i + 1}
	}
	switch {
	case value == "tenant_id":
		return operand{column: true, next: i + 1}
	case identifier(value) && word(tokens, i+1) == "." && word(tokens, i+2) == "tenant_id":
		return operand{qualifier: value, column: true, next: i + 3}
	case strings.HasPrefix(value, "$") && len(value) > 1 && strings.Trim(value[1:], "0123456789") == "":
		return operand{argument: true, next: i + 1}
	case value == "@tenant_id":
		return operand{argument: true, next: i + 1}
	case value == "sqlc" && word(tokens, i+1) == "." && (word(tokens, i+2) == "arg" || word(tokens, i+2) == "narg") && word(tokens, i+3) == "(" && word(tokens, i+4) == "tenant_id" && word(tokens, i+5) == ")":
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
			if ref.depth != depth {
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
	for i, token := range tokens {
		depth := scopes[i]
		switch token.Text {
		case "where", "on":
			clauses[depth] = true
		case "select", "from", "join", "set", "returning", "order", "group", "limit", "offset", "having", "union", ";":
			clauses[depth] = false
		}
		if !clauses[depth] {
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
