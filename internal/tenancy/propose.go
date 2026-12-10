package tenancy

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/stopyellingatme/spinup/internal/manifest"
)

// Propose returns the table scopes from the app migrations. It writes nothing.
func Propose(root string, lock *manifest.Lock) (List, error) {
	list := List{Schema: 1}
	dir := "api/db/migrations"
	files, err := os.ReadDir(filepath.Join(root, dir))
	if errors.Is(err, os.ErrNotExist) {
		return list, nil
	}
	if err != nil {
		return list, fmt.Errorf("cannot read %s: %w\nTry: check the directory permissions", dir, err)
	}
	slices.SortFunc(files, func(a, b os.DirEntry) int {
		return CompareMigrationNames(a.Name(), b.Name())
	})
	tables := map[string]*proposalTable{}
	for _, file := range files {
		if file.IsDir() || !strings.HasSuffix(file.Name(), ".sql") {
			continue
		}
		path := filepath.Join(dir, file.Name())
		data, err := os.ReadFile(filepath.Join(root, path))
		if err != nil {
			return list, fmt.Errorf("cannot read %s: %w\nTry: check the file permissions", filepath.ToSlash(path), err)
		}
		source := string(data)
		if loc := proposalDown.FindStringIndex(source); loc != nil {
			source = source[:loc[0]]
		}
		for _, stmt := range proposalParts(source, ';') {
			applyProposal(tables, strings.TrimSpace(stmt))
		}
	}
	for name, table := range tables {
		generated := lock != nil && lock.Files["api/db/queries/"+name+".sql"].Template == "gen/resource"
		entry := Table{Name: name, Generated: generated, Scope: ScopeManual}
		_, tenant := table.columns["tenant_id"]
		user, hasUser := table.columns["user_id"]
		switch {
		case table.unknown && table.reason != "":
			entry.Reason = table.reason
		case table.unknown:
			entry.Reason = "cannot read the columns and keys of this table form"
		case tenant && table.key("tenant_id"):
			entry.Scope = ScopeTenant
		case tenant:
			entry.Reason = "no unique key (tenant_id, id)"
		case hasUser && proposalOldUser.MatchString(user) && (table.key("user_id") || slices.Equal(table.keys[table.primaryKey], []string{"id"})):
			entry.Scope = ScopeTenant
		case !hasUser && generated:
			entry.Scope, entry.Reason = ScopeShared, "generated with --shared"
		case !hasUser:
			entry.Reason = "no tenant_id or user_id column"
		case !proposalOldUser.MatchString(user):
			entry.Reason = "no user_id bigint NOT NULL REFERENCES users column"
		default:
			entry.Reason = "no primary key on id alone or unique key (user_id, id)"
		}
		list.Tables = append(list.Tables, entry)
	}
	slices.SortFunc(list.Tables, func(a, b Table) int { return strings.Compare(a.Name, b.Name) })
	return list, nil
}

// This reader covers the proposal forms only. The resource reader imports this
// package. The doctor reader belongs to a higher layer (ADR 0043 section 7.5).
type proposalTable struct {
	columns    map[string]string
	keys       map[string][]string
	primaryKey string
	unknown    bool
	// reason names the first alteration that the reader cannot apply.
	reason string
}

// alteration marks the table as unknown after an ALTER TABLE action that the
// reader does not apply to its model. A stale model can give a wrong scope.
func (t *proposalTable) alteration(action string) {
	if !t.unknown {
		action = strings.Join(strings.Fields(action), " ")
		if len(action) > 80 {
			action = action[:80] + "..."
		}
		t.unknown, t.reason = true, "cannot read the alteration "+action
	}
}

// proposalRuleColumn reports whether the proposal rules read the column.
func proposalRuleColumn(name string) bool {
	return name == "id" || name == "tenant_id" || name == "user_id"
}

func (t *proposalTable) key(scope string) bool {
	for name, cols := range t.keys {
		if name != t.primaryKey && slices.Equal(cols, []string{scope, "id"}) {
			return true
		}
	}
	return false
}

