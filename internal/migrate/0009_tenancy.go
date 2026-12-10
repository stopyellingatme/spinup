package migrate

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/stopyellingatme/spinup/internal/doctor/tenantschema"
	"github.com/stopyellingatme/spinup/internal/gen/fields"
	"github.com/stopyellingatme/spinup/internal/gen/resource"
	"github.com/stopyellingatme/spinup/internal/manifest"
	"github.com/stopyellingatme/spinup/internal/tenancy"
)

// TenancyID identifies the codemod that moves the app tables to tenants (ADR 0043
// section 15).
const TenancyID = "0009_tenancy"

// TenancySince is the template version of the tenancy move. The codemods 0009_tenancy and
// 0010_tenancy_report run when an upgrade crosses it. The main loop sets it to the
// template version of the release (ADR 0043 section 15.1). The value is the number of
// commits of the branch that holds the move, plus 1. It must be above each version that
// was built without the move, and at or below the version of the release.
const TenancySince = "0.1.0-alpha.1418"

// tenancyFirstNumber is the lowest number of the tenancy migration. The kit migrations of
// the move use the numbers up to 00018 (ADR 0043 section 3.1).
const tenancyFirstNumber = 19

// tenancyGuide is the upgrade guide of the move.
const tenancyGuide = "docs/upgrade/tenancy.md"

// tenancySchemaTestPath is the schema test that all resources share (ADR 0043 section 5.9).
const tenancySchemaTestPath = "api/internal/handlers/tenant_schema_test.go"

// tenancyAuditActor is the first statement of the migration (ADR 0043 section 3.7).
const tenancyAuditActor = `SELECT set_config('spinup.audit', '{"kind":"system","source":"migrate"}', true);`

// tenancyManual starts the description of each change that the owner makes by hand.
const tenancyManual = "Manual step: "

// The errors of ADR 0043 section 15.3. Each one ends with a Try: line. The texts end with a
// full stop, as the ADR writes them, so they are variables and not constants (ST1005).
var (
	errTenancyNoList       = "cannot move the app to tenants: spinup.resources.toml is missing.\nTry: run spinup g tenancy, check the scope of each table, set confirmed = true, commit the file, then run spinup upgrade again."
	errTenancyNotConfirmed = "cannot move the app to tenants: the resource list is not confirmed.\nTry: check the scope of each table in spinup.resources.toml, set confirmed = true, commit the file, then run spinup upgrade again."
	errTenancyNoEntry      = "cannot move the app to tenants: the resource list has no entry for the table %s.\nTry: run spinup g tenancy, check the new entry, commit the file, then run spinup upgrade again."
	errTenancyNoUser       = "cannot move the table %s to tenants: it has no user_id column that gives the tenant of a row.\nTry: set its scope to manual in spinup.resources.toml, commit the file, and move the table by hand (docs/upgrade/tenancy.md)."
)

func init() { Register(tenancyMove()) }

// tenancyMove returns the Before codemod 0009_tenancy.
func tenancyMove() Migration {
	return Migration{
		ID: TenancyID, Since: TenancySince, Desc: "Move the app tables to tenants", Stage: Before,
		Plan: func(c *Ctx) ([]Change, error) {
			w, err := planTenancyMove(c)
			if err != nil {
				return nil, err
			}
			return w.changes, nil
		},
		Apply: applyTenancyMove,
	}
}

// tenancyRef is a composite reference (<column>, user_id) of a moved table.
type tenancyRef struct {
	table, name, column, target string
}

// tenancyTable is a table with the scope tenant in the form before the move.
type tenancyTable struct {
	name string
	// dropKey is true when the codemod drops the index <name>_user_id_id_idx.
	dropKey bool
	// tenantIndex and userIndex are true when the Up part makes the index
	// <name>_tenant_id_id_idx and the index <name>_user_id_idx. An earlier app migration can
	// already have the index (tenancyRelations.claim).
	tenantIndex, userIndex bool
}

// tenancyFile is one file that the codemod writes. A nil data means that the plan renders
// the bytes in a scratch copy of the app with the migration (renderTenantFiles).
type tenancyFile struct {
	path, table string
	data        []byte
	// isolation marks the isolation test of a table (resource.TenantTestFile).
	isolation bool
	// change is the index of the change of the file in tenancyWork.changes.
	change int
}

