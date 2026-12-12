package resource

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/stopyellingatme/spinup/internal/gen/fields"
	livegen "github.com/stopyellingatme/spinup/internal/gen/live"
	"github.com/stopyellingatme/spinup/internal/manifest"
	"github.com/stopyellingatme/spinup/internal/project"
	"github.com/stopyellingatme/spinup/internal/vfs"
)

// ExistingFiles renders the files of the generated resource of table again,
// in the form that spinup g resource of this version writes (ADR 0043
// section 5.12). It reads the app under root and writes nothing.
//
// The fields come from api/openapi/schemas/<singular>.yaml. The scope, the
// references, and the redacted columns come from the table after each
// migration. The role guards come from the handler and the History handler.
// The options come from the files that exist: audit.InTx and live.Publish in
// the handler, the History handler, the live feed file, and the MCP tool.
//
// It returns, in path order, the query file, the two OpenAPI files, the
// handler, and the CRUD test when it exists, and, when the resource has
// them, the History handler with its OpenAPI file, the live feed file, and
// the MCP tool. It returns no migration, no file that resources share, no
// isolation test (TenantTestFile gives it), and no page of the web app.
func ExistingFiles(root, table string) ([]vfs.File, error) {
	name, def, found, err := existingTable(root, table)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, fmt.Errorf("cannot render the files of %s: no migration creates the table\nTry: check the table name", table)
	}
	fail := func(format string, args ...any) error {
		return fmt.Errorf("cannot render the files of %s: "+format, append([]any{name.Table()}, args...)...)
	}
	schema, err := readAppFile(root, SchemasPath(name))
	if err != nil {
		return nil, err
	}
	if schema == nil {
		return nil, fail("%s is missing, so the fields are unknown\nTry: restore the file, or treat the files of the resource as edited", SchemasPath(name))
	}
	fs, err := schemaFields(schema, name)
	if err != nil {
		return nil, fail("%s: %v\nTry: restore the file that spinup g resource wrote, or treat the files of the resource as edited", SchemasPath(name), err)
	}
	spec := Spec{Root: root, Name: name, Fields: fs, columnOrder: def.columnNames()}

	authenticated, err := hasAuth(root)
	if err != nil {
		return nil, err
	}
	if authenticated {
		maker := def.hasColumn("user_id") && !slices.ContainsFunc(fs, func(f fields.Field) bool { return f.Column() == "user_id" })
		switch {
		case def.tenantKey():
			spec.Owned = true
		case !def.hasColumn("tenant_id") && !maker:
			spec.Shared = true
		default:
			return nil, fail("the table is in the form before tenants, with no tenant key (tenant_id, id)\nTry: write the tenancy migration of the table first (ADR 0043 section 15.5), or treat the files of the resource as edited")
		}
	}

	handler, err := readAppFile(root, handlersPath(name))
	if err != nil {
		return nil, err
	}
	if handler == nil {
		return nil, fail("%s is missing\nTry: restore the handler, or treat the files of the resource as edited", handlersPath(name))
	}
	config, err := loadResourceConfig(root)
	if err != nil {
		return nil, err
	}
	if spec.Owned || spec.Shared {
		if spec.Roles, err = getHistoryRoles(handler, spec, config); err != nil {
			return nil, err
		}
	}
	spec.Live = bytes.Contains(handler, []byte("live.Publish("))
	spec.Audit.On = bytes.Contains(handler, []byte("audit.InTx("))
	if len(def.auditArgs) > 2 {
		spec.Audit.Redact = slices.Clone(def.auditArgs[2:])
	}
	history, err := readAppFile(root, historyHandlerPath(spec))
	if err != nil {
		return nil, err
	}
	if history != nil {
		if spec.Audit.HistoryRoles, err = historyRoles(history, spec, config); err != nil {
			return nil, err
		}
	}

	if spec.tenantRefs, err = planTenantRefs(spec); err != nil {
		return nil, err
	}
	// The composite keys of the table must be the keys that the generator
	// writes for these fields.
	if spec.Owned {
		var want, got []string
		for _, r := range spec.tenantRefs {
			want = append(want, r.Column+">"+r.Table)
		}
		for _, r := range tenantRefsIn(def.Body, name.Table()) {
			got = append(got, r.column+">"+r.table)
		}
		slices.Sort(want)
		slices.Sort(got)
		if !slices.Equal(want, got) {
			return nil, fail("the composite tenant keys of the table (%s) differ from the references of the fields (%s)\nTry: give each reference to a tenant table the key (<ref>_id, tenant_id), or treat the files of the resource as edited", strings.Join(got, ", "), strings.Join(want, ", "))
		}
	}

	module, err := apiModule(root)
	if err != nil {
		return nil, err
	}
	rc := newResourceCode(spec, module, deniedRole(spec.Roles, config.AuthRoles().Names))
	test, err := readAppFile(root, handlersTestPath(name))
	if err != nil {
		return nil, err
	}
	// The first resource of an app also writes server.go, and its test then
	// checks the answers of the server for errors.
	rc.newServer = test != nil && bytes.Contains(test, []byte("func Test"+name.PluralPascal()+"ResponseErrors("))
	rc.boundedOffset = rc.newServer
	if !rc.newServer {
		server, err := readAppFile(root, serverPath)
		if err != nil {
			return nil, err
		}
		rc.boundedOffset = bytes.Contains(server, []byte("maxOffset"))
	}

	handlerData, err := rc.handlersGo()
	if err != nil {
		return nil, err
	}
	files := []vfs.File{
		{Path: QueriesPath(name), Data: queriesSQL(spec), Class: string(manifest.Scaffold)},
		{Path: SchemasPath(name), Data: schemasYAML(spec), Class: string(manifest.Scaffold)},
		{Path: openapiPathsPath(name), Data: pathsYAML(spec), Class: string(manifest.Scaffold)},
		{Path: handlersPath(name), Data: handlerData, Class: string(manifest.Scaffold)},
	}
	if test != nil {
		parents, err := parentInserts(root, spec)
		if err != nil {
			return nil, err
		}
		data, err := rc.handlersTestGo(parents)
		if err != nil {
			return nil, err
		}
		files = append(files, vfs.File{Path: handlersTestPath(name), Data: data, Class: string(manifest.Scaffold)})
	}
	if history != nil {
		data, err := rc.historyGo()
		if err != nil {
			return nil, err
		}
		files = append(files,
			vfs.File{Path: historyHandlerPath(spec), Data: data, Class: string(manifest.Scaffold)},
			vfs.File{Path: historyPathsPath(spec), Data: historyPathsYAML(spec), Class: string(manifest.Scaffold)})
	}
	if exists, err := appFileExists(root, livegen.FeedPath(name)); err != nil {
		return nil, err
	} else if exists {
		data, err := feedSource(module, spec)
		if err != nil {
			return nil, err
		}
		files = append(files, vfs.File{Path: livegen.FeedPath(name), Data: data, Class: string(manifest.Scaffold)})
	}
	if exists, err := appFileExists(root, mcpToolsPath(name)); err != nil {
		return nil, err
	} else if exists {
		data, err := mcpTools(spec, module)
		if err != nil {
			return nil, err
		}
		files = append(files, vfs.File{Path: mcpToolsPath(name), Data: data, Class: string(manifest.Scaffold)})
	}
	slices.SortFunc(files, func(a, b vfs.File) int { return strings.Compare(a.Path, b.Path) })
	return files, nil
}

