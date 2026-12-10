package resource

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/spf13/pflag"

	"github.com/stopyellingatme/spinup/internal/db/ops"
	"github.com/stopyellingatme/spinup/internal/gen"
	"github.com/stopyellingatme/spinup/internal/gen/fields"
	livegen "github.com/stopyellingatme/spinup/internal/gen/live"
	mcpgenerator "github.com/stopyellingatme/spinup/internal/gen/mcp"
	"github.com/stopyellingatme/spinup/internal/gen/registry"
	"github.com/stopyellingatme/spinup/internal/gen/resource/validation"
	"github.com/stopyellingatme/spinup/internal/manifest"
	"github.com/stopyellingatme/spinup/internal/project"
	"github.com/stopyellingatme/spinup/internal/ui"
	"github.com/stopyellingatme/spinup/internal/vfs"
)

func init() {
	registry.Register(gen.Generator{
		Name:  "resource",
		Short: "Generate a CRUD API resource: migration, queries, OpenAPI, handlers, and tests",
		Example: `  # Add a ticket resource with typed fields
  spinup g resource ticket title:string body:text status:enum:open|closed

  # Add a resource that all signed-in users share, for staff only
  spinup g resource note body:text --shared --role staff

  # Add a resource without web pages
  spinup g resource invoice total:decimal due:date --api-only`,
		Usage: "<name> <field:type>...",
		Flags: func(fs *pflag.FlagSet) {
			fs.Bool("live", false, "publish live changes (requires the live module)")
			fs.Bool("mcp", false, "generate typed MCP tools (requires the mcp module)")
			fs.Bool("pages-only", false, "regenerate only the resource pages and navigation")
			fs.Bool("api-only", false, "skip the parts that other packs register, such as web pages")
			fs.Bool("no-tests", false, "skip the handler test file")
			fs.Bool("shared", false, "share rows between signed-in users (requires auth)")
			fs.String("role", "", "comma-separated roles that can use the resource (requires auth)")
			fs.Bool("audit", false, "enable audit (requires the audit module)")
			fs.Bool("no-audit", false, "disable audit for this resource")
			fs.String("audit-redact", "", "additional columns to redact from the trail")
			fs.String("history-role", "", "comma-separated roles that can read history")
		},
		Run: run,
	})
}

// Spec is the resource that the generator and its parts plan.
type Spec struct {
	// Root is the project root.
	Root string
	// Name is the resource name.
	Name fields.Name
	// Fields are the writable fields, in argument order.
	Fields []fields.Field
	// Owned reports a tenant resource (ADR 0043 section 5): each row belongs
	// to the active tenant of the user that made it. The column tenant_id
	// holds the tenant, and the maker column user_id holds the user.
	Owned bool
	// Shared reports whether auth protects a table shared by all signed-in users.
	Shared bool
	// Audit describes the trail and its history guard.
	Audit AuditSpec
	// Live publishes changes in the transaction of each write.
	Live bool
	// Roles are the declared roles that can use the resource.
	Roles []string
	// pagesOnly permits the runner to apply the existing page overwrite rules.
	pagesOnly bool
	// tenantRefs are the ref fields that must refer to rows of the same tenant.
	tenantRefs []tenantRef
	// columnOrder holds the columns of the table in the order of the migrated schema, when
	// a migration creates the table. The query file lists its columns in this order, so
	// sqlc maps a row of a moved table to the model (ADR 0043 section 15.5).
	columnOrder []string
}

// Part plans extra files for each resource, such as web pages.
type Part struct {
	// Name identifies the part. Parts run in name order.
	Name string
	// Plan returns the files of the part and the post-steps they need.
	Plan func(ctx context.Context, spec Spec) (vfs.Plan, []gen.PostStep, error)
	// Paths, when set, returns the files that the part owns for a resource,
	// relative to the project root. Paths includes them.
	Paths func(name fields.Name) []string
}

var (
	partsMu sync.RWMutex
	parts   []Part
)

