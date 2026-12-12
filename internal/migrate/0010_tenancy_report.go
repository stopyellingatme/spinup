package migrate

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/stopyellingatme/spinup/internal/gen/fields"
	"github.com/stopyellingatme/spinup/internal/gen/resource"
	"github.com/stopyellingatme/spinup/internal/project"
	"github.com/stopyellingatme/spinup/internal/tenancy"
)

// TenancyReportID identifies the codemod that prints the manual steps of the tenancy move
// (ADR 0043 section 15.7).
const TenancyReportID = "0010_tenancy_report"

// The split of the lines between the two codemods. 0009_tenancy prints its plan in the
// preview, before the confirmation. Its manual steps name the files that it leaves before the
// merge. 0010_tenancy_report prints the list of work after the merge (ADR 0043 section
// 15.7): the stop, the operators, each generated file of a tenant or shared table that
// differs from the file of resource.ExistingFiles, api/openapi/schemas/audit_event.yaml and
// api/internal/handlers/tenant_schema_test.go when they differ from the form that
// 0009_tenancy writes, each missing isolation test of a generated tenant table, each table
// with the scope manual, the audit backfill, and the billing plans with a role.

// tenancyReportSection returns the reference to a section of the upgrade guide.
func tenancyReportSection(section string) string {
	return "(see " + tenancyGuide + ", \"" + section + "\")"
}

// tenancyAuditBackfill holds the three statements of the audit backfill (ADR 0043 section 6.7).
const tenancyAuditBackfill = "ALTER TABLE audit_events DISABLE TRIGGER audit_events_immutable; " +
	"UPDATE audit_events AS e SET tenant_id = t.id FROM tenants AS t WHERE e.tenant_id IS NULL AND e.owner_id IS NOT NULL AND t.personal_user_id = e.owner_id; " +
	"ALTER TABLE audit_events ENABLE TRIGGER audit_events_immutable;"

func init() { Register(tenancyReport(os.Stdout)) }

// tenancyReport returns the After codemod 0010_tenancy_report. It writes its lines to out.
// It never fails the upgrade and writes no file: each problem becomes a "Manual step:" line.
func tenancyReport(out io.Writer) Migration {
	return Migration{
		ID: TenancyReportID, Since: TenancySince, Desc: "Report the steps of the tenancy move that need a person", Stage: After,
		Plan: func(c *Ctx) ([]Change, error) { return planTenancyReport(c), nil },
		Apply: func(c *Ctx) error {
			for _, change := range planTenancyReport(c) {
				_, _ = fmt.Fprintln(out, change.Desc)
			}
			return nil
		},
	}
}

// planTenancyReport returns the lines of the report in their fixed order: the stop, the
// operators, the edited files by path, the manual tables by name, the audit backfill, and the
// billing plans in the order of spinup.toml.
func planTenancyReport(c *Ctx) []Change {
	if c.Lock == nil || !slices.Contains(c.Lock.Packs, "auth") {
		return nil
	}
	if info, err := os.Stat(c.Root); err != nil || !info.IsDir() {
		problem := "not a directory"
		if err != nil {
			problem = tenancyFirstLine(err)
		}
		return []Change{{Path: ".", Desc: tenancyManual + "check each step of the tenancy move by hand: cannot read the app (" + problem + ") (see " + tenancyGuide + ")"}}
	}
	changes := []Change{{Path: "api/db/kit", Desc: tenancyManual + "stop the app for the deploy of this release: migrate up moves the data to tenants, and the old version cannot write the new tables " + tenancyReportSection("maintenance stop")}}

	config, configErr := project.Load(c.Root)
	if configErr != nil {
		changes = append(changes, Change{Path: project.ConfigFile, Desc: tenancyManual + "name the operators by hand: cannot read " + project.ConfigFile + " (" + tenancyFirstLine(configErr) + ") " + tenancyReportSection("operators")})
	} else {
		changes = append(changes, Change{Path: project.ConfigFile, Desc: tenancyOperatorLine(config.AuthRoles().Admin)})
	}

	changes = append(changes, tenancyReportTables(c)...)

	if slices.Contains(c.Lock.Packs, "audit") {
		changes = append(changes, Change{Path: "api/db/kit", Desc: tenancyManual + "if migrate up prints \"audit: the tenant backfill of old events was skipped\", run these three statements in one transaction with the role that owns audit_events: " + tenancyAuditBackfill + " " + tenancyReportSection("audit backfill")})
	}
	if configErr == nil {
		for _, plan := range config.Billing.Plans {
			if plan.Role != "" {
				changes = append(changes, Change{Path: project.ConfigFile, Desc: tenancyManual + "remove the key role from the plan " + plan.Name + " in " + project.ConfigFile + ": a plan role has no effect after the move. Guard the route with billing.Require " + tenancyReportSection("billing")})
			}
		}
	}
	return changes
}