// tenancyWork is the result of the plan. Plan and Apply compute it in the same way.
type tenancyWork struct {
	migration string
	moved     []tenancyTable
	refs      []tenancyRef
	files     []tenancyFile
	changes   []Change
}

// planTenancyMove reads the app and returns the work of the codemod. It writes nothing.
func planTenancyMove(c *Ctx) (*tenancyWork, error) {
	w := &tenancyWork{}
	if c.Lock == nil || !slices.Contains(c.Lock.Packs, "auth") {
		return w, nil
	}
	if err := w.planTables(c); err != nil {
		return nil, err
	}
	if err := w.planAuditSchema(c); err != nil {
		return nil, err
	}
	return w, nil
}

// planTables plans the migration of the app tables and the files of the generated tables.
func (w *tenancyWork) planTables(c *Ctx) error {
	schema, err := tenantschema.Read(c.Root)
	if err != nil {
		return tenancyError(err)
	}
	proposed, err := tenancy.Propose(c.Root, c.Lock)
	if err != nil {
		return err
	}
	if len(proposed.Tables) == 0 && len(schema.Tables) == 0 {
		return nil
	}
	moved := true
	for _, table := range schema.Tables {
		moved = moved && tenancyKey(table)
	}
	for _, entry := range proposed.Tables {
		table := schema.Tables[entry.Name]
		moved = moved && table != nil && tenancyKey(table)
	}
	if moved {
		return nil
	}
	list, found, err := tenancy.Read(c.Root)
	if err != nil {
		return err
	}
	if !found {
		return errors.New(errTenancyNoList)
	}
	if !list.Confirmed {
		return errors.New(errTenancyNotConfirmed)
	}
	for _, entry := range proposed.Tables {
		if _, ok := list.Find(entry.Name); !ok {
			return fmt.Errorf(errTenancyNoEntry, entry.Name)
		}
	}
	names := make([]string, 0, len(schema.Tables))
	for name := range schema.Tables {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		if _, ok := list.Find(name); !ok {
			return fmt.Errorf(errTenancyNoEntry, name)
		}
	}

	// The tables with the scope tenant in the form before the move, in the order of the list.
	movedNames := map[string]bool{}
	for _, entry := range list.Tables {
		table := schema.Tables[entry.Name]
		if entry.Scope != tenancy.ScopeTenant || table == nil || tenancyKey(table) {
			continue
		}
		if _, ok := table.Columns["tenant_id"]; ok {
			return fmt.Errorf("cannot move the table %s to tenants: it has a column tenant_id but no unique key (tenant_id, id)\nTry: add the key by hand, or set its scope to manual in %s and commit the file", entry.Name, tenancy.ListPath)
		}
		if _, ok := table.Columns["user_id"]; !ok {
			return fmt.Errorf(errTenancyNoUser, entry.Name)
		}
		movedNames[entry.Name] = true
		w.moved = append(w.moved, tenancyTable{name: entry.Name})
	}
	if err := w.planReferences(schema, list, movedNames); err != nil {
		return err
	}
	if len(w.moved) > 0 {
		if err := w.planIndexes(c.Root, schema); err != nil {
			return err
		}
		number, err := tenancyMigrationNumber(c)
		if err != nil {
			return err
		}
		w.migration = fmt.Sprintf("api/db/migrations/%05d_tenancy.sql", number)
		w.changes = append(w.changes, Change{Path: w.migration, Desc: "add the tenant column and the tenant key to " + strings.Join(tenancyNames(w.moved), ", ")})
	}

	// The files of each generated table, in the order of the list.
	for _, entry := range list.Tables {
		if !entry.Generated || schema.Tables[entry.Name] == nil {
			continue
		}
		switch {
		case entry.Scope == tenancy.ScopeTenant && movedNames[entry.Name]:
			if err := w.planTenantFiles(c, entry.Name); err != nil {
				return err
			}
		case entry.Scope == tenancy.ScopeShared:
			if err := w.planSharedFiles(c, entry.Name); err != nil {
				return err
			}
		}
	}
	if len(w.files) > 0 || len(w.moved) > 0 {
		if err := w.planSchemaTest(c); err != nil {
			return err
		}
	}
	for _, entry := range list.Tables {
		if entry.Scope == tenancy.ScopeManual {
			w.changes = append(w.changes, Change{Path: tenancy.ListPath, Desc: fmt.Sprintf("%sthe table %s has the scope manual: the upgrade leaves it as it is. Move it to tenants by hand (%s)", tenancyManual, entry.Name, tenancyGuide)})
		}
	}
	return w.renderTenantFiles(c)
}