// RegisterPart adds a part to every later resource. It panics for an empty
// name, a nil Plan, or a duplicate name.
func RegisterPart(p Part) {
	partsMu.Lock()
	defer partsMu.Unlock()
	if p.Name == "" || p.Plan == nil {
		panic("resource part needs a name and a Plan")
	}
	for _, existing := range parts {
		if existing.Name == p.Name {
			panic(fmt.Sprintf("duplicate resource part %q", p.Name))
		}
	}
	parts = append(parts, p)
}

func registeredParts() []Part {
	partsMu.RLock()
	defer partsMu.RUnlock()
	sorted := append([]Part(nil), parts...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Name < sorted[j].Name })
	return sorted
}

// The paths that the built-in parts write, relative to the project root.
const (
	serverPath         = "api/internal/handlers/server.go"
	requiredFieldsPath = validation.Path
	routesGenPath      = "api/internal/routes/routes_gen.go"
)

// QueriesPath returns the sqlc queries file of a resource.
func QueriesPath(name fields.Name) string { return "api/db/queries/" + name.PluralSnake() + ".sql" }

// SchemasPath returns the OpenAPI schemas file of a resource.
func SchemasPath(name fields.Name) string {
	return "api/openapi/schemas/" + name.Snake() + ".yaml"
}

func openapiPathsPath(name fields.Name) string {
	return "api/openapi/paths/" + name.PluralSnake() + ".yaml"
}

func handlersPath(name fields.Name) string {
	return "api/internal/handlers/" + name.PluralSnake() + ".go"
}

func handlersTestPath(name fields.Name) string {
	return "api/internal/handlers/" + name.PluralSnake() + "_test.go"
}

// Paths returns the files that a resource owns, without its migration and
// without the files that all resources share (server.go, routes_gen.go,
// tenant_schema_test.go, and spinup.resources.toml).
// The list includes the files of registered parts. It is sorted.
// Destroy ignores absent paths and preserves the shared feed registrations.
func Paths(name fields.Name) []string {
	paths := []string{livegen.FeedPath(name), QueriesPath(name), openapiPathsPath(name), SchemasPath(name), handlersPath(name), handlersTestPath(name), tenantTestPath(name), historyHandlerPath(Spec{Name: name}), historyPathsPath(Spec{Name: name})}
	for _, p := range registeredParts() {
		if p.Paths != nil {
			paths = append(paths, p.Paths(name)...)
		}
	}
	sort.Strings(paths)
	return paths
}

// ParseSpec reads the resource name and fields from generator arguments.
// It refuses a resource without fields, a reference to a table that no
// migration creates, and a reference to the resource itself that is not
// nullable.
func ParseSpec(root string, args []string, usage string) (Spec, error) {
	if len(args) < 2 {
		return Spec{}, fmt.Errorf("expected a name and at least one field\nTry: spinup g %s", usage)
	}
	name, err := fields.ParseName(args[0])
	if err != nil {
		return Spec{}, err
	}
	if reservedResourceName(name) {
		return Spec{}, fmt.Errorf("resource name %q is reserved for the API reference\nTry: choose another name, for example document", args[0])
	}
	fs, err := fields.Parse(args[1:])
	if err != nil {
		return Spec{}, err
	}
	for _, f := range fs {
		if f.Type.Ref == "" {
			continue
		}
		if f.Type.Ref == name.Snake() {
			if !f.Nullable {
				return Spec{}, fmt.Errorf("field %q refers to %s itself, so it must be nullable: the first row has nothing to refer to\nTry: use %s:ref:%s?", f.Name.Snake(), name.Table(), f.Name.Snake(), f.Type.Ref)
			}
			continue
		}
		parent, _ := fields.ParseName(f.Type.Ref)
		_, ok, err := findTable(root, parent.Table())
		if err != nil {
			return Spec{}, err
		}
		if !ok {
			return Spec{}, fmt.Errorf("field %q refers to the table %s, but no migration in %s creates it\nTry: spinup g model %s <field:type>... first", f.Name.Snake(), parent.Table(), ops.MigrationsDir, parent.Snake())
		}
	}
	return Spec{Root: root, Name: name, Fields: fs}, nil
}