// tenancyOperatorLine returns the line of the operators. The SQL statement lists the accounts
// that held the admin role before the move: users.role keeps that value for one release.
func tenancyOperatorLine(admin string) string {
	query := "SELECT email FROM users WHERE role = '" + strings.ReplaceAll(admin, "'", "''") + "' ORDER BY email;"
	return tenancyManual + "name the operators: no account is an operator after the move, so each page under /admin/ answers 403. " +
		"List the accounts that held the admin role with " + query + " Then run go run ./cmd/api user set-operator --email <email> in api/ for each account of your staff " + tenancyReportSection("operators")
}

// tenancyReportTables returns the lines of the files, sorted by path, then the lines of the
// problems, and then the lines of the manual tables, sorted by name. A file line names an
// edited file or a missing isolation test. It finds each edited file of a resource with the
// detection of 0009_tenancy: resource.ExistingFiles, or the paths of the resource when
// ExistingFiles cannot read the resource back.
func tenancyReportTables(c *Ctx) []Change {
	root := c.Root
	files := map[string]string{}
	edited := func(p, step string) {
		files[p] = tenancyManual + "move " + p + " to tenants by hand: the file has edits, so the upgrade did not replace it" + step + " " + tenancyReportSection("edited files")
	}
	var problems []Change
	problem := func(p, what string, err error) {
		problems = append(problems, Change{Path: p, Desc: tenancyManual + what + " (" + tenancyFirstLine(err) + ") " + tenancyReportSection("edited files")})
	}
	// The audit event schema, as 0009_tenancy writes it (planAuditSchema).
	if slices.Contains(c.Lock.Packs, "audit") {
		current, err := tenancyRead(root, tenancyAuditSchemaPath)
		switch {
		case err != nil:
			problem(tenancyAuditSchemaPath, "check "+tenancyAuditSchemaPath+" by hand", err)
		case current != nil && !bytes.Equal(current, tenancyAuditSchema()):
			edited(tenancyAuditSchemaPath, ". Add the property tenant_id (type integer, format int64) to AuditEvent")
		}
	}
	list, found, err := tenancy.Read(root)
	if err != nil {
		return append(tenancyFileLines(files, problems), Change{Path: tenancy.ListPath, Desc: tenancyManual + "check the generated files and the manual tables by hand: cannot read " + tenancy.ListPath + " (" + tenancyFirstLine(err) + ") " + tenancyReportSection("edited files")})
	}
	if !found {
		return tenancyFileLines(files, problems)
	}
	// The schema test, as 0009_tenancy writes it (planSchemaTest).
	if current, err := tenancyRead(root, tenancySchemaTestPath); err != nil {
		problem(tenancySchemaTestPath, "check "+tenancySchemaTestPath+" by hand", err)
	} else if current != nil {
		if _, data, err := resource.TenantSchemaTestFile(root); err != nil {
			problem(tenancySchemaTestPath, "check "+tenancySchemaTestPath+" by hand", err)
		} else if !bytes.Equal(current, data) {
			edited(tenancySchemaTestPath, ". Name the shared tables of "+tenancy.ListPath+" in it")
		}
	}
	var manual []string
	for _, entry := range list.Tables {
		switch {
		case entry.Scope == tenancy.ScopeManual:
			manual = append(manual, entry.Name)
		case entry.Generated && (entry.Scope == tenancy.ScopeTenant || entry.Scope == tenancy.ScopeShared):
			paths, err := tenancyEditedFiles(root, entry.Name)
			if err != nil {
				problems = append(problems, Change{Path: tenancy.ListPath, Desc: tenancyManual + "check the generated files of " + entry.Name + " by hand (" + tenancyFirstLine(err) + ") " + tenancyReportSection("edited files")})
			}
			for _, p := range paths {
				edited(p, "")
			}
			if entry.Scope == tenancy.ScopeTenant {
				if p, desc := tenancyIsolationLine(root, entry.Name); p != "" {
					files[p] = desc
				}
			}
		}
	}
	slices.Sort(manual)
	changes := tenancyFileLines(files, problems)
	for _, name := range slices.Compact(manual) {
		changes = append(changes, Change{Path: tenancy.ListPath, Desc: tenancyManual + "move the table " + name + " to tenants by hand, then set its scope in " + tenancy.ListPath + " " + tenancyReportSection("manual tables")})
	}
	return changes
}