// planIndexes decides which indexes the Up part makes. An index that an earlier app
// migration already made, with the same name and columns, stays, and the Down part keeps it.
// An earlier index of another name on (user_id) also makes the index <table>_user_id_idx
// needless. A name that an object of another shape uses stops the codemod.
func (w *tenancyWork) planIndexes(root string, schema tenantschema.Schema) error {
	names, err := readTenancyRelations(root, schema)
	if err != nil {
		return err
	}
	for i, t := range w.moved {
		if w.moved[i].tenantIndex, err = names.claim(t.name+"_tenant_id_id_idx", t.name, "tenant_id", "id"); err != nil {
			return err
		}
		user := t.name + "_user_id_idx"
		if _, exists := names[tenancyPGName(user)]; !exists && names.covered(t.name, "user_id") {
			continue
		}
		if w.moved[i].userIndex, err = names.claim(user, t.name, "user_id"); err != nil {
			return err
		}
	}
	return nil
}

// planAuditSchema plans api/openapi/schemas/audit_event.yaml: the form with tenant_id that
// spinup g resource writes (ADR 0043 section 15). It replaces a file in the pristine old
// form, by the lock hash or by the bytes of the old generator. It names a file that the owner
// changed as a manual step and leaves it.
func (w *tenancyWork) planAuditSchema(c *Ctx) error {
	current, err := tenancyRead(c.Root, tenancyAuditSchemaPath)
	if err != nil || current == nil {
		return err
	}
	data := tenancyAuditSchema()
	if bytes.Equal(current, data) {
		return nil
	}
	pristine := bytes.Equal(current, []byte(tenancyAuditSchemaOld))
	if !pristine {
		if pristine, err = tenancyPristine(c, tenancyAuditSchemaPath); err != nil {
			return err
		}
	}
	if !pristine {
		w.changes = append(w.changes, Change{Path: tenancyAuditSchemaPath, Desc: tenancyManual + tenancyAuditSchemaPath + " differs from the file that spinup wrote. Add the property tenant_id (type integer, format int64) to AuditEvent by hand"})
		return nil
	}
	w.files = append(w.files, tenancyFile{path: tenancyAuditSchemaPath, data: data})
	w.changes = append(w.changes, Change{Path: tenancyAuditSchemaPath, Desc: "add tenant_id to the audit event schema"})
	return nil
}

// tenancyAuditSchemaPath is the schema of the audit events that spinup g resource writes for
// a resource with history.
const tenancyAuditSchemaPath = "api/openapi/schemas/audit_event.yaml"

// tenancyAuditOwner is the property owner_id of tenancyAuditSchemaOld. The new form adds
// tenant_id after it.
const tenancyAuditOwner = "    owner_id:\n      type: integer\n      format: int64\n"

// tenancyAuditSchema returns the form of the audit event schema with tenant_id.
func tenancyAuditSchema() []byte {
	tenant := "    tenant_id:\n      type: integer\n      format: int64\n"
	return []byte(strings.Replace(tenancyAuditSchemaOld, tenancyAuditOwner, tenancyAuditOwner+tenant, 1))
}

// tenancyAuditSchemaOld is the audit event schema that spinup g resource wrote before the
// tenancy move (commit c1632d14).
const tenancyAuditSchemaOld = `AuditEvent:
  type: object
  required: [id, occurred_at, action, table_name, record_id, changes, actor]
  properties:
    id:
      type: integer
      format: int64
    occurred_at:
      type: string
      format: date-time
    action:
      type: string
    table_name:
      type: string
    record_id:
      type: string
    owner_id:
      type: integer
      format: int64
    changes:
      description: Field changes. A row change maps each field to an object with old, new, or redacted. A custom event (audit.Record) may hold any JSON value.
      type: object
      additionalProperties: true
    actor:
      type: object
      required: [kind]
      properties:
        kind:
          type: string
        id:
          type: integer
          format: int64
        email:
          type: string
        role:
          type: string
        source:
          type: string
        reason:
          type: string
        request_id:
          type: string
AuditEventList:
  type: object
  required: [items]
  properties:
    items:
      type: array
      items:
        $ref: "#/components/schemas/AuditEvent"
`

