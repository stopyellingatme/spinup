package resource

import (
	"fmt"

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
		// A kit table keeps the plain foreign key, also when it has tenant_id
		// (section 5.2). The kit owns its keys, and an app migration cannot add one.
		if !ok || def.Kit {
			continue
		}
		switch tenant := def.tenantKey(); {
		case tenant && spec.Shared:
			return nil, fmt.Errorf("cannot reference %s from the shared resource %s: %s is a tenant table, and a shared row cannot point to a row of one tenant\nTry: drop --shared, or remove the field %s", parent.Table(), table, parent.Table(), f.Column())
		case tenant:
			refs = append(refs, tenantRef{Column: f.Column(), Table: parent.Table()})
		case spec.Owned && (def.ownerKey() || def.hasColumn("tenant_id")):
			// The parent is in the form before ADR 0043, or a later
			// migration dropped its tenant key (section 5.4).
			return nil, fmt.Errorf("cannot reference %s: the table has no tenant key (tenant_id, id).\nTry: run spinup upgrade, or add the column and the unique index in a migration", parent.Table())
		}
	}
	return refs, nil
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
