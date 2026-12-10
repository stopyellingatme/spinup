package resource

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/stopyellingatme/spinup/internal/db/ops"
	"github.com/stopyellingatme/spinup/internal/gen/fields"
	"github.com/stopyellingatme/spinup/internal/manifest"
	"github.com/stopyellingatme/spinup/internal/tenancy"
	"github.com/stopyellingatme/spinup/internal/vfs"
)

// tenantSchemaTestPath is the schema test that all resources share (ADR 0043
// section 5.9).
const tenantSchemaTestPath = "api/internal/handlers/tenant_schema_test.go"

// tenantTestPath returns the isolation test of a tenant resource.
func tenantTestPath(name fields.Name) string {
	return "api/internal/handlers/" + name.PluralSnake() + "_tenant_test.go"
}

// TenantTestFile renders the isolation test of the tenant table table from
// the files of the app under root (ADR 0043 section 5.8). It reads the
// columns and the references from the migrations, and the role guard from
// the handler file. It writes nothing. For a table that spinup g resource
// made, it returns the path and the bytes that the generator wrote.
func TenantTestFile(root, table string) (path string, data []byte, err error) {
	name, def, found, err := existingTable(root, table)
	if err != nil {
		return "", nil, err
	}
	if !found {
		return "", nil, fmt.Errorf("cannot render the tenant test of %s: no migration in %s creates the table\nTry: check the table name, or run spinup g resource first", table, ops.MigrationsDir)
	}
	if !hasTenantColumn(def.Body) {
		return "", nil, fmt.Errorf("cannot render the tenant test of %s: the table has no column tenant_id\nTry: add the column and the tenant key in a migration, or give the table the scope shared in %s", name.Table(), tenancy.ListPath)
	}
	dir := ops.MigrationsDir
	if def.Kit {
		dir = "api/db/kit"
	}
	migration, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(dir), def.File))
	if err != nil {
		return "", nil, fmt.Errorf("read %s/%s: %w\nTry: check the file permissions", dir, def.File, err)
	}
	module, err := apiModule(root)
	if err != nil {
		return "", nil, err
	}
	source, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(handlersPath(name))))
	if err != nil {
		return "", nil, fmt.Errorf("cannot render the tenant test of %s: read %s: %w\nTry: run spinup g resource for the table first", name.Table(), handlersPath(name), err)
	}
	config, err := loadResourceConfig(root)
	if err != nil {
		return "", nil, err
	}
	roles, err := getHistoryRoles(source, Spec{Root: root, Name: name}, config)
	if err != nil {
		return "", nil, err
	}
	data, err = tenantIsolationTest(root, module, name, string(migration), roles)
	if err != nil {
		return "", nil, err
	}
	return tenantTestPath(name), data, nil
}

// hasTenantColumn reports whether a CREATE TABLE body has the column tenant_id.
func hasTenantColumn(body string) bool {
	for _, col := range tableColumns(body) {
		if col.Name == "tenant_id" {
			return true
		}
	}
	return false
}

// isolationRef is a tenant reference that the isolation test checks.
type isolationRef struct {
	column, table string
	self          bool
}

// tenantRefsIn returns the composite tenant references of table in the Up
// section of its migration: the constraints in the CREATE TABLE body, then
// the constraints that ALTER TABLE adds.
func tenantRefsIn(up, body, table string) []isolationRef {
	key := `FOREIGN\s+KEY\s*\(\s*"?(\w+)"?\s*,\s*"?tenant_id"?\s*\)\s*REFERENCES\s+(?:"?public"?\.)?"?(\w+)"?\s*\(\s*"?id"?\s*,\s*"?tenant_id"?\s*\)`
	var refs []isolationRef
	add := func(column, target string) {
		for _, r := range refs {
			if r.column == column {
				return
			}
		}
		refs = append(refs, isolationRef{column: column, table: target, self: target == table})
	}
	for _, m := range regexp.MustCompile(`(?i)`+key).FindAllStringSubmatch(body, -1) {
		add(m[1], m[2])
	}
	alter := regexp.MustCompile(`(?is)\bALTER\s+TABLE\s+(?:ONLY\s+)?(?:"?public"?\.)?"?` + regexp.QuoteMeta(table) + `"?\s+ADD\s+(?:CONSTRAINT\s+"?\w+"?\s+)?` + key)
	for _, m := range alter.FindAllStringSubmatch(up, -1) {
		add(m[1], m[2])
	}
	return refs
}