// readAppFile returns the file path of the app, or nil when it is missing.
func readAppFile(root, path string) ([]byte, error) {
	data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(path)))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w\nTry: check the file permissions", path, err)
	}
	return data, nil
}

// appFileExists reports whether the app has the file path.
func appFileExists(root, path string) (bool, error) {
	_, err := os.Stat(filepath.Join(root, filepath.FromSlash(path)))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("check %s: %w\nTry: check the file permissions", path, err)
	}
	return true, nil
}

// refDescription matches the description that schemasYAML gives a reference.
var refDescription = regexp.MustCompile(`^The id of a row in (\w+)\.$`)

// schemaFields reads the fields of a resource from the properties of
// <Name>Input in its OpenAPI schemas file, in their order. Each property
// gives the argument name:type that spinup g resource takes. A string and a
// text field give the same API files, so a string property reads as string.
func schemaFields(data []byte, name fields.Name) ([]fields.Field, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, err
	}
	if len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, fmt.Errorf("the file is not a YAML mapping")
	}
	input := mapValue(doc.Content[0], name.Pascal()+"Input")
	properties := mapValue(input, "properties")
	if properties == nil || properties.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("the schema %sInput has no properties", name.Pascal())
	}
	var args []string
	for i := 0; i+1 < len(properties.Content); i += 2 {
		column, property := properties.Content[i].Value, properties.Content[i+1]
		arg, err := fieldArg(column, property)
		if err != nil {
			return nil, err
		}
		args = append(args, arg)
	}
	return fields.Parse(args)
}