const proposalID = `(?:"[a-zA-Z_][a-zA-Z_0-9]*"|[a-zA-Z_][a-zA-Z_0-9]*)`
const proposalName = `(?:"?public"?\s*\.\s*)?(` + proposalID + `)`

var (
	proposalDown       = regexp.MustCompile(`(?m)^\s*--\s*\+goose\s+Down\b`)
	proposalCreateName = regexp.MustCompile(`(?is)^CREATE\s+(?:UNLOGGED\s+)?TABLE\s+(?:IF\s+NOT\s+EXISTS\s+)?` + proposalName + `(?:\s|\(|$)`)
	proposalCreate     = regexp.MustCompile(`(?is)^CREATE\s+(?:UNLOGGED\s+)?TABLE\s+(?:IF\s+NOT\s+EXISTS\s+)?` + proposalName + `\s*\((.*)\)\s*$`)
	proposalDrop       = regexp.MustCompile(`(?is)^DROP\s+TABLE\s+(?:IF\s+EXISTS\s+)?(.*)$`)
	proposalAlter      = regexp.MustCompile(`(?is)^ALTER\s+TABLE\s+(?:IF\s+EXISTS\s+)?(?:ONLY\s+)?` + proposalName + `\s+(.*)$`)
	proposalIndex      = regexp.MustCompile(`(?is)^CREATE\s+UNIQUE\s+INDEX\s+(?:CONCURRENTLY\s+)?(?:IF\s+NOT\s+EXISTS\s+)?` + proposalName + `\s+ON\s+(?:ONLY\s+)?` + proposalName + `\s*(?:USING\s+btree\s*)?\(([^()]*)\)\s*$`)
	proposalDropIndex  = regexp.MustCompile(`(?is)^DROP\s+INDEX\s+(?:CONCURRENTLY\s+)?(?:IF\s+EXISTS\s+)?(.*)$`)
	proposalUnique     = regexp.MustCompile(`(?is)^(?:CONSTRAINT\s+(` + proposalID + `)\s+)?UNIQUE\s*\(([^()]*)\)\s*$`)
	proposalPrimary    = regexp.MustCompile(`(?is)^(?:CONSTRAINT\s+(` + proposalID + `)\s+)?PRIMARY\s+KEY\s*\(([^()]*)\)\s*$`)
	proposalColumnPK   = regexp.MustCompile(`(?is)(?:^|\s)(?:CONSTRAINT\s+(` + proposalID + `)\s+)?PRIMARY\s+KEY\s*$`)
	proposalColumn     = regexp.MustCompile(`(?is)^(` + proposalID + `)\s+(.*)$`)
	proposalAdd        = regexp.MustCompile(`(?is)^ADD\s+(?:COLUMN\s+)?(?:IF\s+NOT\s+EXISTS\s+)?(.*)$`)
	proposalRemove     = regexp.MustCompile(`(?is)^DROP\s+(COLUMN|CONSTRAINT)\s+(?:IF\s+EXISTS\s+)?(` + proposalID + `)`)
	proposalOldUser    = regexp.MustCompile(`(?is)^bigint\s+NOT\s+NULL\s+REFERENCES\s+(?:"?public"?\s*\.\s*)?"?users"?(?:\s*\(\s*"?id"?\s*\))?(?:\s|$)`)
	proposalNotNull    = regexp.MustCompile(`(?is)^ALTER\s+(?:COLUMN\s+)?(` + proposalID + `)\s+SET\s+NOT\s+NULL\s*$`)
	proposalNullable   = regexp.MustCompile(`(?is)^ALTER\s+(?:COLUMN\s+)?(` + proposalID + `)\s+DROP\s+NOT\s+NULL\s*$`)
	proposalNotNullDef = regexp.MustCompile(`(?is)\s*\bNOT\s+NULL\b`)
	proposalRenameTo   = regexp.MustCompile(`(?is)^RENAME\s+TO\s+` + proposalName + `\s*$`)
	// An action of these forms changes no column and no key of the rules.
	proposalHarmless = regexp.MustCompile(`(?is)^(?:(?:ENABLE|DISABLE|FORCE|NO\s+FORCE|OWNER\s+TO|VALIDATE\s+CONSTRAINT|ALTER\s+CONSTRAINT|REPLICA\s+IDENTITY|CLUSTER\s+ON|SET\s+(?:WITHOUT\s+CLUSTER|LOGGED|UNLOGGED|TABLESPACE|ACCESS\s+METHOD|WITHOUT\s+OIDS))\b|(?:SET|RESET)\s*\()`)
	// An ALTER COLUMN action of these forms changes no column of the rules.
	proposalAlterColumn  = regexp.MustCompile(`(?is)^ALTER\s+(?:COLUMN\s+)?(` + proposalID + `)\s+(.*)$`)
	proposalColumnOption = regexp.MustCompile(`(?is)^(?:(?:SET|DROP)\s+DEFAULT|SET\s+(?:STATISTICS|STORAGE|COMPRESSION))\b|^(?:SET|RESET)\s*\(`)
	proposalDollar       = regexp.MustCompile(`^\$(?:[a-zA-Z_][a-zA-Z_0-9]*)?\$`)
)