// PlanModel plans the migration, the queries file, and the schemas file of
// spec. When a migration already creates the table, PlanModel fails unless
// force is set. With force, it rewrites that migration when its name is
// NNNNN_create_<table>.sql, and plans no migration otherwise.
func PlanModel(spec Spec, force bool) (vfs.Plan, error) {
	table := spec.Name.Table()
	var plan vfs.Plan
	existing, ok, err := findTable(spec.Root, table)
	if err != nil {
		return vfs.Plan{}, err
	}
	if spec.Audit.On && ok {
		return vfs.Plan{}, fmt.Errorf("cannot audit an existing resource through its create migration\nTry: spinup g audit %s", table)
	}
	migration := ""
	switch {
	case ok && !force:
		return vfs.Plan{}, fmt.Errorf("the table %s already exists in %s/%s\nTry: pass --force to generate the files again, or choose another name", table, ops.MigrationsDir, existing.File)
	case ok && strings.HasSuffix(existing.File, "_create_"+table+".sql"):
		migration = existing.File
	case !ok:
		migration, err = ops.NextMigrationName(migrationsDir(spec.Root), "create_"+table)
		if err != nil {
			return vfs.Plan{}, withTry(err)
		}
	}
	if spec.Audit.On {
		if err := CheckAuditMigration(spec.Root, migration); err != nil {
			return vfs.Plan{}, err
		}
	}
	if ok {
		spec.columnOrder = existing.columnNames()
	}
	files := []vfs.File{
		{Path: QueriesPath(spec.Name), Data: queriesSQL(spec), Class: string(manifest.Scaffold)},
		{Path: SchemasPath(spec.Name), Data: schemasYAML(spec), Class: string(manifest.Scaffold)},
	}
	if migration != "" {
		files = append(files, vfs.File{Path: ops.MigrationsDir + "/" + migration, Data: migrationSQL(spec), Class: string(manifest.Seed)})
	}
	for _, f := range files {
		if err := plan.Add(f); err != nil {
			return vfs.Plan{}, err
		}
	}
	return plan, nil
}

// withTry keeps the Try line of a ui.Error in the error text.
func withTry(err error) error {
	var ue *ui.Error
	if errors.As(err, &ue) && ue.Try != "" {
		return fmt.Errorf("%w\nTry: %s", err, ue.Try)
	}
	return err
}

// Bool reads a boolean flag. A missing flag set or flag reads as false.
func Bool(flags *pflag.FlagSet, name string) bool {
	if flags == nil {
		return false
	}
	v, err := flags.GetBool(name)
	return err == nil && v
}

func run(ctx context.Context, in gen.Input) (*gen.Output, error) {
	return build(ctx, in, registeredParts())
}