// tableVar returns the Go variable of the test row of a parent table.
func tableVar(table string) string {
	if name, err := fields.ParseName(table); err == nil {
		return name.Camel() + "ID"
	}
	return "row" + strings.ReplaceAll(table, "_", "") + "ID"
}

// jsonSample returns a valid JSON value for a column of an SQL type, or "" for
// a type that has no sample.
func jsonSample(col tableColumn) string {
	if col.Enum != "" {
		return fmt.Sprintf("%q", col.Enum)
	}
	typ := strings.TrimRight(strings.SplitN(col.Type, "(", 2)[0], "[]")
	switch typ {
	case "text", "varchar", "character", "char", "citext":
		return `"sample"`
	case "integer", "int", "int2", "int4", "int8", "smallint", "bigint":
		return "1"
	case "double", "real", "float4", "float8":
		return "1.5"
	case "numeric", "decimal":
		return `"1.5"`
	case "boolean", "bool":
		return "true"
	case "timestamptz", "timestamp":
		return `"2026-01-02T03:04:05Z"`
	case "date":
		return `"2026-01-02"`
	case "uuid":
		return `"00000000-0000-4000-8000-000000000001"`
	case "jsonb", "json":
		return `{"key": "value"}`
	}
	return ""
}

// tenantIsolationTest renders the isolation test of a tenant resource (ADR
// 0043 section 5.8) from the migration that creates its table and from the
// roles that its guard allows. The generator and TenantTestFile both call
// it, so both give the same bytes. The other tables come from the
// migrations under root.
func tenantIsolationTest(root, module string, name fields.Name, migration string, roles []string) ([]byte, error) {
	table := name.Table()
	up := upSection(migration)
	create := regexp.MustCompile(`(?is)\bCREATE\s+TABLE\s+(?:IF\s+NOT\s+EXISTS\s+)?(?:"?public"?\.)?"?` + regexp.QuoteMeta(table) + `"?\s*\(`)
	loc := create.FindStringIndex(up)
	if loc == nil {
		return nil, fmt.Errorf("cannot render the tenant test of %s: its migration has no CREATE TABLE statement\nTry: check the migration of the table", table)
	}
	body := parenBody(up[loc[1]:])
	cols := tableColumns(body)
	if !hasTenantColumn(body) {
		return nil, fmt.Errorf("cannot render the tenant test of %s: the table has no column tenant_id\nTry: add the column and the tenant key in a migration", table)
	}
	refs := tenantRefsIn(up, body, table)

	// The direct parents: the targets of the required references and of the
	// tenant references. Each gets a row and a variable.
	var parents []string
	for _, col := range cols {
		if col.Ref != "" && col.Ref != table && col.Required && col.arg() == "" && !slices.Contains(parents, col.Ref) {
			parents = append(parents, col.Ref)
		}
	}
	for _, r := range refs {
		if !r.self && !slices.Contains(parents, r.table) {
			parents = append(parents, r.table)
		}
	}
	chain, err := insertChain(root, table, parents)
	if err != nil {
		return nil, err
	}
	// argOf returns the value of a tenant or user argument for the tenant
	// "A" or "B".
	argOf := func(arg, tenant string) string {
		if arg == "tenant" {
			return "fixture.Tenant" + tenant
		}
		return "fixture.Admin" + tenant + ".ID"
	}

	// The JSON body of a write: a valid value for each field. A tenant
	// reference refers to the row of tenant A, or of the tenant in suffix
	// ("" or "B"). column and value replace one value.
	fieldCols := slices.DeleteFunc(slices.Clone(cols), func(col tableColumn) bool {
		switch col.Name {
		case "id", "tenant_id", "user_id", "created_at", "updated_at":
			return true
		}
		return false
	})
	// target returns the table that a column refers to, from the column or
	// from a composite tenant key.
	target := func(col tableColumn) string {
		for _, r := range refs {
			if r.column == col.Name {
				return r.table
			}
		}
		return col.Ref
	}
	// used holds the variables of tenant B that a body uses.
	used := map[string]bool{}
	bodyText := func(column, value, suffix string) string {
		var parts, args []string
		for _, col := range fieldCols {
			v := ""
			ref := target(col)
			switch {
			case col.Name == column:
				v = "%d"
				args = append(args, value)
			case ref != "" && ref != table && slices.Contains(parents, ref):
				v = "%d"
				args = append(args, tableVar(ref)+suffix)
				if suffix != "" {
					used[tableVar(ref)+suffix] = true
				}
			case ref != "":
				v = "null"
			default:
				v = jsonSample(col)
				if v == "" {
					v = "null"
				}
			}
			parts = append(parts, fmt.Sprintf("%q: %s", col.Name, v))
		}
		text := "{" + strings.Join(parts, ", ") + "}"
		if len(args) == 0 {
			return "`" + text + "`"
		}
		return "fmt.Sprintf(`" + text + "`, " + strings.Join(args, ", ") + ")"
	}

	resource, list := name.Pascal(), name.Pascal()+"List"
	base := "/api/" + name.PluralSnake()
	words := strings.ReplaceAll(name.PluralSnake(), "_", " ")
	g := &goFile{pkg: "handlers_test", local: []string{
		module + "/db/migrations",
		module + "/internal/gen",
		module + "/internal/roles",
		module + "/internal/routes",
		"github.com/stopyellingatme/spinup/kit/auth/authtest",
	}}
	g.p("// Test%sTenantIsolation proves that the %s of one tenant stay in that", resource, words)
	g.p("// tenant (ADR 0043 section 5.8). spinup g resource wrote this test.")
	g.p("func Test%sTenantIsolation(t *testing.T) {", resource)
	g.p("t.Parallel()")
	g.p("pool := testkit.DBWithMigrations(t, migrations.FS, testkit.WithKitMigrations(kitmigrations.FS))")
	g.p("handler := app.New(app.WithRoutes(func(mux *http.ServeMux) {")
	g.p("routes.Register(mux, routes.Deps{DB: pool})")
	g.p("})).Handler()")
	g.p("fixture := authtest.TwoTenants(t, pool, roles.Set)")
	if len(roles) > 0 {
		// Each caller holds a role that the guard allows, so that a caller of
		// tenant B meets the tenant filter and not the guard (section 4.16).
		g.p("memberA := authtest.AsMember(handler, fixture.MemberA.ID, fixture.TenantA, %q)", roles[0])
		g.p("adminB := authtest.AsMember(handler, fixture.AdminB.ID, fixture.TenantB, %q)", roles[0])
	} else {
		g.p("memberA := authtest.AsUser(handler, fixture.MemberA)")
		g.p("adminB := authtest.AsUser(handler, fixture.AdminB)")
	}
	g.p("")
	// writeChain writes the inserts of the parent rows of one tenant. The
	// variable of each direct parent gets the suffix.
	writeChain := func(tenant, suffix string) {
		for _, p := range chain {
			var args string
			for _, arg := range p.Args {
				args += ", " + argOf(arg, tenant)
			}
			if v := tableVar(p.Table) + suffix; slices.Contains(parents, p.Table) && (suffix == "" || used[v]) {
				g.p("var %s int64", v)
				g.p("if err := pool.QueryRow(t.Context(), `%s RETURNING id`%s).Scan(&%s); err != nil {", p.SQL, args, v)
			} else {
				g.p("if _, err := pool.Exec(t.Context(), `%s`%s); err != nil {", p.SQL, args)
			}
			g.p("t.Fatalf(\"insert a row into %s: %%v\", err)", p.Table)
			g.p("}")
		}
	}
	g.p("// A row of tenant A, and the rows that it refers to.")
	writeChain("A", "")
	var rowArgs []string
	row := insertSQL(table, requiredOf(cols), func(col requiredColumn) string {
		switch {
		case col.arg() != "":
			rowArgs = append(rowArgs, argOf(col.arg(), "A"))
		case col.Ref != "" && slices.Contains(parents, col.Ref):
			rowArgs = append(rowArgs, tableVar(col.Ref))
		case col.Ref != "":
			return fmt.Sprintf("(SELECT max(id) FROM %s)", col.Ref)
		default:
			return col.Value
		}
		return fmt.Sprintf("$%d", len(rowArgs))
	})
	args := ""
	if len(rowArgs) > 0 {
		args = ", " + strings.Join(rowArgs, ", ")
	}
	g.p("var id int64")
	g.p("if err := pool.QueryRow(t.Context(), `%s RETURNING id`%s).Scan(&id); err != nil {", row, args)
	g.p("t.Fatalf(\"insert a row into %s: %%v\", err)", table)
	g.p("}")
	g.p("path := fmt.Sprintf(\"%s/%%d\", id)", base)
	g.p("body := %s", bodyText("", "", ""))
	g.p("snapshot := func() string {")
	g.p("t.Helper()")
	g.p("var data string")
	g.p("if err := pool.QueryRow(t.Context(), `SELECT to_jsonb(r)::text FROM %s r WHERE id = $1`, id).Scan(&data); err != nil {", table)
	g.p("t.Fatalf(\"read the row of tenant A: %%v\", err)")
	g.p("}")
	g.p("return data")
	g.p("}")
	g.p("before := snapshot()")
	g.p("")
	g.p("// Tenant B does not see the row, and cannot read, change, or delete it.")
	g.p("rec := testkit.Do(t, adminB, http.MethodGet, %q, nil)", base)
	g.p("if rec.Code != http.StatusOK {")
	g.p("t.Fatalf(\"list of tenant B: status %%d, want 200: %%s\", rec.Code, rec.Body)")
	g.p("}")
	g.p("if got := testkit.DecodeJSON[gen.%s](t, rec); got.Total != 0 || len(got.Items) != 0 {", list)
	g.p("t.Fatalf(\"list of tenant B: got %%+v, want no rows\", got)")
	g.p("}")
	g.p("for _, method := range []string{http.MethodGet, http.MethodPut, http.MethodDelete} {")
	g.p("var reqBody io.Reader")
	g.p("if method == http.MethodPut {")
	g.p("reqBody = strings.NewReader(body)")
	g.p("}")
	g.p("rec := testkit.Do(t, adminB, method, path, reqBody)")
	g.p("if rec.Code != http.StatusNotFound {")
	g.p("t.Fatalf(\"%%s by tenant B: status %%d, want 404: %%s\", method, rec.Code, rec.Body)")
	g.p("}")
	g.p("if after := snapshot(); after != before {")
	g.p("t.Fatalf(\"%%s by tenant B changed the row:\\n%%s\\nwant:\\n%%s\", method, after, before)")
	g.p("}")
	g.p("}")
	if len(refs) > 0 {
		g.p("")
		g.p("// Tenant B cannot refer to a row of tenant A. The other references")
		g.p("// of each body refer to the rows of tenant B.")
		var cases []string
		for _, r := range refs {
			value := "id"
			if !r.self {
				value = tableVar(r.table)
			}
			cases = append(cases, fmt.Sprintf("{%q, %s},", r.column, bodyText(r.column, value, "B")))
		}
		if len(used) > 0 {
			writeChain("B", "B")
		}
		g.p("for _, tc := range []struct{ field, body string }{")
		for _, c := range cases {
			g.p("%s", c)
		}
		g.p("} {")
		g.p("rec := testkit.Do(t, adminB, http.MethodPost, %q, strings.NewReader(tc.body))", base)
		g.p("if rec.Code != http.StatusUnprocessableEntity {")
		g.p("t.Fatalf(\"create by tenant B with %%s of tenant A: status %%d, want 422: %%s\", tc.field, rec.Code, rec.Body)")
		g.p("}")
		g.p("}")
		g.p("var rowsB int64")
		g.p("if err := pool.QueryRow(t.Context(), `SELECT count(*) FROM %s WHERE tenant_id = $1`, fixture.TenantB).Scan(&rowsB); err != nil || rowsB != 0 {", table)
		g.p("t.Fatalf(\"rows of tenant B = %%d (%%v), want 0\", rowsB, err)")
		g.p("}")
	}
	g.p("")
	g.p("// The second member of tenant A lists, reads, and changes the row.")
	g.p("rec = testkit.Do(t, memberA, http.MethodGet, %q, nil)", base)
	g.p("if rec.Code != http.StatusOK {")
	g.p("t.Fatalf(\"list of tenant A: status %%d, want 200: %%s\", rec.Code, rec.Body)")
	g.p("}")
	g.p("if got := testkit.DecodeJSON[gen.%s](t, rec); got.Total != 1 || len(got.Items) != 1 || got.Items[0].Id != id {", list)
	g.p("t.Fatalf(\"list of tenant A: got %%+v, want the row %%d\", got, id)")
	g.p("}")
	g.p("rec = testkit.Do(t, memberA, http.MethodGet, path, nil)")
	g.p("if rec.Code != http.StatusOK {")
	g.p("t.Fatalf(\"read by tenant A: status %%d, want 200: %%s\", rec.Code, rec.Body)")
	g.p("}")
	g.p("if got := testkit.DecodeJSON[gen.%s](t, rec); got.Id != id || got.TenantId == nil || *got.TenantId != fixture.TenantA {", resource)
	g.p("t.Fatalf(\"read by tenant A: got %%+v, want the row %%d of tenant %%d\", got, id, fixture.TenantA)")
	g.p("}")
	g.p("rec = testkit.Do(t, memberA, http.MethodPut, path, strings.NewReader(body))")
	g.p("if rec.Code != http.StatusOK {")
	g.p("t.Fatalf(\"update by tenant A: status %%d, want 200: %%s\", rec.Code, rec.Body)")
	g.p("}")
	g.p("")
	g.p("// A user with no active tenant gets 401.")
	g.p("noTenant := authtest.As(handler, fixture.AdminA.ID)")
	g.p("for _, tc := range []struct{ method, path, body string }{")
	g.p("{http.MethodGet, %q, \"\"},", base)
	g.p("{http.MethodPost, %q, body},", base)
	g.p("{http.MethodGet, path, \"\"},")
	g.p("{http.MethodPut, path, body},")
	g.p("{http.MethodDelete, path, \"\"},")
	g.p("} {")
	g.p("var reqBody io.Reader")
	g.p("if tc.body != \"\" {")
	g.p("reqBody = strings.NewReader(tc.body)")
	g.p("}")
	g.p("rec := testkit.Do(t, noTenant, tc.method, tc.path, reqBody)")
	g.p("if rec.Code != http.StatusUnauthorized {")
	g.p("t.Fatalf(\"%%s %%s with no tenant: status %%d, want 401: %%s\", tc.method, tc.path, rec.Code, rec.Body)")
	g.p("}")
	g.p("}")
	g.p("}")
	source, err := g.bytes()
	if err != nil {
		return nil, err
	}
	return withKitMigrations(source, module), nil
}