// planReferences finds the composite references (<column>, user_id) of the moved tables and
// the keys (user_id, id) that the migration drops.
func (w *tenancyWork) planReferences(schema tenantschema.Schema, list tenancy.List, movedNames map[string]bool) error {
	tenantScope := func(name string) bool {
		entry, ok := list.Find(name)
		table := schema.Tables[name]
		return ok && entry.Scope == tenancy.ScopeTenant && table != nil && (movedNames[name] || tenancyKey(table))
	}
	// A table that is not moved and that references a moved table with its key (id, user_id)
	// keeps that key, so the index of the moved table stays.
	kept := map[string]bool{}
	var tables []string
	for name := range schema.Tables {
		tables = append(tables, name)
	}
	slices.Sort(tables)
	for _, name := range tables {
		if movedNames[name] {
			continue
		}
		for _, key := range schema.Tables[name].Constraints {
			if movedNames[key.Target] && slices.Contains(key.References, "user_id") {
				kept[key.Target] = true
			}
		}
	}
	for i, moved := range w.moved {
		table := schema.Tables[moved.name]
		keys := make([]string, 0, len(table.Constraints))
		for key := range table.Constraints {
			keys = append(keys, key)
		}
		slices.Sort(keys)
		for _, key := range keys {
			constraint := table.Constraints[key]
			if len(constraint.Columns) != 2 || constraint.Columns[1] != "user_id" || !slices.Equal(constraint.References, []string{"id", "user_id"}) {
				continue
			}
			if !tenantScope(constraint.Target) {
				return fmt.Errorf("cannot move the table %s to tenants: its reference (%s, user_id) to %s needs the tenant key of %s, and %s has no scope tenant\nTry: give %s the scope tenant in %s, or set the scope of %s to manual, then commit the file", moved.name, constraint.Columns[0], constraint.Target, constraint.Target, constraint.Target, constraint.Target, tenancy.ListPath, moved.name)
			}
			name := key
			if strings.HasPrefix(name, "@") {
				// PostgreSQL names a foreign key with no name <table>_<columns>_fkey.
				name = moved.name + "_" + constraint.Columns[0] + "_user_id_fkey"
			}
			w.refs = append(w.refs, tenancyRef{table: moved.name, name: name, column: constraint.Columns[0], target: constraint.Target})
		}
		_, index := table.Constraints["index:"+moved.name+"_user_id_id_idx"]
		w.moved[i].dropKey = index && !kept[moved.name]
	}
	return nil
}

// planTenantFiles plans the files of a generated table that the migration moves. The
// codemod replaces a file whose bytes match the lock. The bytes come from
// resource.ExistingFiles after the migration, so Apply renders them.
func (w *tenancyWork) planTenantFiles(c *Ctx, table string) error {
	paths, err := tenancyResourcePaths(c.Root, table)
	if err != nil {
		return err
	}
	// Before the migration, ExistingFiles reads the resource and stops at the old form of the
	// table. Another error means that it cannot read the resource back (ADR 0043 section 5.12).
	readable := true
	if _, err := resource.ExistingFiles(c.Root, table); err != nil && !strings.Contains(err.Error(), "in the form before tenants") {
		readable = false
	}
	for _, p := range paths {
		pristine, err := tenancyPristine(c, p)
		if err != nil {
			return err
		}
		switch {
		case !readable:
			w.changes = append(w.changes, Change{Path: p, Desc: tenancyManual + "spinup cannot read the resource of " + table + " back, so " + p + " keeps the form before tenants. Move it by hand (" + tenancyGuide + ")"})
		case !pristine:
			w.changes = append(w.changes, Change{Path: p, Desc: tenancyManual + p + " differs from the file that spinup wrote, so it keeps the form before tenants. Move it by hand (" + tenancyGuide + ")"})
		default:
			w.files = append(w.files, tenancyFile{path: p, table: table, change: len(w.changes)})
			w.changes = append(w.changes, Change{Path: p, Desc: "replace the file with the tenant form of " + table})
		}
	}
	name, err := fields.ParseName(table)
	if err != nil {
		return tenancyError(err)
	}
	isolation := "api/internal/handlers/" + name.PluralSnake() + "_tenant_test.go"
	if exists, err := tenancyExists(c.Root, isolation); err != nil {
		return err
	} else if !exists {
		w.files = append(w.files, tenancyFile{path: isolation, table: table, isolation: true, change: len(w.changes)})
		w.changes = append(w.changes, Change{Path: isolation, Desc: "add the tenant isolation test of " + table})
	}
	return nil
}