// build plans a resource with the built-in parts and then parts, which must
// be in name order.
func build(ctx context.Context, in gen.Input, parts []Part) (*gen.Output, error) {
	spec, err := ParseSpec(in.Root, in.Args, "resource <name> <field:type>... (for example: spinup g resource todo title:string done:bool)")
	if err != nil {
		return nil, err
	}
	if Bool(in.Flags, "pages-only") {
		return buildPagesOnly(ctx, in, spec, parts)
	}
	authenticated, err := hasAuth(in.Root)
	if err != nil {
		return nil, err
	}
	config, err := loadResourceConfig(in.Root)
	if err != nil {
		return nil, err
	}
	if err := configureFlags(&spec, in.Flags, in.Lock, config, authenticated); err != nil {
		return nil, err
	}
	if spec.Owned {
		for _, f := range spec.Fields {
			switch f.Column() {
			case "user_id":
				return nil, fmt.Errorf("field %q conflicts with the maker column of a tenant resource\nTry: choose another field name", f.Column())
			case "tenant_id":
				return nil, fmt.Errorf("field %q conflicts with the tenant column of a tenant resource\nTry: choose another field name", f.Column())
			}
		}
	}
	if spec.tenantRefs, err = planTenantRefs(spec); err != nil {
		return nil, err
	}
	plan, err := PlanModel(spec, Bool(in.Flags, "force"))
	if err != nil {
		return nil, err
	}
	apiPlan, err := planAPI(spec, !Bool(in.Flags, "no-tests"), config.AuthRoles().Names)
	if err != nil {
		return nil, err
	}
	if plan, err = plan.Merge(apiPlan); err != nil {
		return nil, fmt.Errorf("%w\nTry: report this generator bug", err)
	}
	steps := []gen.PostStep{gen.PostOpenAPI, gen.PostSQLC, gen.PostGofmt}
	if spec.Audit.On {
		history, _, err := PlanHistory(spec, false)
		if err != nil {
			return nil, err
		}
		plan, err = plan.Merge(history)
		if err != nil {
			return nil, err
		}
	}
	pagesRan := false
	if !Bool(in.Flags, "api-only") {
		for _, p := range parts {
			partPlan, partSteps, err := p.Plan(ctx, spec)
			if err != nil {
				return nil, fmt.Errorf("resource part %q: %w", p.Name, err)
			}
			if plan, err = plan.Merge(partPlan); err != nil {
				return nil, fmt.Errorf("resource part %q: %w", p.Name, err)
			}
			steps = append(steps, partSteps...)
			pagesRan = pagesRan || p.Name == "pages"
		}
	}
	if pagesRan {
		if plan, err = PlanNav(in.Root, plan, nil); err != nil {
			return nil, err
		}
	}
	edits := validationEdits(apiPlan)
	if authenticated {
		var listEdits []string
		if plan, listEdits, err = planTenancy(spec, plan, !Bool(in.Flags, "no-tests")); err != nil {
			return nil, err
		}
		edits = append(edits, listEdits...)
	}
	out := &gen.Output{
		Plan:      plan,
		PostSteps: steps,
		Next:      []string{"spinup db migrate up", "cd api && go test ./..."},
		Edits:     edits,
	}
	if spec.Live {
		out, err = addLive(spec, in, out)
		if err != nil {
			return nil, err
		}
	}
	if Bool(in.Flags, "mcp") {
		return addMCP(spec, in, out)
	}
	return out, nil
}