// tenancyFileLines returns the lines of files, sorted by path, and then the problems.
func tenancyFileLines(files map[string]string, problems []Change) []Change {
	paths := make([]string, 0, len(files))
	for p := range files {
		paths = append(paths, p)
	}
	slices.Sort(paths)
	changes := make([]Change, 0, len(paths)+len(problems))
	for _, p := range paths {
		changes = append(changes, Change{Path: p, Desc: files[p]})
	}
	return append(changes, problems...)
}

// tenancyIsolationLine returns the path and the line of the isolation test of the generated
// tenant table table when the file is missing (ADR 0043 section 15.4). The line gives the
// reason of resource.TenantTestFile when spinup cannot render the test. It returns an empty
// path when the file exists.
func tenancyIsolationLine(root, table string) (string, string) {
	name, err := fields.ParseName(table)
	if err != nil {
		return "", ""
	}
	p := "api/internal/handlers/" + name.PluralSnake() + "_tenant_test.go"
	if exists, err := tenancyExists(root, p); err == nil && exists {
		return "", ""
	} else if err != nil {
		return p, tenancyManual + "check the isolation test " + p + " of " + table + " by hand (" + tenancyFirstLine(err) + ") " + tenancyReportSection("isolation tests")
	}
	reason := "the upgrade did not write it"
	if _, _, err := resource.TenantTestFile(root, table); err != nil {
		reason = "spinup cannot render it: " + tenancyFirstLine(err)
	}
	return p, tenancyManual + "write the isolation test " + p + " of " + table + " by hand: " + reason + " " + tenancyReportSection("isolation tests")
}

// tenancyEditedFiles returns the files of the generated resource of table that differ from
// the files of resource.ExistingFiles. When ExistingFiles cannot read the resource back, each
// API file of the resource keeps the form before tenants, so it returns each one.
func tenancyEditedFiles(root, table string) ([]string, error) {
	files, err := resource.ExistingFiles(root, table)
	if err != nil {
		return tenancyResourcePaths(root, table)
	}
	var edited []string
	for _, f := range files {
		current, err := tenancyRead(root, f.Path)
		if err != nil {
			return edited, err
		}
		if current != nil && !bytes.Equal(current, f.Data) {
			edited = append(edited, f.Path)
		}
	}
	return edited, nil
}

// tenancyFirstLine returns the first line of the message of err, without its Try: line.
func tenancyFirstLine(err error) string {
	line, _, _ := strings.Cut(err.Error(), "\n")
	return line
}