// requiredOf returns the required columns of cols.
func requiredOf(cols []tableColumn) []requiredColumn {
	var out []requiredColumn
	for _, col := range cols {
		if col.Required {
			out = append(out, col.requiredColumn)
		}
	}
	return out
}

// withKitMigrations adds the import of the kit migrations of the app with the
// name kitmigrations. The import builder supports local package names
// without aliases, so the import goes next to the app migrations import.
func withKitMigrations(source []byte, module string) []byte {
	appImport := fmt.Sprintf("%q", module+"/db/migrations")
	kitImport := fmt.Sprintf("kitmigrations %q\n\t", module+"/db/kit")
	return []byte(strings.Replace(string(source), appImport, kitImport+appImport, 1))
}

// tenantSchemaTest renders api/internal/handlers/tenant_schema_test.go: the
// schema assertion of the kit with the kit tables skipped and the shared
// tables of the resource list (ADR 0043 sections 5.9 and 8.6).
func tenantSchemaTest(module string, list tenancy.List) ([]byte, error) {
	var shared []string
	for _, table := range list.Tables {
		if table.Scope == tenancy.ScopeShared {
			shared = append(shared, fmt.Sprintf("%q", table.Name))
		}
	}
	options := "testkit.SkipTablesOf(kitmigrations.FS)"
	if len(shared) > 0 {
		options += ", testkit.SharedTables(" + strings.Join(shared, ", ") + ")"
	}
	g := &goFile{pkg: "handlers_test", local: []string{module + "/db/migrations"}}
	g.p("// TestTenantSchema checks that each table of the app has a tenant, or is a")
	g.p("// shared table of %s (ADR 0043 section 8.6). spinup g resource", tenancy.ListPath)
	g.p("// writes this file again on each run.")
	g.p("func TestTenantSchema(t *testing.T) {")
	g.p("t.Parallel()")
	g.p("pool := testkit.DBWithMigrations(t, migrations.FS, testkit.WithKitMigrations(kitmigrations.FS))")
	g.p("testkit.AssertTenantSchema(t, pool, %s)", options)
	g.p("}")
	source, err := g.bytes()
	if err != nil {
		return nil, err
	}
	return withKitMigrations(source, module), nil
}

