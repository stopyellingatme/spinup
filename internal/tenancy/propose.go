package tenancy

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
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
		number := func(s string) uint64 {
			prefix, _, _ := strings.Cut(s, "_")
			prefix = strings.TrimSuffix(prefix, ".sql")
			n, _ := strconv.ParseUint(prefix, 10, 64)
			return n
		}
		x, y := number(a.Name()), number(b.Name())
		if x < y {
			return -1
		}
		if x > y {
			return 1
		}
		return strings.Compare(a.Name(), b.Name())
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
		case table.unknown:
			entry.Reason = "cannot read the columns and keys of this table form"
		case tenant && table.key("tenant_id"):
			entry.Scope = ScopeTenant
		case tenant:
			entry.Reason = "no unique key (tenant_id, id)"
		case hasUser && proposalOldUser.MatchString(user) && table.key("user_id"):
			entry.Scope = ScopeTenant
		case !hasUser && generated:
			entry.Scope, entry.Reason = ScopeShared, "generated with --shared"
		case !hasUser:
			entry.Reason = "no tenant_id or user_id column"
		case !proposalOldUser.MatchString(user):
			entry.Reason = "no user_id bigint NOT NULL REFERENCES users column"
		default:
			entry.Reason = "no unique key (user_id, id)"
		}
		list.Tables = append(list.Tables, entry)
	}
	slices.SortFunc(list.Tables, func(a, b Table) int { return strings.Compare(a.Name, b.Name) })
	return list, nil
}

// This reader covers the proposal forms only. The resource reader imports this
// package. The doctor reader belongs to a higher layer (ADR 0043 section 7.5).
type proposalTable struct {
	columns map[string]string
	keys    map[string][]string
	unknown bool
}

func (t *proposalTable) key(scope string) bool {
	for _, cols := range t.keys {
		if slices.Equal(cols, []string{scope, "id"}) {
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
	proposalColumn     = regexp.MustCompile(`(?is)^(` + proposalID + `)\s+(.*)$`)
	proposalAdd        = regexp.MustCompile(`(?is)^ADD\s+(?:COLUMN\s+)?(?:IF\s+NOT\s+EXISTS\s+)?(.*)$`)
	proposalRemove     = regexp.MustCompile(`(?is)^DROP\s+(COLUMN|CONSTRAINT)\s+(?:IF\s+EXISTS\s+)?(` + proposalID + `)`)
	proposalOldUser    = regexp.MustCompile(`(?is)^bigint\s+NOT\s+NULL\s+REFERENCES\s+(?:"?public"?\s*\.\s*)?"?users"?(?:\s*\(\s*"?id"?\s*\))?(?:\s|$)`)
	proposalNotNull    = regexp.MustCompile(`(?is)^ALTER\s+(?:COLUMN\s+)?(` + proposalID + `)\s+SET\s+NOT\s+NULL\s*$`)
	proposalDollar     = regexp.MustCompile(`^\$(?:[a-zA-Z_][a-zA-Z_0-9]*)?\$`)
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
func (t *proposalTable) define(def string) {
	def = strings.TrimSpace(def)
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
	}
}
func applyProposal(tables map[string]*proposalTable, stmt string) {
	if m := proposalCreate.FindStringSubmatch(stmt); m != nil {
		t := &proposalTable{columns: map[string]string{}, keys: map[string][]string{}}
		for _, def := range proposalParts(m[2], ',') {
			t.define(def)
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
		t := tables[proposalIdent(m[1])]
		if t == nil {
			return
		}
		for _, action := range proposalParts(m[2], ',') {
			action = strings.TrimSpace(action)
			if a := proposalAdd.FindStringSubmatch(action); a != nil {
				t.define(a[1])
			} else if a := proposalRemove.FindStringSubmatch(action); a != nil {
				name := proposalIdent(a[2])
				if strings.EqualFold(a[1], "CONSTRAINT") {
					delete(t.keys, name)
				} else {
					delete(t.columns, name)
					for key, cols := range t.keys {
						if slices.Contains(cols, name) {
							delete(t.keys, key)
						}
					}
				}
			} else if a := proposalNotNull.FindStringSubmatch(action); a != nil {
				name := proposalIdent(a[1])
				// Place NOT NULL after the type, as in a generated column definition.
				if def, ok := t.columns[name]; ok {
					typ, rest, _ := strings.Cut(def, " ")
					t.columns[name] = typ + " NOT NULL " + rest
				}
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