// planSharedFiles plans the files of a generated shared table. Its table does not change,
// so the plan renders the files now.
func (w *tenancyWork) planSharedFiles(c *Ctx, table string) error {
	files, err := resource.ExistingFiles(c.Root, table)
	if err != nil {
		paths, pathErr := tenancyResourcePaths(c.Root, table)
		if pathErr != nil {
			return pathErr
		}
		for _, p := range paths {
			w.changes = append(w.changes, Change{Path: p, Desc: tenancyManual + "spinup cannot read the resource of " + table + " back, so " + p + " keeps the form before tenants. Add the operator check by hand (" + tenancyGuide + ")"})
		}
		return nil
	}
	for _, f := range files {
		current, err := tenancyRead(c.Root, f.Path)
		if err != nil {
			return err
		}
		if current != nil && bytes.Equal(current, f.Data) {
			continue
		}
		pristine, err := tenancyPristine(c, f.Path)
		if err != nil {
			return err
		}
		if !pristine {
			w.changes = append(w.changes, Change{Path: f.Path, Desc: tenancyManual + f.Path + " differs from the file that spinup wrote, so it keeps the form before tenants. Add the operator check by hand (" + tenancyGuide + ")"})
			continue
		}
		w.files = append(w.files, tenancyFile{path: f.Path, table: table, data: f.Data})
		w.changes = append(w.changes, Change{Path: f.Path, Desc: "replace the file with the shared form of " + table + " (writes need an operator)"})
	}
	return nil
}

// planSchemaTest plans api/internal/handlers/tenant_schema_test.go.
func (w *tenancyWork) planSchemaTest(c *Ctx) error {
	_, data, err := resource.TenantSchemaTestFile(c.Root)
	if err != nil {
		return err
	}
	current, err := tenancyRead(c.Root, tenancySchemaTestPath)
	if err != nil {
		return err
	}
	switch {
	case current != nil && bytes.Equal(current, data):
	case current == nil:
		w.files = append(w.files, tenancyFile{path: tenancySchemaTestPath, data: data})
		w.changes = append(w.changes, Change{Path: tenancySchemaTestPath, Desc: "add the tenant schema test"})
	default:
		pristine, err := tenancyPristine(c, tenancySchemaTestPath)
		if err != nil {
			return err
		}
		if !pristine {
			w.changes = append(w.changes, Change{Path: tenancySchemaTestPath, Desc: tenancyManual + tenancySchemaTestPath + " differs from the file that spinup wrote. Name the shared tables of " + tenancy.ListPath + " in it by hand"})
			return nil
		}
		w.files = append(w.files, tenancyFile{path: tenancySchemaTestPath, data: data})
		w.changes = append(w.changes, Change{Path: tenancySchemaTestPath, Desc: "write the tenant schema test again"})
	}
	return nil
}