// planTenancy plans the files of the tenant rules of a resource in an app
// with the auth module: the entry of its table in the resource list, the
// schema test, and the isolation test of a tenant resource. It returns the
// plan and the paths that it edits in place.
func planTenancy(spec Spec, plan vfs.Plan, tests bool) (vfs.Plan, []string, error) {
	list, found, err := tenancy.Read(spec.Root)
	if err != nil {
		return vfs.Plan{}, nil, err
	}
	if !found {
		list = tenancy.List{Schema: 1, Confirmed: true}
	}
	entry := tenancy.Table{Name: spec.Name.Table(), Scope: tenancy.ScopeTenant, Generated: true}
	if spec.Shared {
		entry.Scope, entry.Reason = tenancy.ScopeShared, "generated with --shared"
	}
	list.Put(entry)
	files := []vfs.File{{Path: tenancy.ListPath, Data: list.Marshal(), Class: string(manifest.Seed)}}
	if tests {
		module, err := apiModule(spec.Root)
		if err != nil {
			return vfs.Plan{}, nil, err
		}
		schema, err := tenantSchemaTest(module, list)
		if err != nil {
			return vfs.Plan{}, nil, err
		}
		files = append(files, vfs.File{Path: tenantSchemaTestPath, Data: schema, Class: string(manifest.Managed)})
		if spec.Owned {
			migration, err := tableMigration(spec, plan)
			if err != nil {
				return vfs.Plan{}, nil, err
			}
			isolation, err := tenantIsolationTest(spec.Root, module, spec.Name, migration, spec.Roles)
			if err != nil {
				return vfs.Plan{}, nil, err
			}
			files = append(files, vfs.File{Path: tenantTestPath(spec.Name), Data: isolation, Class: string(manifest.Scaffold)})
		}
	}
	for _, f := range files {
		if err := plan.Add(f); err != nil {
			return vfs.Plan{}, nil, fmt.Errorf("%w\nTry: report this generator bug", err)
		}
	}
	return plan, []string{tenancy.ListPath}, nil
}

// tableMigration returns the text of the migration that creates the table of
// spec: the planned migration, or the migration on disk when the plan has
// none.
func tableMigration(spec Spec, plan vfs.Plan) (string, error) {
	suffix := "_create_" + spec.Name.Table() + ".sql"
	for _, f := range plan.Files {
		if strings.HasPrefix(f.Path, ops.MigrationsDir+"/") && strings.HasSuffix(f.Path, suffix) {
			return string(f.Data), nil
		}
	}
	def, ok, err := findTable(spec.Root, spec.Name.Table())
	if err != nil {
		return "", err
	}
	if !ok {
		return "", fmt.Errorf("cannot render the tenant test of %s: no migration creates the table\nTry: report this generator bug", spec.Name.Table())
	}
	dir := ops.MigrationsDir
	if def.Kit {
		dir = "api/db/kit"
	}
	data, err := os.ReadFile(filepath.Join(spec.Root, filepath.FromSlash(dir), def.File))
	if errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("cannot render the tenant test of %s: %s/%s is missing\nTry: restore the migration", spec.Name.Table(), dir, def.File)
	}
	if err != nil {
		return "", fmt.Errorf("read %s/%s: %w\nTry: check the file permissions", dir, def.File, err)
	}
	return string(data), nil
}