func proposalIdent(s string) string {
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, `"`) {
		return strings.Trim(s, `"`)
	}
	return strings.ToLower(s)
}
func proposalColumns(s string) []string {
	parts := strings.Split(s, ",")
	for i := range parts {
		parts[i] = proposalIdent(parts[i])
	}
	return parts
}
func (t *proposalTable) define(def, table string) {
	def = strings.TrimSpace(def)
	if m := proposalPrimary.FindStringSubmatch(def); m != nil {
		t.setPrimaryKey(table, m[1], proposalColumns(m[2]))
		return
	}
	if m := proposalUnique.FindStringSubmatch(def); m != nil {
		key := proposalIdent(m[1])
		if key == "" {
			key = "@" + def
		}
		t.keys[key] = proposalColumns(m[2])
		return
	}
	if m := proposalColumn.FindStringSubmatch(def); m != nil {
		col := proposalIdent(m[1])
		switch strings.ToLower(col) {
		case "constraint", "foreign", "check", "primary", "unique", "exclude":
			return
		}
		t.columns[col] = m[2]
		if p := proposalColumnPK.FindStringSubmatch(m[2]); p != nil {
			t.setPrimaryKey(table, p[1], []string{col})
		}
	}
}

func (t *proposalTable) setPrimaryKey(table, name string, columns []string) {
	key := proposalIdent(name)
	if key == "" {
		key = table + "_pkey"
	}
	t.primaryKey = key
	t.keys[key] = columns
}

