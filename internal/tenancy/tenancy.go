// Package tenancy reads and writes spinup.resources.toml, the list of the app
// tables and their tenant scope (ADR 0043 section 7). It is the only reader
// and writer of the file.
package tenancy

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/pelletier/go-toml/v2"
)

// ListPath is the path of the list, relative to the app root.
const ListPath = "spinup.resources.toml"

// Scope is the tenant scope of a table.
type Scope string

// The scopes of a table.
const (
	// ScopeTenant is a table with tenant_id and the tenant key (tenant_id, id).
	ScopeTenant Scope = "tenant"
	// ScopeShared is a table with no tenant. It needs a reason.
	ScopeShared Scope = "shared"
	// ScopeManual is a table that the owner moves by hand. It needs a reason.
	ScopeManual Scope = "manual"
)

// Table is one entry of the list.
type Table struct {
	// Name is the table name.
	Name string
	// Scope is the tenant scope of the table.
	Scope Scope
	// Reason tells why a shared or manual table has no tenant.
	Reason string
	// Generated marks a table that spinup g resource made.
	Generated bool
}

// List is the content of spinup.resources.toml.
type List struct {
	// Schema is the version of the file format. It is 1.
	Schema int
	// Confirmed is the confirmation of the owner for the tenancy codemod.
	Confirmed bool
	// Tables are the entries. Marshal sorts them by name.
	Tables []Table
}

type rawList struct {
	Schema    int        `toml:"schema"`
	Confirmed bool       `toml:"confirmed"`
	Tables    []rawTable `toml:"tables"`
}

type rawTable struct {
	Name      string `toml:"name"`
	Scope     string `toml:"scope"`
	Reason    string `toml:"reason"`
	Generated bool   `toml:"generated"`
}

const fixTry = "Try: fix " + ListPath + " (see docs/commands/generate-resource.md)"

// Read reads the list of the app under root. With no file, it returns found
// false and no error. It refuses an unknown key, an unknown scope, a schema
// other than 1, a shared or manual entry with no reason, and two entries
// with the same name.
func Read(root string) (list List, found bool, err error) {
	data, err := os.ReadFile(filepath.Join(root, ListPath))
	if errors.Is(err, os.ErrNotExist) {
		return List{}, false, nil
	}
	if err != nil {
		return List{}, false, fmt.Errorf("cannot read %s: %w\nTry: check the file permissions", ListPath, err)
	}
	var raw rawList
	if err := toml.NewDecoder(bytes.NewReader(data)).DisallowUnknownFields().Decode(&raw); err != nil {
		var strict *toml.StrictMissingError
		if errors.As(err, &strict) {
			var keys []string
			for _, e := range strict.Errors {
				keys = append(keys, strings.Join(e.Key(), "."))
			}
			return List{}, true, fmt.Errorf("cannot read %s: unknown key %s\n%s", ListPath, strings.Join(keys, ", "), fixTry)
		}
		return List{}, true, fmt.Errorf("cannot read %s: %w\n%s", ListPath, err, fixTry)
	}
	if raw.Schema != 1 {
		return List{}, true, fmt.Errorf("cannot read %s: schema %d is not known, this spinup reads schema 1\nTry: set schema = 1, or use the spinup version that wrote the file", ListPath, raw.Schema)
	}
	list = List{Schema: raw.Schema, Confirmed: raw.Confirmed}
	seen := map[string]bool{}
	for i, t := range raw.Tables {
		if t.Name == "" {
			return List{}, true, fmt.Errorf("cannot read %s: table entry %d has no name\n%s", ListPath, i+1, fixTry)
		}
		if seen[t.Name] {
			return List{}, true, fmt.Errorf("cannot read %s: the table %s has two entries\nTry: remove one of the entries of %s", ListPath, t.Name, t.Name)
		}
		seen[t.Name] = true
		scope := Scope(t.Scope)
		switch scope {
		case ScopeTenant:
		case ScopeShared, ScopeManual:
			if strings.TrimSpace(t.Reason) == "" {
				return List{}, true, fmt.Errorf("cannot read %s: the table %s has the scope %s and no reason\nTry: add reason = \"<why the table has no tenant>\" to the entry of %s", ListPath, t.Name, scope, t.Name)
			}
		default:
			return List{}, true, fmt.Errorf("cannot read %s: the table %s has the scope %q, which is not known\nTry: use the scope tenant, shared, or manual", ListPath, t.Name, t.Scope)
		}
		list.Tables = append(list.Tables, Table{Name: t.Name, Scope: scope, Reason: t.Reason, Generated: t.Generated})
	}
	return list, true, nil
}

// Marshal returns the file content of the list. It writes the header comment,
// the keys, and the entries sorted by name.
func (l List) Marshal() []byte {
	var b strings.Builder
	b.WriteString("# The tables of this app and their tenant scope (ADR 0043).\n")
	b.WriteString("# `spinup g resource` adds an entry. Edit `scope` and `reason` by hand for a handwritten table.\n")
	fmt.Fprintf(&b, "schema = %d\n", l.Schema)
	fmt.Fprintf(&b, "confirmed = %t\n", l.Confirmed)
	tables := slices.Clone(l.Tables)
	slices.SortStableFunc(tables, func(a, b Table) int { return strings.Compare(a.Name, b.Name) })
	for _, t := range tables {
		b.WriteString("\n[[tables]]\n")
		fmt.Fprintf(&b, "name = %s\n", quote(t.Name))
		fmt.Fprintf(&b, "scope = %s\n", quote(string(t.Scope)))
		if t.Reason != "" {
			fmt.Fprintf(&b, "reason = %s\n", quote(t.Reason))
		}
		fmt.Fprintf(&b, "generated = %t\n", t.Generated)
	}
	return []byte(b.String())
}

// Find returns the entry of the table name.
func (l List) Find(name string) (Table, bool) {
	for _, t := range l.Tables {
		if t.Name == name {
			return t, true
		}
	}
	return Table{}, false
}

// Put adds the entry t, or replaces the entry with the same name.
func (l *List) Put(t Table) {
	for i := range l.Tables {
		if l.Tables[i].Name == t.Name {
			l.Tables[i] = t
			return
		}
	}
	l.Tables = append(l.Tables, t)
}

// Remove removes the entry of the table name. It reports whether the list
// had the entry.
func (l *List) Remove(name string) bool {
	for i := range l.Tables {
		if l.Tables[i].Name == name {
			l.Tables = slices.Delete(l.Tables, i, i+1)
			return true
		}
	}
	return false
}

// quote returns s as a TOML basic string.
func quote(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch {
		case r == '"':
			b.WriteString(`\"`)
		case r == '\\':
			b.WriteString(`\\`)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\t':
			b.WriteString(`\t`)
		case r < 0x20 || r == 0x7f:
			fmt.Fprintf(&b, `\u%04X`, r)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}