// renderTenantFiles renders the files of the moved tables, which need the table after the
// migration. It copies the inputs of the renderers to a scratch directory, adds the
// migration there, and renders from that copy. So Plan stays pure and knows each file that
// cannot render. Such a file stays as it is, and its change becomes a manual step with the
// reason (ADR 0043 section 15.6).
func (w *tenancyWork) renderTenantFiles(c *Ctx) error {
	if !slices.ContainsFunc(w.files, func(f tenancyFile) bool { return f.data == nil }) {
		return nil
	}
	scratch, err := os.MkdirTemp("", "spinup-tenancy-")
	if err != nil {
		return tenancyError(err)
	}
	defer func() { _ = os.RemoveAll(scratch) }()
	if err := copyTenancyInputs(c.Root, scratch); err != nil {
		return err
	}
	root, err := os.OpenRoot(scratch)
	if err != nil {
		return tenancyError(err)
	}
	defer root.Close()
	if err := tenancyWrite(root, w.migration, w.migrationSQL()); err != nil {
		return err
	}
	reason := func(err error) string {
		line := tenancyFirstLine(err)
		return strings.ReplaceAll(line, scratch+string(os.PathSeparator), "")
	}
	type output struct {
		files map[string][]byte
		err   error
	}
	rendered := map[string]output{}
	kept := w.files[:0]
	for _, f := range w.files {
		switch {
		case f.data != nil:
		case f.isolation:
			_, data, err := resource.TenantTestFile(scratch, f.table)
			if err != nil {
				w.changes[f.change].Desc = tenancyManual + "spinup cannot render the isolation test " + f.path + " of " + f.table + " (" + reason(err) + "). Write the test by hand " + tenancyReportSection("isolation tests")
				continue
			}
			f.data = data
		default:
			out, ok := rendered[f.table]
			if !ok {
				out.files = map[string][]byte{}
				files, err := resource.ExistingFiles(scratch, f.table)
				out.err = err
				for _, file := range files {
					out.files[file.Path] = file.Data
				}
				rendered[f.table] = out
			}
			switch {
			case out.err != nil:
				w.changes[f.change].Desc = tenancyManual + "spinup cannot render the tenant form of " + f.table + " (" + reason(out.err) + "), so " + f.path + " keeps the form before tenants. Move it by hand (" + tenancyGuide + ")"
				continue
			case out.files[f.path] == nil:
				w.changes[f.change].Desc = tenancyManual + "spinup gives no tenant form of " + f.path + ", so it keeps the form before tenants. Move it by hand (" + tenancyGuide + ")"
				continue
			}
			f.data = out.files[f.path]
		}
		kept = append(kept, f)
	}
	w.files = kept
	return nil
}

// tenancyInputs are the paths that resource.ExistingFiles and resource.TenantTestFile read.
// A directory counts with each regular file under it.
var tenancyInputs = []string{
	"spinup.toml", "spinup.lock", tenancy.ListPath, "api/go.mod",
	"api/db", "api/openapi", "api/internal/handlers", "api/internal/live", "api/internal/mcp",
}

// copyTenancyInputs copies the regular files of tenancyInputs from root to target. It skips
// a path that is missing and each file that is not a regular file.
func copyTenancyInputs(root, target string) error {
	source, err := os.OpenRoot(root)
	if err != nil {
		return tenancyError(err)
	}
	defer source.Close()
	dest, err := os.OpenRoot(target)
	if err != nil {
		return tenancyError(err)
	}
	defer dest.Close()
	for _, input := range tenancyInputs {
		err := fs.WalkDir(source.FS(), input, func(p string, d fs.DirEntry, err error) error {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			if err != nil || !d.Type().IsRegular() {
				return err
			}
			data, err := source.ReadFile(p)
			if err != nil {
				return err
			}
			return tenancyWrite(dest, p, data)
		})
		if err != nil {
			return tenancyError(err)
		}
	}
	return nil
}

// applyTenancyMove writes the migration and each file that the plan rendered.
func applyTenancyMove(c *Ctx) error {
	w, err := planTenancyMove(c)
	if err != nil {
		return err
	}
	if w.migration == "" && len(w.files) == 0 {
		return nil
	}
	root, err := os.OpenRoot(c.Root)
	if err != nil {
		return tenancyError(err)
	}
	defer root.Close()
	if w.migration != "" {
		if err := tenancyWrite(root, w.migration, w.migrationSQL()); err != nil {
			return err
		}
	}
	for _, f := range w.files {
		if err := tenancyWrite(root, f.path, f.data); err != nil {
			return err
		}
	}
	return nil
}

