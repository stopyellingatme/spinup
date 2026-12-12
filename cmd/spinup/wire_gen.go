// Code maintained by the main loop. DO NOT EDIT in a unit.
//
// Blank imports pull self-registering packages (doctor checks, generators,
// deploy hooks, and similar) into the binary. The pre-seed commit of each
// milestone adds the packages that the milestone creates.

package main

import (
	// M1
	_ "github.com/stopyellingatme/spinup/internal/doctor/composelint"

	// M2
	_ "github.com/stopyellingatme/spinup/internal/doctor/checks"
	_ "github.com/stopyellingatme/spinup/internal/migrate"

	// M3
	_ "github.com/stopyellingatme/spinup/internal/gen/handler"
	_ "github.com/stopyellingatme/spinup/internal/gen/job"
	_ "github.com/stopyellingatme/spinup/internal/gen/migration"
	_ "github.com/stopyellingatme/spinup/internal/gen/model"
	_ "github.com/stopyellingatme/spinup/internal/gen/openapi"
	_ "github.com/stopyellingatme/spinup/internal/gen/resource"

	// M4
	_ "github.com/stopyellingatme/spinup/internal/doctor/clientdrift"
	_ "github.com/stopyellingatme/spinup/internal/doctor/quick"
	_ "github.com/stopyellingatme/spinup/internal/gen/client"
	_ "github.com/stopyellingatme/spinup/internal/gen/component"
	_ "github.com/stopyellingatme/spinup/internal/gen/page"

	// M5
	_ "github.com/stopyellingatme/spinup/internal/backup"
	_ "github.com/stopyellingatme/spinup/internal/doctor/plainsecrets"
	_ "github.com/stopyellingatme/spinup/internal/server"

	// M6
	_ "github.com/stopyellingatme/spinup/internal/gen/alert"
	_ "github.com/stopyellingatme/spinup/internal/gen/dashboard"
	_ "github.com/stopyellingatme/spinup/internal/monitor"

	// M7
	_ "github.com/stopyellingatme/spinup/internal/backup/pgdump"
	_ "github.com/stopyellingatme/spinup/internal/doctor/remote"
	_ "github.com/stopyellingatme/spinup/internal/maintain"
	_ "github.com/stopyellingatme/spinup/internal/maintain/pg"

	// M9
	_ "github.com/stopyellingatme/spinup/internal/gen/mailer"
	_ "github.com/stopyellingatme/spinup/internal/plugin/pack"
	_ "github.com/stopyellingatme/spinup/internal/plugin/render"

	// M10
	_ "github.com/stopyellingatme/spinup/internal/backup/walg"
	_ "github.com/stopyellingatme/spinup/internal/plugin/rpc"

	// Sidecar services (ADR 0022)
	_ "github.com/stopyellingatme/spinup/internal/doctor/rolesdrift"
	_ "github.com/stopyellingatme/spinup/internal/doctor/services"
	_ "github.com/stopyellingatme/spinup/internal/gen/roles"
	_ "github.com/stopyellingatme/spinup/internal/gen/service"
	_ "github.com/stopyellingatme/spinup/internal/gen/serviceclient"

	// Audit trail (ADR 0025)
	_ "github.com/stopyellingatme/spinup/internal/doctor/auditwired"
	_ "github.com/stopyellingatme/spinup/internal/gen/audit"

	// Feature flags (ADR 0029)
	_ "github.com/stopyellingatme/spinup/internal/doctor/flagsdrift"
	_ "github.com/stopyellingatme/spinup/internal/doctor/flagswired"
	_ "github.com/stopyellingatme/spinup/internal/gen/flags"

	// API keys (ADR 0030)
	_ "github.com/stopyellingatme/spinup/internal/doctor/apikeysdrift"
	_ "github.com/stopyellingatme/spinup/internal/doctor/apikeyswired"
	_ "github.com/stopyellingatme/spinup/internal/gen/apikeys"

	// MCP server (ADR 0031)
	_ "github.com/stopyellingatme/spinup/internal/doctor/mcpwired"
	_ "github.com/stopyellingatme/spinup/internal/gen/mcp"

	// Billing (ADR 0032)
	_ "github.com/stopyellingatme/spinup/internal/doctor/billingdrift"
	_ "github.com/stopyellingatme/spinup/internal/doctor/billingwired"
	_ "github.com/stopyellingatme/spinup/internal/gen/billing"

	// Live data (ADR 0033)
	_ "github.com/stopyellingatme/spinup/internal/doctor/consolecheck"
	_ "github.com/stopyellingatme/spinup/internal/doctor/livewired"

	// Web performance and quality gates (ADR 0034, ADR 0036)
	_ "github.com/stopyellingatme/spinup/internal/doctor/gendrift"
	_ "github.com/stopyellingatme/spinup/internal/doctor/webbundle"

	// Tenancy (ADR 0043)
	_ "github.com/stopyellingatme/spinup/internal/doctor/connectwired"
	_ "github.com/stopyellingatme/spinup/internal/doctor/deployenv"
	_ "github.com/stopyellingatme/spinup/internal/doctor/smswired"
	_ "github.com/stopyellingatme/spinup/internal/doctor/tenantfilter"
	_ "github.com/stopyellingatme/spinup/internal/doctor/tenantschema"
	_ "github.com/stopyellingatme/spinup/internal/doctor/webhookswired"
	_ "github.com/stopyellingatme/spinup/internal/gen/tenancy"
)
