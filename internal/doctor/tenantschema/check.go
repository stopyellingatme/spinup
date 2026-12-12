package tenantschema

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/stopyellingatme/spinup/internal/doctor"
	"github.com/stopyellingatme/spinup/internal/manifest"
	"github.com/stopyellingatme/spinup/internal/project"
	"github.com/stopyellingatme/spinup/internal/tenancy"
)

func init() {
	doctor.Register(doctor.Check{ID: "tenant-schema", Title: "Tenant schema", Scope: doctor.Local, Run: runCheck})
}

// Prepare checks the app prerequisites before either tenant check reads SQL.
// A non-nil result stops the check.
func Prepare(root string) (tenancy.List, *doctor.Result) {
	result := func(status doctor.Status, message, fix string) (tenancy.List, *doctor.Result) {
		return tenancy.List{}, &doctor.Result{Status: status, Message: message, Try: fix}
	}
	if root == "" {
		return result(doctor.Skip, "outside a spinup project", "")
	}
	config, err := project.Load(root)
	if err != nil {
		return result(doctor.Fail, "cannot read spinup.toml: "+err.Error(), "correct spinup.toml")
	}
	if !slices.Contains(config.Modules, "auth") {
		return result(doctor.Skip, "no auth module", "")
	}
	info, err := os.Stat(filepath.Join(root, "api/db/migrations"))
	if os.IsNotExist(err) {
		return result(doctor.Skip, "api/db/migrations is missing", "")
	}
	if err != nil {
		return result(doctor.Fail, "cannot read api/db/migrations: "+err.Error(), "check the directory permissions")
	}
	if !info.IsDir() {
		return result(doctor.Fail, "cannot read api/db/migrations: the path is not a directory", "restore the migrations directory")
	}
	lock, err := manifest.Load(filepath.Join(root, "spinup.lock"))
	if err != nil {
		return result(doctor.Fail, err.Error(), "correct spinup.lock")
	}
	if _, found := lock.Files["api/db/kit/00012_tenants.sql"]; slices.Contains(lock.Packs, "auth") && !found {
		return result(doctor.Warn, "this app is from before the tenancy move", "spinup upgrade")
	}
	list, _, err := tenancy.Read(root)
	if err != nil {
		return result(doctor.Fail, err.Error(), "correct "+tenancy.ListPath)
	}
	return list, nil
}

func runCheck(_ context.Context, c *doctor.Context) doctor.Result {
	list, result := Prepare(c.Root)
	if result != nil {
		return *result
	}
	schema, err := Read(c.Root)
	if err != nil {
		return doctor.Result{Status: doctor.Fail, Message: err.Error(), Try: "check the app migrations and their permissions"}
	}
	var failures []string
	warnings := slices.Clone(schema.Warnings)
	names := make([]string, 0, len(schema.Tables))
	for name := range schema.Tables {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		table := schema.Tables[name]
		entry, found := list.Find(name)
		if !found {
			failures = append(failures, name+" has no entry in "+tenancy.ListPath)
			continue
		}
		switch entry.Scope {
		case tenancy.ScopeManual:
			warnings = append(warnings, name+" has the manual scope: "+entry.Reason)
		case tenancy.ScopeShared:
			if _, ok := table.Columns["tenant_id"]; ok {
				failures = append(failures, name+" is shared but has tenant_id")
			}
		case tenancy.ScopeTenant:
			column, ok := table.Columns["tenant_id"]
			if !ok || column.Type != "bigint" || !column.NotNull || !table.tenantReference() {
				failures = append(failures, name+" needs tenant_id bigint NOT NULL with a foreign key to tenants(id)")
			}
			if !table.tenantKey() {
				failures = append(failures, name+" needs a unique key on exactly (tenant_id, id)")
			}
			for _, key := range table.Constraints {
				if key.Target == "" {
					continue
				}
				parent, exists := schema.Tables[key.Target]
				parentEntry, listed := list.Find(key.Target)
				hasTenant := false
				if exists {
					_, hasTenant = parent.Columns["tenant_id"]
				}
				if (!listed || parentEntry.Scope != tenancy.ScopeTenant) && !hasTenant {
					continue
				}
				if len(key.Columns) != 2 || key.Columns[1] != "tenant_id" || !slices.Equal(key.References, []string{"id", "tenant_id"}) {
					failures = append(failures, fmt.Sprintf("%s has a foreign key to %s without the composite tenant key", name, key.Target))
				}
			}
		}
	}
	slices.Sort(warnings)
	if len(failures) > 0 {
		failures = append(failures, warnings...)
		slices.Sort(failures)
		return doctor.Result{Status: doctor.Fail, Message: strings.Join(failures, "\n"), Try: "run spinup g tenancy. Review spinup.resources.toml. Then correct the schema with an app migration."}
	}
	if len(warnings) > 0 {
		return doctor.Result{Status: doctor.Warn, Message: strings.Join(warnings, "\n"), Try: "review the named tables and migrations. Then verify the schema with testkit.AssertTenantSchema."}
	}
	return doctor.Result{Status: doctor.OK, Message: fmt.Sprintf("tenant schema checked for %d app tables", len(names))}
}