// migrationSQL returns the app migration of ADR 0043 section 15.5. Each name of a table,
// a column, an index, or a constraint goes through tenancyIdent.
func (w *tenancyWork) migrationSQL() []byte {
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	q := tenancyIdent
	line("-- +goose Up")
	line("-- The move of the app tables to tenants (ADR 0043 section 15.5). spinup upgrade")
	line("-- wrote this file with the codemod %s. The kit migrations run first, so each", TenancyID)
	line("-- user has a personal tenant. Each row moves to the personal tenant of its maker")
	line("-- (user_id). DISABLE TRIGGER USER stops the audit trigger for the backfill.")
	line("%s", tenancyAuditActor)
	for _, t := range w.moved {
		table := q(t.name)
		line("")
		line("ALTER TABLE %s DISABLE TRIGGER USER;", table)
		line("ALTER TABLE %s ADD COLUMN tenant_id bigint REFERENCES tenants(id) ON DELETE CASCADE;", table)
		line("UPDATE %s AS r SET tenant_id = t.id FROM tenants AS t WHERE t.personal_user_id = r.user_id;", table)
		line("-- spinup:allow-destructive the backfill above gives each row a tenant")
		line("ALTER TABLE %s ALTER COLUMN tenant_id SET NOT NULL;", table)
		if t.tenantIndex {
			line("-- spinup:allow-destructive the app is stopped for the tenancy move")
			line("CREATE UNIQUE INDEX %s ON %s (tenant_id, id);", q(t.name+"_tenant_id_id_idx"), table)
		}
		if t.userIndex {
			line("-- spinup:allow-destructive the app is stopped for the tenancy move")
			line("CREATE INDEX %s ON %s (user_id);", q(t.name+"_user_id_idx"), table)
		}
		line("ALTER TABLE %s ENABLE TRIGGER USER;", table)
	}
	if len(w.refs) > 0 {
		line("")
		for _, r := range w.refs {
			line("ALTER TABLE %s DROP CONSTRAINT %s;", q(r.table), q(r.name))
			line("ALTER TABLE %s ADD CONSTRAINT %s FOREIGN KEY (%s, tenant_id) REFERENCES %s (id, tenant_id);", q(r.table), q(r.name), q(r.column), q(r.target))
		}
	}
	dropped := false
	for _, t := range w.moved {
		if t.dropKey {
			if !dropped {
				line("")
				dropped = true
			}
			line("DROP INDEX %s;", q(t.name+"_user_id_id_idx"))
		}
	}
	line("")
	line("-- +goose Down")
	line("-- The old schema holds a row only in the personal tenant of its maker. The check")
	line("-- refuses the rollback, and changes nothing, when a row is in another tenant.")
	line("%s", tenancyAuditActor)
	line("-- +goose StatementBegin")
	line("DO $$")
	line("BEGIN")
	for _, t := range w.moved {
		line("    IF EXISTS (SELECT 1 FROM %s AS r LEFT JOIN tenants AS t ON t.personal_user_id = r.user_id WHERE t.id IS DISTINCT FROM r.tenant_id) THEN", q(t.name))
		line("        RAISE EXCEPTION 'cannot move %s back: a row belongs to a tenant that is not the personal tenant of its maker. Try: restore the backup from before the upgrade (%s).';", tenancyLiteral(t.name), tenancyGuide)
		line("    END IF;")
	}
	line("END")
	line("$$;")
	line("-- +goose StatementEnd")
	for _, t := range w.moved {
		if t.dropKey {
			line("CREATE UNIQUE INDEX %s ON %s (user_id, id);", q(t.name+"_user_id_id_idx"), q(t.name))
		}
	}
	for _, r := range w.refs {
		line("ALTER TABLE %s DROP CONSTRAINT %s;", q(r.table), q(r.name))
		line("ALTER TABLE %s ADD CONSTRAINT %s FOREIGN KEY (%s, user_id) REFERENCES %s (id, user_id);", q(r.table), q(r.name), q(r.column), q(r.target))
	}
	for _, t := range slices.Backward(w.moved) {
		if t.userIndex {
			line("DROP INDEX %s;", q(t.name+"_user_id_idx"))
		}
		line("ALTER TABLE %s DROP COLUMN tenant_id;", q(t.name))
	}
	return []byte(b.String())
}

// tenancyKey reports whether a table has the tenant key (tenant_id, id).
func tenancyKey(table *tenantschema.Table) bool {
	for _, key := range table.Constraints {
		if key.Unique && slices.Equal(key.Columns, []string{"tenant_id", "id"}) {
			return true
		}
	}
	return false
}

