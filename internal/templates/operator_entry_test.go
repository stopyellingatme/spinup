package templates_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stopyellingatme/spinup/internal/testutil"
)

func TestOperatorEntryWiring(t *testing.T) {
	t.Parallel()
	for _, modules := range []string{"auth", "auth,apikeys", "auth,live", "auth,audit", "auth,audit,apikeys,live", "auth,audit,billing,connect", "auth,audit,apikeys,billing,connect"} {
		t.Run(modules, func(t *testing.T) {
			t.Parallel()
			packs := append([]string{"base", "api", "web"}, strings.Split(modules, ",")...)
			tree := testutil.RenderPack(t, packs, webAppAnswers("ci,"+modules))
			main := embedFile(t, tree, "api/cmd/api/main.go")
			audit := strings.Contains(modules, "audit")
			for _, want := range []string{"auth.WithEntry()", "tenants.WithEntry()", "audit.AdminHandler(pool)"} {
				if strings.Contains(main, want) != audit {
					t.Errorf("%s: presence of %q must equal audit=%v", modules, want, audit)
				}
			}
			if !strings.Contains(main, "tenantAdmin.AdminRoutes(mux, authn)") {
				t.Error("the tenant list is not mounted")
			}
			if strings.Contains(modules, "apikeys") {
				for _, prefix := range []string{`"/api/admin/tenants"`, `"/api/admin/entry/"`} {
					if !strings.Contains(main, prefix) || !strings.Contains(main, "apikeys.WithSessionOnly(") {
						t.Errorf("the session prefixes lack %s", prefix)
					}
				}
			}
			if strings.Contains(modules, "live") && !strings.Contains(main, "kitlive.WithStreamCheck(authn.Recheck, 15*time.Second)") {
				t.Error("the live hub lacks the session check")
			}
			if strings.Contains(modules, "billing") && !strings.Contains(main, "billingSvc.TenantPlans(ctx, q, ids)") {
				t.Error("the tenant list lacks the plan source")
			}
			for _, page := range []string{"admin/tenants"} {
				load := embedFile(t, tree, "web/src/routes/"+page+"/+page.ts")
				if !strings.Contains(load, "requireOperator(user, url)") {
					t.Error("the tenant page lacks the operator guard")
				}
			}
			layout := embedFile(t, tree, "web/src/routes/+layout.svelte")
			if !strings.Contains(layout, "'/admin/tenants'") || !strings.Contains(layout, "{#if verified && session.data.entry}") {
				t.Error("the layout lacks the tenant link or the guarded banner")
			}
			banner := embedFile(t, tree, "web/src/lib/components/app/operator-banner.svelte")
			if !strings.Contains(banner, "{#if banner}\n\t<section") {
				t.Error("the banner markup must require an entry")
			}
			if audit {
				load := embedFile(t, tree, "web/src/routes/admin/audit/+page.ts")
				if !strings.Contains(load, "requireOperator(user, url)") || !strings.Contains(layout, "'/admin/audit'") {
					t.Error("the audit page lacks its guard or link")
				}
			}
		})
	}
}

func TestOperatorEntryBrowser(t *testing.T) {
	if os.Getenv("SPINUP_WEB_CHECK") != "1" {
		t.Skip("set SPINUP_WEB_CHECK=1 for the browser tests")
	}
	tree := testutil.RenderPack(t, []string{"base", "api", "web", "auth", "audit"}, webAppAnswers("ci,auth,audit"))
	dir := filepath.Join(t.TempDir(), "web")
	bunWebCheckWrite(t, tree, dir)
	bun := testutil.RequireBun(t)
	cache := testutil.WarmCache(t, filepath.Join(dir, "bun.lock"), filepath.Join(t.TempDir(), "cache"))
	env := append(os.Environ(), "BUN_INSTALL_CACHE_DIR="+cache)
	bunWebCheckRun(t, dir, bun, env, []string{"install", "--frozen-lockfile", "--offline"})
	bunWebCheckRun(t, dir, bun, env, []string{"--bun", "run", "test", "src/lib/operator-entry.test.ts"})
}
