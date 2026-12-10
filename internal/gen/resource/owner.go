package resource

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"

	"github.com/stopyellingatme/spinup/internal/gen/fields"
)

// tenantRef is a ref field of a tenant resource whose target is a tenant
// table (ADR 0043 section 5.2). The migration gives the field the composite
// foreign key (column, tenant_id) REFERENCES target (id, tenant_id).
// PostgreSQL then checks in the write statement itself that the referenced
// row exists and belongs to the same tenant. A row of another tenant and a
// missing row violate the same constraint, so the API gives the same answer
// for both.
type tenantRef struct {
	// Column is the ref column, such as project_id.
	Column string
	// Table is the referenced table.
	Table string
	// Self reports a reference to the table of the resource itself.
	Self bool
}

// constraint returns the name of the composite foreign key in table.
func (r tenantRef) constraint(table string) string {
	return pgName(table + "_" + r.Column + "_fkey")
}

// pgName shortens an identifier to the 63 bytes that PostgreSQL keeps.
func pgName(name string) string {
	if len(name) > 63 {
		return name[:63]
	}
	return name
}

// planTenantRefs returns the ref fields of a tenant resource that must refer
// to rows of the same tenant: references to itself and to other tenant
// tables. A reference to any other table keeps the plain foreign key. It
// refuses a parent that has only the owner key (user_id, id) of an older
// generator (ADR 0043 section 5.4), and a reference from a shared resource
// to a tenant table (section 5.2).
func planTenantRefs(spec Spec) ([]tenantRef, error) {
	if !spec.Owned && !spec.Shared {
		return nil, nil
	}
	table := spec.Name.Table()
	var refs []tenantRef
	for _, f := range spec.Fields {
		if f.Type.Ref == "" {
			continue
		}
		if f.Type.Ref == spec.Name.Snake() {
			if spec.Owned {
				refs = append(refs, tenantRef{Column: f.Column(), Table: table, Self: true})
			}
			continue
		}
		parent, _ := fields.ParseName(f.Type.Ref)
		def, ok, err := findTable(spec.Root, parent.Table())
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		tenant, err := hasTenantKey(spec.Root, parent.Table(), def.Body)
		if err != nil {
			return nil, err
		}
		switch {
		case tenant && spec.Shared:
			return nil, fmt.Errorf("cannot reference %s from the shared resource %s: %s is a tenant table, and a shared row cannot point to a row of one tenant\nTry: drop --shared, or remove the field %s", parent.Table(), table, parent.Table(), f.Column())
		case tenant:
			refs = append(refs, tenantRef{Column: f.Column(), Table: parent.Table()})
		case spec.Owned:
			owner, err := hasOwnerKey(spec.Root, parent.Table(), def.Body)
			if err != nil {
				return nil, err
			}
			if owner {
				return nil, fmt.Errorf("cannot reference %s: the table has no tenant key (tenant_id, id).\nTry: run spinup upgrade, or add the column and the unique index in a migration", parent.Table())
			}
		}
	}
	return refs, nil
}

// uniqueTenantColumns matches the column list of the tenant key: exactly
// (tenant_id, id), in this order.
const uniqueTenantColumns = `\(\s*"?tenant_id"?\s*,\s*"?id"?\s*\)`

// uniqueOwnerColumns matches the column list of a unique key on user_id and
// id, in either order: the owner key of an older generator.
const uniqueOwnerColumns = `\(\s*(?:"?user_id"?\s*,\s*"?id"?|"?id"?\s*,\s*"?user_id"?)\s*\)`

// hasTenantKey reports whether table has the tenant key (tenant_id, id): a
// UNIQUE clause in its CREATE TABLE body, or a unique index in the Up section
// of any migration (ADR 0043 section 5.3).
func hasTenantKey(root, table, body string) (bool, error) {
	return hasUniqueKey(root, table, body, uniqueTenantColumns)
}

// hasOwnerKey reports whether table has a unique key on (user_id, id): the
// key of an owned table of an older generator.
func hasOwnerKey(root, table, body string) (bool, error) {
	return hasUniqueKey(root, table, body, uniqueOwnerColumns)
}

// hasUniqueKey reports whether table has a unique key on the columns that
// the pattern columns matches: a UNIQUE clause in body, or a unique index in
// the Up section of any migration.
func hasUniqueKey(root, table, body, columns string) (bool, error) {
	if regexp.MustCompile(`(?i)\bUNIQUE\s*` + columns).MatchString(body) {
		return true, nil
	}
	index := regexp.MustCompile(`(?is)\bCREATE\s+UNIQUE\s+INDEX\s+(?:CONCURRENTLY\s+)?(?:IF\s+NOT\s+EXISTS\s+)?(?:"?\w+"?\s+)?ON\s+(?:ONLY\s+)?(?:"?public"?\.)?"?` + regexp.QuoteMeta(table) + `"?\s*(?:USING\s+btree\s*)?` + columns)
	paths, err := migrationPaths(root)
	if err != nil {
		return false, err
	}
	for _, path := range paths {
		data, err := os.ReadFile(filepath.Join(root, path))
		if err != nil {
			return false, fmt.Errorf("read %s: %w\nTry: check the file permissions", path, err)
		}
		if index.MatchString(upSection(string(data))) {
			return true, nil
		}
	}
	return false, nil
}

// tenantRefFor returns the tenant reference of column, if any.
func (s Spec) tenantRefFor(column string) (tenantRef, bool) {
	for _, r := range s.tenantRefs {
		if r.Column == column {
			return r, true
		}
	}
	return tenantRef{}, false
}

// refMessage is the field error of a reference to a row that does not exist
// or that belongs to another tenant.
const refMessage = "must refer to an existing record"