// buildPagesOnly plans browser files without changing the API. It refuses the
// flags that a full run refuses (configureFlags). It reads spinup.toml only for
// --role and --history-role.
func buildPagesOnly(ctx context.Context, in gen.Input, spec Spec, parts []Part) (*gen.Output, error) {
	if Bool(in.Flags, "api-only") {
		return nil, fmt.Errorf("cannot use --pages-only with --api-only\nTry: remove one of the flags")
	}
	lock, err := manifest.Load(filepath.Join(in.Root, "spinup.lock"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if lock == nil || !slices.Contains(lock.Packs, "web") {
		return nil, fmt.Errorf("cannot generate pages: this app has no web app\nTry: remove --pages-only")
	}
	spec.pagesOnly = true
	// Only the role flags read spinup.toml, so a broken API configuration does
	// not stop the pages of a resource without a role guard.
	config := &project.Config{}
	if in.Flags != nil && (in.Flags.Changed("role") || in.Flags.Changed("history-role")) {
		if config, err = loadResourceConfig(in.Root); err != nil {
			return nil, err
		}
	}
	if err := configureFlags(&spec, in.Flags, lock, config, slices.Contains(lock.Packs, "auth")); err != nil {
		return nil, err
	}
	// --mcp changes no page, but a full run refuses it without the module.
	if Bool(in.Flags, "mcp") {
		if err := mcpgenerator.RequirePack(lock); err != nil {
			return nil, err
		}
	}
	for _, part := range parts {
		if part.Name != "pages" {
			continue
		}
		plan, _, err := part.Plan(ctx, spec)
		if err != nil {
			return nil, fmt.Errorf("resource part %q: %w", part.Name, err)
		}
		plan, err = PlanNav(in.Root, plan, nil)
		if err != nil {
			return nil, err
		}
		return &gen.Output{Plan: plan}, nil
	}
	return nil, fmt.Errorf("cannot generate pages: the pages part is not registered\nTry: use a spinup build with the pages generator")
}

// configureFlags applies the flags that shape both the API and the pages of a
// resource: --live, --role, --shared, and the audit flags. A full run and a
// --pages-only run share it, so both refuse the same flags with the same error.
// lock gives the module packs, and authenticated tells whether the app has auth.
func configureFlags(spec *Spec, flags *pflag.FlagSet, lock *manifest.Lock, config *project.Config, authenticated bool) error {
	roles, err := resourceRoles(config, flags)
	if err != nil {
		return err
	}
	spec.Live = Bool(flags, "live")
	if spec.Live {
		if err := livegen.RequirePack(lock); err != nil {
			return err
		}
		if !authenticated {
			return fmt.Errorf("cannot publish live changes because the auth module is missing\nTry: spinup module add auth")
		}
	}
	spec.Roles = roles
	if len(spec.Roles) > 0 {
		if !authenticated {
			return fmt.Errorf("cannot generate a role-guarded resource because the auth module is missing\nTry: spinup module add auth")
		}
		if err := rolesFileMatches(spec.Root, config); err != nil {
			return err
		}
	}
	spec.Shared = Bool(flags, "shared")
	if spec.Shared && !authenticated {
		return fmt.Errorf("cannot generate a shared resource without the auth module\nTry: drop --shared")
	}
	spec.Owned = authenticated && !spec.Shared
	return configureAudit(spec, flags, config, auditColumns(*spec))
}

// loadResourceConfig reads the project configuration or supplies its defaults
// when unit-test input has no spinup.toml.
func loadResourceConfig(root string) (*project.Config, error) {
	config, err := project.Load(root)
	if errors.Is(err, os.ErrNotExist) {
		return &project.Config{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("load %s: %w\nTry: fix %s", project.ConfigFile, err, project.ConfigFile)
	}
	return config, nil
}

// resourceRoles reads the --role flag and validates each requested role.
func resourceRoles(config *project.Config, flags *pflag.FlagSet) ([]string, error) {
	if flags == nil || !flags.Changed("role") {
		return nil, nil
	}
	value, err := flags.GetString("role")
	if err != nil {
		return nil, fmt.Errorf("read --role: %w\nTry: pass --role manager", err)
	}
	var roles []string
	for _, role := range strings.Split(value, ",") {
		role = strings.TrimSpace(role)
		if role != "" {
			roles = append(roles, role)
		}
	}
	if len(roles) == 0 {
		return nil, fmt.Errorf("cannot generate a role-guarded resource because the --role list is empty\nTry: pass --role manager")
	}
	declared := config.AuthRoles()
	if err := declared.Validate(); err != nil {
		return nil, err
	}
	for _, role := range roles {
		if !slices.Contains(declared.Names, role) {
			return nil, fmt.Errorf("cannot generate a role-guarded resource because role %q is not declared\nTry: use one of: %s, or add the role to [auth] and run spinup g roles", role, strings.Join(declared.Names, ", "))
		}
	}
	return roles, nil
}

// rolesFileMatches checks that the generated constants match the project roles.
func rolesFileMatches(root string, config *project.Config) error {
	want := project.RenderRolesFile(config.AuthRoles())
	path := filepath.Join(root, filepath.FromSlash(project.RolesFilePath))
	got, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("cannot generate a role-guarded resource because %s is missing\nTry: spinup g roles", project.RolesFilePath)
	}
	if err != nil {
		return fmt.Errorf("read %s: %w\nTry: check the file permissions", project.RolesFilePath, err)
	}
	if !slices.Equal(got, want) {
		return fmt.Errorf("cannot generate a role-guarded resource because %s differs from [auth] in %s\nTry: spinup g roles", project.RolesFilePath, project.ConfigFile)
	}
	return nil
}

// planAPI plans the OpenAPI paths, the handlers, their test, and the shared
// server and route files.
func planAPI(spec Spec, tests bool, declaredRoles []string) (vfs.Plan, error) {
	module, err := apiModule(spec.Root)
	if err != nil {
		return vfs.Plan{}, err
	}
	rc := newResourceCode(spec, module, deniedRole(spec.Roles, declaredRoles))
	server, err := os.ReadFile(filepath.Join(spec.Root, filepath.FromSlash(serverPath)))
	switch {
	case errors.Is(err, os.ErrNotExist):
		rc.newServer, rc.boundedOffset = true, true
	case err != nil:
		return vfs.Plan{}, fmt.Errorf("read %s: %w\nTry: check the file permissions", serverPath, err)
	default:
		// An app owns server.go after the first resource. Only a server.go
		// with the offset bound passes the generated offset test.
		rc.boundedOffset = bytes.Contains(server, []byte("maxOffset"))
	}
	handlers, err := rc.handlersGo()
	if err != nil {
		return vfs.Plan{}, err
	}
	routes, err := routesGo(module, spec.Owned || spec.Shared)
	if err != nil {
		return vfs.Plan{}, err
	}
	files := []vfs.File{
		{Path: openapiPathsPath(spec.Name), Data: pathsYAML(spec), Class: string(manifest.Scaffold)},
		{Path: handlersPath(spec.Name), Data: handlers, Class: string(manifest.Scaffold)},
		{Path: routesGenPath, Data: routes, Class: string(manifest.Managed)},
	}
	if tests {
		parents, err := parentInserts(spec.Root, spec)
		if err != nil {
			return vfs.Plan{}, err
		}
		test, err := rc.handlersTestGo(parents)
		if err != nil {
			return vfs.Plan{}, err
		}
		files = append(files, vfs.File{Path: handlersTestPath(spec.Name), Data: test, Class: string(manifest.Scaffold)})
	}
	replacement, changed, err := validationReplacement(spec.Root)
	if err != nil {
		return vfs.Plan{}, err
	}
	if changed {
		files = append(files, vfs.File{Path: requiredFieldsPath, Data: replacement, Class: string(manifest.Scaffold)})
	}
	for _, shared := range []struct{ path, source string }{
		{serverPath, serverGo},
	} {
		if _, err := os.Stat(filepath.Join(spec.Root, filepath.FromSlash(shared.path))); errors.Is(err, os.ErrNotExist) {
			source, err := withModule(shared.source, module)
			if err != nil {
				return vfs.Plan{}, err
			}
			files = append(files, vfs.File{Path: shared.path, Data: source, Class: string(manifest.Scaffold)})
		} else if err != nil {
			return vfs.Plan{}, fmt.Errorf("check %s: %w\nTry: check the file permissions", shared.path, err)
		}
	}
	var plan vfs.Plan
	for _, f := range files {
		if err := plan.Add(f); err != nil {
			return vfs.Plan{}, err
		}
	}
	return plan, nil
}

// deniedRole returns a declared role outside allowed, or an undeclared value
// when every declared role can use the resource.
func deniedRole(allowed, declared []string) string {
	for _, role := range declared {
		if !slices.Contains(allowed, role) {
			return role
		}
	}
	return "__spinup_forbidden_role"
}

// hasAuth reports whether the lock lists the auth module.
func hasAuth(root string) (bool, error) {
	lock, err := manifest.Load(filepath.Join(root, "spinup.lock"))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read spinup.lock: %w\nTry: restore a valid spinup.lock", err)
	}
	return slices.Contains(lock.Packs, "auth"), nil
}