func applyProposal(tables map[string]*proposalTable, stmt string) {
	if m := proposalCreate.FindStringSubmatch(stmt); m != nil {
		t := &proposalTable{columns: map[string]string{}, keys: map[string][]string{}}
		for _, def := range proposalParts(m[2], ',') {
			t.define(def, proposalIdent(m[1]))
		}
		tables[proposalIdent(m[1])] = t
	} else if m := proposalCreateName.FindStringSubmatch(stmt); m != nil {
		tables[proposalIdent(m[1])] = &proposalTable{columns: map[string]string{}, keys: map[string][]string{}, unknown: true}
	} else if m := proposalDrop.FindStringSubmatch(stmt); m != nil {
		for _, part := range strings.Split(m[1], ",") {
			words := strings.Fields(part)
			if len(words) > 0 {
				delete(tables, proposalIdent(strings.TrimPrefix(words[0], "public.")))
			}
		}
	} else if m := proposalIndex.FindStringSubmatch(stmt); m != nil {
		if t := tables[proposalIdent(m[2])]; t != nil {
			t.keys["index:"+proposalIdent(m[1])] = proposalColumns(m[3])
		}
	} else if m := proposalDropIndex.FindStringSubmatch(stmt); m != nil {
		for _, part := range strings.Split(m[1], ",") {
			words := strings.Fields(part)
			if len(words) == 0 {
				continue
			}
			for _, t := range tables {
				delete(t.keys, "index:"+proposalIdent(strings.TrimPrefix(words[0], "public.")))
			}
		}
	} else if m := proposalAlter.FindStringSubmatch(stmt); m != nil {
		name := proposalIdent(m[1])
		t := tables[name]
		if t == nil {
			return
		}
		if r := proposalRenameTo.FindStringSubmatch(strings.TrimSpace(m[2])); r != nil {
			// Follow the table to its new name. The rules do not read a renamed table.
			delete(tables, name)
			tables[proposalIdent(r[1])] = t
			t.alteration(m[2])
			return
		}
		for _, action := range proposalParts(m[2], ',') {
			action = strings.TrimSpace(action)
			if a := proposalAdd.FindStringSubmatch(action); a != nil {
				t.define(a[1], name)
			} else if a := proposalRemove.FindStringSubmatch(action); a != nil {
				name := proposalIdent(a[2])
				if strings.EqualFold(a[1], "CONSTRAINT") {
					delete(t.keys, name)
					if t.primaryKey == name {
						t.primaryKey = ""
					}
				} else {
					delete(t.columns, name)
					for key, cols := range t.keys {
						if slices.Contains(cols, name) {
							delete(t.keys, key)
							if t.primaryKey == key {
								t.primaryKey = ""
							}
						}
					}
				}
			} else if a := proposalNotNull.FindStringSubmatch(action); a != nil {
				name := proposalIdent(a[1])
				// Place NOT NULL after the type, as in a generated column definition.
				if def, ok := t.columns[name]; ok && !proposalNotNullDef.MatchString(def) {
					typ, rest, _ := strings.Cut(def, " ")
					t.columns[name] = typ + " NOT NULL " + rest
				}
			} else if a := proposalNullable.FindStringSubmatch(action); a != nil {
				name := proposalIdent(a[1])
				if def, ok := t.columns[name]; ok {
					t.columns[name] = strings.TrimSpace(proposalNotNullDef.ReplaceAllString(def, ""))
				}
			} else if proposalHarmless.MatchString(action) {
				continue
			} else if a := proposalAlterColumn.FindStringSubmatch(action); a != nil {
				// A type or an identity change of a rule column can change the scope.
				if !proposalColumnOption.MatchString(a[2]) && proposalRuleColumn(proposalIdent(a[1])) {
					t.alteration(action)
				}
			} else {
				// RENAME and each other action that the reader does not apply.
				t.alteration(action)
			}
		}
	}
}

// proposalParts separates SQL outside quotes and parentheses. It removes comments
// and preserves function bodies as single values.
func proposalParts(source string, separator byte) []string {
	var out []string
	var b strings.Builder
	depth := 0
	for i := 0; i < len(source); {
		switch {
		case strings.HasPrefix(source[i:], "--"):
			end := strings.IndexByte(source[i:], '\n')
			if end < 0 {
				i = len(source)
			} else {
				i += end + 1
			}
			b.WriteByte(' ')
		case strings.HasPrefix(source[i:], "/*"):
			i += 2
			level := 1
			for i < len(source) && level > 0 {
				switch {
				case strings.HasPrefix(source[i:], "/*"):
					level++
					i += 2
				case strings.HasPrefix(source[i:], "*/"):
					level--
					i += 2
				default:
					i++
				}
			}
			b.WriteByte(' ')
		case source[i] == '\'' || source[i] == '"':
			start, quote := i, source[i]
			i++
			for i < len(source) {
				if source[i] == quote {
					i++
					if i < len(source) && source[i] == quote {
						i++
						continue
					}
					break
				}
				i++
			}
			b.WriteString(source[start:i])
		case source[i] == '$' && proposalDollar.FindString(source[i:]) != "":
			tag := proposalDollar.FindString(source[i:])
			start := i
			i += len(tag)
			if end := strings.Index(source[i:], tag); end >= 0 {
				i += end + len(tag)
			} else {
				i = len(source)
			}
			b.WriteString(source[start:i])
		default:
			ch := source[i]
			i++
			if ch == separator && depth == 0 {
				out = append(out, b.String())
				b.Reset()
				continue
			}
			if ch == '(' {
				depth++
			}
			if ch == ')' {
				depth--
			}
			b.WriteByte(ch)
		}
	}
	if strings.TrimSpace(b.String()) != "" {
		out = append(out, b.String())
	}
	return out
}