func tenancyNames(tables []tenancyTable) []string {
	names := make([]string, len(tables))
	for i, t := range tables {
		names[i] = t.name
	}
	return names
}

// tenancyResourcePaths returns the API files of the generated resource of table that exist,
// in path order: the files of resource.Paths under api/ and the MCP tool. It leaves out the
// isolation test, which TenantTestFile gives.
func tenancyResourcePaths(root, table string) ([]string, error) {
	name, err := fields.ParseName(table)
	if err != nil {
		return nil, tenancyError(err)
	}
	candidates := append(resource.Paths(name), "api/internal/mcp/"+name.PluralSnake()+"_tools.go")
	var paths []string
	for _, p := range candidates {
		if !strings.HasPrefix(p, "api/") || strings.HasSuffix(p, "_tenant_test.go") || slices.Contains(paths, p) {
			continue
		}
		exists, err := tenancyExists(root, p)
		if err != nil {
			return nil, err
		}
		if exists {
			paths = append(paths, p)
		}
	}
	slices.Sort(paths)
	return paths, nil
}

// tenancyPristine reports whether the bytes of the file match the hash of its lock entry.
func tenancyPristine(c *Ctx, p string) (bool, error) {
	entry, ok := c.Lock.Files[p]
	if !ok || entry.Hash == "" {
		return false, nil
	}
	data, err := tenancyRead(c.Root, p)
	if err != nil || data == nil {
		return false, err
	}
	return manifest.Hash(data) == entry.Hash, nil
}

// tenancyMigrationNumber returns one more than the highest number of the app migrations,
// of the kit migrations of the app, and of the kit migrations of the new template version,
// and at least tenancyFirstNumber (ADR 0043 section 15.4).
func tenancyMigrationNumber(c *Ctx) (int, error) {
	highest := tenancyFirstNumber - 1
	number := func(name string) {
		prefix, _, ok := strings.Cut(name, "_")
		if n, err := strconv.Atoi(prefix); ok && err == nil && strings.HasSuffix(name, ".sql") {
			highest = max(highest, n)
		}
	}
	root, err := os.OpenRoot(c.Root)
	if err != nil {
		return 0, tenancyError(err)
	}
	defer root.Close()
	for _, dir := range []string{"api/db/migrations", "api/db/kit"} {
		entries, err := fs.ReadDir(root.FS(), dir)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return 0, tenancyError(err)
		}
		for _, entry := range entries {
			number(entry.Name())
		}
	}
	if c.New != nil && c.New.Packs != nil {
		kit, err := fs.Glob(c.New.Packs, "*/files/api/db/kit/*.sql")
		if err != nil {
			return 0, tenancyError(err)
		}
		for _, name := range kit {
			number(path.Base(name))
		}
	}
	return highest + 1, nil
}

func tenancyExists(root, p string) (bool, error) {
	data, err := tenancyRead(root, p)
	return data != nil, err
}

// tenancyRead returns the file p of the app, or nil when it is missing.
func tenancyRead(root, p string) ([]byte, error) {
	r, err := os.OpenRoot(root)
	if err != nil {
		return nil, tenancyError(err)
	}
	defer r.Close()
	info, err := r.Lstat(p)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, tenancyError(err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("move the app to tenants: %s is not a regular file\nTry: replace the path with a regular file, then run spinup upgrade again", p)
	}
	data, err := r.ReadFile(p)
	if err != nil {
		return nil, tenancyError(err)
	}
	return data, nil
}

// tenancyWrite writes data to p and keeps the mode of a file that exists.
func tenancyWrite(root *os.Root, p string, data []byte) error {
	mode := fs.FileMode(0o644)
	if info, err := root.Lstat(p); err == nil {
		mode = info.Mode().Perm()
	}
	if err := root.MkdirAll(path.Dir(p), 0o755); err != nil {
		return tenancyError(err)
	}
	if err := root.WriteFile(p, data, mode); err != nil {
		return tenancyError(err)
	}
	return nil
}

func tenancyError(err error) error {
	return fmt.Errorf("move the app to tenants: %w\nTry: check the permissions of the upgrade worktree and run spinup upgrade --continue", err)
}