// fieldArg returns the argument name:type of one property of an input schema.
func fieldArg(column string, property *yaml.Node) (string, error) {
	value := func(key string) string {
		if n := mapValue(property, key); n != nil && n.Kind == yaml.ScalarNode {
			return n.Value
		}
		return ""
	}
	typ := ""
	switch kind, format := value("type"), value("format"); {
	case kind == "integer" && format == "int32":
		typ = "int"
	case kind == "integer" && format == "int64":
		typ = "bigint"
		if m := refDescription.FindStringSubmatch(value("description")); m != nil {
			if !strings.HasSuffix(column, "_id") {
				return "", fmt.Errorf("the reference %s has no suffix _id", column)
			}
			target, err := fields.ParseName(m[1])
			if err != nil {
				return "", err
			}
			column = strings.TrimSuffix(column, "_id")
			typ = "ref:" + target.Snake()
		}
	case kind == "number" && format == "double":
		typ = "float"
	case kind == "boolean":
		typ = "bool"
	case kind == "object":
		typ = "json"
	case kind == "string" && format == "decimal":
		typ = "decimal"
	case kind == "string" && format == "date-time":
		typ = "time"
	case kind == "string" && format == "date":
		typ = "date"
	case kind == "string" && format == "uuid":
		typ = "uuid"
	case kind == "string" && format == "":
		typ = "string"
		if enum := mapValue(property, "enum"); enum != nil {
			var values []string
			for _, v := range enum.Content {
				values = append(values, v.Value)
			}
			typ = "enum:" + strings.Join(values, "|")
		}
	default:
		return "", fmt.Errorf("the property %s has the type %q with the format %q, which no field type gives", column, kind, format)
	}
	if value("nullable") == "true" {
		typ += "?"
	}
	return column + ":" + typ, nil
}

// mapValue returns the value of key in the mapping node, or nil.
func mapValue(node *yaml.Node, key string) *yaml.Node {
	if node == nil || node.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(node.Content); i += 2 {
		if node.Content[i].Value == key {
			return node.Content[i+1]
		}
	}
	return nil
}

// historyRoleRE matches the role guard of a History handler.
var historyRoleRE = regexp.MustCompile(`user\.HasRole\(([^)]*)\)`)

// historyRoles reads the roles of the role guard of a History handler.
func historyRoles(source []byte, spec Spec, config *project.Config) ([]string, error) {
	matches := historyRoleRE.FindAllSubmatch(source, -1)
	if len(matches) == 0 {
		return nil, nil
	}
	if len(matches) > 1 {
		return nil, fmt.Errorf("cannot read the role guard of the History of %s: it has more than one\nTry: treat the History handler as edited", spec.Name.Table())
	}
	var roles []string
	for _, arg := range strings.Split(string(matches[0][1]), ",") {
		constant, ok := strings.CutPrefix(strings.TrimSpace(arg), "roles.")
		i := slices.IndexFunc(config.AuthRoles().Names, func(role string) bool { return project.RoleConst(role) == constant })
		if !ok || i < 0 {
			return nil, fmt.Errorf("cannot read the role guard of the History of %s: %s is not a declared role\nTry: treat the History handler as edited", spec.Name.Table(), strings.TrimSpace(arg))
		}
		roles = append(roles, config.AuthRoles().Names[i])
	}
	return roles, nil
}
